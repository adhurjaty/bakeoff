// Command loadtest runs a whole bakeoff against a server with many
// simulated voters, and checks that every voter sees every phase change
// promptly and that every submitted score is counted exactly.
//
//	go run ./cmd/loadtest -url https://bakeoff.example.com -n 100 -pin-file ~/.config/bakeoff/host-pin -reset
//
// Each voter has its own connections (like separate phones) and cookie,
// keeps a live event stream open, and fills in all nine scores at its own
// pace once voting opens, with plenty of odd decimals. Some try an invalid
// score first, some drop their stream mid-ballot and reconnect, some change
// a score after submitting, and a few never submit. The host side opens
// voting, waits for the ballots, closes, tries a double press, and reveals.
//
// The server holds one contest, so the run needs it fresh (not opened yet,
// no visitors). -reset archives whatever is there and starts fresh before
// the run, and again afterwards so the test ballots don't linger.
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	mrand "math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------- Wire types (a subset of the server's snapshots) ----------

type slot struct {
	Entry    string `json:"entry"`
	Category string `json:"category"`
}

type voterSnap struct {
	Phase   string `json:"phase"`
	Entries []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Team string `json:"team"`
	} `json:"entries"`
	Categories []struct {
		ID string `json:"id"`
	} `json:"categories"`
	Ballot struct {
		Scores    map[string]map[string]string `json:"scores"`
		Submitted bool                         `json:"submitted"`
		Missing   []slot                       `json:"missing"`
	} `json:"ballot"`
	Revealed *revealed `json:"revealed"`
}

type revealed struct {
	Entries []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Team string `json:"team"`
	} `json:"entries"`
	Results struct {
		Ballots    int `json:"ballots"`
		Scoreboard []struct {
			Entry      string            `json:"entry"`
			ByCategory map[string]string `json:"byCategory"`
			Total      string            `json:"total"`
		} `json:"scoreboard"`
	} `json:"results"`
}

type hostSnap struct {
	Phase string `json:"phase"`
	Stats struct {
		Devices    int `json:"devices"`
		Submitted  int `json:"submitted"`
		InProgress int `json:"inProgress"`
	} `json:"stats"`
	Revealed *revealed `json:"revealed"`
}

// ---------- Errors and HTTP ----------

var (
	baseURL   string
	hostPin   string
	errorsMu  sync.Mutex
	errorList []string
	httpCalls atomic.Int64
)

func fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	errorsMu.Lock()
	errorList = append(errorList, msg)
	n := len(errorList)
	errorsMu.Unlock()
	if n <= 20 {
		log.Print("ERROR ", msg)
	}
}

// newClient is one phone: its own connections and its own cookie jar.
func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 4
	return &http.Client{Jar: jar, Transport: tr}
}

// call sends a request and decodes a JSON response into out (if non-nil).
func call(c *http.Client, method, path string, body any, host bool, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, baseURL+path, rd)
	if err != nil {
		return 0, err
	}
	if body != nil || method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	if host {
		req.Header.Set("X-Host-Pin", hostPin)
	}
	httpCalls.Add(1)
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, err
	}
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s: %w", path, err)
		}
	}
	return resp.StatusCode, nil
}

// ---------- Event streams ----------

// stream reads a voter's live snapshots and records when each phase
// first arrived.
type stream struct {
	mu      sync.Mutex
	first   map[string]time.Time // phase -> first time seen
	last    voterSnap
	count   int
	resp    *http.Response
	changed chan struct{}
}

func openStream(c *http.Client) (*stream, error) {
	req, _ := http.NewRequest("GET", baseURL+"/api/events", nil)
	httpCalls.Add(1)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("events: status %d", resp.StatusCode)
	}
	s := &stream{first: map[string]time.Time{}, resp: resp, changed: make(chan struct{}, 1)}
	go s.read()
	return s, nil
}

func (s *stream) read() {
	sc := bufio.NewScanner(s.resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || data == "{}" {
			continue
		}
		var snap voterSnap
		if err := json.Unmarshal([]byte(data), &snap); err != nil {
			fail("bad event: %v", err)
			continue
		}
		now := time.Now()
		s.mu.Lock()
		if _, seen := s.first[snap.Phase]; !seen {
			s.first[snap.Phase] = now
		}
		s.last = snap
		s.count++
		s.mu.Unlock()
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}

func (s *stream) close() { s.resp.Body.Close() }

func (s *stream) seen(phase string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.first[phase]
	return t, ok
}

func (s *stream) snapshot() voterSnap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// waitFor blocks until the stream has seen phase, or the timeout passes.
func (s *stream) waitFor(phase string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if _, ok := s.seen(phase); ok {
			return true
		}
		select {
		case <-s.changed:
		case <-deadline:
			return false
		}
	}
}

