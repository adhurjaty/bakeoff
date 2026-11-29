package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store holds the contest state, tells subscribers when it changes, and
// saves it to a single JSON file shortly after any change.
type Store struct {
	path    string
	bakeoff *Bakeoff

	mu    sync.Mutex
	subs  map[*subscriber]struct{}
	dirty bool

	flushMu sync.Mutex // serializes writes to the file
}

// subscriber is one open event stream.
type subscriber struct {
	device string // "" for the host
	host   bool
	notify chan struct{} // buffered (1): a pending signal means "send a fresh snapshot"
}

// OpenStore loads saved state from path for contest c, if the file exists.
//
// A file that can't be loaded is moved aside (to path.corrupt-<time>) and
// the store starts fresh, so a bad file can't stop the server from
// starting, and the original is kept for recovery.
func OpenStore(path string, c Contest) (*Store, error) {
	st := &Store{path: path, subs: map[*subscriber]struct{}{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		st.bakeoff = NewBakeoff(c)
		return st, nil
	case err != nil:
		return nil, err
	}
	b, err := LoadBakeoff(data, c)
	if err != nil {
		st.moveAside(err.Error())
		st.bakeoff = NewBakeoff(c)
		return st, nil
	}
	st.bakeoff = b
	stats := b.Stats()
	log.Printf("store: loaded %s: phase %s, %d device(s), %d submitted ballot(s)", path, b.Phase(), stats.Devices, stats.Submitted)
	return st, nil
}

func (st *Store) moveAside(reason string) {
	dest := fmt.Sprintf("%s.corrupt-%s", st.path, time.Now().UTC().Format("20060102T150405Z"))
	if err := os.Rename(st.path, dest); err != nil {
		log.Printf("store: %s, and moving it aside failed: %v", reason, err)
		return
	}
	log.Printf("store: %s; moved it to %s and started fresh", reason, dest)
}

// Bakeoff returns the contest state. After changing it, call Changed.
func (st *Store) Bakeoff() *Bakeoff {
	return st.bakeoff
}

// Changed records that the state was modified: it will be saved, and
// subscribers are told to send a fresh snapshot. If device is "", every
// subscriber is told (a phase change); otherwise only that device's
// streams and the host's (a ballot change, which moves the host's counts).
func (st *Store) Changed(device string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dirty = true
	for s := range st.subs {
		if device == "" || s.host || s.device == device {
			select {
			case s.notify <- struct{}{}:
			default: // a signal is already pending; one snapshot covers both changes
			}
		}
	}
}

// Reset archives the current state to path.reset-<time> and starts a
// fresh contest. It returns the archive's path.
func (st *Store) Reset() (string, error) {
	st.flushMu.Lock()
	defer st.flushMu.Unlock()
	old, err := st.bakeoff.Reset()
	if err != nil {
		return "", err
	}
	archive := fmt.Sprintf("%s.reset-%s", st.path, time.Now().UTC().Format("20060102T150405.000Z"))
	if err := os.WriteFile(archive, old, 0o644); err != nil {
		// The reset already happened in memory; keep the old state in the log
		// rather than lose it.
		log.Printf("store: reset, but saving the old state to %s failed: %v; old state: %s", archive, err, old)
		archive = ""
	}
	st.Changed("")
	return archive, nil
}

// Subscribe registers an event stream for a device, or for the host if
// host is true. Call the returned function to unsubscribe.
func (st *Store) Subscribe(device string, host bool) (*subscriber, func()) {
	s := &subscriber{device: device, host: host, notify: make(chan struct{}, 1)}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.subs[s] = struct{}{}
	return s, func() {
		st.mu.Lock()
		defer st.mu.Unlock()
		delete(st.subs, s)
	}
}

// Subscribers returns how many event streams are open.
func (st *Store) Subscribers() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.subs)
}

// Flush writes the state to disk if anything changed since the last write.
// The file is replaced atomically, so a crash mid-write can't corrupt it.
func (st *Store) Flush() error {
	st.flushMu.Lock()
	defer st.flushMu.Unlock()

	st.mu.Lock()
	if !st.dirty {
		st.mu.Unlock()
		return nil
	}
	st.dirty = false
	st.mu.Unlock()

	err := writeFileAtomic(st.path, st.bakeoff)
	if err != nil {
		st.mu.Lock()
		st.dirty = true // try again next time
		st.mu.Unlock()
	}
	return err
}

func writeFileAtomic(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Run saves changes every interval until ctx is cancelled. Call Flush
// once more after Run returns to save the final state.
func (st *Store) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.Flush(); err != nil {
				log.Printf("store: save failed: %v", err)
			}
		}
	}
}
