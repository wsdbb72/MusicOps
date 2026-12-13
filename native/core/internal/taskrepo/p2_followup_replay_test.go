package taskrepo

import (
	"encoding/json"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestCreateFollowupReplaysWithDifferentCreatedNS(t *testing.T) {
	engine, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	repo := New(engine)
	spec1 := Spec{ID: "job-1-publishing", Command: "publish", Lane: "publish", Priority: 100, CreatedNS: 1000}
	payload := []byte(`{"track":"1"}`)
	domain := func(v *dataengine.View, _, _ *Task, _ []Task) ([]dataengine.Condition, []dataengine.Mutation, json.RawMessage, error) {
		return nil, nil, json.RawMessage(`{"ok":true}`), nil
	}

	res1, err := repo.CreateFollowup("record-audio-1", spec1, payload, "job-1", nil, domain)
	if err != nil {
		t.Fatalf("first CreateFollowup failed: %v", err)
	}
	if res1.Replayed {
		t.Fatalf("expected first call not to be replayed")
	}

	// Retry with the same requestID and semantics, but a newer CreatedNS.
	spec2 := spec1
	spec2.CreatedNS = 2000
	res2, err := repo.CreateFollowup("record-audio-1", spec2, payload, "job-1", nil, domain)
	if err != nil {
		t.Fatalf("retried CreateFollowup failed: %v", err)
	}
	if !res2.Replayed {
		t.Fatalf("expected retried call to be replayed")
	}
}