// ---------- Voters ----------

type voter struct {
	n          int
	client     *http.Client
	stream     *stream
	reopened   bool                         // the stream was dropped and reopened mid-ballot
	final      map[string]map[string]string // what this voter last saved
	submitted  bool
	willSubmit bool
}

type plan struct {
	entries    []string
	categories []string
}

// randomScore returns a score as typed and the exact value it stands for.
// Most are tidy; some are long decimals; a few use a comma.
func randomScore(rng *mrand.Rand) (typed, exact string) {
	var s string
	switch n := rng.IntN(10); {
	case n == 0: // up to 10 decimals
		whole := rng.IntN(5)
		frac := fmt.Sprintf("%010d", rng.Int64N(10_000_000_000))
		s = fmt.Sprintf("%d.%s", whole, frac)
	case n < 3:
		s = fmt.Sprintf("%d.%02d", rng.IntN(5), rng.IntN(100))
	case n < 6:
		s = fmt.Sprintf("%d.5", rng.IntN(5))
	default:
		s = strconv.Itoa(rng.IntN(6))
	}
	if rng.IntN(15) == 0 {
		return strings.Replace(s, ".", ",", 1), s
	}
	return s, s
}

func (v *voter) save(rng *mrand.Rand, entry, cat string) bool {
	typed, exact := randomScore(rng)
	var resp struct {
		Value string `json:"value"`
	}
	code, err := call(v.client, "PUT", "/api/scores", map[string]string{"entry": entry, "category": cat, "value": typed}, false, &resp)
	if err != nil || code != 200 {
		fail("voter %d: save %s/%s=%q: status %d, %v", v.n, entry, cat, typed, code, err)
		return false
	}
	if !sameDecimal(resp.Value, exact) {
		fail("voter %d: saved %q as %q", v.n, typed, resp.Value)
	}
	if v.final[entry] == nil {
		v.final[entry] = map[string]string{}
	}
	v.final[entry][cat] = resp.Value
	return true
}

// vote runs one voter's whole ballot once voting is open.
func (v *voter) vote(p plan, rng *mrand.Rand, think time.Duration, drop, editAfter bool) {
	time.Sleep(time.Duration(rng.Int64N(int64(think)/2 + 1)))

	// One in eight tries an invalid score first and must get a 422 naming it.
	if rng.IntN(8) == 0 {
		bad := []string{"6", "1e2", "-1", "3.14159265358", "four"}[rng.IntN(5)]
		var e struct {
			Error, Entry, Category string
		}
		req, _ := json.Marshal(map[string]string{"entry": p.entries[0], "category": p.categories[0], "value": bad})
		code, err := callRaw(v.client, "PUT", "/api/scores", req, &e)
		if err != nil || code != 422 || e.Entry != p.entries[0] || e.Error == "" {
			fail("voter %d: invalid score %q: status %d %+v %v", v.n, bad, code, e, err)
		}
	}

	slots := 0
	total := len(p.entries) * len(p.categories)
	for _, e := range p.entries {
		for _, c := range p.categories {
			if !v.save(rng, e, c) {
				return
			}
			slots++
			time.Sleep(time.Duration(rng.Int64N(int64(think)/(2*int64(total)) + 1)))
			if drop && slots == total/2 {
				v.dropAndReconnect(p)
			}
		}
	}

	if !v.willSubmit {
		return
	}
	var snap voterSnap
	code, err := call(v.client, "POST", "/api/submit", struct{}{}, false, &snap)
	if err != nil || code != 200 || !snap.Ballot.Submitted || len(snap.Ballot.Missing) != 0 {
		fail("voter %d: submit: status %d, submitted=%v missing=%d, %v", v.n, code, snap.Ballot.Submitted, len(snap.Ballot.Missing), err)
		return
	}
	v.submitted = true
	if editAfter {
		time.Sleep(time.Duration(rng.Int64N(int64(think)/4 + 1)))
		e, c := p.entries[rng.IntN(len(p.entries))], p.categories[rng.IntN(len(p.categories))]
		v.save(rng, e, c)
	}
}

