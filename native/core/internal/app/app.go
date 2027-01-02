// Package app is the standalone MusicOps process: Pebble, the scheduler, and
// the read-only tracker client. It does not start Python.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/audiorelease"
	"github.com/wsdbb72/MusicOps/native/core/internal/configmigrate"
	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/listening"
	"github.com/wsdbb72/MusicOps/native/core/internal/livemigrate"
	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
	"github.com/wsdbb72/MusicOps/native/core/internal/reviewai"
	"github.com/wsdbb72/MusicOps/native/core/internal/roon"
	"github.com/wsdbb72/MusicOps/native/core/internal/scheduler"
	"github.com/wsdbb72/MusicOps/native/core/internal/tagwriteback"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/tokenledger"
	"github.com/wsdbb72/MusicOps/native/core/internal/trackersearch"
	"github.com/wsdbb72/MusicOps/native/core/internal/vault"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

// StartupLogger receives sanitized, stage-level progress while the native
// store opens. WAL replay happens synchronously inside Pebble, so the log
// records both sides of that call; if replay stalls, the last line identifies
// the stage without exposing credentials or request bodies.
type StartupLogger func(stage, detail string)

// App owns one native directory and its scheduler. Secrets stay in memory.
type App struct {
	Dir           string
	Backup        string
	password      string
	paused        bool
	engine        *dataengine.Engine
	tagWriteback  *tagwriteback.Service
	tasks         *taskrepo.Repository
	flows         *workflow.Repository
	runner        *scheduler.Coordinator
	searcher      *trackersearch.Client
	ledger        *tokenledger.Ledger
	spendSource   tokenledger.SpendSource
	reviews       *reviewai.Cache
	reviewModel   reviewai.Completer
	reviewModelMu sync.RWMutex
	// vault is the profile credential store. Its base is the profile
	// directory: the state directory is <profile>/state/native, so the
	// vault lives two levels up. Keys, cookies and tokens are only ever
	// read through it, never from the settings documents.
	vault *vault.Vault
	nowMu sync.RWMutex
	now   func() time.Time
	Wait  func(context.Context, time.Duration) error
	// playlistBases replaces a platform origin in tests. Production leaves it nil,
	// so a fetch uses the public host and never a caller-chosen remote server.
	playlistBases map[string]string
	// A large playlist preview and its immediate enqueue reuse one immutable
	// library listing. Per-track file state is still checked on every call.
	playlistEntriesMu     sync.Mutex
	playlistEntriesCache  []audiorelease.Entry
	playlistEntriesCached bool
	playlistEntriesAt     time.Time
	playlistIndexCache    playlistLibraryIndex
	playlistIndexCached   bool
	// Incremental library updates avoid a full 100k-record Pebble read on every
	// publish: the engine observer records changed album-audio records here and
	// the next playlist/Apple-chart lookup merges them into the cached listing.
	playlistPendingMu      sync.Mutex
	playlistPendingEntries map[string]audiorelease.Entry
	playlistPendingReload  bool
	playlistScanDirty      bool
	playlistScanMetaRoot   string
	playlistScanMetaFiles  map[string]cachedLibraryScan
	playlistScanMetaReady  bool
	// audioCacheRefsMu shares the queued-task cache-reference scan across
	// workers. Scanning 150k queued rows with one workflow lookup per task on
	// every staged write kept every scheduler slot blocked; queued references
	// are cached with a TTL and active-state references stay fresh.
	audioCacheRefsMu        sync.Mutex
	audioCacheQueuedRefs    []string
	audioCacheQueuedSet     map[string]struct{}
	audioCacheQueuedMaxLen  int
	audioCacheQueuedRefsAt  time.Time
	audioCacheQueuedLoading chan struct{}
	// neteaseBases replaces the NetEase API origin in tests, the same seam as
	// playlistBases. Production leaves it nil.
	neteaseBases map[string]string
	// appleMusicBases replaces the iTunes search, Apple Music web and amp-api
	// origins in tests. Production leaves it nil.
	appleMusicBases map[string]string
	qobuzClientMu   sync.Mutex
	qobuzClient     *qobuz.Client
	// JOOX's public track endpoint is the engine fallback when its rendered
	// card exists but the bundled bridge returns no URL. The two fields are
	// test seams; production leaves them empty and uses jooxTrackAPIBase.
	jooxAPIBaseURL string
	jooxHTTPClient *http.Client
	// missingAlbumFollowup is a test seam for the publish path's immediate
	// incomplete-album expansion. Production leaves it nil and uses the real
	// durable maintenance workflow queue.
	missingAlbumFollowup func(context.Context, map[string][]string) int
	// aiHTTPClient overrides the HTTP client the review model and the AI
	// connection test use. It is nil in production (aiclient.New then
	// uses http.DefaultClient); tests set it to a fake server's client
	// so a TLS test server is trusted. The same seam pattern as
	// searcher.Now and Wait above.
	aiHTTPClient *http.Client
	// lyricsFallbackBase and lyricsHTTPClient are test seams for the public
	// LRCLIB fallback used when the configured lyrics service returns masked
	// placeholders such as "****". Production leaves them empty.
	lyricsFallbackBase string
	lyricsHTTPClient   *http.Client
	// incomingAudioLimit is a test seam; zero uses audiorelease.MaxAudioBytes.
	incomingLimitOverride int64
	// allowCatalogLoopbackOverride 只供测试使用：打开后请求体才能把目录地址覆盖到
	// 本机回环测试服务；生产只允许服务端白名单配置的本机 MusicBrainz 地址。
	allowCatalogLoopbackOverride bool
	// allowDiscogsLoopbackOverride 只供测试使用：打开后请求体才能把 Discogs 覆盖地址
	// 指向本机测试服务，且覆盖地址不会读取或附加 Vault Token。
	allowDiscogsLoopbackOverride bool
	mu                           sync.Mutex
	secretGen                    map[string]uint64
	secretSeq                    uint64
	keyedMu                      sync.Mutex
	keyedLocks                   map[string]*keyedMutex
	lifeMu                       sync.Mutex
	lifeCtx                      context.Context
	lifeCancel                   context.CancelFunc
	lifeClosed                   bool
	libraryFilesMu               sync.Mutex
	wrapperBusyMu                sync.Mutex
	wrapperBusySince             time.Time
	libraryFilesRoot             string
	libraryFilesAt               time.Time
	libraryFilesCache            []string
	libraryFilesCached           bool
	subscriptionCheckMu          sync.Mutex
	subscriptionChecking         map[string]bool
	background                   sync.WaitGroup
	backgroundMu                 sync.Mutex
	backgroundActive             map[string]int
	duplicateMu                  sync.Mutex
	duplicateScanMu              sync.Mutex
	// quarantinePruneCooldownUntil 由 quarantinePruneMu 保护；连续无回收结果后
	// 在冷却期内跳过隔离区全量扫描，新写入合并回执时清零。
	quarantinePruneCooldownUntil time.Time
	scanInvalidMu                sync.Mutex
	scanInvalidSeq               uint64
	scanInvalidGen               map[string]uint64
	scanActivePaths              map[string]int
	duplicateScanStateMu         sync.Mutex
	duplicateScanRunning         bool
	duplicateScanCancel          context.CancelFunc
	duplicateScanReport          duplicateScanReport
	duplicateScanLatest          *duplicateScanResult
	neteaseRecoveryMu            sync.Mutex
	neteaseCookieMu              sync.Mutex
	neteaseCookieSavedAt         time.Time
	neteaseStatusRetryWait       time.Duration
	neteaseQRMu                  sync.Mutex
	neteaseQRSessions            map[string]neteaseQRSession
	// neteaseWeapiTestSecret is a test seam fixing the weapi AES secret so a
	// loopback fake server can decrypt QR requests. Production leaves it nil.
	neteaseWeapiTestSecret []byte
	playlistAuditMu        sync.Mutex
	proxySaveMu            sync.Mutex
	panicLogMu             sync.Mutex
	secrets                map[string]string
	deletedTorrents        map[string]struct{}
	proxyConfigErr         string
	stopSubs               chan struct{}
	stopReconcile          chan struct{}
	stopAutoReview         chan struct{}
	stopLibraryAuto        chan struct{}
	libraryAutomation      *libraryAutomationState
	autoReviewMu           sync.Mutex
	autoReviewRetryAt      map[string]time.Time
	autoReviewAttempts     map[string]int
	autoReviewRuntime      autoReviewRuntime
	jobCountRollup         jobCountCache
	subReusableMu          sync.Mutex
	subReusableLoaded      bool
	subReusableByBase      map[string]string
	// lastTokenRead bounds the background balance reads to one per site per
	// minute. The ledger's read hold only exists for failures; a successful
	// read leaves no trace there, and a 30-second ticker would otherwise read
	// every other sweep.
	reconcileMu   sync.Mutex
	listeningMu   sync.Mutex
	listeningSvc  *listening.Service
	trackReqMu    sync.Mutex
	trackReqStore *trackRequestStore
	lastTokenRead map[string]time.Time
	// solver is the managed FlareSolverr process. launchSolver builds the
	// child command; tests replace it so the supervisor can run without a
	// real solver binary.
	solver       solverRuntime
	launchSolver func(exe string) *exec.Cmd
	// engines are the bundled services this app started (go-music-dl,
	// FlareSolverr). engineMu guards the map and the start sequence.
	engineMu       sync.Mutex
	engines        map[engineName]*engineProcess
	engineStopCh   chan struct{}
	engineStopping bool
	// mediaSourcesSet is the lazily built MusicOps external-source client
	// set. mediaSourcesOverride is a test seam that points clients at fakes.
	mediaSourcesMu       sync.Mutex
	mediaSourcesSet      *mediaSources
	mediaSourcesOverride *mediaSources
	// mediaSimilar holds the in-memory sonic similarity/tag index. The state is
	// loaded lazily from media-similar/index.json; disk writes are serialized
	// outside mediaSimilarMu so readers are not blocked by large snapshots.
	mediaSimilarMu     sync.Mutex
	mediaSimilar       *mediaSimilarState
	mediaSimilarSaveMu sync.Mutex
	mediaSimilarGen    uint64
	// mediaScrobbleHTTPClient is a test seam; production lazily builds an
	// egress client that follows the configured outbound proxy.
	mediaScrobbleMu         sync.Mutex
	mediaScrobbleEgress     *http.Client
	mediaScrobbleHTTPClient *http.Client
	mediaLastFMBase         string
	mediaListenBrainzBase   string
	// librarySettingsMu guards the last successfully loaded/saved library settings
	// so transient store read errors do not silently fall back to the default dir.
	librarySettingsMu     sync.RWMutex
	cachedLibrarySettings *librarySettings
	// Roon extension state: one socket, the zone snapshot the page shows, and
	// the token Roon returned so a reconnect does not ask for approval again.
	roonMu     sync.Mutex
	roonClient *roon.Client
	roonState  string
	roonNote   string
	roonCore   roon.Info
	roonZones  []roon.Zone
	roonToken  string
	// roonService is the transport service the subscription used
	// (transport:2 on Roon 2.x, transport:1 on older cores).
	roonService string
	// roonGeneration discards a registration that finished after a newer
	// connect or a disconnect.
	roonGeneration int
	// roonReady closes when the current registration attempt settles.
	roonReady chan struct{}
	// roonStop ends the reconnect loop on Close.
	roonStop chan struct{}
	// migrationFailure is the reason a legacy profile was not imported at
	// startup. It is set once, before the scheduler serves, and reported by
	// GET /v1/migration. An empty value means nothing failed.
	migrationFailure string
	// Apple Music wrapper runtime and admin login state. The wrapper process
	// is loopback-only; login passwords and 2FA codes only live in memory.
	appleMusicWrapperMu          sync.Mutex
	appleMusicWrapperOpMu        sync.Mutex
	appleMusicWrapperProc        *appleMusicWrapperProcess
	appleMusicWrapperBase        string
	appleMusicWrapperLastAttempt time.Time
	appleMusicWrapperLastErr     string
	appleMusicLoginMu            sync.Mutex
	appleMusicLoginSessions      map[string]*appleMusicLoginSession
	appleMusicLoginLatest        string
	appleMusicLoginTTLOverride   time.Duration
	appleMusicAccountMaskedValue string
	appleMusicCookieStatusMu     sync.RWMutex
	appleMusicCookieStatus       *appleMusicCookieStatusCache
	lyricsBackfillMu             sync.Mutex
	lyricsBackfill               *lyricsBackfillRun
}

