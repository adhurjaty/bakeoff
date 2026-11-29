package main

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testPin = "correct horse battery staple"

func sampleContestFS(t *testing.T) fs.FS {
	t.Helper()
	sub, err := fs.Sub(sampleFS, "sample")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func newTestAPI(t *testing.T) (*Server, *Store) {
	t.Helper()
	photos := sampleContestFS(t)
	contest, err := LoadContest(photos)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(filepath.Join(t.TempDir(), "state.json"), contest)
	if err != nil {
		t.Fatal(err)
	}
	st.Bakeoff().SetSample(true) // as main does when no contest folder exists
	api := NewServer(st, testPin, photos, filepath.Join(t.TempDir(), "contest"))
	api.FailDelay = 0
	api.Coalesce = 5 * time.Millisecond
	api.Heartbeat = time.Hour
	return api, st
}

func testRoutes(t *testing.T) http.Handler {
	api, _ := newTestAPI(t)
	return routes(api)
}

// client is one browser: it keeps its device cookie between requests.
type client struct {
	t    *testing.T
	base string
	http *http.Client
	pin  string
}

func newClient(t *testing.T, srv *httptest.Server) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: srv.URL, http: &http.Client{Jar: jar}}
}

func (c *client) do(method, path, body string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if body != "" || method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.pin != "" {
		req.Header.Set("X-Host-Pin", c.pin)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func (c *client) json(method, path, body string, want int, out any) {
	c.t.Helper()
	code, data := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			c.t.Fatalf("%s %s: %v: %s", method, path, err, data)
		}
	}
}

func (c *client) state() VoterSnapshot {
	var s VoterSnapshot
	c.json("GET", "/api/state", "", 200, &s)
	return s
}

func (c *client) score(entry, cat, value string) (int, map[string]any) {
	c.t.Helper()
	body, _ := json.Marshal(map[string]string{"entry": entry, "category": cat, "value": value})
	code, data := c.do("PUT", "/api/scores", string(body))
	var out map[string]any
	json.Unmarshal(data, &out)
	return code, out
}

func (c *client) step(action string, from Phase) int {
	c.t.Helper()
	code, _ := c.do("POST", "/api/host/step", `{"action":"`+action+`","from":"`+string(from)+`"}`)
	return code
}

func (c *client) fillAll(value string) {
	c.t.Helper()
	for _, e := range []string{"cheesecake", "brownies", "scones"} {
		for _, cat := range Categories {
			if code, out := c.score(e, cat.ID, value); code != 200 {
				c.t.Fatalf("score: %d %v", code, out)
			}
		}
	}
}

func setup(t *testing.T) (*httptest.Server, *Store, *client) {
	api, st := newTestAPI(t)
	srv := httptest.NewServer(routes(api))
	t.Cleanup(srv.Close)
	host := newClient(t, srv)
	host.pin = testPin
	return srv, st, host
}

func TestVoterState(t *testing.T) {
	srv, st, _ := setup(t)
	v := newClient(t, srv)
	s := v.state()
	if s.Phase != PhaseNotOpen || s.Title != "Holiday Bakeoff" || len(s.Entries) != 3 || len(s.Categories) != 3 {
		t.Fatalf("snapshot = %+v", s)
	}
	if s.Entries[0].PhotoURL != "/photos/cheesecake.svg" || s.Entries[0].Team != "" {
		t.Errorf("entry = %+v", s.Entries[0])
	}
	if len(s.Ballot.Missing) != 9 || s.Ballot.Submitted || s.Revealed != nil {
		t.Errorf("ballot = %+v", s.Ballot)
	}
	v.state() // same cookie: still one device
	if got := st.Bakeoff().Stats().Devices; got != 1 {
		t.Errorf("devices = %d, want 1", got)
	}
	newClient(t, srv).state()
	if got := st.Bakeoff().Stats().Devices; got != 2 {
		t.Errorf("devices = %d, want 2", got)
	}
}

