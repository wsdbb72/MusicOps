package workflow

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

func fixture(t *testing.T) (*Repository, *taskrepo.Repository) {
	t.Helper()
	engine, err := dataengine.Open(t.TempDir() + "/data")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	tasks := taskrepo.New(engine)
	return New(engine, tasks), tasks
}

func playlist(now int64) Start {
	return Start{JobID: "album1", BatchID: "batch1", Scene: "playlist", Stage: "identifying", Label: "示例", SourceTrackIDs: []string{"track-1", "track-2"}, LibraryFileCount: 10, MatchedCount: 1, Payload: []byte("synthetic tracks"), NowNS: now}
}

func confirmed(id string, payload []byte) EvidenceInput {
	return EvidenceInput{ID: id, Kind: "api", Source: "musicbrainz", SubjectID: "release1", TracklistVerified: true, IdentityConfirmed: true, Payload: payload}
}

func startPlaylist(t *testing.T, repo *Repository) {
	t.Helper()
	result, err := repo.Start("start", playlist(1000))
	if err != nil || result.Job == nil || result.Job.Stage != "identifying" || result.Job.SourceTrackCount != 2 || result.Job.LibraryFileCount != 10 || result.Job.MatchedCount != 1 {
		t.Fatalf("%+v %v", result.Job, err)
	}
}

func TestWorkflowDefaultPriorityIsTenForQueuedBacklog(t *testing.T) {
	repo, tasks := fixture(t)
	start := playlist(1000)
	start.Priority = 0
	result, err := repo.Start("start-default-priority", start)
	if err != nil || result.Job == nil || result.Job.Priority != 10 {
		t.Fatalf("start=%+v err=%v", result.Job, err)
	}
	first, err := tasks.Get("album1")
	if err != nil || first == nil || first.Priority != 10 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
}

