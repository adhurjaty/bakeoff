package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// openBakeoff returns a bakeoff for testContest with voting open.
func openBakeoff(t *testing.T) *Bakeoff {
	t.Helper()
	b := NewBakeoff(testContest)
	if err := b.Step(ActionOpen, PhaseNotOpen); err != nil {
		t.Fatal(err)
	}
	return b
}

// fill enters all 9 scores for device.
func fill(t *testing.T, b *Bakeoff, device string, scores map[string][3]string) {
	t.Helper()
	for entry, vals := range scores {
		for i, v := range vals {
			if _, err := b.SetScore(device, entry, Categories[i].ID, v); err != nil {
				t.Fatalf("SetScore(%s, %s, %q): %v", entry, Categories[i].ID, v, err)
			}
		}
	}
}

var allFours = map[string][3]string{
	"cheesecake": {"4", "4", "4"},
	"brownies":   {"4", "4", "4"},
	"scones":     {"4", "4", "4"},
}

func TestTransitions(t *testing.T) {
	type step struct {
		action string
		from   Phase
		err    error
		to     Phase
	}
	steps := []step{
		{ActionClose, PhaseNotOpen, ErrBadTransition, PhaseNotOpen},
		{ActionReveal, PhaseNotOpen, ErrBadTransition, PhaseNotOpen},
		{ActionReopen, PhaseNotOpen, ErrBadTransition, PhaseNotOpen},
		{ActionOpen, PhaseOpen, ErrStale, PhaseNotOpen}, // screen out of date
		{"dance", PhaseNotOpen, ErrUnknownAction, PhaseNotOpen},
		{ActionOpen, PhaseNotOpen, nil, PhaseOpen},
		{ActionOpen, PhaseNotOpen, ErrStale, PhaseOpen}, // double press
		{ActionReveal, PhaseOpen, ErrBadTransition, PhaseOpen},
		{ActionClose, PhaseOpen, nil, PhaseClosed},
		{ActionReopen, PhaseClosed, nil, PhaseOpen},
		{ActionClose, PhaseOpen, nil, PhaseClosed},
		{ActionOpen, PhaseClosed, ErrBadTransition, PhaseClosed},
		{ActionReveal, PhaseClosed, nil, PhaseRevealed},
		{ActionReopen, PhaseRevealed, ErrBadTransition, PhaseRevealed}, // a reveal is final
		{ActionClose, PhaseRevealed, ErrBadTransition, PhaseRevealed},
	}
	b := NewBakeoff(testContest)
	for i, s := range steps {
		err := b.Step(s.action, s.from)
		if !errors.Is(err, s.err) {
			t.Errorf("step %d (%s from %s): err = %v, want %v", i, s.action, s.from, err, s.err)
		}
		if got := b.Phase(); got != s.to {
			t.Errorf("step %d: phase = %s, want %s", i, got, s.to)
		}
	}
}

func TestScoringOnlyWhileOpen(t *testing.T) {
	dev := newID()
	b := NewBakeoff(testContest)
	if _, err := b.SetScore(dev, "scones", "taste", "4"); !errors.Is(err, ErrVotingNotOpen) {
		t.Errorf("before open: %v", err)
	}
	if err := b.Submit(dev); !errors.Is(err, ErrVotingNotOpen) {
		t.Errorf("submit before open: %v", err)
	}
	b.Step(ActionOpen, PhaseNotOpen)
	fill(t, b, dev, allFours)
	b.Step(ActionClose, PhaseOpen)
	if _, err := b.SetScore(dev, "scones", "taste", "5"); !errors.Is(err, ErrVotingNotOpen) {
		t.Errorf("after close: %v", err)
	}
	if err := b.Submit(dev); !errors.Is(err, ErrVotingNotOpen) {
		t.Errorf("submit after close: %v", err)
	}
	bal, _ := b.Ballot(dev)
	if bal.Scores["scones"]["taste"].String() != "4" {
		t.Error("a score changed after voting closed")
	}
}

