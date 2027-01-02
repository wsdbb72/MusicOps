// Package scheduler keeps independent bounded lanes full without waiting for
// a wave's slowest task. Production handlers are registered by the application;
// this package contains no demo handler or success-producing placeholder.
package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
)

var ErrCancelled = errors.New("cancelled at an execution checkpoint")
var ErrRequeued = errors.New("read-only execution requeued after a local stale conflict")

// secretShape matches the credential query keys an upstream error string can
// quote. The task store never holds the secret itself; only the shape.
var secretShape = regexp.MustCompile(`(?i)(authkey|torrent_pass|cookie|password|usetoken)=[^&\s"']*`)

// panicError keeps a recovered panic together with the stack that produced it.
type panicError struct {
	value string
	stack string
}

func (p *panicError) Error() string { return "执行器崩溃: " + p.value }

// frame is the first line of the panic stack that names a function, which is
// enough to locate the executor without storing a whole trace in health.
func (p *panicError) frame() string {
	lines := strings.Split(p.stack, "\n")
	for i, line := range lines {
		// A Go stack prints the function on one line and "<file>.go:<line>"
		// on the next. The first file line after the panic belongs to the
		// executor that panicked.
		if i == 0 || !strings.Contains(line, ".go:") {
			continue
		}
		name := strings.TrimSpace(lines[i-1])
		if strings.HasPrefix(name, "panic(") || strings.HasPrefix(name, "runtime.") {
			continue
		}
		return clip(strings.TrimSpace(name), 160) + " @ " + clip(strings.TrimSpace(line), 160)
	}
	return ""
}

var ErrShutdownPending = errors.New("owned execution has not reached shutdown")

type Outcome struct {
	State               string
	Payload             []byte
	ErrorClass, Message string
	Followups           []taskrepo.NewTask
}

// A handler returns only after all of its owned child work has stopped. An
// unclassified error/panic requires reconciliation; it is never blindly retried.
type Handler func(context.Context, *Execution, []byte) (Outcome, error)
type Config struct {
	Limits           map[string]int
	ProgressInterval time.Duration
	// OnPanic receives a recovered panic value and its full stack. The task
	// message only ever carries the first frame; the stack belongs in a log
	// the operator can read, not in a task row that is shown in the UI.
	OnPanic func(value, stack string)
	// BeforeClaim lets the application stop new ownership when a global
	// control (for example the maintenance pause switch) is active. Tasks
	// stay queued instead of appearing as claimed workers.
	BeforeClaim func(context.Context) error
	// BeforeExecute validates a claimed workflow task against current job
	// ownership before it crosses Begin. Returning skip records a safe
	// cancellation of a superseded task and leaves the current job alone.
	BeforeExecute func(context.Context, taskrepo.Task) (bool, error)
	// BeginDomain is evaluated by taskrepo.BeginOwned in the same CAS that
	// changes claimed -> started. It closes the Check/Begin time-of-check to
	// time-of-use window for workflow-owned tasks.
	BeginDomain func(context.Context, taskrepo.Task) (taskrepo.Domain, error)
	// TaskIdleTimeout bounds how long a running execution may go without any
	// checkpoint heartbeat before the watchdog cancels it. Zero disables the
	// watchdog (used by narrow unit tests). DefaultConfig enables it.
	TaskIdleTimeout time.Duration
	// WatchdogInterval controls how often the idle watchdog inspects active
	// executions. It is only used when TaskIdleTimeout is positive.
	WatchdogInterval time.Duration
}

func DefaultConfig() Config {
	return Config{
		Limits:           map[string]int{"identify": 4, "publish": 1, "transcode": 1, "aux": 4, "download": 3},
		ProgressInterval: 500 * time.Millisecond,
		TaskIdleTimeout:  15 * time.Minute,
		WatchdogInterval: 15 * time.Second,
	}
}

