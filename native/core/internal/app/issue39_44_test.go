package app

import (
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

func TestTrackRequestReadOnlyStoreAndReplay(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows read-only replacement semantics")
	}
	a := newApp(t)
	tok := issuePersonalToken(t, a, "u_test", "tester", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})
	s := a.trackRequestsStore()
	s.path = filepath.Join(a.Dir, "requests.json")
	if e := os.WriteFile(s.path, []byte("{}"), 0400); e != nil {
		t.Fatal(e)
	}
	defer os.Chmod(s.path, 0600)
	submit := func() int {
		return openTrackCall(t, a, "POST", "/v1/open/track-requests", tok, map[string]string{"Idempotency-Key": "review-one"}, map[string]any{"origin": "playlist_import", "items": []map[string]any{{"client_item_id": "1", "title": "Demo Track", "artist": "Demo Artist"}}}).Code
	}
	for _, want := range []int{500, 500, 202, 200} {
		if want == 202 {
			if err := os.Chmod(s.path, 0600); err != nil {
				t.Fatal(err)
			}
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
		if err := s.saveLocked(doc); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(s.path, 0400); err != nil {
			t.Fatal(err)
		}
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
		if err := os.Chmod(s.path, 0600); err != nil {
			t.Fatal(err)
		}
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

func TestTrackRequestMovedArchive(t *testing.T) {
	a := newApp(t)
	e := releaseTaggedFLAC(t, a, "track-moved", "Demo", "Album", "First", 1)
	path := a.entryFilePath(e)
	check := func(want bool) {
		t.Helper()
		got, err := a.isTrackAlreadyInLibrary(t.Context(), "Demo", "Album", "First", 0, true)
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
