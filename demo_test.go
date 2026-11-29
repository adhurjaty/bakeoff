package main

import (
	"strings"
	"testing"
)

func TestDemoRuns(t *testing.T) {
	var out strings.Builder
	if code := runDemo(&out, t.TempDir(), 12, 1); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	for _, want := range []string{"the contest has already moved on", "saved as 3.1415", "after clear: submitted=false", "same overall total: true"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q", want)
		}
	}
}