// dropAndReconnect closes the event stream mid-ballot, reopens it, and
// checks the first snapshot has every score saved so far.
func (v *voter) dropAndReconnect(p plan) {
	v.stream.close()
	time.Sleep(500 * time.Millisecond)
	s, err := openStream(v.client)
	if err != nil {
		fail("voter %d: reconnect: %v", v.n, err)
		return
	}
	v.stream = s
	v.reopened = true
	if !s.waitFor("open", 3*time.Second) {
		fail("voter %d: no snapshot after reconnecting", v.n)
		return
	}
	got := s.snapshot().Ballot.Scores
	for e, cats := range v.final {
		for c, val := range cats {
			if got[e][c] != val {
				fail("voter %d: after reconnect %s/%s = %q, saved %q", v.n, e, c, got[e][c], val)
			}
		}
	}
}

func callRaw(c *http.Client, method, path string, body []byte, out any) (int, error) {
	req, _ := http.NewRequest(method, baseURL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	httpCalls.Add(1)
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
}

// ---------- Exact arithmetic ----------

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		fail("not a decimal: %q", s)
		return new(big.Rat)
	}
	return r
}

func sameDecimal(a, b string) bool { return rat(a).Cmp(rat(b)) == 0 }

// ---------- Host ----------

func host() *http.Client { return newClient() }

func hostState(c *http.Client) hostSnap {
	var s hostSnap
	if code, err := call(c, "GET", "/api/host/state", nil, true, &s); err != nil || code != 200 {
		log.Fatalf("host state: status %d, %v", code, err)
	}
	return s
}

// step performs a host action and returns when the server accepted it.
func step(c *http.Client, action, from string) time.Time {
	t0 := time.Now()
	var s hostSnap
	code, err := call(c, "POST", "/api/host/step", map[string]string{"action": action, "from": from}, true, &s)
	if err != nil || code != 200 {
		log.Fatalf("host %s: status %d, %v", action, code, err)
	}
	return t0
}

func reset(c *http.Client) {
	var out struct {
		Archive string `json:"archive"`
	}
	code, err := call(c, "POST", "/api/host/reset", map[string]string{"confirm": "reset"}, true, &out)
	if err != nil || code != 200 {
		log.Fatalf("reset: status %d, %v", code, err)
	}
	log.Printf("reset the contest; the old state is kept on the server as %s", out.Archive)
}

// ---------- Latency report ----------

type latencies map[string][]time.Duration // step -> per-voter delay

func (l latencies) report(limit time.Duration) {
	for _, name := range []string{"open", "closed", "revealed"} {
		ds := l[name]
		if len(ds) == 0 {
			continue
		}
		slices.Sort(ds)
		pct := func(p float64) time.Duration { return ds[min(len(ds)-1, int(float64(len(ds))*p))] }
		log.Printf("  %-9s p50 %-6v p95 %-6v max %-6v (%d voters)", name, pct(.5).Round(time.Millisecond), pct(.95).Round(time.Millisecond), ds[len(ds)-1].Round(time.Millisecond), len(ds))
		if ds[len(ds)-1] > limit {
			fail("%s reached a voter after %v, over the %v limit", name, ds[len(ds)-1].Round(time.Millisecond), limit)
		}
	}
}