// Open creates the native store and starts the scheduler. Torrent bytes are
// not treated as an imported album.
func Open(dir, backup, password string) (*App, error) {
	return open(dir, backup, password, nil)
}

// OpenWithLogger is Open with bounded stage diagnostics for the desktop and
// container entrypoint. The callback must not log the password or payloads.
func OpenWithLogger(dir, backup, password string, logger StartupLogger) (*App, error) {
	return open(dir, backup, password, logger)
}

func open(dir, backup, password string, logger StartupLogger) (*App, error) {
	progress := func(stage, detail string) {
		if logger != nil {
			logger(stage, detail)
		}
	}
	progress("arguments", "validating state and backup directories")
	if len(password) < 16 || dir == "" || backup == "" {
		return nil, errors.New("state directory, backup directory and a password of at least 16 characters are required")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	profile := filepath.Dir(filepath.Dir(absDir))
	legacyDB := filepath.Join(profile, "state", "musicops.sqlite")
	// A broken legacy profile is input to the new build, not a reason to
	// refuse to start: the old SQLite file is only ever read, and a failure
	// here used to leave a desktop install unstartable with no way in
	// (P0-4). The failure is reported on GET /v1/migration and the next
	// start retries; nothing is deleted or overwritten.
	var migrationFailure string
	progress("native_store_open", "opening Pebble; WAL replay may be in progress")
	engine, err := dataengine.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open native Pebble store: %w", err)
	}
	progress("native_store_ready", "Pebble opened and schema checked")
	legacyInfo, legacyStatErr := os.Stat(legacyDB)
	hasLegacyDB := legacyStatErr == nil
	if hasLegacyDB {
		progress("legacy_config", "checking the optional legacy profile")
		// 复用已打开的 Pebble 实例，避免冷启动阶段重复开关并重放两次 WAL。
		var cfgErr error
		if filepath.Clean(absDir) == filepath.Clean(filepath.Join(profile, "state", "native")) {
			_, cfgErr = configmigrate.MaybeMigrateEngine(profile, engine)
		} else {
			_, cfgErr = configmigrate.MaybeMigrate(profile)
		}
		if cfgErr != nil {
			migrationFailure = "旧版配置迁移失败：" + scrub(cfgErr.Error())
			progress("legacy_config", migrationFailure)
		}
	}
	app := &App{Dir: dir, Backup: backup, password: password, engine: engine, tasks: taskrepo.New(engine), searcher: &trackersearch.Client{ReadInterval: 2 * time.Second}, now: time.Now, secrets: map[string]string{}, secretGen: map[string]uint64{}, autoReviewRetryAt: map[string]time.Time{}, libraryAutomation: &libraryAutomationState{}}
	app.initLifecycle()
	engine.SetChangeObserver(app.observeNativeChanges)
	app.tagWriteback = tagwriteback.New(engine, &tagWritebackBackend{app: app})
	progress("outbound_proxy", "loading saved proxy before the scheduler starts")
	if proxyErr := app.restoreOutboundProxy(); proxyErr != nil {
		progress("outbound_proxy", "saved proxy could not be applied; local services remain available")
	}
	progress("vault", "opening the encrypted credential vault")
	app.vault, err = vault.Open(filepath.Dir(filepath.Dir(absDir)))
	if err != nil {
		engine.Close()
		return nil, fmt.Errorf("open credential vault: %w", err)
	}
	app.ledger = tokenledger.New(engine)
	// The spend source is a file the operator writes (spend-proofs.jsonl
	// under the state directory). No file means no proofs and no behaviour
	// change; a real online ledger would replace this field with a source
	// that reads its own format.
	app.spendSource = tokenledger.NewFileSpendSource(filepath.Join(dir, "spend-proofs.jsonl"))
	app.reviews = reviewai.NewCache(2)
	// Wire the production review model from the saved AI settings, if any.
	// A missing or disabled configuration leaves reviewModel nil and the
	// search executor keeps its local-only classification.
	app.refreshReviewModel()
	app.flows = workflow.New(engine, app.tasks)
	app.loadPipelinePause()
	if hasLegacyDB {
		if cooledFailure, skip := app.liveMigrationInCooldown(legacyInfo); skip {
			migrationFailure = cooledFailure
			progress("legacy_migration", "skipping live migration during failure cooldown")
		} else {
			progress("legacy_migration", "importing the legacy profile into the native store")
			if backupErr := app.backupBeforeLiveMigration(); backupErr != nil {
				migrationFailure = "迁移前备份失败，旧库未导入：" + scrub(backupErr.Error())
				app.recordLiveMigrationFailure(legacyInfo, migrationFailure)
			} else if _, err = livemigrate.Activate(engine, profile, app.flows, app.ledger, app.currentNow()); err != nil {
				migrationFailure = "旧库导入失败，旧库与音乐文件未改动：" + scrub(err.Error())
				app.recordLiveMigrationFailure(legacyInfo, migrationFailure)
			} else {
				app.clearLiveMigrationFailure()
			}
		}
	}
	app.migrationFailure = migrationFailure
	runnerConfig := scheduler.DefaultConfig()
	// A recovered panic keeps its first frame in the task row; the whole
	// stack goes to panic.log, redacted the same way.
	runnerConfig.OnPanic = app.recordPanic
	// The global pause must stop every lane before it claims more work. A
	// handler-level wait alone still showed queued jobs as running workers.
	runnerConfig.BeforeClaim = app.waitIfPaused
	runnerConfig.BeforeExecute = func(ctx context.Context, task taskrepo.Task) (bool, error) {
		if err := app.waitIfPaused(ctx); err != nil {
			return false, err
		}
		prefix := "claim-gate-" + strconv.FormatInt(app.now().UnixNano(), 10)
		return app.flows.ReconcileClaimedSuperseded(prefix, task, app.now().UnixNano())
	}
	runnerConfig.BeginDomain = func(_ context.Context, task taskrepo.Task) (taskrepo.Domain, error) {
		if task.WorkflowJobID == "" {
			return nil, nil
		}
		return app.flows.ClaimedBeginDomain(task), nil
	}
	progress("scheduler_init", "creating bounded workflow queues")
	runner, err := scheduler.New(app.tasks, app.handlers(), runnerConfig)
	if err != nil {
		engine.Close()
		return nil, fmt.Errorf("create scheduler: %w", err)
	}
	if err = runner.SetWorkflowHooks(scheduler.WorkflowHooks{
		Block: func(requestID string, token taskrepo.Token, nowNS int64) error {
			_, err := app.flows.BlockUnregistered(requestID, token, nowNS)
			return err
		},
		Interrupt: func(requestID string, token taskrepo.Token, nowNS int64, reason string) error {
			if _, err := app.flows.Interrupt(requestID, token, nowNS, reason); err != nil {
				return err
			}
			if task, _ := app.tasks.Get(token.ID); task != nil && task.CancelRequested {
				// The process is gone and the user already requested cancellation.
				// There is no executor left to acknowledge it, so commit the final
				// cancelled edge instead of leaving recovery_required forever.
				_, _ = app.flows.Control(boundedReviewRequestID("cancel-interrupted-"+token.ID+"-"+token.Owner), task.WorkflowJobID, "cancel", nowNS)
			}
			return nil
		},
		Cancel: func(requestID string, token taskrepo.Token, nowNS int64) error {
			// A cancel that lands before the executor started: commit it as
			// the job's own terminal state instead of leaving the job behind.
			_, err := app.flows.Complete(requestID, token, workflow.Complete{
				Edge: workflow.EdgeTerminal, NextStage: "cancelled", TaskState: "cancelled",
				Message: "已取消；未开始的阶段不会继续", NowNS: nowNS,
			})
			if err == nil {
				app.forgetTaskRoot(token.ID)
			}
			return err
		},
		Timeout: app.recoverTimedOutTask,
	}); err != nil {
		engine.Close()
		return nil, fmt.Errorf("install workflow hooks: %w", err)
	}
	app.runner = runner
	// Recovery must finish before workers can claim. Starting both at once let
	// the scheduler execute an old queued retry while startup recovery was
	// changing the same workflow, producing hundreds of false
	// RECOVERY_REQUIRED reviews. Only the bounded running/recovery_required
	// scan stays synchronous: a large queued backlog (hundreds of thousands of
	// rows) is reconciled after scheduler_start in a throttled background pass
	// so workers become live within seconds. Claimed queued rows are still
	// guarded by BeforeExecute/ReconcileClaimedSuperseded.
	bootstrapDone := make(chan error, 1)
	app.startBackgroundContext("scheduler-bootstrap", func(ctx context.Context) {
		progress("tag_writeback", "recovering interrupted tag writeback runs")
		if _, recoverErr := app.tagWriteback.RecoverInterruptedContext(ctx); recoverErr != nil && !errors.Is(recoverErr, context.Canceled) {
			progress("tag_writeback", "recover tag writeback runs failed: "+scrub(recoverErr.Error()))
		}
		if ctx.Err() != nil {
			bootstrapDone <- nil
			return
		}
		progress("task_recovery", "recovering orphaned tasks before starting scheduler workers")
		app.recoverOrphanedTasks(ctx, runner.Owner(), progress)
		if ctx.Err() != nil {
			bootstrapDone <- nil
			return
		}
		progress("scheduler_start", "starting scheduler workers")
		if startErr := runner.Start(ctx); startErr != nil {
			progress("scheduler_start", "start scheduler failed: "+scrub(startErr.Error()))
			bootstrapDone <- startErr
			return
		}
		// Queued cleanup is bookkeeping only and never blocks the scheduler or
		// HTTP readiness. It is lifecycle-tracked so Close cancels it before
		// runner.Stop and engine shutdown, and it yields between pages to leave
		// storage and CPU for live workers.
		app.startBackgroundContext("queued-reconcile", func(reconcileCtx context.Context) {
			app.normalizeLegacyRetrySchedules(reconcileCtx, progress)
			if reconcileCtx.Err() != nil {
				return
			}
			app.reconcileSupersededQueuedTasks(reconcileCtx, progress)
		})
		bootstrapDone <- nil
	})
	select {
	case startErr := <-bootstrapDone:
		if startErr != nil {
			_ = app.Close()
			return nil, fmt.Errorf("start scheduler: %w", startErr)
		}
	case <-time.After(5 * time.Second):
		progress("task_recovery", "continuing startup recovery in background so HTTP /healthz is ready immediately")
	}
	app.stopSubs = make(chan struct{})
	stopSubs := app.stopSubs
	app.startBackground("published-root-reconcile", func() { app.reconcilePublishedRoots(stopSubs, time.Now(), progress) })
	app.startBackground("playlist-subscriptions", func() { app.runSubscriptions(stopSubs) })
	// Token reconciliation runs with the app: an unanswered spend must stop
	// blocking its site on evidence, not only on a 30-minute deadline.
	app.stopReconcile = make(chan struct{})
	stopReconcile := app.stopReconcile
	app.startBackground("token-reconcile", func() { app.runTokenReconciler(stopReconcile) })
	// Safe review items are retried by the core itself. Token checkpoints use
	// the deterministic pre-spend/reconciliation policy; uncertain effects are
	// never replayed and are resolved from ledger evidence or streaming fallback.
	app.stopAutoReview = make(chan struct{})
	stopAutoReview := app.stopAutoReview
	app.startBackground("auto-review", func() { app.runAutoReview(stopAutoReview) })
	app.startBackground("download-failure-recovery", func() { app.runDownloadFailureRecovery(stopSubs) })
	app.stopLibraryAuto = make(chan struct{})
	stopLibraryAuto := app.stopLibraryAuto
	app.startBackground("library-automation", func() { app.runLibraryAutomationScheduler(stopLibraryAuto) })
	// A managed solver is started once, in the background: a slow browser
	// start must not delay the UI, and the settings page reports the state.
	// Tracked in a.background so Close() waits for it and never races engineMu
	// or leaks a child process started during shutdown.
	app.engineStopCh = make(chan struct{})
	app.startBackground("auto-start-solver", func() { app.autoStartSolver() })
	if app.appleMusicWrapperBuiltinEnabled() && app.appleMusicWrapperBinary() != "" {
		app.startBackground("apple-music-wrapper", func() { _ = app.ensureAppleMusicWrapperBaseURL() })
	}
	// MusicOps is a Roon extension: with a stored token it rejoins on its own,
	// which is also what keeps it visible in Roon's Extensions list.
	app.startRoonSupervisor()
	if _, err := os.Stat(filepath.Join(app.Dir, "track-requests.json")); !os.IsNotExist(err) {
		store := app.trackRequestsStore()
		store.mu.Lock()
		app.recoverTrackStartsLocked(store)
		store.mu.Unlock()
	}
	progress("ready", "native store and scheduler are ready")
	return app, nil
}

