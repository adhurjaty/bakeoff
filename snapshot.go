package main

import "net/url"

// Snapshots are what pages receive, both from GET requests and on event
// streams. Before the reveal they never contain team names, other voters'
// scores, or any totals. Entries carry their photo as a URL.

// EntryView is a bake as shown to clients. Team is empty until the reveal.
type EntryView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	PhotoURL string `json:"photoUrl"`
	Team     string `json:"team,omitempty"`
}

// BallotView is a voter's own ballot.
type BallotView struct {
	Scores    BallotScores `json:"scores"`
	Submitted bool         `json:"submitted"`
	Missing   []Slot       `json:"missing"` // in ballot order
}

// RevealedView is the fixed outcome, with teams.
type RevealedView struct {
	Entries []EntryView `json:"entries"`
	Results Results     `json:"results"`
}

// VoterSnapshot is what one device sees.
type VoterSnapshot struct {
	Title      string        `json:"title"`
	Phase      Phase         `json:"phase"`
	Entries    []EntryView   `json:"entries"`
	Categories []Category    `json:"categories"`
	Ballot     BallotView    `json:"ballot"`
	Revealed   *RevealedView `json:"revealed,omitempty"`
}

// HostSnapshot is what the host screen sees: counts while voting, and the
// full scoreboard once revealed. It holds nothing secret before the reveal,
// so the host's event stream doesn't need the PIN (EventSource can't send
// headers, and the PIN must never go in a URL).
type HostSnapshot struct {
	Title      string        `json:"title"`
	Sample     bool          `json:"sampleContest"` // the built-in sample is running
	Phase      Phase         `json:"phase"`
	Entries    []EntryView   `json:"entries"`
	Categories []Category    `json:"categories"`
	Stats      Stats         `json:"stats"`
	Revealed   *RevealedView `json:"revealed,omitempty"`
}

func photoURL(name string) string {
	return "/photos/" + url.PathEscape(name)
}

func entryViews(c Contest, withTeams bool) []EntryView {
	out := make([]EntryView, len(c.Entries))
	for i, e := range c.Entries {
		out[i] = EntryView{ID: e.ID, Name: e.Name, PhotoURL: photoURL(e.Photo)}
		if withTeams {
			out[i].Team = e.Team
		}
	}
	return out
}

func (b *Bakeoff) revealedView() *RevealedView {
	rev, ok := b.Revealed()
	if !ok {
		return nil
	}
	return &RevealedView{Entries: entryViews(rev.Contest, true), Results: rev.Results}
}

// VoterSnapshot returns the contest as seen by device.
func (b *Bakeoff) VoterSnapshot(device string) VoterSnapshot {
	c := b.Contest()
	snap := VoterSnapshot{
		Title:      c.Title,
		Phase:      b.Phase(),
		Entries:    entryViews(c, false),
		Categories: Categories,
		Ballot:     BallotView{Scores: BallotScores{}},
		Revealed:   b.revealedView(),
	}
	if bal, ok := b.Ballot(device); ok {
		snap.Ballot.Scores = bal.Scores
		snap.Ballot.Submitted = bal.Submitted
	}
	snap.Ballot.Missing = snap.Ballot.Scores.Missing(c)
	if snap.Ballot.Missing == nil {
		snap.Ballot.Missing = []Slot{}
	}
	return snap
}

// HostSnapshot returns the contest as seen by the host screen.
func (b *Bakeoff) HostSnapshot() HostSnapshot {
	c := b.Contest()
	return HostSnapshot{
		Title:      c.Title,
		Sample:     b.Sample(),
		Phase:      b.Phase(),
		Entries:    entryViews(c, false),
		Categories: Categories,
		Stats:      b.Stats(),
		Revealed:   b.revealedView(),
	}
}
