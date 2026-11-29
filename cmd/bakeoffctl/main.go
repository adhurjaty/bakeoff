// Command bakeoffctl manages the bakeoff's setup from a terminal.
//
//	bakeoffctl status              what's running: contest, phase, counts
//	bakeoffctl check DIR           check a contest folder against the server, changing nothing
//	bakeoffctl upload DIR          replace the contest with the folder's entries.json and photos
//	bakeoffctl backup [FILE]       download the saved state (default bakeoff-state-<time>.json)
//	bakeoffctl results [FILE]      download the results CSV (default: print it)
//	bakeoffctl reset [-yes]        archive everything and start a fresh contest
//
// It talks to the server's host API, so it needs the URL and the host PIN:
// -url (or BAKEOFF_URL) and -pin-file (or HOST_PIN). Both default to the
// production server and ~/.config/bakeoff/host-pin.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultURL     = "https://bakeoff.5.78.111.152.sslip.io"
	defaultPinFile = "~/.config/bakeoff/host-pin"
)

var (
	baseURL string
	pin     string
	client  = &http.Client{Timeout: 5 * time.Minute}
)

func usage() {
	fmt.Fprint(os.Stderr, `Usage: bakeoffctl [-url URL] [-pin-file FILE] COMMAND [ARGS]

Commands:
  status            what's running: contest (with teams), phase and counts
  check DIR         check a contest folder against the server, changing nothing
  upload DIR        replace the contest with DIR's entries.json and photos
                    (only before voting opens and before anyone has scored)
  backup [FILE]     download the saved state (default bakeoff-state-<time>.json)
  results [FILE]    download the results CSV, after the reveal (default: print it)
  reset [-yes]      archive every ballot and start a fresh contest

Flags:
`)
	flag.PrintDefaults()
}

func main() {
	url := flag.String("url", envOr("BAKEOFF_URL", defaultURL), "server address (or BAKEOFF_URL)")
	pinFile := flag.String("pin-file", defaultPinFile, "file holding the host PIN (HOST_PIN overrides it)")
	flag.Usage = usage
	flag.Parse()
	if flag.NArg() == 0 {
		usage()
		os.Exit(2)
	}
	baseURL = strings.TrimRight(*url, "/")
	pin = os.Getenv("HOST_PIN")
	if pin == "" {
		data, err := os.ReadFile(expandHome(*pinFile))
		if err != nil {
			fatalf("no host PIN: set HOST_PIN or use -pin-file (%v)", err)
		}
		pin = strings.TrimSpace(string(data))
	}

	cmd, args := flag.Arg(0), flag.Args()[1:]
	var err error
	switch cmd {
	case "status":
		err = status()
	case "check":
		err = sendContest(oneArg(cmd, args), true)
	case "upload":
		err = sendContest(oneArg(cmd, args), false)
	case "backup":
		err = backup(optArg(args, fmt.Sprintf("bakeoff-state-%s.json", time.Now().Format("20060102-150405"))))
	case "results":
		err = results(optArg(args, ""))
	case "reset":
		fs := flag.NewFlagSet("reset", flag.ExitOnError)
		yes := fs.Bool("yes", false, "don't ask for confirmation")
		fs.Parse(args)
		err = reset(*yes)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fatalf("%v", err)
	}
}

// ---------- Commands ----------

type contestInfo struct {
	Title   string `json:"title"`
	Sample  bool   `json:"sample"`
	Entries []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Photo      string `json:"photo"`
		Team       string `json:"team"`
		PhotoBytes int64  `json:"photoBytes"`
	} `json:"entries"`
}

type hostState struct {
	Phase string `json:"phase"`
	Stats struct {
		Devices    int `json:"devices"`
		Submitted  int `json:"submitted"`
		InProgress int `json:"inProgress"`
	} `json:"stats"`
}

var phaseNames = map[string]string{"not_open": "not open", "open": "voting open", "closed": "voting closed", "revealed": "results revealed"}

func status() error {
	var c contestInfo
	if err := getJSON("/api/host/contest", &c); err != nil {
		return err
	}
	var s hostState
	if err := getJSON("/api/host/state", &s); err != nil {
		return err
	}
	fmt.Printf("Server:   %s\n", baseURL)
	fmt.Printf("Phase:    %s\n", phaseNames[s.Phase])
	fmt.Printf("Devices:  %d · %d ballots submitted · %d still scoring\n", s.Stats.Devices, s.Stats.Submitted, s.Stats.InProgress)
	fmt.Printf("Contest:  %q", c.Title)
	if c.Sample {
		fmt.Print("  (THE BUILT-IN SAMPLE: upload the real one with `bakeoffctl upload DIR`)")
	}
	fmt.Println()
	printEntries(c)
	return nil
}

func printEntries(c contestInfo) {
	for _, e := range c.Entries {
		fmt.Printf("  %-14s %-28s %-20s %s (%s)\n", e.ID, e.Name, e.Team, e.Photo, size(e.PhotoBytes))
	}
}