// schedulerLanes is the exact set of queue lanes the coordinator runs. The
// download lane is separate from aux on purpose: a multi-hour torrent download
// must not consume one of the two aux slots the identify/acquire stages need
// for short site reads (D6).
var schedulerLanes = []string{"identify", "publish", "transcode", "aux", "download"}

type Health struct {
	Owner    string            `json:"owner"`
	Stopping bool              `json:"stopping"`
	Active   map[string]string `json:"active"`
	Errors   map[string]string `json:"errors"`
}

// WorkflowHooks let a missing executor record that fact on the workflow job.
// Without them, a workflow-owned task is left running instead of reported complete.
type WorkflowHooks struct {
	Block     func(requestID string, token taskrepo.Token, nowNS int64) error
	Interrupt func(requestID string, token taskrepo.Token, nowNS int64, reason string) error
	// Cancel commits a cancelled workflow-owned task. The generic Finish
	// refuses workflow tasks (ErrWorkflowOwned), so without this hook a
	// cancel that lands before the executor runs — at the before_execute
	// checkpoint — left the job in "downloading" (or whatever stage) with
	// no live executor and no way out.
	Cancel func(requestID string, token taskrepo.Token, nowNS int64) error
	// Timeout lets the application safely settle a running task whose
	// execution was cancelled by the idle watchdog. Returning handled=false
	// falls back to the ordinary interrupt transition. The hook must leave
	// the task owned by no executor (queued for a backed-off retry, or in
	// recovery_required) before the worker slot is released.
	Timeout func(requestID string, token taskrepo.Token, nowNS int64, reason string) (handled bool, err error)
}

type activeRun struct {
	token        taskrepo.Token
	lane         string
	cancel       context.CancelFunc
	lastActivity time.Time
	timedOut     bool
	reason       string
}

type laneClaimState struct {
	mu     sync.Mutex
	cursor int
}

type Coordinator struct {
	repo     *taskrepo.Repository
	config   Config
	handlers map[string]Handler
	hooks    WorkflowHooks
	owner    string
	mu       sync.Mutex
	cancel   context.CancelFunc
	ctx      context.Context
	done     chan struct{}
	active   map[string]string
	runs     map[string]*activeRun
	failures map[string]string
	// laneClaims is populated once in New and read-only thereafter; each lane
	// holds its own mutex and rotation cursor so lanes never contend or race.
	laneClaims map[string]*laneClaimState
}

// fairClaimSchedule rotates queued priorities for every execution lane where
// strict priority order lets an old high-priority backlog starve chart (p2)
// or subscription work. The weight of a priority is its repetition count
// (p1,p2,p5 get 2 slots each per 8 claims, p10 and p50 one each). Tiers are
// interleaved so the chart tier is reached within the first few claims instead
// of filling every slot with a 187k-row p1 backlog.
var fairClaimSchedule = map[string][]int{
	"identify":  {1, 2, 5, 10, 50, 1, 2, 5},
	"publish":   {1, 2, 5, 10, 50, 1, 2, 5},
	"transcode": {1, 2, 5, 10, 50, 1, 2, 5},
	"aux":       {1, 2, 5, 10, 50, 1, 2, 5},
	"download":  {1, 2, 5, 10, 50, 1, 2, 5},
}

