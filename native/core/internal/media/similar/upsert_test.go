package similar

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/playback/sonic"
)

func TestCloneIsolation(t *testing.T) {
	idx := NewIndex()
	var first sonic.Embedding
	first[0] = 1
	var tags sonic.Tags
	tags[1] = 0.8
	idx.Add("a", "album", "artist", "A", &first, &tags)
	clone := idx.Clone()
	if clone.Len() != 1 || idx.Len() != 1 {
		t.Fatalf("clone Len=%d original Len=%d", clone.Len(), idx.Len())
	}
	// 修改副本不得影响原索引。
	clone.Upsert("a", "changed", "changed", "A", &first, nil)
	clone.Upsert("b", "album", "artist", "B", &first, nil)
	if clone.Len() != 2 || idx.Len() != 1 {
		t.Fatalf("clone mutation leaked: clone=%d original=%d", clone.Len(), idx.Len())
	}
	if tags := idx.TrackTags("a"); tags[sonic.TagKeys()[1]] != 0.8 {
		t.Fatalf("original tags changed: %v", tags)
	}
	if len(clone.TrackTags("a")) != 0 {
		t.Fatalf("clone tags should be cleared: %v", clone.TrackTags("a"))
	}
}

func TestIndexUpsertAndRemove(t *testing.T) {
	idx := NewIndex()
	var first sonic.Embedding
	first[0] = 1
	var second sonic.Embedding
	second[1] = 1
	var tags sonic.Tags
	tags[0] = 1

	idx.Upsert("a", "album-1", "artist-1", "Title A", &first, &tags)
	idx.Upsert("b", "album-1", "artist-1", "Title B", &second, nil)
	if idx.Len() != 2 {
		t.Fatalf("Len = %d, want 2", idx.Len())
	}
	// Upsert 同 ID 应原地更新，不追加重复条目，并允许清空标签。
	idx.Upsert("a", "album-2", "artist-2", "Title A2", &second, nil)
	if idx.Len() != 2 {
		t.Fatalf("Len after upsert = %d, want 2", idx.Len())
	}
	if len(idx.TrackTags("a")) != 0 {
		t.Fatalf("tags should be cleared on upsert: %v", idx.TrackTags("a"))
	}
	if !idx.Remove("a") || idx.Remove("a") {
		t.Fatal("Remove should report true once and false afterwards")
	}
	if idx.Len() != 1 {
		t.Fatalf("Len after remove = %d, want 1", idx.Len())
	}
	if _, found := idx.Select(Start{Kind: "track", ID: "a"}, 1, func() float64 { return 0 }); found {
		t.Fatal("removed track must not be selectable")
	}
}
