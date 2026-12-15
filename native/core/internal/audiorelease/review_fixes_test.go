package audiorelease

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

func TestReviewFix_RestoreAliasedReleaseDeletesOldPathIndexes(t *testing.T) {
	engine, err := dataengine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	library := t.TempDir()
	oldPath := filepath.Join(library, "old-track.wav")
	newPath := filepath.Join(library, "restored-track.wav")
	body := []byte("alias-restore-payload")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(oldPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	const requestID = "alias-req-1"
	const rootID = "alias-root-1"
	rec := record{
		RequestID: requestID, RootID: rootID, Path: oldPath, SHA256: digest,
		Format: "wav", DecodeState: "decoded", State: "published", Verified: true, LibraryPublished: true,
		Library: library,
		AliasedFrom: &aliasOrigin{
			Path: oldPath, SHA256: digest, Format: "wav", DecodeState: "decoded", Library: library,
		},
		AliasOfRequestID: "keeper-req",
	}
	rawRec, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	albumKeyBytes := albumKey(rootID, 1)
	albumRec := record{RequestID: requestID, RootID: rootID, Path: oldPath}
	rawAlbum, _ := json.Marshal(albumRec)
	oldReleaseIdx := pathReleaseIndexEntry(oldPath, requestID)
	oldAlbumIdx := pathAlbumIndexEntry(oldPath, requestID, albumKeyBytes)

	conds := []dataengine.Condition{
		{Key: releaseKey(requestID), Absent: true},
		{Key: albumKeyBytes, Absent: true},
		{Key: oldReleaseIdx.key, Absent: true},
		{Key: oldAlbumIdx.key, Absent: true},
	}
	vals := []dataengine.Mutation{
		{Key: releaseKey(requestID), Value: rawRec},
		{Key: albumKeyBytes, Value: rawAlbum},
		{Key: oldReleaseIdx.key, Value: oldReleaseIdx.value},
		{Key: oldAlbumIdx.key, Value: oldAlbumIdx.value},
	}
	if ok, err := engine.CompareAndSwap(conds, vals); err != nil || !ok {
		t.Fatal(ok, err)
	}

	if _, err := restoreAliasedRelease(engine, requestID, newPath, digest, "wav", "decoded", library); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{
		pathReleaseIndexKey(oldPath, requestID),
		pathAlbumIndexKey(oldPath, requestID, albumKeyBytes),
	} {
		if _, found, err := readRaw(engine, key); err != nil || found {
			t.Fatalf("old path index %q was not deleted: found=%v err=%v", key, found, err)
		}
	}
	for _, key := range [][]byte{
		pathReleaseIndexKey(newPath, requestID),
		pathAlbumIndexKey(newPath, requestID, albumKeyBytes),
	} {
		if _, found, err := readRaw(engine, key); err != nil || !found {
			t.Fatalf("new path index %q missing: found=%v err=%v", key, found, err)
		}
	}
}
