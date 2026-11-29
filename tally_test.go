package main

import (
	"math/big"
	"math/rand/v2"
	"reflect"
	"strconv"
	"testing"
)

var testContest = Contest{Title: "T", Entries: []Entry{
	{ID: "cheesecake", Name: "Gingerbread Cheesecake", Photo: "a.jpg", Team: "Team Sugarplum"},
	{ID: "brownies", Name: "Peppermint Bark Brownies", Photo: "b.jpg", Team: "Team Tinsel"},
	{ID: "scones", Name: "Cranberry Orange Scones", Photo: "c.jpg", Team: "Team Holly"},
}}

func mustScore(t *testing.T, s string) Score {
	t.Helper()
	sc, err := ParseScore(s)
	if err != nil {
		t.Fatalf("ParseScore(%q): %v", s, err)
	}
	return sc
}

// ballot builds a ballot from entry -> [presentation, taste, christmasy].
func ballot(t *testing.T, scores map[string][3]string) BallotScores {
	t.Helper()
	b := BallotScores{}
	for entry, vals := range scores {
		b[entry] = map[string]Score{}
		for i, v := range vals {
			if v != "" {
				b[entry][Categories[i].ID] = mustScore(t, v)
			}
		}
	}
	return b
}

func TestMissing(t *testing.T) {
	b := ballot(t, map[string][3]string{
		"cheesecake": {"4", "3.1415", "5"},
		"brownies":   {"4", "", "4.75"},
		"scones":     {"3.5", "", ""},
	})
	want := []Slot{{"brownies", "taste"}, {"scones", "taste"}, {"scones", "christmasy"}}
	if got := b.Missing(testContest); !reflect.DeepEqual(got, want) {
		t.Errorf("Missing = %v, want %v", got, want)
	}
	if b.Complete(testContest) {
		t.Error("Complete should be false")
	}
	if got := (BallotScores{}).Missing(testContest); len(got) != 9 {
		t.Errorf("empty ballot misses %d scores, want 9", len(got))
	}
}

func TestTallyExactSumsAndWinners(t *testing.T) {
	ballots := []BallotScores{
		ballot(t, map[string][3]string{
			"cheesecake": {"4.5", "3.1415", "5"},
			"brownies":   {"4", "4.25", "4.75"},
			"scones":     {"3.5", "4", "2"},
		}),
		ballot(t, map[string][3]string{
			"cheesecake": {"3", "5", "4"},
			"brownies":   {"5", "2.1", "5"},
			"scones":     {"4.5", "4.9", "3.25"},
		}),
		// Incomplete: skipped.
		ballot(t, map[string][3]string{"cheesecake": {"0", "0", "0"}}),
	}
	r := Tally(testContest, ballots)

	if r.Ballots != 2 {
		t.Errorf("Ballots = %d, want 2", r.Ballots)
	}
	// cheesecake 7.5 + 8.1415 + 9 = 24.6415; brownies 9 + 6.35 + 9.75 = 25.1; scones 8 + 8.9 + 5.25 = 22.15
	wantOverall := []Standing{{"brownies", "25.1", 1}, {"cheesecake", "24.6415", 2}, {"scones", "22.15", 3}}
	if !reflect.DeepEqual(r.Overall.Standings, wantOverall) {
		t.Errorf("overall = %+v", r.Overall.Standings)
	}
	if !reflect.DeepEqual(r.Overall.Winners, []string{"brownies"}) || r.Overall.Category != "" {
		t.Errorf("overall winners = %v", r.Overall.Winners)
	}

	if len(r.Categories) != 3 {
		t.Fatalf("%d category awards", len(r.Categories))
	}
	want := map[string][]Standing{
		"presentation": {{"brownies", "9", 1}, {"scones", "8", 2}, {"cheesecake", "7.5", 3}},
		"taste":        {{"scones", "8.9", 1}, {"cheesecake", "8.1415", 2}, {"brownies", "6.35", 3}},
		"christmasy":   {{"brownies", "9.75", 1}, {"cheesecake", "9", 2}, {"scones", "5.25", 3}},
	}
	for i, a := range r.Categories {
		if a.Category != Categories[i].ID || a.Title != Categories[i].Award {
			t.Errorf("award %d is %q/%q", i, a.Category, a.Title)
		}
		if !reflect.DeepEqual(a.Standings, want[a.Category]) {
			t.Errorf("%s = %+v", a.Category, a.Standings)
		}
	}

	wantBoard := []EntryTotals{
		{"brownies", map[string]string{"presentation": "9", "taste": "6.35", "christmasy": "9.75"}, "25.1"},
		{"cheesecake", map[string]string{"presentation": "7.5", "taste": "8.1415", "christmasy": "9"}, "24.6415"},
		{"scones", map[string]string{"presentation": "8", "taste": "8.9", "christmasy": "5.25"}, "22.15"},
	}
	if !reflect.DeepEqual(r.Scoreboard, wantBoard) {
		t.Errorf("scoreboard = %+v", r.Scoreboard)
	}
}

