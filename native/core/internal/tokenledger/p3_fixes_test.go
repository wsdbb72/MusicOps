package tokenledger

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestReadAllowedSelfHealsCorruptHold(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ledger := New(engine)
	if _, err := engine.CompareAndSwap(nil, []dataengine.Mutation{{
		Key:   limitKey("dicmusic"),
		Value: []byte("{corrupt-json"),
	}}); err != nil {
		t.Fatal(err)
	}
	allowed, class, until := ledger.ReadAllowed("dicmusic", time.Now())
	if !allowed || class != "" || until != 0 {
		t.Fatalf("expected corrupt hold to self-heal, got allowed=%v class=%q until=%d", allowed, class, until)
	}
	var stillPresent bool
	_ = engine.View(func(v *dataengine.View) error {
		_, ok, err := v.Get(limitKey("dicmusic"))
		stillPresent = ok
		return err
	})
	if stillPresent {
		t.Fatal("expected corrupt hold key to be deleted")
	}
}

func TestFileSpendSourceSkipsOversizedLineAndRespectsCancel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spends.jsonl")
	oversized := strings.Repeat("x", maxSpendLineBytes+64) + "\n"
	valid := `{"account":"u1","resource_id":"r1","request_id":"req-1","spent":1,"at":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(path, []byte(oversized+valid), 0o600); err != nil {
		t.Fatal(err)
	}
	src := NewFileSpendSource(path)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := src.Spend(ctx, "dicmusic", "req-1"); err == nil {
		t.Fatal("expected canceled context error")
	}
	if _, _, err := src.Spend(context.Background(), "dicmusic", "nonexistent"); err != nil {
		t.Fatalf("unexpected error on oversized line: %v", err)
	}
}
