package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"
)

const realEntries = `{
  "title": "Bakeoff 2026",
  "entries": [
    {"id": "stollen", "name": "Stollen", "photo": "stollen.jpg", "team": "The Kneaders"},
    {"id": "yule-log", "name": "Yule Log", "photo": "log.png", "team": "Log Jammers"}
  ]
}`

// upload sends a contest as the host. files maps form file names to
// contents; "entries.json" goes in the "entries" field, the rest as photos.
func upload(t *testing.T, c *client, query string, files map[string]string) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for name, data := range files {
		field := "photo"
		if name == entriesFile {
			field = "entries"
		}
		fw, _ := mw.CreateFormFile(field, name)
		fw.Write([]byte(data))
	}
	mw.Close()
	req, _ := http.NewRequest("PUT", c.base+"/api/host/contest"+query, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.pin != "" {
		req.Header.Set("X-Host-Pin", c.pin)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

var realFiles = map[string]string{entriesFile: realEntries, "stollen.jpg": "jpg-bytes", "log.png": "png-bytes"}

func TestGetContest(t *testing.T) {
	srv, _, host := setup(t)
	if code, _ := newClient(t, srv).do("GET", "/api/host/contest", ""); code != 401 {
		t.Errorf("without PIN: %d", code)
	}
	var info ContestInfo
	host.json("GET", "/api/host/contest", "", 200, &info)
	if !info.Sample || len(info.Entries) != 3 || info.Entries[1].Team != "Team Tinsel" || info.Entries[0].PhotoBytes == 0 {
		t.Errorf("contest = %+v", info)
	}
	var hs HostSnapshot
	host.json("GET", "/api/host/state", "", 200, &hs)
	if !hs.Sample {
		t.Error("host snapshot should say the sample is running")
	}
}

func TestUploadContest(t *testing.T) {
	srv, _, host := setup(t)
	v := newClient(t, srv)
	v.state()
	events := openStream(t, v, "/api/events")
	events.next(t)

	if code, _ := upload(t, newClient(t, srv), "", realFiles); code != 401 {
		t.Errorf("without PIN: %d", code)
	}

	// A dry run checks without changing anything.
	code, out := upload(t, host, "?dry_run=1", realFiles)
	if code != 200 || out["dryRun"] != true {
		t.Fatalf("dry run: %d %v", code, out)
	}
	if s := v.state(); s.Entries[0].Name != "Gingerbread Cheesecake" {
		t.Error("dry run changed the contest")
	}

	code, out = upload(t, host, "", realFiles)
	if code != 200 {
		t.Fatalf("upload: %d %v", code, out)
	}
	// Open pages follow along, without teams.
	var vs VoterSnapshot
	events.until(t, func(data []byte) bool {
		json.Unmarshal(data, &vs)
		return vs.Title == "Bakeoff 2026"
	})
	if len(vs.Entries) != 2 || vs.Entries[0].Name != "Stollen" || vs.Entries[0].Team != "" || vs.Entries[1].PhotoURL != "/photos/log.png" {
		t.Errorf("voter sees %+v", vs.Entries)
	}
	// The new photos are served; the sample's aren't.
	if code, data := v.do("GET", "/photos/log.png", ""); code != 200 || string(data) != "png-bytes" {
		t.Errorf("new photo: %d %q", code, data)
	}
	if code, _ := v.do("GET", "/photos/cheesecake.svg", ""); code != 404 {
		t.Errorf("old photo: %d", code)
	}
	var hs HostSnapshot
	host.json("GET", "/api/host/state", "", 200, &hs)
	if hs.Sample {
		t.Error("still marked as the sample")
	}

	// Uploading again keeps the previous folder.
	code, out = upload(t, host, "", realFiles)
	if code != 200 || !strings.Contains(out["previous"].(string), ".old-") {
		t.Fatalf("second upload: %d %v", code, out)
	}
}

func TestUploadRejectsProblems(t *testing.T) {
	srv, _, host := setup(t)
	v := newClient(t, srv)
	cases := map[string]struct {
		files map[string]string
		want  []string
	}{
		"missing photo": {
			map[string]string{entriesFile: realEntries, "stollen.jpg": "x"},
			[]string{`entries[1].photo: file "log.png" not found`},
		},
		"bad json": {
			map[string]string{entriesFile: `{"entries": [`},
			[]string{"unexpected end of file"},
		},
		"bad photo name": {
			map[string]string{entriesFile: realEntries, "stollen.jpg": "x", "log.png": "x", "..": "x"},
			[]string{`photo "..": not a plain file name`},
		},
	}
	for name, c := range cases {
		code, out := upload(t, host, "", c.files)
		problems, _ := json.Marshal(out["problems"])
		if code != 422 {
			t.Errorf("%s: status %d %v", name, code, out)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(string(problems), strings.ReplaceAll(w, `"`, `\"`)) {
				t.Errorf("%s: problems %s, want %q", name, problems, w)
			}
		}
	}
	if s := v.state(); s.Entries[0].Name != "Gingerbread Cheesecake" {
		t.Error("a rejected upload changed the contest")
	}
	// No entries file at all.
	code, _ := upload(t, host, "", map[string]string{"stollen.jpg": "x"})
	if code != 400 {
		t.Errorf("no entries file: %d", code)
	}
}

func TestUploadLockedOnceScoring(t *testing.T) {
	srv, _, host := setup(t)
	host.step(ActionOpen, PhaseNotOpen)
	if code, _ := upload(t, host, "", realFiles); code != 409 {
		t.Errorf("while open: %d", code)
	}
	v := newClient(t, srv)
	v.score("scones", "taste", "4")
	host.step(ActionClose, PhaseOpen)
	host.step(ActionReopen, PhaseClosed)
	host.step(ActionClose, PhaseOpen)
	if code, _ := upload(t, host, "", realFiles); code != 409 {
		t.Errorf("with a ballot: %d", code)
	}
	// A dry run is still fine.
	if code, _ := upload(t, host, "?dry_run=1", realFiles); code != 200 {
		t.Errorf("dry run while locked: %d", code)
	}
	host.do("POST", "/api/host/reset", `{"confirm":"reset"}`)
	if code, out := upload(t, host, "", realFiles); code != 200 {
		t.Errorf("after reset: %d %v", code, out)
	}
}

func TestBackup(t *testing.T) {
	srv, _, host := setup(t)
	host.step(ActionOpen, PhaseNotOpen)
	v := newClient(t, srv)
	v.score("scones", "taste", "3.1415")
	time.Sleep(10 * time.Millisecond)
	if code, _ := v.do("GET", "/api/host/backup", ""); code != 401 {
		t.Errorf("without PIN: %d", code)
	}
	code, data := host.do("GET", "/api/host/backup", "")
	if code != 200 {
		t.Fatalf("backup: %d", code)
	}
	b, err := LoadBakeoff(data, testContestFromSample(t))
	if err != nil {
		t.Fatal(err)
	}
	if b.Phase() != PhaseOpen || b.Stats().InProgress != 1 {
		t.Errorf("backup: phase %s, stats %+v", b.Phase(), b.Stats())
	}
}