func nonce() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("OS random source unavailable")
	}
	return hex.EncodeToString(value[:])
}
func New(repo *taskrepo.Repository, handlers map[string]Handler, config Config) (*Coordinator, error) {
	if repo == nil || len(config.Limits) != len(schedulerLanes) || config.Limits["publish"] != 1 || config.ProgressInterval <= 0 {
		return nil, errors.New("invalid bounded scheduler configuration")
	}
	for _, lane := range schedulerLanes {
		if config.Limits[lane] < 1 || config.Limits[lane] > 8 {
			return nil, errors.New("invalid lane capacity")
		}
	}
	copied := map[string]Handler{}
	for name, handler := range handlers {
		if handler == nil {
			return nil, errors.New("nil executor")
		}
		copied[name] = handler
	}
	limits := map[string]int{}
	for lane, value := range config.Limits {
		limits[lane] = value
	}
	config.Limits = limits
	if config.TaskIdleTimeout > 0 && config.WatchdogInterval <= 0 {
		config.WatchdogInterval = time.Second
		if config.WatchdogInterval > config.TaskIdleTimeout {
			config.WatchdogInterval = config.TaskIdleTimeout
		}
	}
	laneClaims := make(map[string]*laneClaimState, len(schedulerLanes))
	for _, lane := range schedulerLanes {
		laneClaims[lane] = &laneClaimState{}
	}
	return &Coordinator{
		repo: repo, handlers: copied, config: config, owner: nonce(), done: make(chan struct{}),
		active: map[string]string{}, runs: map[string]*activeRun{}, failures: map[string]string{},
		laneClaims: laneClaims,
	}, nil
}

// Owner identifies this scheduler incarnation. Tasks carrying another owner
// can no longer have a live executor in this process and are recovered at
// startup after the process-level single-instance lock has been acquired.
func (c *Coordinator) Owner() string { return c.owner }
func (c *Coordinator) SetWorkflowHooks(hooks WorkflowHooks) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return errors.New("workflow hooks must be installed before the scheduler starts")
	}
	c.hooks = hooks
	return nil
}

func (c *Coordinator) Start(parent context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return errors.New("coordinator already started")
	}
	ctx, cancel := context.WithCancel(parent)
	c.cancel = cancel
	c.ctx = ctx
	var workers sync.WaitGroup
	for lane, limit := range c.config.Limits {
		for i := 0; i < limit; i++ {
			workers.Add(1)
			go func(lane string) { defer workers.Done(); c.worker(ctx, lane) }(lane)
		}
	}
	if c.config.TaskIdleTimeout > 0 {
		workers.Add(1)
		go func() { defer workers.Done(); c.watchdog(ctx) }()
	}
	go func() { workers.Wait(); close(c.done) }()
	return nil
}

// watchdog cancels executions that have stopped sending heartbeats. The
// per-execution context passed to the handler is cancelled, the handler must
// return promptly, and execute() records the safe recovery transition before
// returning the worker slot to its lane.
func (c *Coordinator) watchdog(ctx context.Context) {
	interval := c.config.WatchdogInterval
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := time.Now()
		var candidates []*activeRun
		c.mu.Lock()
		for _, run := range c.runs {
			if run.timedOut {
				continue
			}
			if now.Sub(run.lastActivity) < c.config.TaskIdleTimeout {
				continue
			}
			candidates = append(candidates, run)
		}
		c.mu.Unlock()
		for _, run := range candidates {
			// A paused execution is intentionally waiting for an operator, not
			// stuck. Check repo state BEFORE marking timedOut so execute() can
			// never observe a false timeout while a paused run is being checked.
			if task, err := c.repo.Get(run.token.ID); err == nil && task != nil && matchesTaskToken(task, run.token) && (task.State == "paused" || task.PauseRequested) {
				c.mu.Lock()
				if c.runs[run.token.ID] == run && !run.timedOut {
					run.lastActivity = time.Now()
				}
				c.mu.Unlock()
				continue
			}
			shouldCancel := false
			c.mu.Lock()
			if c.runs[run.token.ID] == run && !run.timedOut && time.Since(run.lastActivity) >= c.config.TaskIdleTimeout {
				run.timedOut = true
				run.reason = fmt.Sprintf("执行超过 %s 无心跳，已安全取消并回收执行线程", c.config.TaskIdleTimeout)
				shouldCancel = true
			}
			c.mu.Unlock()
			if shouldCancel {
				run.cancel()
			}
		}
	}
}