// sendContest uploads DIR's entries.json and the photos it names, either
// to check (dry run) or to replace the contest.
func sendContest(dir string, dryRun bool) error {
	entriesPath := filepath.Join(dir, "entries.json")
	data, err := os.ReadFile(entriesPath)
	if err != nil {
		return err
	}
	var parsed struct {
		Entries []struct {
			Photo string `json:"photo"`
		} `json:"entries"`
	}
	json.Unmarshal(data, &parsed) // the server reports any JSON problem in full

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := addFile(mw, "entries", entriesPath); err != nil {
		return err
	}
	sent := map[string]bool{}
	var missing []string
	for _, e := range parsed.Entries {
		if e.Photo == "" || sent[e.Photo] || strings.ContainsAny(e.Photo, `/\`) {
			continue
		}
		sent[e.Photo] = true
		if err := addFile(mw, "photo", filepath.Join(dir, e.Photo)); errors.Is(err, os.ErrNotExist) {
			missing = append(missing, e.Photo)
		} else if err != nil {
			return err
		}
	}
	mw.Close()

	path := "/api/host/contest"
	verb := "Uploading"
	if dryRun {
		path += "?dry_run=1"
		verb = "Checking"
	}
	fmt.Printf("%s %s (%s) to %s…\n", verb, dir, size(int64(body.Len())), baseURL)
	req, _ := http.NewRequest("PUT", baseURL+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		Error    string      `json:"error"`
		Problems []string    `json:"problems"`
		Contest  contestInfo `json:"contest"`
		Previous string      `json:"previous"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	switch {
	case resp.StatusCode == http.StatusUnprocessableEntity:
		fmt.Println("The contest has problems (entry numbers start at 0):")
		for _, p := range out.Problems {
			fmt.Println("  " + p)
		}
		return errors.New("nothing was changed")
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s: %s", resp.Status, out.Error)
	}
	if len(missing) > 0 { // can't happen if the server accepted it, but say so if it did
		fmt.Printf("Note: not found locally: %s\n", strings.Join(missing, ", "))
	}
	if dryRun {
		fmt.Printf("OK: %q with %d entries. Nothing was changed; run `bakeoffctl upload %s` to use it.\n", out.Contest.Title, len(out.Contest.Entries), dir)
	} else {
		fmt.Printf("Uploaded: %q with %d entries is now running. Open pages have switched to it.\n", out.Contest.Title, len(out.Contest.Entries))
		if out.Previous != "" {
			fmt.Printf("The previous contest folder is kept on the server as %s.\n", out.Previous)
		}
	}
	printEntries(out.Contest)
	return nil
}

func backup(dest string) error {
	req, _ := http.NewRequest("GET", baseURL+"/api/host/backup", nil)
	n, err := download(req, dest)
	if err != nil {
		return err
	}
	fmt.Printf("Saved the state to %s (%s).\n", dest, size(n))
	return nil
}

func results(dest string) error {
	req, _ := http.NewRequest("GET", baseURL+"/api/host/results.csv", nil)
	if dest == "" {
		_, err := download(req, "-")
		return err
	}
	if _, err := download(req, dest); err != nil {
		return err
	}
	fmt.Printf("Saved the results to %s.\n", dest)
	return nil
}

func reset(yes bool) error {
	var s hostState
	if err := getJSON("/api/host/state", &s); err != nil {
		return err
	}
	fmt.Printf("%s is %s with %d devices, %d ballots submitted and %d still scoring.\n",
		baseURL, phaseNames[s.Phase], s.Stats.Devices, s.Stats.Submitted, s.Stats.InProgress)
	if !yes {
		fmt.Print("Reset discards every ballot (a copy is kept on the server). Type \"reset\" to continue: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(line) != "reset" {
			return errors.New("not reset")
		}
	}
	req, _ := http.NewRequest("POST", baseURL+"/api/host/reset", strings.NewReader(`{"confirm":"reset"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		Error   string `json:"error"`
		Archive string `json:"archive"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, out.Error)
	}
	fmt.Printf("Reset: the contest is fresh and not open. The old state is kept on the server as %s.\n", out.Archive)
	return nil
}

// ---------- HTTP ----------

func do(req *http.Request) (*http.Response, error) {
	req.Header.Set("X-Host-Pin", pin)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, errors.New("the server refused the host PIN")
	}
	return resp, nil
}

func getJSON(path string, out any) error {
	req, _ := http.NewRequest("GET", baseURL+path, nil)
	resp, err := do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, errorText(resp))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// download saves a response body to dest, or prints it if dest is "-".
func download(req *http.Request, dest string) (int64, error) {
	resp, err := do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, errors.New(errorText(resp))
	}
	if dest == "-" {
		return io.Copy(os.Stdout, resp.Body)
	}
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

func errorText(resp *http.Response) string {
	var e struct {
		Error string `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&e)
	if e.Error != "" {
		return e.Error
	}
	return resp.Status
}

func addFile(mw *multipart.Writer, field, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := mw.CreateFormFile(field, filepath.Base(path))
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

// ---------- Helpers ----------

func oneArg(cmd string, args []string) string {
	if len(args) != 1 {
		fatalf("usage: bakeoffctl %s DIR", cmd)
	}
	return args[0]
}

func optArg(args []string, fallback string) string {
	if len(args) > 0 {
		return args[0]
	}
	return fallback
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "bakeoffctl: "+format+"\n", args...)
	os.Exit(1)
}