const (
	preMigrationBackupReuseWindow = 24 * time.Hour
	liveMigrationFailureKey       = "app/migration/live-failure"
)

type liveMigrationFailureRecord struct {
	SourceSize      int64  `json:"source_size"`
	SourceModTimeNS int64  `json:"source_mtime_ns"`
	FailedAtNS      int64  `json:"failed_at_ns"`
	Attempts        int    `json:"attempts"`
	LastError       string `json:"last_error"`
}

func liveMigrationFailureCooldown(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return 15 * time.Minute
	case attempts == 2:
		return 30 * time.Minute
	default:
		return time.Hour
	}
}

func (a *App) liveMigrationInCooldown(legacyInfo os.FileInfo) (string, bool) {
	if a.engine == nil || legacyInfo == nil {
		return "", false
	}
	var raw []byte
	var found bool
	if err := a.engine.View(func(v *dataengine.View) error {
		var readErr error
		raw, found, readErr = v.Get([]byte(liveMigrationFailureKey))
		return readErr
	}); err != nil || !found {
		return "", false
	}
	var rec liveMigrationFailureRecord
	if json.Unmarshal(raw, &rec) != nil || rec.LastError == "" || rec.FailedAtNS <= 0 {
		return "", false
	}
	if rec.SourceSize != legacyInfo.Size() || rec.SourceModTimeNS != legacyInfo.ModTime().UnixNano() {
		return "", false
	}
	elapsed := a.currentNow().Sub(time.Unix(0, rec.FailedAtNS))
	if elapsed < 0 || elapsed >= liveMigrationFailureCooldown(rec.Attempts) {
		return "", false
	}
	return rec.LastError, true
}