func matchesTaskToken(task *taskrepo.Task, token taskrepo.Token) bool {
	return task != nil && task.Owner == token.Owner && task.Fence == token.Fence
}
func (c *Coordinator) Stop(ctx context.Context) error {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ErrShutdownPending
	}
}
func (c *Coordinator) Health() Health {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := map[string]string{}
	failures := map[string]string{}
	for key, value := range c.active {
		active[key] = value
	}
	for key, value := range c.failures {
		failures[key] = value
	}
	stopping := c.ctx != nil && c.ctx.Err() != nil
	return Health{Owner: c.owner, Stopping: stopping, Active: active, Errors: failures}
}
func (c *Coordinator) failure(lane string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.failures, lane)
	} else {
		c.failures[lane] = failureDetail(err)
	}
}

// failureDetail is what the health view keeps for one lane. Storing only the
// error type ("%T") told an operator that something failed but never what,
// which made "执行已退出" unactionable (P1-3). The text is scrubbed and
// bounded, and a panic keeps the first frame of its stack.
func failureDetail(err error) string {
	if err == nil {
		return ""
	}
	var panicked *panicError
	if errors.As(err, &panicked) {
		return clip(detailText(panicked.value)+" "+panicked.frame(), 400)
	}
	return clip(detailText(err.Error()), 400)
}

// detailText removes the credential shapes an executor error may quote and
// collapses whitespace so a message stays one line in the task list.
func detailText(value string) string {
	value = secretShape.ReplaceAllString(value, "$1=redacted")
	value = strings.Join(strings.Fields(value), " ")
	return value
}

func clip(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "…"
}
func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
func (c *Coordinator) worker(ctx context.Context, lane string) {
	for ctx.Err() == nil {
		if c.config.BeforeClaim != nil {
			if err := c.config.BeforeClaim(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				c.failure(lane, err)
				if !wait(ctx, 100*time.Millisecond) {
					return
				}
				continue
			}
		}
		changed := c.repo.Changes()
		var result taskrepo.Result
		var err error
		if _, fair := fairClaimSchedule[lane]; fair {
			var ok bool
			result, ok = c.claimFair(ctx, lane)
			if !ok {
				return
			}
		} else {
			requestID := "claim-" + nonce()
			// Retry a storage uncertainty using the same intent ID, not another claim.
			for {
				result, err = c.repo.Claim(requestID, lane, c.owner, time.Now().UnixNano())
				if err == nil {
					c.failure(lane, nil)
					break
				}
				c.failure(lane, err)
				if !wait(ctx, 100*time.Millisecond) {
					return
				}
			}
		}
		if result.Task == nil {
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-time.After(time.Second):
			}
			continue
		}
		if c.config.BeforeExecute != nil {
			skip, gateErr := c.config.BeforeExecute(ctx, *result.Task)
			if gateErr != nil {
				c.failure(lane, gateErr)
				token := taskrepo.Token{ID: result.Task.ID, Owner: result.Task.Owner, Fence: result.Task.Fence}
				_, releaseErr := c.repo.ReleaseClaim("gate-release-"+nonce(), token, time.Now().UnixNano())
				if releaseErr != nil && !errors.Is(releaseErr, taskrepo.ErrStale) {
					c.failure(lane, releaseErr)
				}
				if !wait(ctx, 100*time.Millisecond) {
					return
				}
				continue
			}
			if skip {
				continue
			}
		}
		c.execute(ctx, *result.Task)
	}
}