func TestTallyTies(t *testing.T) {
	ballots := []BallotScores{ballot(t, map[string][3]string{
		"cheesecake": {"4", "4", "4"},
		"brownies":   {"4", "3", "5"},
		"scones":     {"3", "5", "1"},
	})}
	r := Tally(testContest, ballots)
	// Totals 12, 12, 9: a two-way tie for first, in contest order.
	want := []Standing{{"cheesecake", "12", 1}, {"brownies", "12", 1}, {"scones", "9", 3}}
	if !reflect.DeepEqual(r.Overall.Standings, want) {
		t.Errorf("overall = %+v", r.Overall.Standings)
	}
	if !reflect.DeepEqual(r.Overall.Winners, []string{"cheesecake", "brownies"}) {
		t.Errorf("winners = %v", r.Overall.Winners)
	}
	// Presentation 4, 4, 3: tie. Taste 4, 3, 5: scones alone.
	if got := r.Categories[0].Winners; !reflect.DeepEqual(got, []string{"cheesecake", "brownies"}) {
		t.Errorf("presentation winners = %v", got)
	}
	if got := r.Categories[1].Winners; !reflect.DeepEqual(got, []string{"scones"}) {
		t.Errorf("taste winners = %v", got)
	}
}

func TestTallyNoBallots(t *testing.T) {
	r := Tally(testContest, nil)
	if r.Ballots != 0 || len(r.Overall.Winners) != 3 {
		t.Errorf("with no ballots everyone ties at 0: %+v", r.Overall)
	}
	for _, s := range r.Overall.Standings {
		if s.Score != "0" || s.Rank != 1 {
			t.Errorf("standing %+v", s)
		}
	}
}

// TestTallyMatchesIndependentSum checks Tally against a plain integer sum,
// with scores as whole numbers of 10^-10 units, over many random ballots.
func TestTallyMatchesIndependentSum(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	const units = 10_000_000_000 // 10^10
	want := map[string]int64{}
	var ballots []BallotScores
	for range 500 {
		b := BallotScores{}
		for _, e := range testContest.Entries {
			b[e.ID] = map[string]Score{}
			for _, cat := range Categories {
				u := rng.Int64N(5*units + 1) // 0 to 5 in 10^-10 steps
				str := strconv.FormatInt(u/units, 10) + "." + leftPad(strconv.FormatInt(u%units, 10), 10)
				b[e.ID][cat.ID] = mustScore(t, str)
				want[e.ID] += u
			}
		}
		ballots = append(ballots, b)
	}
	r := Tally(testContest, ballots)
	for _, row := range r.Scoreboard {
		exp := FormatDecimal(new(big.Rat).SetFrac64(want[row.Entry], units))
		if row.Total != exp {
			t.Errorf("%s total = %s, independent sum = %s", row.Entry, row.Total, exp)
		}
	}
}

func leftPad(s string, n int) string {
	for len(s) < n {
		s = "0" + s
	}
	return s
}