func TestScoreAndSubmitFlow(t *testing.T) {
	srv, _, host := setup(t)
	v := newClient(t, srv)
	v.state()

	if code, _ := v.score("scones", "taste", "4"); code != 409 {
		t.Errorf("score before open: %d", code)
	}
	if host.step(ActionOpen, PhaseNotOpen) != 200 {
		t.Fatal("open failed")
	}

	code, out := v.score("scones", "taste", "03,14150")
	if code != 200 || out["value"] != "3.1415" || out["submitted"] != false || len(out["missing"].([]any)) != 8 {
		t.Fatalf("score: %d %v", code, out)
	}
	code, out = v.score("scones", "taste", "6")
	if code != 422 || out["error"] != "enter a number from 0 to 5" || out["entry"] != "scones" || out["category"] != "taste" {
		t.Errorf("invalid score: %d %v", code, out)
	}
	if code, _ := v.score("pie", "taste", "4"); code != 400 {
		t.Errorf("unknown entry: %d", code)
	}

	// Submit with missing scores: 422 with the list, in ballot order.
	code, data := v.do("POST", "/api/submit", "")
	var inc struct {
		Missing []Slot `json:"missing"`
	}
	json.Unmarshal(data, &inc)
	if code != 422 || len(inc.Missing) != 8 || inc.Missing[0] != (Slot{"cheesecake", "presentation"}) {
		t.Fatalf("incomplete submit: %d %s", code, data)
	}

	v.fillAll("4.5")
	var s VoterSnapshot
	v.json("POST", "/api/submit", "", 200, &s)
	if !s.Ballot.Submitted || len(s.Ballot.Missing) != 0 || s.Ballot.Scores["scones"]["taste"].String() != "4.5" {
		t.Errorf("after submit: %+v", s.Ballot)
	}

	// Clearing a score unsubmits.
	code, out = v.score("scones", "taste", "")
	if code != 200 || out["value"] != "" || out["submitted"] != false {
		t.Errorf("clear: %d %v", code, out)
	}
}

func TestScoreRequestValidation(t *testing.T) {
	srv, _, host := setup(t)
	host.step(ActionOpen, PhaseNotOpen)
	v := newClient(t, srv)
	cases := map[string]int{
		`{"entry":"scones","category":"taste","value":4.5}`:                                 400, // a number, not a string
		`{"entry":"scones","category":"taste"}`:                                             400, // no value
		`{"entry":"scones","category":"taste","value":"4","x":1}`:                           400, // unknown field
		`{"entry":"scones","category":"taste","value":"4"} {}`:                              400, // trailing data
		`{"entry":"scones","category":"taste","value":"` + strings.Repeat("1", 5000) + `"}`: 400, // too big
	}
	for body, want := range cases {
		if code, data := v.do("PUT", "/api/scores", body); code != want {
			t.Errorf("%.60s: %d %s, want %d", body, code, data, want)
		}
	}
	// A form post (what a cross-site attack could send) is refused.
	resp, err := v.http.Post(srv.URL+"/api/submit", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", resp.StatusCode)
	}
}

func TestHostAuth(t *testing.T) {
	srv, _, _ := setup(t)
	anon := newClient(t, srv)
	wrong := newClient(t, srv)
	wrong.pin = "nope"
	for _, c := range []*client{anon, wrong} {
		for _, path := range []string{"/api/host/check", "/api/host/step"} {
			if code, _ := c.do("POST", path, `{}`); code != 401 {
				t.Errorf("POST %s with pin %q: %d", path, c.pin, code)
			}
		}
		for _, path := range []string{"/api/host/state", "/api/host/results.csv"} {
			if code, _ := c.do("GET", path, ""); code != 401 {
				t.Errorf("GET %s with pin %q: %d", path, c.pin, code)
			}
		}
	}
	host := newClient(t, srv)
	host.pin = testPin
	if code, _ := host.do("POST", "/api/host/check", ""); code != 204 {
		t.Errorf("check: %d", code)
	}

	// No PIN configured: host routes are off, not open.
	api, _ := newTestAPI(t)
	api.hostPin = ""
	off := httptest.NewServer(routes(api))
	defer off.Close()
	c := newClient(t, off)
	c.pin = ""
	if code, _ := c.do("POST", "/api/host/check", ""); code != 503 {
		t.Errorf("disabled: %d", code)
	}
}

