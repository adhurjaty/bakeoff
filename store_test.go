package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pending(s *subscriber) bool {
	select {
	case <-s.notify:
		return true
	default:
		return false
	}
}

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	st, err := OpenStore(path, testContest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Bakeoff().Phase() != PhaseNotOpen {
		t.Fatal("fresh store should not be open")
	}
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("Flush with no changes should not write")
	}

	b := st.Bakeoff()
	dev := newID()
	b.Step(ActionOpen, PhaseNotOpen)
	fill(t, b, dev, allFours)
	b.Submit(dev)
	st.Changed("")
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}

	st2, err := OpenStore(path, testContest)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Bakeoff().Phase() != PhaseOpen || st2.Bakeoff().Stats().Submitted != 1 {
		t.Errorf("after reopen: phase %s, stats %+v", st2.Bakeoff().Phase(), st2.Bakeoff().Stats())
	}
	if leftovers, _ := filepath.Glob(path + ".tmp-*"); len(leftovers) > 0 {
		t.Errorf("temp files left: %v", leftovers)
	}
}

func TestStoreMovesCorruptFileAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	os.WriteFile(path, []byte(`{"phase": "nonsense"}`), 0o644)
	st, err := OpenStore(path, testContest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Bakeoff().Phase() != PhaseNotOpen {
		t.Error("should start fresh")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "state.json.corrupt-*"))
	if len(matches) != 1 {
		t.Fatalf("corrupt copies: %v", matches)
	}
	if data, _ := os.ReadFile(matches[0]); !strings.Contains(string(data), "nonsense") {
		t.Error("the original file should be kept for recovery")
	}
}

func TestChangedNotifiesTheRightStreams(t *testing.T) {
	st, _ := OpenStore(filepath.Join(t.TempDir(), "state.json"), testContest)
	a, b := newID(), newID()
	subA, unsubA := st.Subscribe(a, false)
	subA2, _ := st.Subscribe(a, false) // same phone, second tab
	subB, _ := st.Subscribe(b, false)
	host, _ := st.Subscribe("", true)
	if st.Subscribers() != 4 {
		t.Fatalf("subscribers = %d", st.Subscribers())
	}

	// A ballot change reaches that device and the host only.
	st.Changed(a)
	if !pending(subA) || !pending(subA2) || !pending(host) || pending(subB) {
		t.Error("device change reached the wrong streams")
	}
	// A phase change reaches everyone.
	st.Changed("")
	if !pending(subA) || !pending(subB) || !pending(host) {
		t.Error("phase change missed a stream")
	}
	// Bursts merge into one pending signal.
	st.Changed("")
	st.Changed("")
	if !pending(subB) || pending(subB) {
		t.Error("signals should merge")
	}

	unsubA()
	if st.Subscribers() != 3 {
		t.Errorf("subscribers after unsubscribe = %d", st.Subscribers())
	}
}

func TestStoreRunSavesAndFlushRetries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	st, _ := OpenStore(path, testContest)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { st.Run(ctx, 10*time.Millisecond); close(done) }()

	st.Bakeoff().Step(ActionOpen, PhaseNotOpen)
	st.Changed("")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), `"open"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not save the change")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	// A failed write leaves the state dirty, so the next Flush tries again.
	st.path = filepath.Join(dir, "missing-dir", "state.json")
	st.Changed("")
	if err := st.Flush(); err == nil {
		t.Fatal("expected a write error")
	}
	st.path = path
	st.Bakeoff().Step(ActionClose, PhaseOpen)
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"closed"`) {
		t.Error("retry did not save")
	}
}