func (a *App) recordLiveMigrationFailure(legacyInfo os.FileInfo, reason string) {
	if a.engine == nil || legacyInfo == nil || strings.TrimSpace(reason) == "" {
		return
	}
	var prevRaw []byte
	var found bool
	var prev liveMigrationFailureRecord
	if err := a.engine.View(func(v *dataengine.View) error {
		var readErr error
		prevRaw, found, readErr = v.Get([]byte(liveMigrationFailureKey))
		return readErr
	}); err == nil && found {
		_ = json.Unmarshal(prevRaw, &prev)
	}
	attempts := 1
	if prev.SourceSize == legacyInfo.Size() && prev.SourceModTimeNS == legacyInfo.ModTime().UnixNano() && prev.Attempts > 0 {
		attempts = prev.Attempts + 1
	}
	next := liveMigrationFailureRecord{
		SourceSize:      legacyInfo.Size(),
		SourceModTimeNS: legacyInfo.ModTime().UnixNano(),
		FailedAtNS:      a.currentNow().UnixNano(),
		Attempts:        attempts,
		LastError:       reason,
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return
	}
	cond := dataengine.Condition{Key: []byte(liveMigrationFailureKey), Absent: !found}
	if found {
		cond.Value = prevRaw
	}
	_, _ = a.engine.CompareAndSwap([]dataengine.Condition{cond}, []dataengine.Mutation{{Key: []byte(liveMigrationFailureKey), Value: encoded}})
}

