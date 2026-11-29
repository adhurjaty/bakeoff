package main

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
)

// runDemo plays a whole contest with simulated voters against the real
// contest logic and store, printing what happens at each step. The saved
// state is left in dataDir for inspection. It returns the exit code.
func runDemo(w io.Writer, dataDir string, voters int, seed uint64) int {
	contest, _, _, err := openContest(filepath.Join(dataDir, "contest"))
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	path := filepath.Join(dataDir, "state.json")
	os.Remove(path)
	st, err := OpenStore(path, contest)
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	b := st.Bakeoff()
	rng := rand.New(rand.NewPCG(seed, seed))
	step := func(title string) { fmt.Fprintf(w, "\n== %s\n", title) }
	stats := func() {
		s := b.Stats()
		fmt.Fprintf(w, "   phase %s · %d devices · %d submitted · %d still scoring\n", b.Phase(), s.Devices, s.Submitted, s.InProgress)
	}
	host := func(action string) {
		from := b.Phase()
		if err := b.Step(action, from); err != nil {
			fmt.Fprintf(w, "   host %s: %v\n", action, err)
			return
		}
		st.Changed("")
		fmt.Fprintf(w, "   host %s: %s -> %s\n", action, from, b.Phase())
	}

	step(fmt.Sprintf("Contest %q: %d bakes, %d voters", contest.Title, len(contest.Entries), voters))
	devices := make([]string, voters)
	for i := range devices {
		devices[i] = newID()
		b.Visit(devices[i])
	}
	stats()

	step("Scoring before voting opens is refused")
	_, err = b.SetScore(devices[0], contest.Entries[0].ID, "taste", "4")
	fmt.Fprintf(w, "   voter 1 scores taste: %v\n", err)

	step("Host opens voting")
	host(ActionOpen)
	// A double press: the second click still says "from not_open".
	fmt.Fprintf(w, "   host open again (double press): %v\n", b.Step(ActionOpen, PhaseNotOpen))

	step("Voter 1 tries some bad inputs")
	e0 := contest.Entries[0].ID
	for _, raw := range []string{"6", "1e2", "-1", "3.14159265358", "four"} {
		_, err := b.SetScore(devices[0], e0, "taste", raw)
		fmt.Fprintf(w, "   %-15q -> %v\n", raw, err)
	}
	for _, raw := range []string{"3.1415", "04,50"} {
		b.SetScore(devices[0], e0, "taste", raw)
		bal, _ := b.Ballot(devices[0])
		fmt.Fprintf(w, "   %-15q -> saved as %s\n", raw, bal.Scores[e0]["taste"])
	}

	step("Voter 1 submits with 8 scores missing")
	var ie *IncompleteError
	if err := b.Submit(devices[0]); errors.As(err, &ie) {
		first := ie.Missing[0]
		e, _ := contest.Entry(first.Entry)
		fmt.Fprintf(w, "   refused: %v; focus goes to %s / %s\n", err, e.Name, first.Category)
	}

	step("Everyone scores; most submit")
	notSubmitting := map[int]bool{voters - 1: true} // fills everything, never submits
	partial := map[int]bool{voters - 2: true}       // gives up halfway
	for i, dev := range devices {
		for j, e := range contest.Entries {
			for _, c := range Categories {
				if partial[i] && j > 0 {
					continue
				}
				if i == 0 && e.ID == e0 && c.ID == "taste" {
					continue // keep voter 1's 4.5
				}
				b.SetScore(dev, e.ID, c.ID, randomScore(rng))
			}
		}
		st.Changed(dev)
		if !notSubmitting[i] && !partial[i] {
			if err := b.Submit(dev); err != nil {
				fmt.Fprintf(w, "   voter %d: %v\n", i+1, err)
			}
		}
	}
	stats()

	step("Voter 2 edits after submitting, then clears a score")
	b.SetScore(devices[1], e0, "presentation", "2.71828")
	bal, _ := b.Ballot(devices[1])
	fmt.Fprintf(w, "   after edit:  submitted=%v\n", bal.Submitted)
	b.SetScore(devices[1], e0, "presentation", "")
	bal, _ = b.Ballot(devices[1])
	fmt.Fprintf(w, "   after clear: submitted=%v\n", bal.Submitted)
	b.SetScore(devices[1], e0, "presentation", "5")
	b.Submit(devices[1])
	bal, _ = b.Ballot(devices[1])
	fmt.Fprintf(w, "   re-scored and submitted: submitted=%v\n", bal.Submitted)

	step("Host closes, reopens, closes, reveals")
	host(ActionReveal) // not allowed while open
	host(ActionClose)
	host(ActionReopen)
	host(ActionClose)
	stats()
	host(ActionReveal)
	host(ActionReopen) // a reveal is final

	rev, _ := b.Revealed()
	r := rev.Results
	name := func(id string) string {
		e, _ := rev.Contest.Entry(id)
		return fmt.Sprintf("%s (%s)", e.Name, e.Team)
	}
	step(fmt.Sprintf("Results from %d submitted ballots", r.Ballots))
	fmt.Fprintf(w, "   %s: %s, %s points\n", r.Overall.Title, joinNames(r.Overall.Winners, name), r.Overall.Standings[0].Score)
	for _, a := range r.Categories {
		fmt.Fprintf(w, "   %s: %s, %s points\n", a.Title, joinNames(a.Winners, name), a.Standings[0].Score)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprint(tw, "Rank\tBake\t")
	for _, c := range Categories {
		fmt.Fprintf(tw, "%s\t", c.Label)
	}
	fmt.Fprint(tw, "Total\t\n")
	for i, row := range r.Scoreboard {
		e, _ := rev.Contest.Entry(row.Entry)
		fmt.Fprintf(tw, "%d\t%s\t", r.Overall.Standings[i].Rank, e.Name)
		for _, c := range Categories {
			fmt.Fprintf(tw, "%s\t", row.ByCategory[c.ID])
		}
		fmt.Fprintf(tw, "%s\t\n", row.Total)
	}
	tw.Flush()

	if err := st.Flush(); err != nil {
		fmt.Fprintln(w, "save failed:", err)
		return 1
	}
	reloaded, err := OpenStore(path, contest)
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	again, _ := reloaded.Bakeoff().Revealed()
	fmt.Fprintf(w, "\nSaved to %s and reloaded: phase %s, same overall total: %v\n",
		path, reloaded.Bakeoff().Phase(), again.Results.Overall.Standings[0] == r.Overall.Standings[0])
	return 0
}

// randomScore picks a plausible score: mostly whole and half points, with
// the odd prankster decimal.
func randomScore(rng *rand.Rand) string {
	switch n := rng.IntN(20); {
	case n == 0:
		return "3.1415"
	case n == 1:
		return "4.20"
	case n < 8:
		return strconv.Itoa(1+rng.IntN(4)) + ".5"
	default:
		return strconv.Itoa(1 + rng.IntN(5))
	}
}

func joinNames(ids []string, name func(string) string) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = name(id)
	}
	if len(names) > 1 {
		return "tie: " + strings.Join(names, " and ")
	}
	return names[0]
}
