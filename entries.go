package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// The contest is described by entries.json in the contest directory, next
// to the photos it names. See entries.schema.json for the editor-facing
// definition and sample/ for an example.

const (
	entriesFile   = "entries.json"
	defaultTitle  = "Holiday Bakeoff"
	maxTitleLen   = 100
	maxNameLen    = 100
	minEntries    = 2
	maxEntries    = 12
	maxPhotoBytes = 15 << 20
)

var (
	entryIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	photoNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)
	photoExtensions  = []string{".jpg", ".jpeg", ".png", ".webp", ".gif", ".svg"}
)

// Category is one of the things every bake is scored on.
type Category struct {
	ID    string `json:"id"`
	Label string `json:"label"` // as shown on the ballot
	Award string `json:"award"` // as shown on the results
}

// Categories are fixed for the contest, in ballot order.
var Categories = []Category{
	{"presentation", "Presentation", "Best presentation"},
	{"taste", "Taste", "Best taste"},
	{"christmasy", "Christmas-y", "Most Christmas-y"},
}

// Entry is one bake. Team stays hidden from voters until results are revealed.
type Entry struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Photo string `json:"photo"`
	Team  string `json:"team"`
}

type Contest struct {
	Title   string  `json:"title"`
	Entries []Entry `json:"entries"`
}

// Entry returns the entry with this ID, or false.
func (c Contest) Entry(id string) (Entry, bool) {
	i := slices.IndexFunc(c.Entries, func(e Entry) bool { return e.ID == id })
	if i < 0 {
		return Entry{}, false
	}
	return c.Entries[i], true
}

// ValidationError lists every problem found in an entries file.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "invalid " + entriesFile + ":\n  " + strings.Join(e.Problems, "\n  ")
}

// LoadContest reads entries.json from fsys and checks it, including that
// every photo it names exists in fsys. On failure it returns a
// *ValidationError listing every problem, not just the first.
func LoadContest(fsys fs.FS) (Contest, error) {
	data, err := fs.ReadFile(fsys, entriesFile)
	if err != nil {
		return Contest{}, err
	}
	c, err := ParseContest(data)
	var verr *ValidationError
	if err != nil && !errors.As(err, &verr) {
		return Contest{}, err
	}
	if verr == nil {
		verr = &ValidationError{}
	}
	// Check photos even when other fields have problems, so the host sees
	// everything at once. ParseContest returns the entries it could read.
	for i, e := range c.Entries {
		if e.Photo == "" {
			continue
		}
		p := fmt.Sprintf("entries[%d].photo", i)
		info, err := fs.Stat(fsys, e.Photo)
		switch {
		case err != nil:
			verr.Problems = append(verr.Problems, fmt.Sprintf("%s: file %q not found next to %s", p, e.Photo, entriesFile))
		case !info.Mode().IsRegular():
			verr.Problems = append(verr.Problems, fmt.Sprintf("%s: %q is not a regular file", p, e.Photo))
		case info.Size() > maxPhotoBytes:
			verr.Problems = append(verr.Problems, fmt.Sprintf("%s: %q is %d MB; the limit is %d MB", p, e.Photo, info.Size()>>20, maxPhotoBytes>>20))
		}
	}
	if len(verr.Problems) > 0 {
		return Contest{}, verr
	}
	return c, nil
}

// ParseContest parses and checks the contents of an entries file, without
// looking at photos. On failure it returns a *ValidationError, plus the
// entries it could read so the caller can check more.
func ParseContest(data []byte) (Contest, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return Contest{}, &ValidationError{[]string{describeJSONError(data, err)}}
	}
	if rest := bytes.TrimLeft(data[dec.InputOffset():], " \t\r\n"); len(rest) > 0 {
		line, col := lineCol(data, int64(len(data)-len(rest)))
		return Contest{}, &ValidationError{[]string{
			fmt.Sprintf("line %d, column %d: unexpected content after the JSON object", line, col),
		}}
	}
	top, ok := raw.(map[string]any)
	if !ok {
		return Contest{}, &ValidationError{[]string{"the file must contain a JSON object"}}
	}

	v := &validator{}
	v.unknownFields(top, "", "$schema", "title", "entries")
	c := Contest{Title: v.str(top, "title", "title", false, maxTitleLen)}
	if c.Title == "" {
		c.Title = defaultTitle
	}
	c.Entries = v.entries(top)
	if len(v.problems) > 0 {
		return c, &ValidationError{v.problems}
	}
	return c, nil
}

