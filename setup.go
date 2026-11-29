package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Contest setup for the host, used by cmd/bakeoffctl: see the running
// contest, upload a new one without a restart, and download a backup.

const maxUploadBytes = 12*maxPhotoBytes + 1<<20

// ContestInfo describes the running contest for the host, teams included.
type ContestInfo struct {
	Title   string      `json:"title"`
	Sample  bool        `json:"sample"`
	Entries []EntryInfo `json:"entries"`
}

type EntryInfo struct {
	Entry
	PhotoBytes int64 `json:"photoBytes"`
}

func contestInfo(c Contest, photos fs.FS, sample bool) ContestInfo {
	info := ContestInfo{Title: c.Title, Sample: sample}
	for _, e := range c.Entries {
		ei := EntryInfo{Entry: e}
		if st, err := fs.Stat(photos, e.Photo); err == nil {
			ei.PhotoBytes = st.Size()
		}
		info.Entries = append(info.Entries, ei)
	}
	return info
}

func (s *Server) handleGetContest(w http.ResponseWriter, r *http.Request) {
	b := s.store.Bakeoff()
	s.photosMu.RLock()
	photos := s.photos
	s.photosMu.RUnlock()
	writeJSON(w, http.StatusOK, contestInfo(b.Contest(), photos, b.Sample()))
}

// handleUploadContest replaces the contest with an uploaded one: a
// multipart form with an "entries" file (entries.json) and one "photo"
// file per photo, named as entries.json names them. Everything is checked
// before anything changes; problems come back as 422 with the full list.
// With ?dry_run=1 it only checks.
//
// The new folder replaces CONTEST_DIR, and the old one is kept beside it as
// <dir>.old-<time>. Replacing is only allowed before voting opens and
// before anyone has entered a score.
func (s *Server) handleUploadContest(w http.ResponseWriter, r *http.Request) {
	dryRun := r.URL.Query().Get("dry_run") == "1"
	b := s.store.Bakeoff()
	if !dryRun {
		if err := b.CanReplaceContest(); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("upload is larger than %d MB", maxUploadBytes>>20))
			return
		}
		writeError(w, http.StatusBadRequest, "send a multipart form with an \"entries\" file and \"photo\" files: "+err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	entries := r.MultipartForm.File["entries"]
	if len(entries) != 1 {
		writeError(w, http.StatusBadRequest, `send exactly one "entries" file (entries.json)`)
		return
	}

	// Stage the upload in a new folder next to the contest folder, so the
	// final swap is a rename on the same disk.
	parent := filepath.Dir(s.contestDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		writeBakeoffError(w, err)
		return
	}
	staging, err := os.MkdirTemp(parent, ".contest-upload-")
	if err != nil {
		writeBakeoffError(w, err)
		return
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(staging)
		}
	}()

	var problems []string
	if err := saveUpload(entries[0], filepath.Join(staging, entriesFile)); err != nil {
		writeBakeoffError(w, err)
		return
	}
	for _, fh := range r.MultipartForm.File["photo"] {
		name := filepath.Base(fh.Filename)
		if name == entriesFile || !photoNamePattern.MatchString(name) {
			problems = append(problems, fmt.Sprintf("photo %q: not a plain file name", fh.Filename))
			continue
		}
		if err := saveUpload(fh, filepath.Join(staging, name)); err != nil {
			writeBakeoffError(w, err)
			return
		}
	}
	c, err := LoadContest(os.DirFS(staging))
	var verr *ValidationError
	if errors.As(err, &verr) {
		problems = append(problems, verr.Problems...)
	} else if err != nil {
		writeBakeoffError(w, err)
		return
	}
	if len(problems) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "the contest has problems", "problems": problems})
		return
	}
	info := contestInfo(c, os.DirFS(staging), false)
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{"dryRun": true, "contest": info})
		return
	}

	// Swap the folders, then the contest in memory; undo the swap if the
	// contest got locked in the meantime (someone entered a score).
	old := ""
	if _, err := os.Stat(s.contestDir); err == nil {
		old = fmt.Sprintf("%s.old-%s", s.contestDir, time.Now().UTC().Format("20060102T150405Z"))
		if err := os.Rename(s.contestDir, old); err != nil {
			writeBakeoffError(w, err)
			return
		}
	}
	if err := os.Rename(staging, s.contestDir); err != nil {
		if old != "" {
			os.Rename(old, s.contestDir)
		}
		writeBakeoffError(w, err)
		return
	}
	keep = true
	if err := b.ReplaceContest(c); err != nil {
		os.Rename(s.contestDir, staging)
		if old != "" {
			os.Rename(old, s.contestDir)
		}
		os.RemoveAll(staging)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.photosMu.Lock()
	s.photos = os.DirFS(s.contestDir)
	s.photosMu.Unlock()
	s.store.Changed("")
	log.Printf("host uploaded contest %q with %d entries; previous folder kept as %s", c.Title, len(c.Entries), old)
	resp := map[string]any{"contest": info}
	if old != "" {
		resp["previous"] = filepath.Base(old)
	}
	writeJSON(w, http.StatusOK, resp)
}

func saveUpload(fh *multipart.FileHeader, dest string) error {
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}

// handleBackup sends the whole saved state as a download.
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	data, err := json.Marshal(s.store.Bakeoff())
	if err != nil {
		writeBakeoffError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="bakeoff-state-%s.json"`, time.Now().UTC().Format("20060102T150405Z")))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}
