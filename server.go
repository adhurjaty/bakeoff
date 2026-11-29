package main

import (
	"crypto/subtle"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

const maxRequestBytes = 4 << 10

// Server is the HTTP API.
type Server struct {
	store      *Store
	hostPin    string
	contestDir string // where uploaded contests are kept

	photosMu sync.RWMutex
	photos   fs.FS // the running contest's folder

	// Heartbeat is how often an idle event stream sends a ping, so the page
	// can tell a live connection from a dead one.
	Heartbeat time.Duration
	// Coalesce is how long an event stream waits after a change before
	// sending, so a burst of changes becomes one update.
	Coalesce time.Duration
	// FailDelay slows down wrong host PIN attempts.
	FailDelay time.Duration
}

func NewServer(store *Store, hostPin string, photos fs.FS, contestDir string) *Server {
	return &Server{
		store:      store,
		hostPin:    hostPin,
		photos:     photos,
		contestDir: contestDir,
		Heartbeat:  15 * time.Second,
		Coalesce:   100 * time.Millisecond,
		FailDelay:  time.Second,
	}
}

// Register adds the API routes to mux. Every route except the host ones
// identifies the voter by the device cookie, so mux must be wrapped in
// withDevice.
//
//	GET  /api/state              voter  this device's snapshot
//	GET  /api/events             voter  SSE stream of this device's snapshots
//	PUT  /api/scores             voter  {"entry", "category", "value"}; "" clears
//	POST /api/submit             voter  submit this device's ballot
//	GET  /photos/{name}          any    an entry's photo
//	GET  /qr.svg                 any    QR code of the voter page's address
//	POST /api/host/check         host   check the host PIN
//	GET  /api/host/state         host   host snapshot
//	GET  /api/host/events        any    SSE stream of host snapshots (nothing secret)
//	POST /api/host/step          host   {"action", "from"}
//	GET  /api/host/results.csv   host   scoreboard, after the reveal
//	POST /api/host/reset         host   {"confirm": "reset"}: archive everything and start fresh
//	GET  /api/host/contest       host   the running contest, with teams
//	PUT  /api/host/contest       host   upload a contest (multipart: entries.json + photos); ?dry_run=1 only checks
//	GET  /api/host/backup        host   the saved state, as a download
//
// Host routes need the X-Host-Pin header.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/events", s.handleVoterEvents)
	mux.HandleFunc("PUT /api/scores", s.handleScore)
	mux.HandleFunc("POST /api/submit", s.handleSubmit)
	mux.HandleFunc("GET /photos/{name}", s.handlePhoto)
	mux.HandleFunc("GET /qr.svg", s.handleQR)

	mux.HandleFunc("POST /api/host/check", s.host(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/host/state", s.host(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.store.Bakeoff().HostSnapshot())
	}))
	mux.HandleFunc("GET /api/host/events", s.handleHostEvents)
	mux.HandleFunc("POST /api/host/step", s.host(s.handleStep))
	mux.HandleFunc("GET /api/host/results.csv", s.host(s.handleCSV))
	mux.HandleFunc("POST /api/host/reset", s.host(s.handleReset))
	mux.HandleFunc("GET /api/host/contest", s.host(s.handleGetContest))
	mux.HandleFunc("PUT /api/host/contest", s.host(s.handleUploadContest))
	mux.HandleFunc("GET /api/host/backup", s.host(s.handleBackup))
}

// host rejects requests without the right X-Host-Pin. If no PIN is
// configured, host routes are disabled rather than left open.
func (s *Server) host(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.hostPin == "" {
			writeError(w, http.StatusServiceUnavailable, "host controls are disabled because HOST_PIN is not set")
			return
		}
		pin := r.Header.Get("X-Host-Pin")
		if subtle.ConstantTimeCompare([]byte(pin), []byte(s.hostPin)) != 1 {
			time.Sleep(s.FailDelay)
			writeError(w, http.StatusUnauthorized, "wrong host PIN")
			return
		}
		h(w, r)
	}
}