func (a *App) clearLiveMigrationFailure() {
	if a.engine == nil {
		return
	}
	_, _ = a.engine.CompareAndSwap(nil, []dataengine.Mutation{{Key: []byte(liveMigrationFailureKey), Delete: true}})
}

// hasRecentPreMigrationBackup reports whether a valid non-empty pre-migration-*
// checkpoint already exists within preMigrationBackupReuseWindow, preventing
// crash-loop restarts from repeatedly copying the entire Pebble store.
func (a *App) hasRecentPreMigrationBackup(now time.Time) bool {
	entries, err := os.ReadDir(a.Backup)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "pre-migration-") {
			continue
		}
		dirPath := filepath.Join(a.Backup, entry.Name())
		children, readErr := os.ReadDir(dirPath)
		if readErr != nil || len(children) == 0 {
			continue
		}
		stamp := strings.TrimPrefix(entry.Name(), "pre-migration-")
		var createdAt time.Time
		if parsed, parseErr := time.Parse("20060102-150405.000000000", stamp); parseErr == nil {
			createdAt = parsed
		} else if parsed, parseErr := time.Parse("20060102-150405", stamp); parseErr == nil {
			createdAt = parsed
		} else if info, infoErr := entry.Info(); infoErr == nil {
			createdAt = info.ModTime().UTC()
		} else {
			continue
		}
		age := now.UTC().Sub(createdAt)
		if age >= -5*time.Minute && age <= preMigrationBackupReuseWindow {
			return true
		}
	}
	return false
}

