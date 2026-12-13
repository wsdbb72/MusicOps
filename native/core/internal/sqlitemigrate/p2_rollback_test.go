package sqlitemigrate

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestRollbackClearsDomainProjection(t *testing.T) {
	engine, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer engine.Close()

	// Write a stale domain manifest and doc as if a previous source had been projected.
	ok, err := engine.CompareAndSwap(nil, []dataengine.Mutation{
		{Key: []byte(domainManifestKey), Value: []byte(`{"state":"verified","source_sha256":"old-source"}`)},
		{Key: []byte("domain/doc/t/1"), Value: []byte(`{"table":"t","pk":"1"}`)},
		{Key: []byte("archive/meta/manifest"), Value: []byte(`{"state":"verified","source_sha256":"old-source"}`)},
	})
	if err != nil || !ok {
		t.Fatalf("seed engine: ok=%v err=%v", ok, err)
	}

	deleted, err := Rollback(engine)
	if err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	if deleted < 3 {
		t.Fatalf("expected at least 3 keys deleted (archive + domain), got %d", deleted)
	}

	manifest, err := readDomainManifest(engine)
	if err != nil {
		t.Fatalf("readDomainManifest: %v", err)
	}
	if manifest != nil {
		t.Fatalf("expected domain manifest to be deleted after Rollback, got %+v", manifest)
	}
}