// ---------- Main ----------

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	url := flag.String("url", "http://localhost:8080", "server address")
	n := flag.Int("n", 100, "number of voters")
	pinFile := flag.String("pin-file", "", "file holding the host PIN (or set HOST_PIN)")
	think := flag.Duration("think", 20*time.Second, "voters finish their ballots within about this long")
	ramp := flag.Duration("ramp", 10*time.Second, "spread voters' arrival over this long")
	drops := flag.Int("drops", 10, "voters who drop their stream mid-ballot and reconnect")
	unsubmitted := flag.Int("unsubmitted", 5, "voters who fill everything in but never submit")
	doReset := flag.Bool("reset", false, "archive the server's current state and start fresh, before and after the run")
	limit := flag.Duration("limit", 2*time.Second, "fail if a phase change takes longer than this to reach a voter")
	seed := flag.Uint64("seed", uint64(time.Now().UnixNano()), "random seed")
	flag.Parse()

	baseURL = strings.TrimRight(*url, "/")
	hostPin = os.Getenv("HOST_PIN")
	if *pinFile != "" {
		data, err := os.ReadFile(expandHome(*pinFile))
		if err != nil {
			log.Fatal(err)
		}
		hostPin = strings.TrimSpace(string(data))
	}
	if hostPin == "" {
		log.Fatal("give the host PIN with -pin-file or HOST_PIN")
	}
	*drops = min(*drops, *n)
	*unsubmitted = min(*unsubmitted, *n-*drops)
	log.Printf("loadtest: %d voters against %s (seed %d)", *n, baseURL, *seed)

	h := host()
	if code, err := call(h, "POST", "/api/host/check", nil, true, nil); err != nil || code != 204 {
		log.Fatalf("host PIN check: status %d, %v", code, err)
	}
	if *doReset {
		reset(h)
	}
	if s := hostState(h); s.Phase != "not_open" || s.Stats.Devices > 0 {
		log.Fatalf("the contest isn't fresh (phase %s, %d devices); run with -reset to archive it and start over", s.Phase, s.Stats.Devices)
	}

	// Voters arrive and open their streams.
	voters := make([]*voter, *n)
	var wg sync.WaitGroup
	var p plan
	var planOnce sync.Once
	start := time.Now()
	for i := range voters {
		v := &voter{n: i + 1, client: newClient(), final: map[string]map[string]string{}, willSubmit: i >= *drops+*unsubmitted || i < *drops}
		voters[i] = v
		wg.Go(func() {
			time.Sleep(time.Duration(float64(*ramp) * float64(i) / float64(*n)))
			var snap voterSnap
			if code, err := call(v.client, "GET", "/api/state", nil, false, &snap); err != nil || code != 200 {
				fail("voter %d: state: status %d, %v", v.n, code, err)
				return
			}
			if snap.Phase != "not_open" || len(snap.Entries) == 0 {
				fail("voter %d: unexpected first snapshot: phase %s, %d entries", v.n, snap.Phase, len(snap.Entries))
			}
			for _, e := range snap.Entries {
				if e.Team != "" {
					fail("voter %d: team %q visible before the reveal", v.n, e.Team)
				}
			}
			planOnce.Do(func() {
				for _, e := range snap.Entries {
					p.entries = append(p.entries, e.ID)
				}
				for _, c := range snap.Categories {
					p.categories = append(p.categories, c.ID)
				}
			})
			s, err := openStream(v.client)
			if err != nil {
				fail("voter %d: %v", v.n, err)
				return
			}
			v.stream = s
			if !s.waitFor("not_open", 5*time.Second) {
				fail("voter %d: the event stream sent nothing within 5s; is a proxy buffering or compressing it?", v.n)
			}
		})
	}
	wg.Wait()
	log.Printf("%d voters connected in %v", *n, time.Since(start).Round(time.Millisecond))
	waitHost(h, func(s hostSnap) bool { return s.Stats.Devices == *n }, 10*time.Second, "every device on the host screen")

	lat := latencies{}
	record := func(phase string, t0 time.Time) {
		var missed atomic.Int64
		var mu sync.Mutex
		var rw sync.WaitGroup
		for _, v := range voters {
			if v.stream == nil {
				continue
			}
			s := v.stream
			rw.Go(func() {
				if !s.waitFor(phase, *limit+5*time.Second) {
					missed.Add(1)
					return
				}
				t, _ := s.seen(phase)
				mu.Lock()
				lat[phase] = append(lat[phase], t.Sub(t0))
				mu.Unlock()
			})
		}
		rw.Wait()
		if n := missed.Load(); n > 0 {
			fail("%d voter(s) never saw %s", n, phase)
		}
	}

	// Open, and everyone votes at their own pace.
	t0 := step(h, "open", "not_open")
	record("open", t0)
	if code, _ := call(h, "POST", "/api/host/step", map[string]string{"action": "open", "from": "not_open"}, true, nil); code != 409 {
		fail("double-pressed open: status %d, want 409", code)
	}
	log.Printf("voting open; voters are scoring")
	rng := mrand.New(mrand.NewPCG(*seed, *seed))
	var rngMu sync.Mutex
	for i, v := range voters {
		if v.stream == nil {
			continue
		}
		rngMu.Lock()
		vr := mrand.New(mrand.NewPCG(rng.Uint64(), rng.Uint64()))
		editAfter := rng.IntN(5) == 0
		rngMu.Unlock()
		wg.Go(func() { v.vote(p, vr, *think, i < *drops, editAfter) })
	}
	wg.Wait()

	wantSubmitted := 0
	for _, v := range voters {
		if v.submitted {
			wantSubmitted++
		}
	}
	s := waitHost(h, func(s hostSnap) bool { return s.Stats.Submitted == wantSubmitted }, 5*time.Second, "the submitted count")
	log.Printf("ballots: %d submitted, %d still scoring", s.Stats.Submitted, s.Stats.InProgress)
	if s.Stats.InProgress != *unsubmitted {
		fail("host shows %d still scoring, want %d", s.Stats.InProgress, *unsubmitted)
	}

	// Close; a late score is refused.
	t0 = step(h, "close", "open")
	record("closed", t0)
	if code, _ := call(voters[0].client, "PUT", "/api/scores", map[string]string{"entry": p.entries[0], "category": p.categories[0], "value": "1"}, false, nil); code != 409 {
		fail("score after close: status %d, want 409", code)
	}
	if code, _ := call(h, "POST", "/api/host/step", map[string]string{"action": "close", "from": "open"}, true, nil); code != 409 {
		fail("double-pressed close: status %d, want 409", code)
	}

	// Reveal.
	t0 = step(h, "reveal", "closed")
	record("revealed", t0)

	// Check the results against an independent exact sum.
	checkResults(h, voters, p)

	log.Printf("phase change reached voters after (from the host's click):")
	lat.report(*limit)
	var reopened int
	for _, v := range voters {
		if v.reopened {
			reopened++
		}
		if v.stream != nil {
			v.stream.close()
		}
	}
	log.Printf("%d voters reconnected mid-ballot; %d HTTP requests in %v", reopened, httpCalls.Load(), time.Since(start).Round(time.Second))

	if *doReset {
		reset(h)
	}
	if len(errorList) > 0 {
		log.Printf("FAILED with %d error(s)", len(errorList))
		os.Exit(1)
	}
	log.Printf("PASSED")
}

