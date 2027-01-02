package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
)

func TestArtistFolderSidecarConflictKeepsOriginals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"dual", map[string]string{"one.lrc": "standard", "one.flac.lrc": "legacy"}},
		{"existing", map[string]string{"one.flac.lrc": "legacy", "two.lrc": "existing"}},
		{"target legacy", map[string]string{"one.lrc": "standard", "two.flac.lrc": "existing"}},
		{"audio move fails", map[string]string{"one.lrc": "standard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if tc.name != "audio move fails" {
				tc.files["one.flac"] = "audio"
			}
			for name, body := range tc.files {
				if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			a := newApp(t)
			moved, why := a.relocateOne(artistFolderPlan{LooseFile: true, From: filepath.Join(d, "one.flac"), To: filepath.Join(d, "two.flac")}, relocationIndex{})
			if moved != "" || why == "" {
				t.Fatal(moved, why)
			}
			files, err := os.ReadDir(d)
			if err != nil || len(files) != len(tc.files) {
				t.Fatal(files, err)
			}
			for name, body := range tc.files {
				data, err := os.ReadFile(filepath.Join(d, name))
				if err != nil || string(data) != body {
					t.Fatal(name, err)
				}
			}
		})
	}
}

func TestWAVReceiptFailureKeepsSource(t *testing.T) {
	a := newApp(t)
	src := filepath.Join(a.Dir, "one.wav")
	dest := filepath.Join(a.Dir, "recycle", "wav", "one.wav")
	if e := os.WriteFile(src, []byte("fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(dest+".json", 0700); e != nil {
		t.Fatal(e)
	}
	result := a.finishWAV(src, "out.flac", "recycle")
	_, err := os.Stat(src)
	_, de := os.Stat(dest)
	if result != "keep" || err != nil || !os.IsNotExist(de) {
		t.Error("reported keep but source moved, no receipt")
	}
}

func runTrackRequestSaveFailureReplay(t *testing.T, setFailure func(store *trackRequestStore, fail bool)) {
	t.Helper()
	a := newApp(t)
	tok := issuePersonalToken(t, a, "u_test", "tester", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})
	s := a.trackRequestsStore()
	s.path = filepath.Join(a.Dir, "requests.json")
	setFailure(s, true)
	submit := func() int {
		return openTrackCall(t, a, "POST", "/v1/open/track-requests", tok, map[string]string{"Idempotency-Key": "review-one"}, map[string]any{"origin": "playlist_import", "items": []map[string]any{{"client_item_id": "1", "title": "Demo Track", "artist": "Demo Artist"}}}).Code
	}
	for _, want := range []int{500, 500, 202, 200} {
		if want == 202 {
			setFailure(s, false)
		}
		if got := submit(); got != want {
			t.Fatalf("got %d want %d", got, want)
		}
		p, err := a.flows.List(nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		roots := 0
		for _, job := range p.Jobs {
			if strings.HasPrefix(job.ID, "trjob-") {
				roots++
			}
		}
		if (want == 500 && len(p.Jobs) != 0) || (want != 500 && roots != 1) {
			t.Fatalf("HTTP %d: roots=%d jobs=%d", want, roots, len(p.Jobs))
		}
	}
	doc, err := s.loadLocked()
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range doc.Requests {
		rec.Status = trackStatusFailed
		rec.Retryable = true
		s.mu.Lock()
		err := s.saveLocked(doc)
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		setFailure(s, true)
		retry := func() int {
			return openTrackCall(t, a, "POST", "/v1/open/track-requests/"+rec.RequestID+"/retry", tok, nil, nil).Code
		}
		if code := retry(); code != 500 {
			t.Fatal(code)
		}
		id := trackAttemptID(rec, 1)
		if job, err := a.flows.Job(id); err != nil || job != nil {
			t.Fatal(job, err)
		}
		setFailure(s, false)
		if code := retry(); code != 202 {
			t.Fatal(code)
		}
		loaded, err := s.loadLocked()
		if err != nil {
			t.Fatal(err)
		}
		got := loaded.Requests[rec.RequestID]
		if got.RetryCount != 1 || got.JobID != id {
			t.Fatal(got)
		}
		if job, err := a.flows.Job(id); err != nil || job == nil {
			t.Fatal(job, err)
		}
	}
}

func TestTrackRequestReadOnlyStoreAndReplay(t *testing.T) {
	t.Run("injected save failure", func(t *testing.T) {
		runTrackRequestSaveFailureReplay(t, func(s *trackRequestStore, fail bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if fail {
				s.saveFail = func() error { return os.ErrPermission }
			} else {
				s.saveFail = nil
			}
		})
	})
	if runtime.GOOS == "windows" {
		t.Run("windows readonly file", func(t *testing.T) {
			runTrackRequestSaveFailureReplay(t, func(s *trackRequestStore, fail bool) {
				if fail {
					// A read-only store can only block replacement once it exists;
					// seed a valid empty store before applying the read-only bit.
					if _, err := os.Stat(s.path); os.IsNotExist(err) {
						if err := os.WriteFile(s.path, []byte("{}\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				mode := os.FileMode(0600)
				if fail {
					mode = 0400
				}
				if err := os.Chmod(s.path, mode); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestTrackStartRecoveryBeforeAndAfterStart(t *testing.T) {
	a := newApp(t)
	store := a.trackRequestsStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	doc, err := store.loadLocked()
	if err != nil {
		t.Fatal(err)
	}
	rec := &trackRequestRecord{RequestID: "trq_test", BatchID: "trb_test", Title: "Demo", Artist: "Artist", Origin: "now_playing", Status: trackStatusQueued, RetryCount: 1, ExpiresAt: a.now().Add(time.Hour)}
	rec.JobID = trackAttemptID(rec, 1)
	doc.Requests[rec.RequestID] = rec
	for i := 0; i < 2; i++ {
		rec.PendingStart = true
		if err := store.saveLocked(doc); err != nil {
			t.Fatal(err)
		}
		if err := a.dispatchTrackStartsLocked(store, doc); err != nil {
			t.Fatal(err)
		}
		loaded, err := store.loadLocked()
		if err != nil {
			t.Fatal(err)
		}
		got := loaded.Requests[rec.RequestID]
		if got.PendingStart || got.RetryCount != 1 || got.JobID != rec.JobID {
			t.Fatal(got)
		}
		job, err := a.flows.Job(rec.JobID)
		if err != nil || job == nil {
			t.Fatal(job, err)
		}
	}
}

func TestWAVRecycleOrphanReceiptRecovered(t *testing.T) {
	a := newApp(t)
	src := filepath.Join(a.Dir, "one.wav")
	dest := filepath.Join(a.Dir, "recycle", "wav", "one.wav")
	if err := os.WriteFile(src, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"original": src, "output": "out.flac", "recycled": dest})
	if err := os.WriteFile(dest+".json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	result := a.finishWAV(src, "out.flac", "recycle")
	if result != "recycle" {
		t.Fatalf("result=%s", result)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var receipt map[string]string
	data, err := os.ReadFile(dest + ".json")
	if err != nil || json.Unmarshal(data, &receipt) != nil || receipt["recycled"] != dest {
		t.Fatal(string(data), err)
	}
}

func TestWAVRecycleExistingTargetPicksTimestampedName(t *testing.T) {
	a := newApp(t)
	src := filepath.Join(a.Dir, "one.wav")
	dest := filepath.Join(a.Dir, "recycle", "wav", "one.wav")
	if err := os.WriteFile(src, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+".json", []byte(`{"recycled":"`+dest+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if result := a.finishWAV(src, "out.flac", "recycle"); result != "recycle" {
		t.Fatalf("result=%s", result)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "old" {
		t.Fatal(string(data), err)
	}
	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, e := range entries {
		if e.Name() != "one.wav" && strings.HasPrefix(e.Name(), "one-") && strings.HasSuffix(e.Name(), ".wav") {
			moved++
		}
	}
	if moved != 1 {
		t.Fatal(moved)
	}
}

func TestExpiredPendingStartIsCleared(t *testing.T) {
	a := newApp(t)
	store := a.trackRequestsStore()
	store.mu.Lock()
	defer store.mu.Unlock()
	doc, err := store.loadLocked()
	if err != nil {
		t.Fatal(err)
	}
	rec := &trackRequestRecord{RequestID: "trq_expired", BatchID: "trb_expired", Title: "Demo", Artist: "Artist", Origin: "now_playing", Status: trackStatusQueued, PendingStart: true, ExpiresAt: a.now().Add(-time.Minute)}
	rec.JobID = trackAttemptID(rec, 1)
	doc.Requests[rec.RequestID] = rec
	if err := store.saveLocked(doc); err != nil {
		t.Fatal(err)
	}
	if err := a.dispatchTrackStartsLocked(store, doc); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.loadLocked()
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Requests[rec.RequestID]
	if got == nil || got.PendingStart {
		t.Fatal(got)
	}
	if job, err := a.flows.Job(rec.JobID); err != nil || job != nil {
		t.Fatal(job, err)
	}
}

func TestTrackRequestMovedArchive(t *testing.T) {
	a := newApp(t)
	e := releaseTaggedFLAC(t, a, "track-moved", "Demo", "Album", "First", 1)
	path := a.entryFilePath(e)
	check := func(want bool) {
		t.Helper()
		got, err := a.isTrackAlreadyInLibrary(t.Context(), a.trackArchiveIndex(), "Demo", "Album", "First", 0, true)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	check(true)
	if err := os.Rename(path, path+".absent"); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.Rename(path+".absent", path); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestArtistFolderRollbackRestoresRecords(t *testing.T) {
	a := newApp(t)
	first := releaseTaggedFLAC(t, a, "rev-a", "Demo", "Album", "First", 1)
	second := releaseTaggedFLAC(t, a, "rev-b", "Demo", "Album", "Second", 2)
	old := a.entryFilePath(first)
	other := a.entryFilePath(second)
	if filepath.Dir(old) != filepath.Dir(other) {
		t.Fatal("fixture dirs")
	}
	idx := buildRelocationIndex(a, []audiorelease.Entry{first, second})
	if e := os.WriteFile(other, []byte("changed"), 0600); e != nil {
		t.Fatal(e)
	}
	_, why := a.relocateOne(artistFolderPlan{From: filepath.Dir(old), To: filepath.Join(a.Dir, "library-audio", "Moved"), File: old}, idx)
	if !strings.Contains(why, "已移回原位置") {
		t.Fatal(why)
	}
	if _, e := os.Stat(old); e != nil {
		t.Fatal(e)
	}
	list, e := audiorelease.List(a.engine)
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range list {
		if r.RequestID == first.RequestID {
			if a.entryFilePath(r) != old || !r.FilePresent || !r.PresenceUnchanged() {
				t.Fatal(r)
			}
			path, found, err := audiorelease.PathFor(a.engine, r.RequestID)
			if err != nil || !found || path != old {
				t.Fatal(path, found, err)
			}
			if _, err := os.Stat(filepath.Join(a.Dir, "library-audio", "Moved")); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("first library entry missing")
}