// visit records the device and, if it's new, updates the host's count.
func (s *Server) visit(device string) {
	if isNew, _ := s.store.Bakeoff().Visit(device); isNew {
		s.store.Changed(device)
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	device := DeviceID(r)
	s.visit(device)
	writeJSON(w, http.StatusOK, s.store.Bakeoff().VoterSnapshot(device))
}

type scoreRequest struct {
	Entry    string  `json:"entry"`
	Category string  `json:"category"`
	Value    *string `json:"value"` // a string, so the exact digits arrive; never a JSON number
}

// ScoreResponse tells the page what was saved.
type ScoreResponse struct {
	Value     string `json:"value"` // canonical form, or "" if cleared
	Submitted bool   `json:"submitted"`
	Missing   []Slot `json:"missing"`
}

func (s *Server) handleScore(w http.ResponseWriter, r *http.Request) {
	var req scoreRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Value == nil {
		writeError(w, http.StatusBadRequest, `"value" is required: a string, or "" to clear the score`)
		return
	}
	device := DeviceID(r)
	b := s.store.Bakeoff()
	changed, err := b.SetScore(device, req.Entry, req.Category, *req.Value)
	if err != nil {
		writeBakeoffError(w, err)
		return
	}
	if changed {
		s.store.Changed(device)
	}
	resp := ScoreResponse{Missing: BallotScores{}.Missing(b.Contest())}
	if bal, ok := b.Ballot(device); ok {
		resp.Value = bal.Scores[req.Entry][req.Category].String()
		resp.Submitted = bal.Submitted
		resp.Missing = bal.Scores.Missing(b.Contest())
	}
	if resp.Missing == nil {
		resp.Missing = []Slot{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	device := DeviceID(r)
	b := s.store.Bakeoff()
	before, _ := b.Ballot(device)
	if err := b.Submit(device); err != nil {
		writeBakeoffError(w, err)
		return
	}
	if !before.Submitted {
		s.store.Changed(device)
	}
	writeJSON(w, http.StatusOK, b.VoterSnapshot(device))
}

type stepRequest struct {
	Action string `json:"action"`
	From   Phase  `json:"from"`
}

func (s *Server) handleStep(w http.ResponseWriter, r *http.Request) {
	var req stepRequest
	if !decodeBody(w, r, &req) {
		return
	}
	b := s.store.Bakeoff()
	if err := b.Step(req.Action, req.From); err != nil {
		writeBakeoffError(w, err)
		return
	}
	s.store.Changed("")
	snap := b.HostSnapshot()
	log.Printf("host %s: now %s (%d submitted, %d still scoring)", req.Action, snap.Phase, snap.Stats.Submitted, snap.Stats.InProgress)
	writeJSON(w, http.StatusOK, snap)
}

type resetRequest struct {
	Confirm string `json:"confirm"`
}

// handleReset starts a fresh contest, keeping a copy of the old state. It
// is for clearing out a rehearsal or load test; the host page has no
// button for it.
func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	var req resetRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Confirm != "reset" {
		writeError(w, http.StatusBadRequest, `send {"confirm": "reset"} to discard every ballot and start fresh`)
		return
	}
	archive, err := s.store.Reset()
	if err != nil {
		writeBakeoffError(w, err)
		return
	}
	log.Printf("host reset the contest; old state saved to %s", archive)
	writeJSON(w, http.StatusOK, map[string]any{"archive": filepath.Base(archive), "state": s.store.Bakeoff().HostSnapshot()})
}

func (s *Server) handleCSV(w http.ResponseWriter, r *http.Request) {
	rev, ok := s.store.Bakeoff().Revealed()
	if !ok {
		writeError(w, http.StatusConflict, "results aren't revealed yet")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="bakeoff-results.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	header := []string{"rank", "bake", "team"}
	for _, c := range Categories {
		header = append(header, c.Label)
	}
	cw.Write(append(header, "total", "ballots"))
	for i, row := range rev.Results.Scoreboard {
		e, _ := rev.Contest.Entry(row.Entry)
		rec := []string{strconv.Itoa(rev.Results.Overall.Standings[i].Rank), e.Name, e.Team}
		for _, c := range Categories {
			rec = append(rec, row.ByCategory[c.ID])
		}
		cw.Write(append(rec, row.Total, strconv.Itoa(rev.Results.Ballots)))
	}
	cw.Flush()
}

// handlePhoto serves only the photos the contest names, so nothing else in
// the contest folder (such as entries.json, which has the teams) can be
// fetched.
func (s *Server) handlePhoto(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !slices.ContainsFunc(s.store.Bakeoff().Contest().Entries, func(e Entry) bool { return e.Photo == name }) {
		writeError(w, http.StatusNotFound, "photo not found")
		return
	}
	// SVG can carry scripts; this stops them running if a photo is opened directly.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=300")
	s.photosMu.RLock()
	photos := s.photos
	s.photosMu.RUnlock()
	http.ServeFileFS(w, r, photos, name)
}

func (s *Server) handleVoterEvents(w http.ResponseWriter, r *http.Request) {
	device := DeviceID(r)
	s.visit(device)
	b := s.store.Bakeoff()
	sub, unsubscribe := s.store.Subscribe(device, false)
	defer unsubscribe()
	s.stream(w, r, sub, func() any { return b.VoterSnapshot(device) })
}

func (s *Server) handleHostEvents(w http.ResponseWriter, r *http.Request) {
	b := s.store.Bakeoff()
	sub, unsubscribe := s.store.Subscribe("", true)
	defer unsubscribe()
	s.stream(w, r, sub, func() any { return b.HostSnapshot() })
}

// stream sends a snapshot now and after every change signalled on sub,
// until the client goes away. The caller must subscribe before calling, so
// no change between subscribing and the first snapshot is missed.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, sub *subscriber, snapshot func() any) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	// no-transform stops proxies from compressing the stream: Coolify's
	// Caddy gzips responses for browsers that accept it, and a gzip encoder
	// holds events back until its buffer fills, so phones would never see
	// updates.
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)

	send := func() error {
		data, err := json.Marshal(snapshot())
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		return rc.Flush()
	}

	// Tell the browser to retry quickly after a dropped connection.
	if _, err := io.WriteString(w, "retry: 2000\n\n"); err != nil {
		return
	}
	if err := send(); err != nil {
		return
	}

	heartbeat := time.NewTicker(s.Heartbeat)
	defer heartbeat.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.notify:
			if s.Coalesce > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(s.Coalesce):
				}
				// Drop a signal that arrived while waiting; this send covers it.
				select {
				case <-sub.notify:
				default:
				}
			}
			if err := send(); err != nil {
				return
			}
		case <-heartbeat.C:
			// A named event (not a comment) so the page can see it and
			// detect a connection that has silently died.
			if _, err := io.WriteString(w, "event: ping\ndata: {}\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// requireJSON insists on a JSON content type for requests that change
// state. Browsers can't send that cross-site without a CORS preflight,
// which this server never approves, so another site can't make a voter's
// browser change their ballot.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send Content-Type: application/json")
		return false
	}
	return true
}

// decodeBody reads a small JSON request body strictly: unknown fields and
// trailing data are rejected.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if !requireJSON(w, r) {
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "invalid request body: unexpected data after JSON")
		return false
	}
	return true
}

func writeBakeoffError(w http.ResponseWriter, err error) {
	var se *ScoreError
	var ie *IncompleteError
	switch {
	case errors.As(err, &se):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error": se.Error(), "entry": se.Slot.Entry, "category": se.Slot.Category,
		})
	case errors.As(err, &ie):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error": fmt.Sprintf("%d score(s) still missing", len(ie.Missing)), "missing": ie.Missing,
		})
	case errors.Is(err, ErrVotingNotOpen), errors.Is(err, ErrStale), errors.Is(err, ErrBadTransition):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrInvalidDevice), errors.Is(err, ErrUnknownEntry),
		errors.Is(err, ErrUnknownCategory), errors.Is(err, ErrUnknownAction):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("unexpected error: %v", err)
		writeError(w, http.StatusInternalServerError, "something went wrong")
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}