// claimFair rotates claims across the lane's weighted priority schedule.
// It returns ok=false only when ctx ended. A nil Task with ok=true means no
// tier had a claimable row and the caller should wait for a change.
func (c *Coordinator) claimFair(ctx context.Context, lane string) (taskrepo.Result, bool) {
	schedule := fairClaimSchedule[lane]
	state := c.laneClaims[lane]
	if state == nil {
		state = &laneClaimState{}
	}
	state.mu.Lock()
	locked := true
	defer func() {
		if locked {
			state.mu.Unlock()
		}
	}()
	start := state.cursor
	triedEmpty := make(map[int]bool, len(schedule))
	for offset := 0; offset < len(schedule); offset++ {
		index := (start + offset) % len(schedule)
		priority := schedule[index]
		if triedEmpty[priority] {
			continue
		}
		requestID := "claim-" + nonce()
		var result taskrepo.Result
		var err error
		for {
			result, err = c.repo.ClaimPriority(requestID, lane, priority, c.owner, time.Now().UnixNano())
			if err == nil {
				c.failure(lane, nil)
				break
			}
			c.failure(lane, err)
			// Never hold the lane lock while backing off.
			state.mu.Unlock()
			locked = false
			if !wait(ctx, 100*time.Millisecond) {
				return taskrepo.Result{}, false
			}
			state.mu.Lock()
			locked = true
		}
		if result.Task != nil {
			state.cursor = (index + 1) % len(schedule)
			return result, true
		}
		triedEmpty[priority] = true
	}
	// Release lane lock before fallback claim so retries never block other workers.
	state.mu.Unlock()
	locked = false
	// Fallback preserves legacy behavior for any priority tier not listed in
	// the weighted schedule (for example an operator-supplied custom value).
	requestID := "claim-" + nonce()
	for {
		result, err := c.repo.Claim(requestID, lane, c.owner, time.Now().UnixNano())
		if err == nil {
			c.failure(lane, nil)
			return result, true
		}
		c.failure(lane, err)
		if !wait(ctx, 100*time.Millisecond) {
			return taskrepo.Result{}, false
		}
	}
}