func TestWorkflowPriorityPropagatesToFollowupStages(t *testing.T) {
	repo, tasks := fixture(t)
	start := playlist(1000)
	start.Priority = 50
	result, err := repo.Start("start-priority", start)
	if err != nil || result.Job == nil || result.Job.Priority != 50 {
		t.Fatalf("start=%+v err=%v", result.Job, err)
	}
	first, err := tasks.Get("album1")
	if err != nil || first == nil || first.Priority != 50 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("complete-priority", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	followup, err := tasks.Get("search:album1")
	if err != nil || followup == nil || followup.Priority != 50 {
		t.Fatalf("followup=%+v err=%v", followup, err)
	}
	job, err := repo.Job("search:album1")
	if err != nil || job == nil || job.Priority != 50 {
		t.Fatalf("job=%+v err=%v", job, err)
	}
}

func begin(t *testing.T, tasks *taskrepo.Repository, id, lane string) taskrepo.Token {
	t.Helper()
	claimAt := int64(2000)
	if task, err := tasks.Get(id); err != nil {
		t.Fatal(err)
	} else if task != nil && task.NotBeforeNS > claimAt {
		claimAt = task.NotBeforeNS
	}
	// Tests sometimes pass a generic label for "the next task in this lane".
	// Claim selects the first queued task, so its persisted deadline also
	// determines when this test helper may proceed.
	page, listErr := tasks.List(lane, "queued", nil, 200)
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(page.Tasks) > 0 && page.Tasks[0].NotBeforeNS > claimAt {
		claimAt = page.Tasks[0].NotBeforeNS
	}
	claim, err := tasks.Claim("claim-"+id, lane, "owner", claimAt)
	if err != nil || claim.Task == nil {
		t.Fatalf("%+v %v", claim, err)
	}
	token := taskrepo.Token{ID: claim.Task.ID, Owner: claim.Task.Owner, Fence: claim.Task.Fence}
	if _, err = tasks.Begin("begin-"+id, token, claimAt+100); err != nil {
		t.Fatal(err)
	}
	return token
}

func handoff(now int64) Complete {
	return Complete{JobID: "album1", Edge: edgeQueueSearch, TaskState: "completed", Message: "识别完成", Result: []byte("identity"), Evidence: []EvidenceInput{confirmed("evidence-1", []byte("tracklist"))}, NowNS: now}
}

func closedError(in Inspection) error {
	switch in.Job.Stage {
	case "identifying", "snapshotting":
		if in.Job.SearchJobID != "" || len(in.Children) != 0 || len(in.Evidence) != 0 {
			return errors.New("successor or evidence visible before stage commit")
		}
		if in.Task != nil && (in.Task.State == "completed" || in.Task.State == "cancelled") {
			return errors.New("task reached a terminal state without the workflow")
		}
	case "completed":
		if in.Job.SearchJobID == "" || len(in.Children) != 1 || len(in.Evidence) == 0 || in.Task == nil || in.Task.State != "completed" || len(in.ChildTasks) != 1 {
			return errors.New("incomplete commit")
		}
		if in.Children[0].ID != in.Job.SearchJobID || in.ChildTasks[0].ID != in.Children[0].ActiveTaskID {
			return errors.New("successor edge does not match the task")
		}
		if in.Children[0].SourceTrackCount != in.Job.SourceTrackCount || in.Children[0].LibraryFileCount != in.Job.LibraryFileCount {
			return errors.New("playlist and library counts were collapsed")
		}
	case "cancelled":
		if len(in.Children) != 0 || in.Job.SearchJobID != "" {
			return errors.New("cancel created a successor")
		}
	}
	return nil
}

func TestStageEvidenceAndSuccessorCommitTogether(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	result, err := repo.Complete("handoff", token, handoff(3000))
	if err != nil || result.Replayed || result.Job.Stage != "completed" || len(result.Children) != 1 || result.Children[0].Stage != "searching" {
		t.Fatal(result, err)
	}
	body, found, err := repo.EvidenceData("evidence-1")
	if err != nil || !found || !bytes.Equal(body, []byte("tracklist")) {
		t.Fatal(found, err)
	}
	replay, err := repo.Complete("handoff", token, handoff(3000))
	if err != nil || !replay.Replayed || len(replay.Children) != 1 {
		t.Fatal(replay, err)
	}
	children, err := repo.Children("album1", nil, 20)
	if err != nil || len(children.Jobs) != 1 {
		t.Fatal(children, err)
	}
	search, err := tasks.Get("search:album1")
	if err != nil || search == nil || search.State != "queued" || search.Command != cmdSearch || search.WorkflowJobID != "search:album1" {
		t.Fatal(search, err)
	}
	inspected, err := repo.Inspect("album1")
	if err != nil {
		t.Fatal(err)
	}
	if err = closedError(inspected); err != nil {
		t.Fatal(err)
	}
	counts, err := tasks.Counts()
	if err != nil || counts.States["completed"] != 1 || counts.States["queued"] != 1 {
		t.Fatal(counts, err)
	}
}

func TestReplayRejectsADifferentIntent(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("handoff", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	changed := handoff(3000)
	changed.Evidence[0].Payload = []byte("other tracklist")
	if _, err := repo.Complete("handoff", token, changed); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	children, _ := repo.Children("album1", nil, 20)
	if len(children.Jobs) != 1 {
		t.Fatal("conflict duplicated a successor")
	}
}

func TestSuccessorCollisionRollsBackTheWholeStage(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	if _, err := tasks.Enqueue("seed", taskrepo.Spec{ID: "search:album1", Command: "identify_metadata", Lane: "identify", Priority: DefaultPriority, CreatedNS: 1500}, []byte("occupied")); err != nil {
		t.Fatal(err)
	}
	token := begin(t, tasks, "album1", "identify")
	_, err := repo.Complete("collision", token, handoff(3000))
	if !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	job, _ := repo.Job("album1")
	task, _ := tasks.Get("album1")
	item, _ := repo.Evidence("evidence-1")
	if job.Stage != "identifying" || task.State != "running" || item != nil || job.SearchJobID != "" {
		t.Fatalf("partial commit job=%+v task=%+v evidence=%+v", job, task, item)
	}
	status, err := repo.Request("collision")
	if err != nil || status.State != "REJECTED" {
		t.Fatal(status, err)
	}
}

func TestEvidenceConflictRollsBackTheWholeStage(t *testing.T) {
	repo, tasks := fixture(t)
	started := playlist(1000)
	started.Evidence = []EvidenceInput{confirmed("evidence-1", []byte("original"))}
	if _, err := repo.Start("start", started); err != nil {
		t.Fatal(err)
	}
	token := begin(t, tasks, "album1", "identify")
	_, err := repo.Complete("collision", token, handoff(3000))
	if !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	job, _ := repo.Job("album1")
	task, _ := tasks.Get("album1")
	if job.Stage != "identifying" || task.State != "running" {
		t.Fatalf("%+v %+v", job, task)
	}
}

func TestFinishDomainAcceptsBenignRevisionBumpForSameOwner(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("benign-handoff", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	live, err := repo.Job("search:album1")
	if err != nil || live == nil || live.Stage != "searching" {
		t.Fatalf("job=%+v err=%v", live, err)
	}
	planned := *live
	planned.Revision--
	var conditions []dataengine.Condition
	err = repo.engine.View(func(v *dataengine.View) error {
		var domainErr error
		conditions, _, _, domainErr = repo.finishDomain(v, planned, Complete{
			Edge: edgeTerminal, NextStage: "needs_review", ReviewKind: "search", TaskState: "blocked", NowNS: 4000,
		}, nil, nil, nil, nil, nil, nil)
		return domainErr
	})
	if err != nil || len(conditions) == 0 {
		t.Fatalf("conditions=%+v err=%v", conditions, err)
	}
}

func TestConcurrentCompletionCreatesOneSuccessor(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	var wins atomic.Int32
	var readers sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				inspected, err := repo.Inspect("album1")
				if err != nil {
					t.Error(err)
					return
				}
				if err = closedError(inspected); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	var workers sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		workers.Add(1)
		go func(id string) {
			defer workers.Done()
			_, err := repo.Complete("finish-"+id, token, handoff(3000))
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrStale) {
				t.Error(err)
			}
		}(id)
	}
	workers.Wait()
	close(stop)
	readers.Wait()
	if wins.Load() != 1 {
		t.Fatal("both completions committed")
	}
	inspected, err := repo.Inspect("album1")
	if err != nil {
		t.Fatal(err)
	}
	if err = closedError(inspected); err != nil {
		t.Fatal(err)
	}
}

func TestOldFenceAndOwnerCannotAdvanceTheWorkflow(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	claim, err := tasks.Claim("claim-first", "identify", "owner", 2000)
	if err != nil || claim.Task == nil {
		t.Fatal(claim, err)
	}
	stale := taskrepo.Token{ID: "album1", Owner: "owner", Fence: claim.Task.Fence}
	if _, err = tasks.ReleaseClaim("release", stale, 2050); err != nil {
		t.Fatal(err)
	}
	token := begin(t, tasks, "album1", "identify")
	if token.Fence == stale.Fence {
		t.Fatal("fence did not advance")
	}
	if _, err = repo.Complete("stale-fence", stale, handoff(3000)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	wrong := token
	wrong.Owner = "other-owner"
	if _, err = repo.Complete("wrong-owner", wrong, handoff(3000)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	job, _ := repo.Job("album1")
	if job.Stage != "identifying" || job.SearchJobID != "" {
		t.Fatal(job)
	}
	if _, err = repo.Complete("current", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Finish("bare", token, taskrepo.Completion{State: "completed", NowNS: 4000}, nil); !errors.Is(err, taskrepo.ErrWorkflowOwned) {
		t.Fatal(err)
	}
}

func TestCancelBlocksSuccessorsAndPausePropagates(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		repo, tasks := fixture(t)
		startPlaylist(t, repo)
		token := begin(t, tasks, "album1", "identify")
		if _, err := tasks.Control("bare", "album1", "cancel", 2200); !errors.Is(err, taskrepo.ErrWorkflowOwned) {
			t.Fatal(err)
		}
		controlled, err := repo.Control("cancel", "album1", "cancel", 2200)
		if err != nil || !controlled.Job.CancelRequested || controlled.Job.Stage != "identifying" {
			t.Fatal(controlled, err)
		}
		result, err := repo.Complete("handoff", token, handoff(3000))
		if err != nil || result.Job.Stage != "cancelled" || len(result.Children) != 0 || len(result.Followups) != 0 {
			t.Fatal(result, err)
		}
		if result.Task.CancelOutcome != "completed_with_cancel_request" {
			t.Fatal(result.Task)
		}
		inspected, err := repo.Inspect("album1")
		if err != nil {
			t.Fatal(err)
		}
		if err = closedError(inspected); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("pause", func(t *testing.T) {
		repo, tasks := fixture(t)
		startPlaylist(t, repo)
		token := begin(t, tasks, "album1", "identify")
		controlled, err := repo.Control("pause", "album1", "pause", 2200)
		if err != nil || !controlled.Job.Paused {
			t.Fatal(controlled, err)
		}
		result, err := repo.Complete("handoff", token, handoff(3000))
		if err != nil || result.Job.Stage != "completed" || len(result.Children) != 1 || !result.Children[0].Paused {
			t.Fatal(result, err)
		}
		if len(result.Followups) != 1 || result.Followups[0].State != "paused" || !result.Followups[0].PauseRequested {
			t.Fatal(result.Followups)
		}
		claim, err := tasks.Claim("next", "identify", "owner", 4000)
		if err != nil || claim.Task != nil {
			t.Fatal("paused search task was claimed", claim, err)
		}
	})
}

func TestAliasAndAIEvidenceCannotOpenSearch(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	ai := handoff(3000)
	ai.Evidence = []EvidenceInput{{ID: "ai-1", Kind: "ai", Source: "assistant", AliasLanguage: "zh", IdentityConfirmed: true, TracklistVerified: true, Payload: []byte("alias")}}
	if _, err := repo.Complete("ai", token, ai); !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatal(err)
	}
	alias := handoff(3000)
	alias.Evidence = []EvidenceInput{{ID: "alias-1", Kind: "website", Source: "catalog", AliasLanguage: "ja", TracklistVerified: true, Payload: []byte("page")}}
	if _, err := repo.Complete("alias", token, alias); !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatal(err)
	}
	synthetic := handoff(3000)
	synthetic.Evidence = []EvidenceInput{{ID: "fixture-1", Kind: "synthetic_fixture", Source: "fixture", ProductionVerified: true, Payload: []byte("demo")}}
	if _, err := repo.Complete("synthetic", token, synthetic); !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatal(err)
	}
	job, _ := repo.Job("album1")
	if job.Stage != "identifying" {
		t.Fatal(job)
	}
}

func TestDuplicatePlaylistIDsAndSameJobAdvance(t *testing.T) {
	repo, tasks := fixture(t)
	invalid := playlist(1000)
	invalid.SourceTrackIDs = []string{"track-1", "track-1"}
	if _, err := repo.Start("dup", invalid); !errors.Is(err, dataengine.ErrInvalidRequest) {
		t.Fatal(err)
	}
	if _, err := repo.Start("repair", Start{JobID: "repair1", BatchID: "batch1", Scene: "complete", Stage: "metadata", LibraryFileCount: 4, Payload: []byte("files"), NowNS: 1000}); err != nil {
		t.Fatal(err)
	}
	token := begin(t, tasks, "repair1", "aux")
	result, err := repo.Complete("advance", token, Complete{JobID: "repair1", Edge: edgeAdvance, NextStage: "validating", TaskState: "completed", NowNS: 3000, Result: []byte("ready")})
	if err != nil || result.Job.Stage != "validating" || result.Job.ActiveTaskID != "stage:repair1:validating" || len(result.Followups) != 1 {
		t.Fatal(result, err)
	}
	next, err := tasks.Get("stage:repair1:validating")
	if err != nil || next == nil || next.State != "queued" || next.Command != cmdProcess || next.Lane != "publish" || next.WorkflowJobID != "repair1" {
		t.Fatal(next, err)
	}
}

func TestInterruptRejectsTheOldFenceAndSearchHandoff(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	result, err := repo.Interrupt("stop", token, 3000, "执行已退出，等待核对执行记录")
	if err != nil || result.Job.Stage != "needs_review" || result.Job.ReviewKind != "interrupted" || result.Job.ErrorClass != "RECOVERY_REQUIRED" {
		t.Fatal(result, err)
	}
	task, err := tasks.Get("album1")
	if err != nil || task == nil || task.State != "recovery_required" || task.Fence == token.Fence {
		t.Fatal(task, err)
	}
	if _, err = repo.Complete("late", token, handoff(4000)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err = tasks.Interrupt("bare", token, 5000, "不要绕过工作流"); !errors.Is(err, taskrepo.ErrWorkflowOwned) {
		t.Fatal(err)
	}
	recovered, err := repo.RecoverInterrupted("recover-orphan", "album1", 6000)
	if err != nil || recovered.Job == nil || recovered.Job.Stage != "identifying" || recovered.Job.ReviewKind != "" {
		t.Fatal(recovered, err)
	}
	task, err = tasks.Get("album1")
	if err != nil || task == nil || task.State != "queued" || task.Owner != "" || task.Execution != "" {
		t.Fatal(task, err)
	}
	search, _ := tasks.Get("search:album1")
	if search != nil {
		t.Fatal(search)
	}
}

func startNeteaseFallbackProcess(t *testing.T, batchID string) (*Repository, *taskrepo.Repository, string) {
	t.Helper()
	repo, tasks := fixture(t)
	start := Start{JobID: "album1", BatchID: batchID, Scene: "expand", Stage: "identifying", Label: "示例", Payload: []byte("synthetic tracks"), NowNS: 1000}
	if _, err := repo.Start("start", start); err != nil {
		t.Fatal(err)
	}
	identifyToken := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("identify", identifyToken, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	searchToken := begin(t, tasks, "search:album1", "identify")
	report := matchedReport()
	report.Scene = "expand"
	report.SourceFallback = true
	report.StreamingEnabled = true
	report.SelectedSite = ""
	report.SelectedCandidateID = ""
	report.Sites = fourSites(nil)
	queued, err := repo.Complete("fallback", searchToken, Complete{
		JobID: "search:album1", Edge: edgeQueueProcess, NextStage: "fallback", TaskState: "completed",
		NowNS: 4000, Evidence: searchEvidence(), Search: &report,
	})
	if err != nil || len(queued.Children) != 1 {
		t.Fatal(queued, err)
	}
	return repo, tasks, queued.Children[0].ID
}

func TestRecoverInterruptedResumesOnlyNeteaseFallbackProcess(t *testing.T) {
	t.Run("netease fallback resumes", func(t *testing.T) {
		repo, tasks, processID := startNeteaseFallbackProcess(t, "pl-netease-590536461-test")
		held := begin(t, tasks, processID, "aux")
		if _, err := repo.Interrupt("interrupt-netease", held, 5000, "执行器返回错误：context canceled"); err != nil {
			t.Fatal(err)
		}
		recovered, err := repo.RecoverInterrupted("recover-netease", processID, 6000)
		if err != nil || recovered.Job == nil || recovered.Job.Stage != "fallback" || recovered.Job.ReviewKind != "" {
			t.Fatal(recovered, err)
		}
		task, err := tasks.Get(processID)
		if err != nil || task == nil || task.State != "queued" || task.Owner != "" || task.Execution != "" {
			t.Fatal(task, err)
		}
	})

	t.Run("tracker acquire stays for review", func(t *testing.T) {
		repo, tasks, processID := startNeteaseFallbackProcess(t, "batch1")
		held := begin(t, tasks, processID, "aux")
		if _, err := repo.Interrupt("interrupt-tracker", held, 5000, "执行器返回错误：context canceled"); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.RecoverInterrupted("recover-tracker", processID, 6000); !errors.Is(err, ErrStale) {
			t.Fatalf("expected ErrStale, got %v", err)
		}
		job, err := repo.Job(processID)
		if err != nil || job == nil || job.Stage != "needs_review" || job.ReviewKind != "interrupted" {
			t.Fatal(job, err)
		}
	})

	t.Run("netease phase resumes without repeating tracker acquire", func(t *testing.T) {
		repo, tasks, processID := startNeteaseFallbackProcess(t, "pl-netease-590536461-test")
		held := begin(t, tasks, processID, "aux")
		if _, err := tasks.Progress(held, taskrepo.Point{Sequence: 1, Percent: 40, Phase: "netease_album", NowNS: 4500}); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Interrupt("interrupt-netease-phase", held, 5000, "执行器返回错误：context canceled"); err != nil {
			t.Fatal(err)
		}
		recovered, err := repo.RecoverInterrupted("recover-netease-phase", processID, 6000)
		if err != nil || recovered.Job == nil || recovered.Job.Stage != "fallback" || recovered.Job.ReviewKind != "" {
			t.Fatal(recovered, err)
		}
	})
}

func TestSearchHandoffCreatesProcessTaskWithoutRunningIt(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("identify", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	searchToken := begin(t, tasks, "search:album1", "identify")
	matched := matchedReport()
	result, err := repo.Complete("search", searchToken, Complete{JobID: "search:album1", Edge: edgeQueueProcess, NextStage: "requesting", TaskState: "completed", NowNS: 4000, Result: []byte("candidates"), Evidence: []EvidenceInput{{ID: "search-evidence", Kind: "catalog", Source: "redacted", Payload: []byte("observed candidates")}}, Search: &matched})
	if err != nil || result.Job.Stage != "completed" || len(result.Children) != 1 || result.Children[0].Stage != "requesting" {
		t.Fatal(result, err)
	}
	process, err := tasks.Get(result.Children[0].ID)
	if err != nil || process == nil || process.State != "queued" || process.Command != cmdProcess || process.Lane != "aux" {
		t.Fatal(process, err)
	}
}

func TestCommandsStayUnregisteredNames(t *testing.T) {
	if len(Commands) != 8 {
		t.Fatal(Commands)
	}
	for _, command := range Commands {
		if command == "" {
			t.Fatal("blank command")
		}
	}
}

func recordRelease(t *testing.T, repo *Repository, jobID, requestID string, now int64) Result {
	t.Helper()
	receipt := []byte(`{"schema":1,"root_id":"` + jobID + `"}`)
	result, err := repo.RecordRelease(RecordReleaseInput{
		JobID: jobID, RequestID: requestID,
		Evidence: EvidenceInput{ID: "rel-" + requestID, Kind: "catalog", Source: "local-library", SubjectID: jobID, TracklistVerified: true, Payload: receipt},
		Payload:  receipt, NowNS: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func completedAlbum(t *testing.T) (*Repository, *taskrepo.Repository) {
	t.Helper()
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("handoff", token, handoff(3000)); err != nil {
		t.Fatal(err)
	}
	job, err := repo.Job("album1")
	if err != nil || job == nil || job.Stage != "completed" {
		t.Fatalf("%+v %v", job, err)
	}
	return repo, tasks
}

func catalogEvidence(t *testing.T, repo *Repository, jobID string) []Evidence {
	t.Helper()
	inspection, err := repo.Inspect(jobID)
	if err != nil {
		t.Fatal(err)
	}
	var out []Evidence
	for _, item := range inspection.Evidence {
		if item.Kind == "catalog" && item.Source == "local-library" {
			out = append(out, item)
		}
	}
	return out
}

func TestRecordReleasePublishesAndQueuesPublishTask(t *testing.T) {
	repo, tasks := completedAlbum(t)
	result := recordRelease(t, repo, "album1", "record-1", 4000)
	if result.Job == nil || result.Job.Stage != "publishing" || result.Job.ActiveTaskID != "stage:album1:publishing" {
		t.Fatalf("%+v", result.Job)
	}
	if result.Task == nil || result.Task.ID != "stage:album1:publishing" {
		t.Fatalf("%+v", result.Task)
	}
	task, err := tasks.Get("stage:album1:publishing")
	if err != nil || task == nil || task.State != "queued" || task.Command != cmdPublish || task.Lane != "publish" || task.WorkflowJobID != "album1" {
		t.Fatalf("%+v %v", task, err)
	}
	if got := catalogEvidence(t, repo, "album1"); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestRecordReleaseSecondTrackAppendsEvidenceOnly(t *testing.T) {
	repo, tasks := completedAlbum(t)
	recordRelease(t, repo, "album1", "record-1", 4000)
	recordRelease(t, repo, "album1", "record-2", 4100)
	job, err := repo.Job("album1")
	if err != nil || job == nil || job.Stage != "publishing" {
		t.Fatalf("%+v %v", job, err)
	}
	task, err := tasks.Get("stage:album1:publishing")
	if err != nil || task == nil || task.State != "queued" {
		t.Fatalf("%+v %v", task, err)
	}
	if got := catalogEvidence(t, repo, "album1"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestRecordReleaseAfterPublishStaysCompleted(t *testing.T) {
	repo, tasks := completedAlbum(t)
	recordRelease(t, repo, "album1", "record-1", 4000)
	token := begin(t, tasks, "stage:album1:publishing", "publish")
	if _, err := repo.Complete("publish-1", token, Complete{
		Edge: edgeTerminal, NextStage: "completed", TaskState: "completed", Message: "verified",
		Evidence: []EvidenceInput{{ID: "publish-ev", Kind: "catalog", Source: "local-library", SubjectID: "album1", TracklistVerified: true, Payload: []byte("receipt")}},
		NowNS:    5000,
	}); err != nil {
		t.Fatal(err)
	}
	job, err := repo.Job("album1")
	if err != nil || job == nil || job.Stage != "completed" {
		t.Fatalf("%+v %v", job, err)
	}
	// A late ingest is recorded as evidence; the finished stage is left
	// alone instead of reopening publishing with no task to complete it.
	recordRelease(t, repo, "album1", "record-3", 6000)
	job, err = repo.Job("album1")
	if err != nil || job == nil || job.Stage != "completed" {
		t.Fatalf("late ingest reopened publishing: %+v %v", job, err)
	}
	if got := catalogEvidence(t, repo, "album1"); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestRecordReleaseRejectsFailedJob(t *testing.T) {
	repo, tasks := fixture(t)
	startPlaylist(t, repo)
	token := begin(t, tasks, "album1", "identify")
	if _, err := repo.Complete("fail-1", token, Complete{
		Edge: edgeTerminal, NextStage: "failed", TaskState: "failed", Message: "identify failed", NowNS: 3000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RecordRelease(RecordReleaseInput{
		JobID: "album1", RequestID: "record-1",
		Evidence: EvidenceInput{ID: "rel-record-1", Kind: "catalog", Source: "local-library", SubjectID: "album1", TracklistVerified: true, Payload: []byte("receipt")},
		Payload:  []byte("receipt"), NowNS: 4000,
	}); err == nil {
		t.Fatal("failed job accepted a release")
	}
	task, err := tasks.Get("stage:album1:publishing")
	if err != nil || task != nil {
		t.Fatal("rejected release left a publish task", task, err)
	}
}
func TestReconcilePublishedRootClosesOnlyStalePublicationBookkeeping(t *testing.T) {
	repo, _ := fixture(t)
	job := Job{
		ID: "published-root", Kind: "album", Scene: "expand", Stage: "publishing",
		TaskType: "album", TaskGroup: "process", BatchID: "batch-published", RootID: "published-root",
		ActiveTaskID: "stage-published-root-publishing", Label: "Published",
		Message: "awaiting follow-up", Revision: 1, CreatedNS: 1000, UpdatedNS: 2000, StageStartedNS: 2000,
	}
	condition, writes, err := putJob(nil, job)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{condition}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, changed, err := repo.ReconcilePublishedRoot(job.ID, 1500, 3000); err != nil || changed {
		t.Fatal("a recent publication was reconciled", changed, err)
	}
	updated, changed, err := repo.ReconcilePublishedRoot(job.ID, 2500, 3000)
	if err != nil || !changed || updated == nil || updated.Stage != "completed" || updated.Message != "已入库并完成发布校验" {
		t.Fatal(updated, changed, err)
	}
	if _, changed, err := repo.ReconcilePublishedRoot(job.ID, 3500, 4000); err != nil || changed {
		t.Fatal("a completed root was reconciled again", changed, err)
	}
}

func TestReconcilePublishedRootClosesVerifiedLegacyFailure(t *testing.T) {
	repo, _ := fixture(t)
	job := Job{
		ID: "verified-failed-root", Kind: "album", Scene: "expand", Stage: "failed",
		TaskType: "identification", TaskGroup: "identify", BatchID: "batch-verified-failed",
		RootID: "verified-failed-root", ActiveTaskID: "verified-failed-root", Label: "Published",
		Message: "library record did not verify: library release conflict", ErrorClass: "VERIFY_FAILED",
		Revision: 1, CreatedNS: 1000, UpdatedNS: 2000, StageStartedNS: 2000,
	}
	condition, writes, err := putJob(nil, job)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{condition}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, changed, err := repo.ReconcilePublishedRoot(job.ID, 2500, 3000); err != nil || !changed {
		t.Fatal(changed, err)
	}
	updated, err := repo.Job(job.ID)
	if err != nil || updated == nil || updated.Stage != "completed" || updated.ErrorClass != "" || updated.Message != "已入库并完成发布校验" {
		t.Fatal(updated, err)
	}

	other := job
	other.ID = "unverified-failed-root"
	other.RootID = other.ID
	other.ActiveTaskID = other.ID
	other.ErrorClass = "PUBLISH_FAILED"
	condition, writes, err = putJob(nil, other)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{condition}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, changed, err := repo.ReconcilePublishedRoot(other.ID, 2500, 3000); err != nil || changed {
		t.Fatal("an unrelated failure was reconciled", changed, err)
	}
}

func TestReconcileLibrarySatisfiedRootClosesOnlySafeAcquisitionFailures(t *testing.T) {
	repo, _ := fixture(t)
	job := Job{
		ID: "library-satisfied-root", Kind: "album", Scene: "expand", Stage: "failed",
		TaskType: "identification", TaskGroup: "identify", BatchID: "playlist-batch",
		RootID: "library-satisfied-root", ActiveTaskID: "failed-download-task", Label: "Artist - Song",
		Message: "tracker candidate failed", ErrorClass: "LIBRARY_CONFLICT",
		Revision: 1, CreatedNS: 1000, UpdatedNS: 2000, StageStartedNS: 2000,
	}
	condition, writes, err := putJob(nil, job)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{condition}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, changed, err := repo.ReconcileLibrarySatisfiedRoot(job.ID, 1500, 3000); err != nil || changed {
		t.Fatal("recent failure was reconciled", changed, err)
	}
	updated, changed, err := repo.ReconcileLibrarySatisfiedRoot(job.ID, 2500, 3000)
	if err != nil || !changed || updated == nil || updated.Stage != "completed" || updated.ActiveTaskID != "" || updated.ErrorClass != "" {
		t.Fatal(updated, changed, err)
	}

	unsafe := job
	unsafe.ID = "quality-pending-root"
	unsafe.RootID = unsafe.ID
	unsafe.ActiveTaskID = unsafe.ID
	unsafe.ErrorClass = "QUALITY_NOT_PROVEN"
	condition, writes, err = putJob(nil, unsafe)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.engine.CompareAndSwap([]dataengine.Condition{condition}, writes); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, changed, err := repo.ReconcileLibrarySatisfiedRoot(unsafe.ID, 2500, 3000); err != nil || changed {
		t.Fatal("quality upgrade was falsely closed", changed, err)
	}
}

func TestEffectivePriorityInfersLegacyChartAndSubscriptionJobs(t *testing.T) {
	cases := []struct {
		job  Job
		want int
	}{
		{Job{ID: "sub-applemusic-charts-legacy"}, 2},
		{Job{ID: "search:sub-applemusic-charts-abc-r-123", BatchID: "sub-applemusic-charts-abc"}, 2},
		{Job{ID: "sub-netease-590536461-abc"}, 5},
		{Job{ID: "process:search:sub-netease-590536461-abc", BatchID: "sub-netease-590536461-abc"}, 5},
		{Job{ID: "search:trjob-abcdef0123456789", BatchID: "batch-1"}, 1},
		{Job{ID: "sub-backfill-590536461-b000"}, 10},
		{Job{ID: "ordinary-job"}, 10},
		{Job{ID: "sub-applemusic-charts-x", Priority: 7}, 7},
	}
	for _, tc := range cases {
		if got := EffectivePriority(tc.job); got != tc.want {
			t.Fatalf("EffectivePriority(%+v)=%d want %d", tc.job, got, tc.want)
		}
	}
}

func TestLegacyChartJobFollowupsKeepChartPriorityAcrossStages(t *testing.T) {
	repo, tasks := fixture(t)
	start := playlist(1000)
	start.JobID = "sub-applemusic-charts-legacy"
	start.BatchID = start.JobID
	start.Priority = 2
	result, err := repo.Start("start-legacy-chart", start)
	if err != nil || result.Job == nil {
		t.Fatal(result, err)
	}
	legacy := *result.Job
	legacy.Priority = 0 // simulate a job persisted before the priority field existed
	token := begin(t, tasks, start.JobID, "identify")
	in := handoff(3000)
	in.JobID = start.JobID
	followups, _, child, err := planFollowups(legacy, in, nil)
	if err != nil || len(followups) != 1 || followups[0].Spec.Priority != 2 {
		t.Fatalf("followups=%+v err=%v", followups, err)
	}
	if child == nil || child.Job == nil || child.Job.Priority != 2 {
		t.Fatalf("child=%+v", child)
	}
	if _, err := repo.Complete("complete-legacy-chart", token, in); err != nil {
		t.Fatal(err)
	}
	search, err := tasks.Get("search:" + start.JobID)
	if err != nil || search == nil || search.Priority != 2 {
		t.Fatalf("search=%+v err=%v", search, err)
	}
	childJob, err := repo.Job("search:" + start.JobID)
	if err != nil || childJob == nil || childJob.Priority != 2 {
		t.Fatalf("childJob=%+v err=%v", childJob, err)
	}
}
