package workflow

import (
	"errors"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func TestRecordReleaseRejectsDifferentPayloadForSameJob(t *testing.T) {
	repo, _ := completedAlbum(t)
	recordRelease(t, repo, "album1", "record-1", 4000)

	otherPayload := []byte(`{"schema":1,"root_id":"album1","track":2}`)
	_, err := repo.RecordRelease(RecordReleaseInput{
		JobID:     "album1",
		RequestID: "record-different-payload",
		Evidence:  EvidenceInput{ID: "pub-record-different-payload", Kind: "catalog", Source: "controlled-audio", SubjectID: "album1", TracklistVerified: true, Payload: otherPayload},
		Payload:   otherPayload,
		NowNS:     4100,
	})
	if !errors.Is(err, taskrepo.ErrRequestConflict) {
		t.Fatalf("expected ErrRequestConflict when second RecordRelease has different payload, got %v", err)
	}
}
