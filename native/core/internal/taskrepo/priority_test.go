package taskrepo

import "testing"

func TestClaimOrdersQueuedTasksByPriorityBeforeDefaultBacklog(t *testing.T) {
	r, _ := fixture(t)
	// Seed the default historical backlog first so created/queued time would
	// pick it before the interactive tiers if priority were ignored.
	for i, item := range []struct {
		id       string
		priority int
		created  int64
	}{
		{"history-10", 10, 1000},
		{"history-10-b", 10, 1001},
		{"sync-5", 5, 1002},
		{"chart-2", 2, 1003},
		{"user-1", 1, 1004},
	} {
		spec := Spec{ID: item.id, Command: "search_release", Lane: "identify", Priority: item.priority, CreatedNS: item.created}
		if _, err := r.Enqueue("seed-priority-"+string(rune('a'+i)), spec, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"user-1", "chart-2", "sync-5", "history-10", "history-10-b"}
	for i, id := range want {
		claim, err := r.Claim("claim-priority-"+id, "identify", "owner", 10_000)
		if err != nil || claim.Task == nil {
			t.Fatalf("claim %d: %+v %v", i, claim, err)
		}
		if claim.Task.ID != id {
			t.Fatalf("claim %d picked %q with priority %d, want %q", i, claim.Task.ID, claim.Task.Priority, id)
		}
	}
}