func (c *Coordinator) execute(ctx context.Context, claimed taskrepo.Task) {
	token := taskrepo.Token{ID: claimed.ID, Owner: claimed.Owner, Fence: claimed.Fence}
	taskCtx, taskCancel := context.WithCancel(ctx)
	defer taskCancel()
	run := &activeRun{token: token, lane: claimed.Lane, cancel: taskCancel, lastActivity: time.Now()}
	c.mu.Lock()
	hooks := c.hooks
	c.active[claimed.ID] = claimed.Lane
	c.runs[claimed.ID] = run
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.active, claimed.ID)
		if c.runs[claimed.ID] == run {
			delete(c.runs, claimed.ID)
		}
		c.mu.Unlock()
	}()
	ctx = taskCtx
	beginID := "begin-" + nonce()
	for {
		if ctx.Err() != nil {
			current, err := c.repo.Get(token.ID)
			if err == nil && current != nil && current.Owner == token.Owner && current.Fence == token.Fence {
				if current.Execution == "claimed" {
					_, err = c.repo.ReleaseClaim("release-"+nonce(), token, time.Now().UnixNano())
				} else if current.Execution == "started" {
					err = c.interrupt(hooks, token, "启动交接期间退出，等待核对执行记录")
				}
			}
			if err != nil && !errors.Is(err, taskrepo.ErrStale) {
				c.failure(claimed.Lane, err)
			}
			return
		}
		changed := c.repo.Changes()
		current, err := c.repo.Get(claimed.ID)
		if err != nil {
			c.failure(claimed.Lane, err)
			if !wait(ctx, 100*time.Millisecond) {
				continue
			}
			continue
		}
		if current == nil || current.Owner != token.Owner || current.Fence != token.Fence {
			return
		}
		if current.Execution == "started" {
			receipt, queryErr := c.repo.Request(beginID)
			if queryErr == nil && receipt.State == "COMMITTED" {
				break
			}
			if queryErr != nil {
				c.failure(claimed.Lane, queryErr)
				wait(ctx, 100*time.Millisecond)
				continue
			}
			return
		}
		if current.Execution != "claimed" {
			return
		}
		if current.PauseRequested {
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		beginDomain := taskrepo.Domain(nil)
		if c.config.BeginDomain != nil {
			var domainErr error
			beginDomain, domainErr = c.config.BeginDomain(ctx, *current)
			if domainErr != nil {
				c.failure(claimed.Lane, domainErr)
				if _, releaseErr := c.repo.ReleaseClaim("begin-domain-release-"+nonce(), token, time.Now().UnixNano()); releaseErr != nil && !errors.Is(releaseErr, taskrepo.ErrStale) {
					c.failure(claimed.Lane, releaseErr)
				}
				return
			}
		}
		if beginDomain != nil {
			_, err = c.repo.BeginOwned(beginID, token, time.Now().UnixNano(), beginDomain)
		} else {
			_, err = c.repo.Begin(beginID, token, time.Now().UnixNano())
		}
		if err == nil {
			break
		}
		if errors.Is(err, taskrepo.ErrStale) {
			// Re-run the authoritative gate after any Begin CAS conflict. It
			// either cancels a now-superseded claim or leaves the still-current
			// claim queued for one fresh Begin attempt.
			if c.config.BeforeExecute != nil {
				fresh, getErr := c.repo.Get(claimed.ID)
				if getErr != nil {
					c.failure(claimed.Lane, getErr)
					if _, releaseErr := c.repo.ReleaseClaim("begin-gate-release-"+nonce(), token, time.Now().UnixNano()); releaseErr != nil && !errors.Is(releaseErr, taskrepo.ErrStale) {
						c.failure(claimed.Lane, releaseErr)
					}
					return
				}
				if fresh == nil || fresh.Owner != token.Owner || fresh.Fence != token.Fence {
					return
				}
				skip, gateErr := c.config.BeforeExecute(ctx, *fresh)
				if gateErr != nil || skip {
					if gateErr != nil {
						c.failure(claimed.Lane, gateErr)
						if _, releaseErr := c.repo.ReleaseClaim("begin-gate-release-"+nonce(), token, time.Now().UnixNano()); releaseErr != nil && !errors.Is(releaseErr, taskrepo.ErrStale) {
							c.failure(claimed.Lane, releaseErr)
						}
					}
					return
				}
			}
			beginID = "begin-" + nonce()
			continue
		}
		c.failure(claimed.Lane, err)
		if !wait(ctx, 100*time.Millisecond) {
			continue
		}
	}
	execution := &Execution{
		repo: c.repo, token: token, interval: c.config.ProgressInterval,
		touch: func() {
			c.mu.Lock()
			if c.runs[claimed.ID] == run {
				run.lastActivity = time.Now()
			}
			c.mu.Unlock()
		},
	}
	outcome, err := c.invoke(ctx, execution, claimed)
	if c.runTimedOut(claimed.ID, run) {
		c.mu.Lock()
		reason := run.reason
		c.mu.Unlock()
		if reason == "" {
			reason = "执行长时间无心跳，已安全取消并回收执行线程"
		}
		handled := false
		if hooks.Timeout != nil {
			var hookErr error
			handled, hookErr = hooks.Timeout("timeout-recover-"+nonce(), token, time.Now().UnixNano(), reason)
			if hookErr != nil && !errors.Is(hookErr, taskrepo.ErrStale) {
				c.failure(claimed.Lane, hookErr)
			}
		}
		if !handled {
			if persist := c.interrupt(hooks, token, reason); persist != nil && !errors.Is(persist, taskrepo.ErrStale) {
				c.failure(claimed.Lane, persist)
			}
		}
		return
	}
	if ctx.Err() != nil || (err != nil && !errors.Is(err, ErrCancelled)) {
		reason := "执行已退出，等待自动核对外部操作记录"
		if err != nil && !errors.Is(err, ErrCancelled) {
			// Keep an ordinary executor error with the task: the reason is
			// the only place an operator sees why the run stopped. A panic
			// value stays out of the task message (it can quote a secret);
			// it is recorded in health with its frame instead.
			var panicked *panicError
			if errors.As(err, &panicked) {
				// The panic value stays out of the task message because it
				// can quote a secret; its first stack frame is safe and is
				// what locates the failing executor.
				reason = "执行器崩溃，等待核对外部影响：" + panicked.frame()
			} else {
				reason = "执行器返回错误，等待核对外部影响：" + detailText(err.Error())
			}
			c.failure(claimed.Lane, err)
		}
		if persist := c.interrupt(hooks, token, reason); persist != nil && !errors.Is(persist, taskrepo.ErrStale) {
			c.failure(claimed.Lane, persist)
		}
		return
	}
	if errors.Is(err, ErrCancelled) {
		outcome.State = "cancelled"
		outcome.ErrorClass = "CANCELLED"
	}
	if outcome.State == "" {
		outcome.State = "completed"
	}
	switch outcome.State {
	case "completed", "failed", "cancelled", "blocked", "recovery_required":
	default:
		if persist := c.interrupt(hooks, token, "执行器返回无效状态，等待核对执行记录"); persist != nil {
			c.failure(claimed.Lane, persist)
		}
		return
	}
	if claimed.WorkflowJobID != "" && outcome.State == "blocked" && outcome.ErrorClass == "UNSUPPORTED_COMMAND" && hooks.Block != nil {
		if persist := hooks.Block("workflow-unregistered-"+nonce(), token, time.Now().UnixNano()); persist != nil && !errors.Is(persist, taskrepo.ErrStale) {
			c.failure(claimed.Lane, persist)
		}
		return
	}
	completion := taskrepo.Completion{State: outcome.State, Payload: outcome.Payload, ErrorClass: outcome.ErrorClass, Message: outcome.Message, NowNS: time.Now().UnixNano()}
	requestID := "finish-" + nonce()
	for {
		_, persist := c.repo.Finish(requestID, token, completion, outcome.Followups)
		if errors.Is(persist, taskrepo.ErrWorkflowOwned) && outcome.State == "cancelled" && hooks.Cancel != nil {
			// The task belongs to a workflow job: the cancellation has to be
			// committed by the workflow layer, which the app hooks in.
			if cancelErr := hooks.Cancel("workflow-cancel-"+nonce(), token, time.Now().UnixNano()); cancelErr != nil && !errors.Is(cancelErr, taskrepo.ErrStale) {
				c.failure(claimed.Lane, cancelErr)
			}
			return
		}
		if persist == nil || errors.Is(persist, taskrepo.ErrStale) || errors.Is(persist, taskrepo.ErrWorkflowOwned) {
			return
		}
		c.failure(claimed.Lane, persist)
		if !wait(ctx, 100*time.Millisecond) {
			return
		}
	}
}
func (c *Coordinator) runTimedOut(id string, run *activeRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs[id] == run && run.timedOut
}