func TestHostSteps(t *testing.T) {
	srv, _, host := setup(t)
	var snap HostSnapshot
	host.json("GET", "/api/host/state", "", 200, &snap)
	if snap.Phase != PhaseNotOpen {
		t.Fatalf("phase %s", snap.Phase)
	}
	host.json("POST", "/api/host/step", `{"action":"open","from":"not_open"}`, 200, &snap)
	if snap.Phase != PhaseOpen {
		t.Errorf("after open: %s", snap.Phase)
	}
	if code := host.step(ActionOpen, PhaseNotOpen); code != 409 {
		t.Errorf("double press: %d", code)
	}
	if code := host.step(ActionReveal, PhaseOpen); code != 409 {
		t.Errorf("reveal while open: %d", code)
	}
	if code := host.step("dance", PhaseOpen); code != 400 {
		t.Errorf("unknown action: %d", code)
	}
	if code, _ := host.do("GET", "/api/host/results.csv", ""); code != 409 {
		t.Errorf("CSV before reveal: %d", code)
	}

	v := newClient(t, srv)
	v.fillAll("4")
	v.do("POST", "/api/submit", "")
	w := newClient(t, srv)
	w.score("scones", "taste", "2")
	host.json("GET", "/api/host/state", "", 200, &snap)
	if snap.Stats != (Stats{Devices: 2, Submitted: 1, InProgress: 1}) {
		t.Errorf("stats = %+v", snap.Stats)
	}
}

// TestNoSecretsBeforeReveal checks every voter and host response in every
// phase before the reveal for team names and totals.
func TestNoSecretsBeforeReveal(t *testing.T) {
	srv, _, host := setup(t)
	v := newClient(t, srv)
	other := newClient(t, srv)
	secrets := []string{"Team Sugarplum", "Team Tinsel", "Team Holly", `"team"`, `"results"`, `"total"`, "entries.json"}
	check := func(label string, data []byte) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(string(data), s) {
				t.Errorf("%s leaks %q: %s", label, s, data)
			}
		}
	}
	look := func(phase string) {
		t.Helper()
		_, data := v.do("GET", "/api/state", "")
		check(phase+" voter state", data)
		_, data = host.do("GET", "/api/host/state", "")
		check(phase+" host state", data)
		check(phase+" voter stream", firstEvent(t, v, "/api/events"))
		check(phase+" host stream", firstEvent(t, v, "/api/host/events")) // no PIN needed
	}
	look("not_open")
	host.step(ActionOpen, PhaseNotOpen)
	other.fillAll("5")
	other.do("POST", "/api/submit", "")
	v.score("scones", "taste", "1")
	look("open")
	// One voter never sees another's scores.
	if s := v.state(); len(s.Ballot.Scores) != 1 {
		t.Errorf("voter sees %v", s.Ballot.Scores)
	}
	host.step(ActionClose, PhaseOpen)
	look("closed")

	host.step(ActionReveal, PhaseClosed)
	s := v.state()
	if s.Revealed == nil || s.Revealed.Entries[1].Team != "Team Tinsel" || s.Revealed.Results.Ballots != 1 {
		t.Errorf("after reveal: %+v", s.Revealed)
	}
}

func TestPhotos(t *testing.T) {
	srv, _, _ := setup(t)
	c := newClient(t, srv)
	resp, err := c.http.Get(srv.URL + "/photos/cheesecake.svg")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/svg+xml") || !strings.Contains(string(body), "<svg") {
		t.Errorf("photo: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Error("photo without CSP sandbox")
	}
	for _, path := range []string{"/photos/entries.json", "/photos/..%2fentries.json", "/photos/nope.jpg", "/photos/"} {
		if code, _ := c.do("GET", path, ""); code != 404 {
			t.Errorf("%s: %d, want 404", path, code)
		}
	}
}

