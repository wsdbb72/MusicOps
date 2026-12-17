package dataengine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func openTest(t *testing.T) *Engine {
	t.Helper()
	e, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}
func getTest(t *testing.T, e *Engine, key string) ([]byte, bool) {
	t.Helper()
	var value []byte
	var found bool
	err := e.View(func(v *View) error { var err error; value, found, err = v.Get([]byte(key)); return err })
	if err != nil {
		t.Fatal(err)
	}
	return value, found
}

func TestSyncedAtomicWriteAndConditionalRejection(t *testing.T) {
	e := openTest(t)
	writes := []Mutation{{Key: []byte("record/a"), Value: []byte("data")}, {Key: []byte("index/queued/a"), Value: []byte("a")}}
	if applied, err := e.CompareAndSwap([]Condition{{Key: []byte("record/a"), Absent: true}}, writes); err != nil || !applied {
		t.Fatalf("%v %v", applied, err)
	}
	if applied, err := e.CompareAndSwap([]Condition{{Key: []byte("record/a"), Value: []byte("other")}}, []Mutation{{Key: []byte("record/a"), Value: []byte("wrong")}}); err != nil || applied {
		t.Fatalf("%v %v", applied, err)
	}
	if value, _ := getTest(t, e, "record/a"); string(value) != "data" {
		t.Fatal("rejected batch changed data")
	}
}