type validator struct {
	problems []string
}

func (v *validator) addf(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

func (v *validator) unknownFields(obj map[string]any, path string, allowed ...string) {
	var unknown []string
	for k := range obj {
		if !slices.Contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		if path == "" {
			v.addf("unknown field %q", k)
		} else {
			v.addf("%s: unknown field %q", path, k)
		}
	}
}

// str reads an optional or required string field, trimmed.
func (v *validator) str(obj map[string]any, key, path string, required bool, maxLen int) string {
	val, present := obj[key]
	if !present || val == nil {
		if required {
			v.addf("%s: is required", path)
		}
		return ""
	}
	s, ok := val.(string)
	if !ok {
		v.addf("%s: must be a string", path)
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" {
		if required {
			v.addf("%s: must not be blank", path)
		}
		return ""
	}
	if n := utf8.RuneCountInString(s); n > maxLen {
		v.addf("%s: must be at most %d characters (got %d)", path, maxLen, n)
	}
	return s
}

func (v *validator) entries(top map[string]any) []Entry {
	val, present := top["entries"]
	if !present || val == nil {
		v.addf("entries: is required")
		return nil
	}
	list, ok := val.([]any)
	if !ok {
		v.addf("entries: must be a list")
		return nil
	}
	if len(list) < minEntries || len(list) > maxEntries {
		v.addf("entries: must have between %d and %d entries (got %d)", minEntries, maxEntries, len(list))
	}
	out := make([]Entry, 0, len(list))
	ids := map[string]int{}
	names := map[string]int{}
	for i, item := range list {
		p := fmt.Sprintf("entries[%d]", i)
		obj, ok := item.(map[string]any)
		if !ok {
			v.addf("%s: must be an object", p)
			continue
		}
		v.unknownFields(obj, p, "id", "name", "photo", "team")
		e := Entry{
			ID:    v.str(obj, "id", p+".id", true, 32),
			Name:  v.str(obj, "name", p+".name", true, maxNameLen),
			Photo: v.str(obj, "photo", p+".photo", true, 100),
			Team:  v.str(obj, "team", p+".team", true, maxNameLen),
		}
		if e.ID != "" {
			if !entryIDPattern.MatchString(e.ID) {
				v.addf("%s.id: use 1 to 32 lowercase letters, digits and dashes, starting with a letter or digit (got %q)", p, e.ID)
			} else if j, dup := ids[e.ID]; dup {
				v.addf("%s.id: %q is already used by entries[%d]", p, e.ID, j)
			} else {
				ids[e.ID] = i
			}
		}
		if e.Name != "" {
			key := strings.ToLower(e.Name)
			if j, dup := names[key]; dup {
				v.addf("%s.name: %q is already used by entries[%d]", p, e.Name, j)
			} else {
				names[key] = i
			}
		}
		if e.Photo != "" {
			ext := strings.ToLower(path.Ext(e.Photo))
			switch {
			case !photoNamePattern.MatchString(e.Photo):
				v.addf("%s.photo: must be a plain file name in the same folder, like \"cheesecake.jpg\" (got %q)", p, e.Photo)
				e.Photo = "" // don't look it up
			case !slices.Contains(photoExtensions, ext):
				v.addf("%s.photo: must end in one of %s (got %q)", p, strings.Join(photoExtensions, ", "), e.Photo)
			}
		}
		out = append(out, e)
	}
	return out
}

func describeJSONError(data []byte, err error) string {
	var syn *json.SyntaxError
	switch {
	case errors.As(err, &syn):
		line, col := lineCol(data, syn.Offset-1)
		return fmt.Sprintf("line %d, column %d: invalid JSON: %s", line, col, syn.Error())
	case errors.Is(err, io.EOF):
		return "the file is empty"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected end of file: a closing bracket, brace or quote is probably missing"
	default:
		return "invalid JSON: " + err.Error()
	}
}

// lineCol converts a byte offset into a 1-based line and column.
func lineCol(data []byte, offset int64) (line, col int) {
	offset = max(0, min(offset, int64(len(data))))
	before := data[:offset]
	line = 1 + bytes.Count(before, []byte("\n"))
	col = int(offset) - bytes.LastIndexByte(before, '\n')
	return line, col
}