func TestResultsCSV(t *testing.T) {
	srv, _, host := setup(t)
	host.step(ActionOpen, PhaseNotOpen)
	for _, v := range []string{"4", "3.1415"} {
		c := newClient(t, srv)
		c.fillAll(v)
		c.score("brownies", "taste", "5")
		c.do("POST", "/api/submit", "")
	}
	host.step(ActionClose, PhaseOpen)
	host.step(ActionReveal, PhaseClosed)
	code, data := host.do("GET", "/api/host/results.csv", "")
	if code != 200 {
		t.Fatalf("CSV: %d %s", code, data)
	}
	rows, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"rank", "bake", "team", "Presentation", "Taste", "Christmas-y", "total", "ballots"},
		{"1", "Peppermint Bark Brownies", "Team Tinsel", "7.1415", "10", "7.1415", "24.283", "2"},
		{"2", "Gingerbread Cheesecake", "Team Sugarplum", "7.1415", "7.1415", "7.1415", "21.4245", "2"},
		{"2", "Cranberry Orange Scones", "Team Holly", "7.1415", "7.1415", "7.1415", "21.4245", "2"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %v", rows)
	}
	for i := range want {
		if strings.Join(rows[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("row %d = %v, want %v", i, rows[i], want[i])
		}
	}
}

// eventStream reads snapshots from an SSE endpoint.
type eventStream struct {
	events chan []byte
	close  func()
}

func openStream(t *testing.T, c *client, path string) *eventStream {
	t.Helper()
	req, _ := http.NewRequest("GET", c.base+path, nil)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	// Without no-transform, the production proxy gzips the stream and holds
	// events back.
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
		t.Fatalf("event stream Cache-Control %q must include no-transform", cc)
	}
	es := &eventStream{events: make(chan []byte, 16), close: func() { resp.Body.Close() }}
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok && data != "{}" {
				es.events <- []byte(data)
			}
		}
		close(es.events)
	}()
	t.Cleanup(es.close)
	return es
}

func (es *eventStream) next(t *testing.T) []byte {
	t.Helper()
	select {
	case data := <-es.events:
		return data
	case <-time.After(2 * time.Second):
		t.Fatal("no event within 2s")
		return nil
	}
}

// until reads events until one satisfies ok, failing after 2s.
func (es *eventStream) until(t *testing.T, ok func([]byte) bool) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case data := <-es.events:
			if ok(data) {
				return
			}
		case <-deadline:
			t.Fatal("expected event never arrived")
		}
	}
}

func (es *eventStream) none(t *testing.T) {
	t.Helper()
	select {
	case data := <-es.events:
		t.Errorf("unexpected event: %s", data)
	case <-time.After(100 * time.Millisecond):
	}
}

func firstEvent(t *testing.T, c *client, path string) []byte {
	es := openStream(t, c, path)
	defer es.close()
	return es.next(t)
}

func TestEventStreams(t *testing.T) {
	srv, _, host := setup(t)
	a, b := newClient(t, srv), newClient(t, srv)
	a.state()
	b.state()

	aEvents := openStream(t, a, "/api/events")
	bEvents := openStream(t, b, "/api/events")
	hostEvents := openStream(t, host, "/api/host/events")
	var vs VoterSnapshot
	var hs HostSnapshot
	json.Unmarshal(aEvents.next(t), &vs)
	json.Unmarshal(hostEvents.next(t), &hs)
	if vs.Phase != PhaseNotOpen || hs.Stats.Devices != 2 {
		t.Fatalf("initial: %s %+v", vs.Phase, hs.Stats)
	}
	bEvents.next(t)

	// A phase change reaches everyone.
	host.step(ActionOpen, PhaseNotOpen)
	for _, es := range []*eventStream{aEvents, bEvents} {
		json.Unmarshal(es.next(t), &vs)
		if vs.Phase != PhaseOpen {
			t.Errorf("voter phase %s", vs.Phase)
		}
	}
	json.Unmarshal(hostEvents.next(t), &hs)
	if hs.Phase != PhaseOpen {
		t.Errorf("host phase %s", hs.Phase)
	}

	// A score reaches that voter's streams and the host, not other voters.
	a.score("scones", "taste", "4")
	json.Unmarshal(aEvents.next(t), &vs)
	if vs.Ballot.Scores["scones"]["taste"].String() != "4" {
		t.Errorf("a's stream: %+v", vs.Ballot)
	}
	json.Unmarshal(hostEvents.next(t), &hs)
	if hs.Stats.InProgress != 1 {
		t.Errorf("host stats %+v", hs.Stats)
	}
	bEvents.none(t)

	// A burst of scores becomes few updates, ending in the latest state.
	for _, v := range []string{"1", "2", "3", "4.5"} {
		a.score("scones", "presentation", v)
	}
	aEvents.until(t, func(data []byte) bool {
		json.Unmarshal(data, &vs)
		return vs.Ballot.Scores["scones"]["presentation"].String() == "4.5"
	})

	// A new visitor bumps the host's device count.
	// (Earlier updates from the burst may still be queued, so wait for it.)
	newClient(t, srv).state()
	hostEvents.until(t, func(data []byte) bool {
		json.Unmarshal(data, &hs)
		return hs.Stats.Devices == 3
	})
}

