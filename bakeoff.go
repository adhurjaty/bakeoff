package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Phase is where the contest is. The host moves it along:
//
//	not_open --open--> open --close--> closed --reveal--> revealed
//	                     ^               |
//	                     +----reopen-----+
//
// Voters work through their ballots at their own pace while it's open.
type Phase string

const (
	PhaseNotOpen  Phase = "not_open"
	PhaseOpen     Phase = "open"
	PhaseClosed   Phase = "closed"
	PhaseRevealed Phase = "revealed"
)

func (p Phase) valid() bool {
	switch p {
	case PhaseNotOpen, PhaseOpen, PhaseClosed, PhaseRevealed:
		return true
	}
	return false
}

// Host actions, and the phase each one moves from and to.
const (
	ActionOpen   = "open"
	ActionClose  = "close"
	ActionReopen = "reopen"
	ActionReveal = "reveal"
)

var transitions = map[string]struct{ from, to Phase }{
	ActionOpen:   {PhaseNotOpen, PhaseOpen},
	ActionClose:  {PhaseOpen, PhaseClosed},
	ActionReopen: {PhaseClosed, PhaseOpen},
	ActionReveal: {PhaseClosed, PhaseRevealed},
}

// Ballot sources. Paper ballots, entered by the host, come in a later version.
const (
	SourceDevice = "device"
	SourcePaper  = "paper"
)

var (
	ErrInvalidDevice   = errors.New("invalid device ID")
	ErrVotingNotOpen   = errors.New("voting isn't open")
	ErrUnknownEntry    = errors.New("unknown entry")
	ErrUnknownCategory = errors.New("unknown category")
	ErrStale           = errors.New("the contest has already moved on")
	ErrBadTransition   = errors.New("that action isn't available right now")
	ErrUnknownAction   = errors.New("unknown action")
	ErrCorruptedState  = errors.New("saved state is invalid")
	ErrContestInUse    = errors.New("the contest can only be replaced before voting opens and before anyone has entered a score; reset first")
)

// IncompleteError is returned by Submit when scores are missing.
type IncompleteError struct {
	Missing []Slot // in ballot order, so the first one is where to send the voter
}

func (e *IncompleteError) Error() string {
	return fmt.Sprintf("%d score(s) still missing", len(e.Missing))
}

// ScoreError is returned by SetScore when the typed value isn't a valid score.
type ScoreError struct {
	Slot Slot
	Err  error // one of the ErrScore* errors
}

func (e *ScoreError) Error() string { return e.Err.Error() }
func (e *ScoreError) Unwrap() error { return e.Err }

// Ballot is one voter's scores. Only submitted ballots are counted.
//
// A ballot belongs to a device, and a device holds a list of ballots, so a
// later version can let several people vote from one phone. Paper ballots
// (also later) have no device.
type Ballot struct {
	ID          string       `json:"id"`
	Source      string       `json:"source"`
	Device      string       `json:"device,omitempty"`
	Scores      BallotScores `json:"scores"`
	Submitted   bool         `json:"submitted"`
	CreatedAt   time.Time    `json:"createdAt"`
	UpdatedAt   time.Time    `json:"updatedAt"`
	SubmittedAt time.Time    `json:"submittedAt,omitzero"`
}

func (b *Ballot) clone() Ballot {
	c := *b
	c.Scores = make(BallotScores, len(b.Scores))
	for entry, cats := range b.Scores {
		c.Scores[entry] = make(map[string]Score, len(cats))
		for cat, s := range cats {
			c.Scores[entry][cat] = s
		}
	}
	return c
}

// hasScores reports whether any score has been entered.
func (b *Ballot) hasScores() bool {
	for _, cats := range b.Scores {
		if len(cats) > 0 {
			return true
		}
	}
	return false
}

// Device is one browser, identified by its cookie.
type Device struct {
	FirstSeen time.Time `json:"firstSeen"`
	Ballots   []string  `json:"ballots"` // ballot IDs; one per device for now
}

// Revealed is the outcome, fixed at the moment the host reveals it. The
// contest is copied too, so names and teams can't drift if the entries
// file is edited afterwards.
type Revealed struct {
	At      time.Time `json:"at"`
	Contest Contest   `json:"contest"`
	Results Results   `json:"results"`
}

// Bakeoff is the whole contest state. It is safe for concurrent use.
type Bakeoff struct {
	mu      sync.Mutex
	contest Contest // from the entries file; not saved with the state
	sample  bool    // contest is the built-in sample, not a real one
	s       state
}

// state is everything that is saved to disk.
type state struct {
	Phase          Phase              `json:"phase"`
	PhaseChangedAt time.Time          `json:"phaseChangedAt"`
	Devices        map[string]*Device `json:"devices"`
	Ballots        map[string]*Ballot `json:"ballots"`
	Revealed       *Revealed          `json:"revealed,omitempty"`
}

