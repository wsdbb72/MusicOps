package app

import (
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
)

func TestTrackRequestRetrySharesRoot(t *testing.T) {
	a := newApp(t)
	tok := issuePersonalToken(t, a, "u_test", "tester", []string{listening.ScopeTrackRequestsRead, listening.ScopeTrackRequestsWrite})
	url := "/v1/open/track-requests"
	var ids []string
	var old string
	for _, id := range []string{"a", "b"} {
		r := openTrackCall(t, a, "POST", url, tok, nil, map[string]any{"origin": "playlist_import", "items": []map[string]any{{"client_item_id": id, "artist": "Demo", "title": "Demo Song"}}})
		item := decodeBody(t, r)["items"].([]any)[0].(map[string]any)
		job := item["job_id"].(string)
		if old != "" && job != old {
			t.Fatal("not reused")
		}
		old = job
		ids = append(ids, item["request_id"].(string))
	}
	st := a.trackRequestsStore()
	st.mu.Lock()
	doc, err := st.loadLocked()
	if err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	for _, id := range ids {
		rec := doc.Requests[id]
		rec.Status = trackStatusFailed
		rec.Retryable = true
		rec.ErrorCode = "JOB_FAILED"
	}
	err = st.saveLocked(doc)
	st.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var shared string
	for _, id := range ids {
		r := openTrackCall(t, a, "POST", url+"/"+id+"/retry", tok, nil, nil)
		if r.Code != 202 {
			t.Fatal(r.Body.String())
		}
		body := decodeBody(t, r)
		job := body["job_id"].(string)
		if job == old || (shared != "" && (shared != job || body["reused"] != true)) {
			t.Fatalf("unexpected retry: %v", body)
		}
		shared = job
	}
	jobs, err := a.flows.List(nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	roots := 0
	for _, job := range jobs.Jobs {
		if strings.HasPrefix(job.ID, "trjob-") && job.ID != old {
			roots++
		}
	}
	if roots != 1 {
		t.Fatalf("got %d retry roots", roots)
	}
	for _, id := range ids {
		r := openTrackCall(t, a, "GET", url+"/"+id, tok, nil, nil)
		if r.Code != 200 || decodeBody(t, r)["job_id"] != shared {
			t.Fatal(r.Body.String())
		}
	}
}

func TestTrackRequestBatchLoadsArchiveOnce(t *testing.T) {
	a := newApp(t)
	loads := 0
	archive := newTrackArchiveIndex(func() ([]audiorelease.Entry, error) { loads++; return nil, nil })
	if loads != 0 {
		t.Fatal("eager load")
	}
	for i := 0; i < trackRequestMaxBatchSize; i++ {
		if found, err := a.isTrackAlreadyInLibrary(t.Context(), archive, "Demo", "Album", "Missing", 0, true); found || err != nil {
			t.Fatal(found, err)
		}
	}
	if loads != 1 {
		t.Fatalf("loaded archive %d times", loads)
	}
}

func TestTrackRequestPendingStartIsReusable(t *testing.T) {
	a := newApp(t)
	now := a.now()
	pending := &trackRequestRecord{Fingerprint: "song", JobID: "trjob-pending", PendingStart: true, Status: trackStatusQueued, ExpiresAt: now.Add(time.Hour)}
	doc := trackRequestStoreFile{Requests: map[string]*trackRequestRecord{"a": pending}}
	if got := a.inFlightTracksLocked(doc, now, "song")["song"]; got != pending {
		t.Fatal("pending attempt missing from deduplication index")
	}
}
