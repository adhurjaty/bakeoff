package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const validEntries = `{
  "title": "Test Bakeoff",
  "entries": [
    {"id": "a", "name": "Apple Pie", "photo": "a.jpg", "team": "Team A"},
    {"id": "b", "name": "Brownies", "photo": "b.png", "team": "Team B"},
    {"id": "c", "name": "Cookies", "photo": "c.webp", "team": "Team C"}
  ]
}`

func contestFS(entries string, photos ...string) fstest.MapFS {
	m := fstest.MapFS{entriesFile: {Data: []byte(entries)}}
	for _, p := range photos {
		m[p] = &fstest.MapFile{Data: []byte("img")}
	}
	return m
}

func problemsOf(t *testing.T, err error) []string {
	t.Helper()
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("want *ValidationError, got %v", err)
	}
	return verr.Problems
}

func wantProblems(t *testing.T, got []string, want ...string) {
	t.Helper()
	all := strings.Join(got, "\n")
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("missing problem containing %q; got:\n  %s", w, strings.Join(got, "\n  "))
		}
	}
}

func TestLoadContestValid(t *testing.T) {
	c, err := LoadContest(contestFS(validEntries, "a.jpg", "b.png", "c.webp"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Test Bakeoff" || len(c.Entries) != 3 {
		t.Fatalf("got %+v", c)
	}
	if e, ok := c.Entry("b"); !ok || e.Name != "Brownies" || e.Team != "Team B" {
		t.Errorf("Entry(b) = %+v, %v", e, ok)
	}
	if _, ok := c.Entry("zzz"); ok {
		t.Error("Entry(zzz) should not be found")
	}
}

func TestSampleContestLoads(t *testing.T) {
	c, err := LoadContest(os.DirFS("sample"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Entries) != 3 {
		t.Errorf("sample has %d entries", len(c.Entries))
	}
	// The embedded copy, used as the fallback, must load too.
	sub, _ := fs.Sub(sampleFS, "sample")
	if _, err := LoadContest(sub); err != nil {
		t.Errorf("embedded sample: %v", err)
	}
}

func TestDefaultTitle(t *testing.T) {
	c, err := ParseContest([]byte(`{"entries": [
		{"id": "a", "name": "A", "photo": "a.jpg", "team": "x"},
		{"id": "b", "name": "B", "photo": "b.jpg", "team": "y"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != defaultTitle {
		t.Errorf("title = %q", c.Title)
	}
}

func TestAllProblemsListedAtOnce(t *testing.T) {
	bad := `{
	  "title": "x",
	  "colour": "red",
	  "entries": [
	    {"id": "Bad ID", "name": "Pie", "photo": "pie.jpg", "team": "A"},
	    {"id": "b", "name": "pie", "photo": "../secret.jpg", "team": ""},
	    {"id": "b", "name": "Cake", "photo": "cake.bmp", "team": "C", "txt": 1},
	    {"name": "Tart", "photo": "missing.png", "team": "D"},
	    "oops"
	  ]
	}`
	_, err := LoadContest(contestFS(bad, "pie.jpg", "cake.bmp"))
	wantProblems(t, problemsOf(t, err),
		`unknown field "colour"`,
		`entries[0].id: use 1 to 32 lowercase letters`,
		`entries[1].name: "pie" is already used by entries[0]`,
		`entries[1].photo: must be a plain file name`,
		`entries[1].team: must not be blank`,
		`entries[2].id: "b" is already used by entries[1]`,
		`entries[2].photo: must end in one of`,
		`entries[2]: unknown field "txt"`,
		`entries[3].id: is required`,
		`entries[3].photo: file "missing.png" not found`,
		`entries[4]: must be an object`,
	)
}

func TestEntryCountLimits(t *testing.T) {
	one := `{"entries": [{"id": "a", "name": "A", "photo": "a.jpg", "team": "x"}]}`
	_, err := LoadContest(contestFS(one, "a.jpg"))
	wantProblems(t, problemsOf(t, err), "entries: must have between 2 and 12 entries (got 1)")

	_, err = LoadContest(contestFS(`{"title": "x"}`))
	wantProblems(t, problemsOf(t, err), "entries: is required")
}

func TestPhotoChecks(t *testing.T) {
	fsys := contestFS(validEntries, "a.jpg", "c.webp")
	fsys["b.png"] = &fstest.MapFile{Mode: fs.ModeDir}
	_, err := LoadContest(fsys)
	wantProblems(t, problemsOf(t, err), `entries[1].photo: "b.png" is not a regular file`)

	fsys = contestFS(validEntries, "a.jpg", "c.webp")
	fsys["b.png"] = &fstest.MapFile{Data: make([]byte, maxPhotoBytes+1)}
	_, err = LoadContest(fsys)
	wantProblems(t, problemsOf(t, err), `entries[1].photo: "b.png" is 15 MB; the limit is 15 MB`)
}

func TestBadJSON(t *testing.T) {
	cases := map[string]string{
		"":                            "the file is empty",
		`{"entries": [`:               "unexpected end of file",
		"{\n  \"title\": x\n}":        "line 2, column",
		`[]`:                          "must contain a JSON object",
		`{"entries": []} {}`:          "unexpected content after the JSON object",
		`{"title": 5, "entries": []}`: "title: must be a string",
	}
	for in, want := range cases {
		_, err := ParseContest([]byte(in))
		wantProblems(t, problemsOf(t, err), want)
	}
}

func TestMissingEntriesFile(t *testing.T) {
	_, err := LoadContest(fstest.MapFS{})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %v, want not-exist", err)
	}
}

func TestOpenContestFallsBackToSample(t *testing.T) {
	c, photos, sample, err := openContest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Entries) != 3 || !sample {
		t.Fatalf("got %d entries, sample=%v", len(c.Entries), sample)
	}
	if _, err := fs.Stat(photos, c.Entries[0].Photo); err != nil {
		t.Errorf("sample photo not served: %v", err)
	}
}

func TestOpenContestRejectsInvalidFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/"+entriesFile, []byte(`{"entries": []}`), 0o644)
	if _, _, _, err := openContest(dir); err == nil {
		t.Fatal("an invalid entries.json should stop startup, not fall back to the sample")
	}
}

func TestCheckContest(t *testing.T) {
	var out strings.Builder
	if code := checkContest(&out, "sample"); code != 0 || !strings.Contains(out.String(), "Gingerbread Cheesecake") {
		t.Errorf("sample: code %d, output %q", code, out.String())
	}
	dir := t.TempDir()
	os.WriteFile(dir+"/"+entriesFile, []byte(`{"entries": []}`), 0o644)
	out.Reset()
	if code := checkContest(&out, dir); code != 1 || !strings.Contains(out.String(), "must have between") {
		t.Errorf("invalid: code %d, output %q", code, out.String())
	}
}