func NewBakeoff(c Contest) *Bakeoff {
	return &Bakeoff{contest: c, s: state{
		Phase:          PhaseNotOpen,
		PhaseChangedAt: now(),
		Devices:        map[string]*Device{},
		Ballots:        map[string]*Ballot{},
	}}
}

// now is replaceable in tests.
var now = func() time.Time { return time.Now().UTC() }

func (b *Bakeoff) Contest() Contest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.contest
}

// Sample reports whether the built-in sample contest is running.
func (b *Bakeoff) Sample() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sample
}

// SetSample records whether the contest is the built-in sample. It is set
// once at startup.
func (b *Bakeoff) SetSample(sample bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sample = sample
}

// CanReplaceContest reports whether a new contest may be loaded: only
// before voting opens and before anyone has entered a score, so no ballot
// can refer to bakes that are no longer there.
func (b *Bakeoff) CanReplaceContest() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.canReplaceLocked()
}

func (b *Bakeoff) canReplaceLocked() error {
	if b.s.Phase != PhaseNotOpen || len(b.s.Ballots) > 0 {
		return ErrContestInUse
	}
	return nil
}

// ReplaceContest swaps in a new contest, under the same rule as
// CanReplaceContest.
func (b *Bakeoff) ReplaceContest(c Contest) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.canReplaceLocked(); err != nil {
		return err
	}
	b.contest = c
	b.sample = false
	return nil
}

func (b *Bakeoff) Phase() Phase {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.s.Phase
}