func TestSetScoreValidation(t *testing.T) {
	b := openBakeoff(t)
	dev := newID()
	cases := []struct {
		device, entry, cat, raw string
		err                     error
	}{
		{"not-a-device", "scones", "taste", "4", ErrInvalidDevice},
		{dev, "pie", "taste", "4", ErrUnknownEntry},
		{dev, "scones", "smell", "4", ErrUnknownCategory},
		{dev, "scones", "taste", "6", ErrScoreRange},
		{dev, "scones", "taste", "abc", ErrScoreFormat},
		{dev, "scones", "taste", "1.00000000001", ErrScorePrecision},
	}
	for _, c := range cases {
		_, err := b.SetScore(c.device, c.entry, c.cat, c.raw)
		if !errors.Is(err, c.err) {
			t.Errorf("SetScore(%s, %s, %q): %v, want %v", c.entry, c.cat, c.raw, err, c.err)
		}
	}
	var se *ScoreError
	_, err := b.SetScore(dev, "scones", "taste", "9")
	if !errors.As(err, &se) || se.Slot != (Slot{"scones", "taste"}) {
		t.Errorf("ScoreError slot: %v", err)
	}
	if _, ok := b.Ballot(dev); ok {
		t.Error("invalid scores should not create a ballot")
	}
}

func TestSetScoreSavesAndKeepsOldOnInvalid(t *testing.T) {
	b := openBakeoff(t)
	dev := newID()
	changed, err := b.SetScore(dev, "cheesecake", "taste", "03.14150")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	bal, ok := b.Ballot(dev)
	if !ok || bal.Scores["cheesecake"]["taste"].String() != "3.1415" || bal.Source != SourceDevice || bal.Device != dev {
		t.Fatalf("ballot = %+v", bal)
	}
	if changed, _ := b.SetScore(dev, "cheesecake", "taste", "3.1415"); changed {
		t.Error("same value should not count as a change")
	}
	b.SetScore(dev, "cheesecake", "taste", "7")
	bal, _ = b.Ballot(dev)
	if bal.Scores["cheesecake"]["taste"].String() != "3.1415" {
		t.Error("an invalid value replaced the saved score")
	}
	// The returned ballot is a copy.
	bal.Scores["cheesecake"]["taste"] = mustScore(t, "1")
	again, _ := b.Ballot(dev)
	if again.Scores["cheesecake"]["taste"].String() != "3.1415" {
		t.Error("Ballot returned shared state")
	}
}

func TestClearScore(t *testing.T) {
	b := openBakeoff(t)
	dev := newID()
	if changed, err := b.SetScore(dev, "scones", "taste", ""); changed || err != nil {
		t.Errorf("clearing with no ballot: changed=%v err=%v", changed, err)
	}
	if _, ok := b.Ballot(dev); ok {
		t.Error("clearing should not create a ballot")
	}
	b.SetScore(dev, "scones", "taste", "4")
	if changed, _ := b.SetScore(dev, "scones", "taste", "  "); !changed {
		t.Error("clearing should count as a change")
	}
	bal, _ := b.Ballot(dev)
	if _, ok := bal.Scores["scones"]; ok {
		t.Errorf("score not cleared: %+v", bal.Scores)
	}
}

func TestSubmit(t *testing.T) {
	b := openBakeoff(t)
	dev := newID()

	var ie *IncompleteError
	if err := b.Submit(dev); !errors.As(err, &ie) || len(ie.Missing) != 9 {
		t.Fatalf("empty submit: %v", err)
	}
	b.SetScore(dev, "cheesecake", "presentation", "4")
	b.SetScore(dev, "cheesecake", "taste", "4")
	b.SetScore(dev, "brownies", "taste", "4")
	err := b.Submit(dev)
	if !errors.As(err, &ie) {
		t.Fatalf("partial submit: %v", err)
	}
	// Ballot order: the first missing one is where the page sends focus.
	if ie.Missing[0] != (Slot{"cheesecake", "christmasy"}) || ie.Missing[1] != (Slot{"brownies", "presentation"}) || len(ie.Missing) != 6 {
		t.Errorf("missing = %v", ie.Missing)
	}
	if bal, _ := b.Ballot(dev); bal.Submitted {
		t.Error("incomplete ballot was submitted")
	}

	fill(t, b, dev, allFours)
	if err := b.Submit(dev); err != nil {
		t.Fatal(err)
	}
	bal, _ := b.Ballot(dev)
	if !bal.Submitted || bal.SubmittedAt.IsZero() {
		t.Errorf("ballot = %+v", bal)
	}
	first := bal.SubmittedAt
	if err := b.Submit(dev); err != nil {
		t.Errorf("second submit: %v", err)
	}
	if bal, _ := b.Ballot(dev); bal.SubmittedAt != first {
		t.Error("submitting again changed SubmittedAt")
	}
}