func (c *Coordinator) interrupt(hooks WorkflowHooks, token taskrepo.Token, reason string) error {
	now := time.Now().UnixNano()
	_, err := c.repo.Interrupt("interrupted-"+nonce(), token, now, reason)
	if errors.Is(err, taskrepo.ErrWorkflowOwned) && hooks.Interrupt != nil {
		return hooks.Interrupt("workflow-interrupt-"+nonce(), token, now, reason)
	}
	return err
}

func (c *Coordinator) invoke(ctx context.Context, e *Execution, task taskrepo.Task) (out Outcome, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			stack := string(debug.Stack())
			err = &panicError{value: fmt.Sprint(recovered), stack: stack}
			if c.config.OnPanic != nil {
				c.config.OnPanic(fmt.Sprint(recovered), stack)
			}
		}
	}()
	if err = e.Checkpoint(ctx, "before_execute", 0, ""); err != nil {
		return Outcome{}, err
	}
	handler := c.handlers[task.Command]
	if handler == nil {
		return Outcome{State: "blocked", ErrorClass: "UNSUPPORTED_COMMAND", Message: "执行器尚未注册，任务内容保留"}, nil
	}
	arguments, found, err := c.repo.Data(task.ID, "arguments", 0)
	if err != nil || !found {
		return Outcome{}, errors.New("execution arguments unavailable")
	}
	return handler(ctx, e, arguments)
}