func TestHeartbeat(t *testing.T) {
	api, _ := newTestAPI(t)
	api.Heartbeat = 20 * time.Millisecond
	srv := httptest.NewServer(routes(api))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if sc.Text() == "event: ping" {
			return
		}
	}
	t.Fatal("no ping")
}

func TestQRCode(t *testing.T) {
	srv, _, _ := setup(t)
	c := newClient(t, srv)
	code, data := c.do("GET", "/qr.svg", "")
	if code != 200 || !strings.HasPrefix(string(data), "<svg") {
		t.Fatalf("qr: %d %.40s", code, data)
	}
	req := httptest.NewRequest("GET", "/qr.svg", nil)
	req.Host = "bakeoff.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	if got := joinURL(req); got != "https://bakeoff.example.com/" {
		t.Errorf("joinURL = %q", got)
	}
}

func TestHostPageServed(t *testing.T) {
	rec := get(t, testRoutes(t), "/host", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Host PIN") {
		t.Errorf("host page: %d", rec.Code)
	}
}

func TestReset(t *testing.T) {
	srv, st, host := setup(t)
	v := newClient(t, srv)
	host.step(ActionOpen, PhaseNotOpen)
	v.fillAll("4")
	v.do("POST", "/api/submit", "")
	events := openStream(t, v, "/api/events")
	events.next(t)

	if code, _ := host.do("POST", "/api/host/reset", `{}`); code != 400 {
		t.Errorf("reset without confirm: %d", code)
	}
	anon := newClient(t, srv)
	if code, _ := anon.do("POST", "/api/host/reset", `{"confirm":"reset"}`); code != 401 {
		t.Errorf("reset without PIN: %d", code)
	}
	var out struct {
		Archive string       `json:"archive"`
		State   HostSnapshot `json:"state"`
	}
	host.json("POST", "/api/host/reset", `{"confirm":"reset"}`, 200, &out)
	if out.State.Phase != PhaseNotOpen || out.State.Stats != (Stats{}) {
		t.Errorf("after reset: %+v", out.State)
	}
	// Open pages follow along.
	var vs VoterSnapshot
	events.until(t, func(data []byte) bool {
		json.Unmarshal(data, &vs)
		return vs.Phase == PhaseNotOpen
	})
	if len(vs.Ballot.Scores) != 0 {
		t.Errorf("voter still has scores: %v", vs.Ballot.Scores)
	}
	// The old state is archived next to state.json.
	matches, _ := filepath.Glob(st.path + ".reset-*")
	if len(matches) != 1 || filepath.Base(matches[0]) != out.Archive {
		t.Fatalf("archives %v, response %q", matches, out.Archive)
	}
	if _, err := LoadBakeoff(mustRead(t, matches[0]), testContestFromSample(t)); err != nil {
		t.Errorf("archive doesn't load: %v", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testContestFromSample(t *testing.T) Contest {
	c, err := LoadContest(sampleContestFS(t))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