func TestEditAfterSubmit(t *testing.T) {
	b := openBakeoff(t)
	dev := newID()
	fill(t, b, dev, allFours)
	b.Submit(dev)

	// Changing a score keeps it submitted.
	b.SetScore(dev, "scones", "taste", "3.1415")
	if bal, _ := b.Ballot(dev); !bal.Submitted {
		t.Error("editing a score unsubmitted the ballot")
	}
	// An invalid edit changes nothing.
	b.SetScore(dev, "scones", "taste", "x")
	if bal, _ := b.Ballot(dev); !bal.Submitted || bal.Scores["scones"]["taste"].String() != "3.1415" {
		t.Error("an invalid edit changed the ballot")
	}
	// Clearing a score makes it incomplete, so it's no longer submitted.
	b.SetScore(dev, "scones", "taste", "")
	if bal, _ := b.Ballot(dev); bal.Submitted || !bal.SubmittedAt.IsZero() {
		t.Error("an incomplete ballot stayed submitted")
	}
}

func TestRevealCountsOnlySubmitted(t *testing.T) {
	b := openBakeoff(t)
	a, c, d := newID(), newID(), newID()
	fill(t, b, a, map[string][3]string{
		"cheesecake": {"5", "5", "5"}, "brownies": {"1", "1", "1"}, "scones": {"2", "2", "2"},
	})
	b.Submit(a)
	fill(t, b, c, map[string][3]string{
		"cheesecake": {"0", "0", "0"}, "brownies": {"4.5", "3.1415", "5"}, "scones": {"2", "2", "2"},
	})
	b.Submit(c)
	// Complete but never submitted: not counted.
	fill(t, b, d, map[string][3]string{
		"cheesecake": {"0", "0", "0"}, "brownies": {"5", "5", "5"}, "scones": {"5", "5", "5"},
	})
	b.Visit(newID()) // just looking

	if _, ok := b.Revealed(); ok {
		t.Error("results before the reveal")
	}
	if got := b.Stats(); got != (Stats{Devices: 4, Submitted: 2, InProgress: 1}) {
		t.Errorf("stats = %+v", got)
	}

	b.Step(ActionClose, PhaseOpen)
	b.Step(ActionReopen, PhaseClosed) // reopening keeps every ballot
	b.Step(ActionClose, PhaseOpen)
	if err := b.Step(ActionReveal, PhaseClosed); err != nil {
		t.Fatal(err)
	}
	rev, ok := b.Revealed()
	if !ok {
		t.Fatal("no results after reveal")
	}
	r := rev.Results
	if r.Ballots != 2 {
		t.Errorf("counted %d ballots, want 2", r.Ballots)
	}
	// cheesecake 15 + 0 = 15; brownies 3 + 12.6415 = 15.6415; scones 6 + 6 = 12
	want := []Standing{{"brownies", "15.6415", 1}, {"cheesecake", "15", 2}, {"scones", "12", 3}}
	if !reflect.DeepEqual(r.Overall.Standings, want) {
		t.Errorf("overall = %+v", r.Overall.Standings)
	}
	if rev.Contest.Entries[1].Team != "Team Tinsel" || rev.At.IsZero() {
		t.Errorf("revealed = %+v", rev)
	}
}

func TestVisit(t *testing.T) {
	b := NewBakeoff(testContest)
	dev := newID()
	if isNew, err := b.Visit(dev); !isNew || err != nil {
		t.Errorf("first visit: %v %v", isNew, err)
	}
	if isNew, _ := b.Visit(dev); isNew {
		t.Error("second visit reported new")
	}
	if _, err := b.Visit("bad"); !errors.Is(err, ErrInvalidDevice) {
		t.Errorf("bad device: %v", err)
	}
	if got := b.Stats(); got.Devices != 1 {
		t.Errorf("devices = %d", got.Devices)
	}
}