func waitHost(h *http.Client, ok func(hostSnap) bool, timeout time.Duration, what string) hostSnap {
	deadline := time.Now().Add(timeout)
	for {
		s := hostState(h)
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			fail("timed out waiting for %s (stats %+v)", what, s.Stats)
			return s
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func checkResults(h *http.Client, voters []*voter, p plan) {
	want := map[string]map[string]*big.Rat{}
	for _, e := range p.entries {
		want[e] = map[string]*big.Rat{}
		for _, c := range p.categories {
			want[e][c] = new(big.Rat)
		}
	}
	counted := 0
	for _, v := range voters {
		if !v.submitted {
			continue
		}
		counted++
		for _, e := range p.entries {
			for _, c := range p.categories {
				want[e][c].Add(want[e][c], rat(v.final[e][c]))
			}
		}
	}

	s := hostState(h)
	if s.Revealed == nil {
		fail("no results after the reveal")
		return
	}
	r := s.Revealed.Results
	if r.Ballots != counted {
		fail("results count %d ballots, voters submitted %d", r.Ballots, counted)
	}
	for _, row := range r.Scoreboard {
		total := new(big.Rat)
		for _, c := range p.categories {
			total.Add(total, want[row.Entry][c])
			if !sameDecimal(row.ByCategory[c], want[row.Entry][c].FloatString(10)) {
				fail("%s %s: server %s, expected %s", row.Entry, c, row.ByCategory[c], want[row.Entry][c].FloatString(10))
			}
		}
		if !sameDecimal(row.Total, total.FloatString(10)) {
			fail("%s total: server %s, expected %s", row.Entry, row.Total, total.FloatString(10))
		}
	}
	for i := 1; i < len(r.Scoreboard); i++ {
		if rat(r.Scoreboard[i].Total).Cmp(rat(r.Scoreboard[i-1].Total)) > 0 {
			fail("scoreboard out of order at row %d", i)
		}
	}
	log.Printf("results: %d ballots; totals match an independent exact sum", r.Ballots)
	for _, row := range r.Scoreboard {
		log.Printf("  %-12s %s", row.Entry, row.Total)
	}

	// Every voter's last snapshot has the same results, now with teams.
	for _, v := range voters {
		if v.stream == nil {
			continue
		}
		snap := v.stream.snapshot()
		if snap.Revealed == nil || len(snap.Revealed.Results.Scoreboard) != len(r.Scoreboard) || snap.Revealed.Results.Scoreboard[0].Total != r.Scoreboard[0].Total {
			fail("voter %d: results on the phone don't match the host's", v.n)
			break
		}
		if snap.Revealed.Entries[0].Team == "" {
			fail("voter %d: no team after the reveal", v.n)
			break
		}
	}

	// The CSV matches too.
	req, _ := http.NewRequest("GET", baseURL+"/api/host/results.csv", nil)
	req.Header.Set("X-Host-Pin", hostPin)
	resp, err := h.Do(req)
	if err != nil {
		fail("CSV: %v", err)
		return
	}
	defer resp.Body.Close()
	rows, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil || len(rows) != len(r.Scoreboard)+1 {
		fail("CSV: %d rows, %v", len(rows), err)
		return
	}
	totalCol := slices.Index(rows[0], "total")
	for i, row := range r.Scoreboard {
		if rows[i+1][totalCol] != row.Total {
			fail("CSV row %d total %s, results %s", i+1, rows[i+1][totalCol], row.Total)
		}
	}
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return home + "/" + rest
		}
	}
	return path
}