func TestHealthReadsOpenStoreAndFailsAfterClose(t *testing.T) {
	e, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Health(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Health(); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestInvalidMutationCannotPartiallyApply(t *testing.T) {
	e := openTest(t)
	_, err := e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/a"), Value: []byte("x")}, {Key: []byte("system/schema"), Value: []byte("bad")}})
	if err == nil {
		t.Fatal("reserved key accepted")
	}
	if _, exists := getTest(t, e, "record/a"); exists {
		t.Fatal("partial batch committed")
	}
}

func TestSnapshotRemainsConsistentAcrossConcurrentWriter(t *testing.T) {
	e := openTest(t)
	e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/a"), Value: []byte("old")}})
	err := e.View(func(v *View) error {
		var writer sync.WaitGroup
		writer.Add(1)
		go func() {
			defer writer.Done()
			if _, err := e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/a"), Value: []byte("new")}}); err != nil {
				t.Error(err)
			}
		}()
		writer.Wait()
		value, found, err := v.Get([]byte("record/a"))
		if err != nil || !found || string(value) != "old" {
			t.Fatalf("snapshot changed: %s %v", value, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if value, _ := getTest(t, e, "record/a"); string(value) != "new" {
		t.Fatal("new view did not see committed write")
	}
}

func TestConcurrentWritesKeepAllRecordsAndIndexes(t *testing.T) {
	e := openTest(t)
	var writers sync.WaitGroup
	for i := 0; i < 32; i++ {
		writers.Add(1)
		go func(i int) {
			defer writers.Done()
			id := fmt.Sprint(i)
			if _, err := e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/" + id), Value: []byte(id)}, {Key: []byte("index/" + id), Value: []byte(id)}}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	writers.Wait()
	for i := 0; i < 32; i++ {
		for _, prefix := range []string{"record/", "index/"} {
			if value, found := getTest(t, e, prefix+fmt.Sprint(i)); !found || string(value) != fmt.Sprint(i) {
				t.Fatal("lost concurrent update")
			}
		}
	}
}

func TestBoundedCursorScanDoesNotSkipOrRepeat(t *testing.T) {
	e := openTest(t)
	mutations := make([]Mutation, 0, 451)
	for i := 0; i < 451; i++ {
		mutations = append(mutations, Mutation{Key: []byte(fmt.Sprintf("index/%04d", i)), Value: []byte("x")})
	}
	e.CompareAndSwap(nil, mutations)
	var after []byte
	seen := map[string]bool{}
	for {
		var page Page
		if err := e.View(func(v *View) error { var err error; page, err = v.Scan([]byte("index/"), after, 200); return err }); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) > 200 {
			t.Fatal("unbounded page")
		}
		for _, item := range page.Items {
			if seen[string(item.Key)] {
				t.Fatal("duplicate cursor item")
			}
			seen[string(item.Key)] = true
		}
		if len(page.Next) == 0 {
			break
		}
		after = page.Next
	}
	if len(seen) != 451 {
		t.Fatalf("lost records: %d", len(seen))
	}
}

func TestCheckpointCanOpenIndependentlyAfterOriginalChanges(t *testing.T) {
	e := openTest(t)
	e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/a"), Value: []byte("old")}})
	destination := filepath.Join(t.TempDir(), "checkpoint")
	if err := e.Checkpoint(destination); err != nil {
		t.Fatal(err)
	}
	e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/a"), Value: []byte("new")}})
	copy, err := Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	if value, _ := getTest(t, copy, "record/a"); string(value) != "old" {
		t.Fatal("checkpoint not independent")
	}
}

func TestRejectForeignDirectoryAndExclusiveOpen(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "user-file")
	os.WriteFile(file, []byte("keep"), 0600)
	if _, err := Open(dir); !errors.Is(err, ErrForeignDirectory) {
		t.Fatal(err)
	}
	if value, _ := os.ReadFile(file); string(value) != "keep" {
		t.Fatal("foreign data modified")
	}
	dir = filepath.Join(t.TempDir(), "owned")
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := Open(dir); err == nil {
		second.Close()
		t.Fatal("multiple data writers opened directory")
	}
}

func TestOpenRecoversInterruptedInitializationMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "init-crash")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeInitMarker(dir); err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(dir, ".musicops-engine-crash.tmp")
	if err := os.WriteFile(temp, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(dir)
	if err != nil {
		t.Fatalf("interrupted initialization marker blocked open: %v", err)
	}
	defer e.Close()
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("own temp was not cleaned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, initMarkerFile)); !os.IsNotExist(err) {
		t.Fatalf("initialization marker was not removed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, ownerFile)); err != nil || string(data) != owner {
		t.Fatalf("owner was not written: %q err=%v", data, err)
	}

	foreign := filepath.Join(t.TempDir(), "foreign-marker")
	if err := os.MkdirAll(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, initMarkerFile), []byte(`{"foreign":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(foreign); !errors.Is(err, ErrForeignDirectory) {
		t.Fatalf("invalid initialization marker was accepted: %v", err)
	}
}

func TestOpenRecoversPartialInitializationMarker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []byte
	}{
		{"empty", []byte{}},
		{"partial", []byte(initMarker[:10])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), tc.name)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, initMarkerFile), tc.content, 0600); err != nil {
				t.Fatal(err)
			}
			temp := filepath.Join(dir, ".musicops-engine-partial.tmp")
			if err := os.WriteFile(temp, []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}
			e, err := Open(dir)
			if err != nil {
				t.Fatalf("partial initialization marker blocked open: %v", err)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, initMarkerFile)); !os.IsNotExist(err) {
				t.Fatalf("initialization marker was not removed: %v", err)
			}
			if _, err := os.Stat(temp); !os.IsNotExist(err) {
				t.Fatalf("own temp was not cleaned: %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(dir, ownerFile)); err != nil || string(data) != owner {
				t.Fatalf("owner was not written: %q err=%v", data, err)
			}
		})
	}

	// 空/半截标记旁还有外来文件时仍拒绝接管，且不改动外来数据。
	foreign := filepath.Join(t.TempDir(), "partial-with-foreign")
	if err := os.MkdirAll(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(foreign, "user-file")
	if err := os.WriteFile(userFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, initMarkerFile), []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(foreign); !errors.Is(err, ErrForeignDirectory) {
		t.Fatalf("partial marker next to foreign file was accepted: %v", err)
	}
	if data, err := os.ReadFile(userFile); err != nil || string(data) != "keep" {
		t.Fatalf("foreign data modified: %q err=%v", data, err)
	}

	// writeInitMarker 使用临时文件 + 原子重命名，成功后目录只留下完整标记。
	markerDir := t.TempDir()
	if err := writeInitMarker(markerDir); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(markerDir, initMarkerFile)); err != nil || string(data) != initMarker {
		t.Fatalf("marker content=%q err=%v, want %q", data, err, initMarker)
	}
	entries, err := os.ReadDir(markerDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != initMarkerFile {
		t.Fatalf("unexpected files left after writeInitMarker: %v", entries)
	}
}

func TestOpenCleansStaleOwnTempFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stale-temp")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(dir, ".musicops-engine-123456.tmp")
	if err := os.WriteFile(temp, []byte(`{"application":"MusicOps"`), 0600); err != nil {
		t.Fatal(err)
	}
	// 只有前缀临时文件、没有 owner 或 Pebble 痕迹的目录属于外来目录，不得清理或接管。
	if _, err := Open(dir); !errors.Is(err, ErrForeignDirectory) {
		t.Fatalf("temp-only foreign directory was accepted: %v", err)
	}
	if _, err := os.Stat(temp); err != nil {
		t.Fatalf("foreign temp file was removed: %v", err)
	}

	ownedDir := filepath.Join(t.TempDir(), "owned-temp")
	first, err := Open(ownedDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(ownedDir, ".musicops-engine-crash.tmp")
	if err := os.WriteFile(stale, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ownedDir)
	if err != nil {
		t.Fatalf("stale temp next to owner blocked open: %v", err)
	}
	defer reopened.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temp next to owner was not cleaned: %v", err)
	}

	foreignDir := t.TempDir()
	foreignTemp := filepath.Join(foreignDir, ".musicops-engine-x.tmp")
	userFile := filepath.Join(foreignDir, "user-file")
	if err := os.WriteFile(foreignTemp, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(foreignDir); !errors.Is(err, ErrForeignDirectory) {
		t.Fatal(err)
	}
	if value, _ := os.ReadFile(userFile); string(value) != "keep" {
		t.Fatal("foreign data modified")
	}
}

func TestCrashRecoveryFromSyncedWAL(t *testing.T) {
	if dir := os.Getenv("MUSICOPS_CRASH_TEST_DIR"); dir != "" {
		e, err := Open(dir)
		if err != nil {
			panic(err)
		}
		if _, err = e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/crash"), Value: []byte("durable")}}); err != nil {
			panic(err)
		}
		os.Exit(0) // Intentional: bypass deferred DB.Close to exercise WAL recovery.
	}
	dir := filepath.Join(t.TempDir(), "crash")
	process := exec.Command(os.Args[0], "-test.run=^TestCrashRecoveryFromSyncedWAL$")
	process.Env = append(os.Environ(), "MUSICOPS_CRASH_TEST_DIR="+dir)
	if output, err := process.CombinedOutput(); err != nil {
		t.Fatalf("crash child: %v %s", err, output)
	}
	e, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if value, _ := getTest(t, e, "record/crash"); string(value) != "durable" {
		t.Fatal("acknowledged write lost after crash")
	}
}

func TestChangeObserverRunsOnlyAfterCommittedBatch(t *testing.T) {
	e := openTest(t)
	var calls int
	e.SetChangeObserver(func(conditions []Condition, mutations []Mutation) {
		calls++
		if len(conditions) != 0 || len(mutations) != 1 || string(mutations[0].Key) != "record/observed" {
			t.Errorf("observer condition/mutation mismatch: %+v %+v", conditions, mutations)
		}
	})
	if ok, err := e.CompareAndSwap(nil, []Mutation{{Key: []byte("record/observed"), Value: []byte("one")}}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if calls != 1 {
		t.Fatalf("observer calls=%d", calls)
	}
	condition := []Condition{{Key: []byte("record/observed"), Value: []byte("wrong")}}
	if ok, err := e.CompareAndSwap(condition, []Mutation{{Key: []byte("record/observed"), Value: []byte("two")}}); err != nil || ok {
		t.Fatal(ok, err)
	}
	if calls != 1 {
		t.Fatalf("failed compare notified observer: calls=%d", calls)
	}
	if _, err := e.CompareAndSwap(nil, []Mutation{{Key: []byte("system/schema"), Value: []byte("bad")}}); err == nil {
		t.Fatal("reserved key accepted")
	}
	if calls != 1 {
		t.Fatalf("rejected batch notified observer: calls=%d", calls)
	}
}