// backupBeforeLiveMigration copies the current store into the backup
// directory before a legacy import writes into it. A first successful import
// already leaves both the receipt and this backup, so later starts skip the
// copy: the legacy database is never removed, and copying the whole store on
// every start would be a real cost.
func (a *App) backupBeforeLiveMigration() error {
	if _, found, err := livemigrate.Read(a.engine); err != nil || found {
		return err
	}
	if err := os.MkdirAll(a.Backup, 0o700); err != nil {
		return err
	}
	now := a.currentNow()
	if a.hasRecentPreMigrationBackup(now) {
		return nil
	}
	destination := filepath.Join(a.Backup, "pre-migration-"+now.UTC().Format("20060102-150405.000000000"))
	return a.engine.Checkpoint(destination)
}

// handlers are the executors this process runs. publish_album only
// verifies an already-imported local library record: saving a torrent or a
// fixture must not be registered as an audio download.
func (a *App) handlers() map[string]scheduler.Handler {
	return map[string]scheduler.Handler{
		workflow.CommandIdentify: a.whenPipelineRunning(a.identify),
		workflow.CommandSnapshot: a.whenPipelineRunning(a.identify),
		workflow.CommandSearch:   a.whenPipelineRunning(a.search),
		workflow.CommandProcess:  a.whenPipelineRunning(a.acquire),
		workflow.CommandDownload: a.whenPipelineRunning(a.download),
		workflow.CommandPublish:  a.whenPipelineRunning(a.publish),
		transcodeCommand:         a.whenPipelineRunning(a.transcode),
	}
}