// Visit records that a device has loaded the page. It reports whether the
// device is new.
func (b *Bakeoff) Visit(device string) (bool, error) {
	if !validDeviceID(device) {
		return false, ErrInvalidDevice
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Devices[device] != nil {
		return false, nil
	}
	b.s.Devices[device] = &Device{FirstSeen: now(), Ballots: []string{}}
	return true, nil
}

// Ballot returns a copy of the device's ballot, or false if it hasn't
// entered any score yet.
func (b *Bakeoff) Ballot(device string) (Ballot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bal := b.ballotLocked(device)
	if bal == nil {
		return Ballot{}, false
	}
	return bal.clone(), true
}

func (b *Bakeoff) ballotLocked(device string) *Ballot {
	d := b.s.Devices[device]
	if d == nil || len(d.Ballots) == 0 {
		return nil
	}
	return b.s.Ballots[d.Ballots[0]]
}

// SetScore saves one score from a device's ballot, as typed. An empty value
// clears the score. It reports whether anything changed.
//
// Clearing a score on a submitted ballot makes it incomplete, so it goes
// back to unsubmitted; any other edit keeps it submitted. An invalid value
// returns a *ScoreError and leaves the saved score as it was.
func (b *Bakeoff) SetScore(device, entry, category, raw string) (bool, error) {
	if !validDeviceID(device) {
		return false, ErrInvalidDevice
	}
	slot := Slot{entry, category}
	var score Score
	if strings.TrimSpace(raw) != "" {
		var err error
		if score, err = ParseScore(raw); err != nil {
			return false, &ScoreError{slot, err}
		}
	}
	if !validCategory(category) {
		return false, ErrUnknownCategory
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.contest.Entry(entry); !ok {
		return false, ErrUnknownEntry
	}
	if b.s.Phase != PhaseOpen {
		return false, ErrVotingNotOpen
	}
	bal := b.ballotLocked(device)
	if bal == nil {
		if score.IsZero() {
			return false, nil // clearing a score that was never entered
		}
		bal = b.newDeviceBallotLocked(device)
	}
	if bal.Scores[entry][category] == score {
		return false, nil
	}
	t := now()
	if score.IsZero() {
		delete(bal.Scores[entry], category)
		if len(bal.Scores[entry]) == 0 {
			delete(bal.Scores, entry)
		}
		if bal.Submitted {
			bal.Submitted = false
			bal.SubmittedAt = time.Time{}
		}
	} else {
		if bal.Scores[entry] == nil {
			bal.Scores[entry] = map[string]Score{}
		}
		bal.Scores[entry][category] = score
	}
	bal.UpdatedAt = t
	return true, nil
}

func (b *Bakeoff) newDeviceBallotLocked(device string) *Ballot {
	d := b.s.Devices[device]
	if d == nil {
		d = &Device{FirstSeen: now(), Ballots: []string{}}
		b.s.Devices[device] = d
	}
	t := now()
	bal := &Ballot{ID: newID(), Source: SourceDevice, Device: device, Scores: BallotScores{}, CreatedAt: t, UpdatedAt: t}
	b.s.Ballots[bal.ID] = bal
	d.Ballots = append(d.Ballots, bal.ID)
	return bal
}

// Submit marks the device's ballot as submitted. If any score is missing it
// returns an *IncompleteError listing them. Submitting again is a no-op.
func (b *Bakeoff) Submit(device string) error {
	if !validDeviceID(device) {
		return ErrInvalidDevice
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Phase != PhaseOpen {
		return ErrVotingNotOpen
	}
	bal := b.ballotLocked(device)
	if bal == nil {
		return &IncompleteError{BallotScores{}.Missing(b.contest)}
	}
	if missing := bal.Scores.Missing(b.contest); len(missing) > 0 {
		return &IncompleteError{missing}
	}
	if !bal.Submitted {
		bal.Submitted = true
		bal.SubmittedAt = now()
	}
	return nil
}

// Step performs a host action. from must be the phase the host's screen is
// showing, so a repeated or out-of-date press returns ErrStale instead of
// doing something unintended. Revealing tallies the submitted ballots and
// fixes the results.
func (b *Bakeoff) Step(action string, from Phase) error {
	tr, ok := transitions[action]
	if !ok {
		return ErrUnknownAction
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if from != b.s.Phase {
		return ErrStale
	}
	if tr.from != b.s.Phase {
		return ErrBadTransition
	}
	b.s.Phase = tr.to
	b.s.PhaseChangedAt = now()
	if tr.to == PhaseRevealed {
		b.s.Revealed = &Revealed{At: b.s.PhaseChangedAt, Contest: b.contest, Results: Tally(b.contest, b.submittedLocked())}
	}
	return nil
}

func (b *Bakeoff) submittedLocked() []BallotScores {
	var out []BallotScores
	for _, bal := range b.s.Ballots {
		if bal.Submitted {
			out = append(out, bal.Scores)
		}
	}
	return out
}

// Revealed returns the fixed results, or false before the reveal.
func (b *Bakeoff) Revealed() (Revealed, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.s.Revealed == nil {
		return Revealed{}, false
	}
	return *b.s.Revealed, true // never modified after the reveal
}

// Reset discards every device, ballot and result and starts a fresh
// contest in the not_open phase. It returns the old state as JSON, so the
// caller can keep a copy.
func (b *Bakeoff) Reset() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old, err := json.Marshal(b.s)
	if err != nil {
		return nil, err
	}
	b.s = NewBakeoff(b.contest).s
	return old, nil
}

// Stats are the counts on the host screen.
type Stats struct {
	Devices    int `json:"devices"`    // browsers that have loaded the page
	Submitted  int `json:"submitted"`  // ballots that will count
	InProgress int `json:"inProgress"` // ballots with some scores, not submitted
}

func (b *Bakeoff) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := Stats{Devices: len(b.s.Devices)}
	for _, bal := range b.s.Ballots {
		switch {
		case bal.Submitted:
			st.Submitted++
		case bal.hasScores():
			st.InProgress++
		}
	}
	return st
}

func validCategory(id string) bool {
	for _, c := range Categories {
		if c.ID == id {
			return true
		}
	}
	return false
}

func (b *Bakeoff) MarshalJSON() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return json.Marshal(b.s)
}

// LoadBakeoff restores saved state for contest c and checks that it is
// internally consistent, so a damaged file can't cause a panic later.
// Scores for entries that are no longer in the contest are kept but
// ignored, since Missing and Tally only look at the contest's entries.
func LoadBakeoff(data []byte, c Contest) (*Bakeoff, error) {
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptedState, err)
	}
	if !s.Phase.valid() {
		return nil, fmt.Errorf("%w: unknown phase %q", ErrCorruptedState, s.Phase)
	}
	if s.Devices == nil {
		s.Devices = map[string]*Device{}
	}
	if s.Ballots == nil {
		s.Ballots = map[string]*Ballot{}
	}
	if s.Phase == PhaseRevealed && s.Revealed == nil {
		return nil, fmt.Errorf("%w: revealed but no results", ErrCorruptedState)
	}
	for id, d := range s.Devices {
		if !validDeviceID(id) || d == nil {
			return nil, fmt.Errorf("%w: bad device %q", ErrCorruptedState, id)
		}
		if d.Ballots == nil {
			d.Ballots = []string{}
		}
		for _, bid := range d.Ballots {
			bal := s.Ballots[bid]
			if bal == nil || bal.Device != id {
				return nil, fmt.Errorf("%w: device %s lists ballot %q, which isn't its own", ErrCorruptedState, id, bid)
			}
		}
	}
	for id, bal := range s.Ballots {
		switch {
		case bal == nil || bal.ID != id:
			return nil, fmt.Errorf("%w: ballot %q is stored under the wrong ID", ErrCorruptedState, id)
		case bal.Source != SourceDevice && bal.Source != SourcePaper:
			return nil, fmt.Errorf("%w: ballot %s has unknown source %q", ErrCorruptedState, id, bal.Source)
		case bal.Source == SourceDevice && s.Devices[bal.Device] == nil:
			return nil, fmt.Errorf("%w: ballot %s belongs to unknown device %q", ErrCorruptedState, id, bal.Device)
		}
		if bal.Scores == nil {
			bal.Scores = BallotScores{}
		}
		for entry, cats := range bal.Scores {
			if cats == nil {
				delete(bal.Scores, entry)
			}
		}
	}
	return &Bakeoff{contest: c, s: s}, nil
}