func TestSaveAndLoad(t *testing.T) {
	b := openBakeoff(t)
	dev, other := newID(), newID()
	fill(t, b, dev, allFours)
	b.SetScore(dev, "scones", "taste", "3.1415")
	b.Submit(dev)
	b.SetScore(other, "brownies", "taste", "2.5")
	b.Visit(newID())

	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := LoadBakeoff(data, testContest)
	if err != nil {
		t.Fatal(err)
	}
	if got.Phase() != PhaseOpen || got.Stats() != b.Stats() {
		t.Errorf("phase %s stats %+v, want open %+v", got.Phase(), got.Stats(), b.Stats())
	}
	want, _ := b.Ballot(dev)
	have, _ := got.Ballot(dev)
	if !reflect.DeepEqual(want, have) {
		t.Errorf("ballot after load:\n got %+v\nwant %+v", have, want)
	}

	// The revealed results survive too.
	got.Step(ActionClose, PhaseOpen)
	got.Step(ActionReveal, PhaseClosed)
	data, _ = json.Marshal(got)
	again, err := LoadBakeoff(data, testContest)
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := got.Revealed()
	r2, ok := again.Revealed()
	if !ok || !reflect.DeepEqual(r1.Results, r2.Results) {
		t.Error("results changed after reload")
	}
}

func TestLoadRejectsDamagedState(t *testing.T) {
	dev, bal := newID(), newID()
	good := func(phase, devices, ballots, extra string) string {
		return fmt.Sprintf(`{"phase": %q, "devices": %s, "ballots": %s %s}`, phase, devices, ballots, extra)
	}
	devs := fmt.Sprintf(`{%q: {"ballots": [%q]}}`, dev, bal)
	bals := fmt.Sprintf(`{%q: {"id": %q, "source": "device", "device": %q, "scores": {"scones": {"taste": "4"}}}}`, bal, bal, dev)
	if _, err := LoadBakeoff([]byte(good("open", devs, bals, "")), testContest); err != nil {
		t.Fatalf("valid state rejected: %v", err)
	}

	cases := map[string]string{
		"not json":         `{`,
		"bad phase":        good("voting", devs, bals, ""),
		"revealed no data": good("revealed", devs, bals, ""),
		"bad device id":    good("open", `{"x": {"ballots": []}}`, `{}`, ""),
		"missing ballot":   good("open", devs, `{}`, ""),
		"ballot wrong id":  good("open", devs, strings.Replace(bals, `"id": "`+bal, `"id": "zzz`, 1), ""),
		"unknown device":   good("open", `{}`, bals, ""),
		"bad source":       good("open", devs, strings.Replace(bals, `"device",`, `"fax",`, 1), ""),
		"score too high":   good("open", devs, strings.Replace(bals, `"4"`, `"6"`, 1), ""),
		"score not string": good("open", devs, strings.Replace(bals, `"4"`, `4`, 1), ""),
	}
	for name, data := range cases {
		if _, err := LoadBakeoff([]byte(data), testContest); !errors.Is(err, ErrCorruptedState) {
			t.Errorf("%s: err = %v, want ErrCorruptedState", name, err)
		}
	}
}

func TestConcurrentVoting(t *testing.T) {
	b := openBakeoff(t)
	var wg sync.WaitGroup
	devices := make([]string, 50)
	for i := range devices {
		devices[i] = newID()
		wg.Go(func() {
			dev := devices[i]
			b.Visit(dev)
			for _, e := range testContest.Entries {
				for _, c := range Categories {
					b.SetScore(dev, e.ID, c.ID, "2.5")
				}
			}
			b.Submit(dev)
			b.Stats()
			json.Marshal(b)
		})
	}
	wg.Wait()
	if got := b.Stats(); got.Submitted != 50 {
		t.Errorf("submitted = %d", got.Submitted)
	}
	b.Step(ActionClose, PhaseOpen)
	b.Step(ActionReveal, PhaseClosed)
	rev, _ := b.Revealed()
	if rev.Results.Scoreboard[0].Total != "375" { // 50 ballots x 3 categories x 2.5
		t.Errorf("total = %s", rev.Results.Scoreboard[0].Total)
	}
}