// whenPipelineRunning closes the small race between claiming a task and a
// pause arriving just before its executor starts. Existing work is allowed to
// reach its next safe checkpoint; the executor itself starts only while the
// global pipeline is running.
func (a *App) whenPipelineRunning(handler scheduler.Handler) scheduler.Handler {
	return func(ctx context.Context, execution *scheduler.Execution, payload []byte) (scheduler.Outcome, error) {
		if err := a.waitIfPaused(ctx); err != nil {
			return scheduler.Outcome{}, err
		}
		return handler(ctx, execution, payload)
	}
}

func (a *App) startBackground(name string, fn func()) {
	a.startBackgroundContext(name, func(context.Context) { fn() })
}

func (a *App) backgroundSnapshot() map[string]int {
	a.backgroundMu.Lock()
	defer a.backgroundMu.Unlock()
	out := make(map[string]int, len(a.backgroundActive))
	for name, count := range a.backgroundActive {
		out[name] = count
	}
	return out
}

// Close stops workers and closes Pebble. It does not delete imported rows.
func (a *App) Close() error {
	if a == nil {
		return nil
	}
	a.cancelLifecycle()
	a.mu.Lock()
	stop := a.stopSubs
	stopReconcile := a.stopReconcile
	stopAutoReview := a.stopAutoReview
	stopLibraryAuto := a.stopLibraryAuto
	var engineStopCh chan struct{}
	if !a.engineStopping {
		a.engineStopping = true
		engineStopCh = a.engineStopCh
	}
	a.stopSubs = nil
	a.stopReconcile = nil
	a.stopAutoReview = nil
	a.stopLibraryAuto = nil
	a.mu.Unlock()
	if engineStopCh != nil {
		close(engineStopCh)
	}
	if stop != nil {
		close(stop)
	}
	if stopReconcile != nil {
		close(stopReconcile)
	}
	if stopAutoReview != nil {
		close(stopAutoReview)
	}
	if stopLibraryAuto != nil {
		close(stopLibraryAuto)
	}
	a.cancelDuplicateScan()
	if a.libraryAutomation != nil {
		a.libraryAutomation.stop()
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 15*time.Second)
		a.libraryAutomation.wait(waitCtx)
		cancelWait()
	}

	var shutdownErr error
	backgroundDone := make(chan struct{})
	go func() {
		a.background.Wait()
		close(backgroundDone)
	}()
	backgroundCtx, cancelBackground := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelBackground()
	backgroundTimedOut := false
	select {
	case <-backgroundDone:
	case <-backgroundCtx.Done():
		// 后台等待超时后仍需继续停止执行器与托管子进程，避免孤儿进程和资源泄漏。
		backgroundTimedOut = true
		shutdownErr = fmt.Errorf("%w: background tasks still running: %v", scheduler.ErrShutdownPending, a.backgroundSnapshot())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runnerStopped := true
	if a.runner != nil {
		if err := a.runner.Stop(ctx); err != nil {
			runnerStopped = false
			shutdownErr = errors.Join(shutdownErr, err)
		}
	}
	// Helper processes stay alive until every executor has stopped using them.
	// Shutting them down first made an in-flight transcode/download observe a
	// dead engine while its task was still writing durable progress.
	a.stopManagedSolver()
	a.stopEngines()
	a.stopAppleMusicWrapper()
	a.closeRoon()
	if !runnerStopped || backgroundTimedOut {
		// A timed-out executor or background task still owns the Pebble store.
		// Closing it underneath that goroutine turns an orderly shutdown into
		// corrupt task writes; the process exit is safer, and startup recovery
		// will reconcile the durable owner on the next launch.
		return shutdownErr
	}
	if err := a.engine.Close(); err != nil {
		return errors.Join(shutdownErr, err)
	}
	return shutdownErr
}

