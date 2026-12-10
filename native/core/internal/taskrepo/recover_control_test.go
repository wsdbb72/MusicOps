package taskrepo

import (
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestControlRecoverRequeuesInterruptedNonWorkflowTask(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	repo := New(engine)
	now := int64(1_000_000)
	created, err := repo.Enqueue("req-create-1", Spec{
		ID:        "transcode-1",
		Lane:      "transcode",
		Command:   "transcode_audio",
		CreatedNS: now,
	}, []byte(`{"path":"a.wav"}`))
	if err != nil {
		t.Fatalf("enqueue task: %v", err)
	}
	claimed, err := repo.Claim("req-claim-1", "transcode", "worker-old", now+10)
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	token := Token{ID: claimed.Task.ID, Owner: claimed.Task.Owner, Fence: claimed.Task.Fence}
	if _, err = repo.Begin("req-begin-1", token, now+20); err != nil {
		t.Fatalf("begin task: %v", err)
	}
	interrupted, err := repo.Interrupt("req-int-1", token, now+30, "process exited")
	if err != nil {
		t.Fatalf("interrupt task: %v", err)
	}
	if interrupted.Task.State != "recovery_required" || interrupted.Task.Execution != "interrupted" {
		t.Fatalf("unexpected interrupted state: %+v", interrupted.Task)
	}

	recovered, err := repo.Control("req-recover-1", created.Task.ID, "recover", now+40)
	if err != nil {
		t.Fatalf("Control(recover) failed: %v", err)
	}
	if recovered.Task.State != "queued" || recovered.Task.Owner != "" || recovered.Task.Execution != "" {
		t.Fatalf("expected queued task after recover, got %+v", recovered.Task)
	}
}