// currentNow 线程安全地读取并返回当前时间，避免并发测试替换时钟函数触发数据竞争。
func (a *App) currentNow() time.Time {
	a.nowMu.RLock()
	fn := a.now
	a.nowMu.RUnlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

// setNow 线程安全地替换时钟函数（用于测试注入可控时钟）。
func (a *App) setNow(fn func() time.Time) {
	a.nowMu.Lock()
	a.now = fn
	a.nowMu.Unlock()
}

func (a *App) remember(jobID, cookie string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	gen := a.nextSecretGenerationLocked(jobID)
	if cookie == "" {
		delete(a.secrets, jobID)
		return gen
	}
	a.secrets[jobID] = cookie
	return gen
}

func (a *App) secret(jobID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.secrets[jobID]
}

const maxSecretGenerations = 2048

func (a *App) nextSecretGenerationLocked(key string) uint64 {
	if a.secretGen == nil {
		a.secretGen = map[string]uint64{}
	}
	a.secretSeq++
	gen := a.secretSeq
	a.secretGen[key] = gen
	if len(a.secretGen) > maxSecretGenerations {
		// 先清理已没有对应凭据的旧版本号；全局递增版本号保证清理后重新写入
		// 不会复用旧版本，因此不会破坏失败回滚的 CAS 判定。
		for k := range a.secretGen {
			if k == key {
				// 当前 key 的凭据由调用方在返回后写入，不能在这里当作无活跃凭据清理。
				continue
			}
			if _, active := a.secrets[k]; !active {
				delete(a.secretGen, k)
			}
		}
		// 仍然超出上限时按最旧版本淘汰，并且必须连同凭据一起清理：
		// 只删 secretGen 会让 forgetSearchVersions 的版本判定失效，使旧 Cookie
		// 在失败回滚时永远留在内存里。
		for len(a.secretGen) > maxSecretGenerations {
			victim := ""
			var oldest uint64
			for k, g := range a.secretGen {
				if k == key {
					continue
				}
				if victim == "" || g < oldest {
					victim, oldest = k, g
				}
			}
			if victim == "" {
				break
			}
			delete(a.secretGen, victim)
			delete(a.secrets, victim)
		}
	}
	return gen
}

func (a *App) rememberDownload(jobID, site, value string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := jobID + "/" + site
	gen := a.nextSecretGenerationLocked(key)
	if value == "" {
		delete(a.secrets, key)
		return gen
	}
	a.secrets[key] = value
	return gen
}

// forgetSearchVersions 只回滚调用方自己写入的凭据版本；期间有新请求写入更高版本时保留新凭据。
func (a *App) forgetSearchVersions(jobID string, cookieGen, dicmusicGen, orpheusGen uint64) {
	if jobID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, gen := range map[string]uint64{
		jobID:               cookieGen,
		jobID + "/dicmusic": dicmusicGen,
		jobID + "/orpheus":  orpheusGen,
	} {
		if gen == 0 || a.secretGen[key] != gen {
			continue
		}
		delete(a.secrets, key)
		delete(a.secretGen, key)
	}
}

func (a *App) forget(jobID string) {
	if jobID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, key := range []string{jobID, jobID + "/dicmusic", jobID + "/orpheus"} {
		delete(a.secrets, key)
		delete(a.secretGen, key)
	}
}

func (a *App) forgetTaskRoot(taskID string) {
	if taskID == "" || a.tasks == nil || a.flows == nil {
		return
	}
	task, err := a.tasks.Get(taskID)
	if err != nil || task == nil || task.WorkflowJobID == "" {
		return
	}
	if job, err := a.flows.Job(task.WorkflowJobID); err == nil && job != nil && job.RootID != "" {
		a.forget(job.RootID)
	}
	a.forget(task.WorkflowJobID)
}

func (a *App) markTorrentDeletedByControl(jobID string) {
	if jobID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.deletedTorrents == nil {
		a.deletedTorrents = map[string]struct{}{}
	}
	a.deletedTorrents[jobID] = struct{}{}
}

func (a *App) unmarkTorrentDeletedByControl(jobID string) {
	if jobID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.deletedTorrents, jobID)
}

func (a *App) consumeTorrentDeletedByControl(jobID string) bool {
	if jobID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.deletedTorrents[jobID]; ok {
		delete(a.deletedTorrents, jobID)
		return true
	}
	return false
}
