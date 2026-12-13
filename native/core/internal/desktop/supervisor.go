// Core supervision for the desktop shell.
//
// Ports worker/supervision.py (the Windows PowerShell supervisor: 5s
// patrol, restart, 5 restarts in 10 minutes then 30s backoff),
// worker/lifecycle.py (lifecycle.jsonl with 2MB rotation, worker-health.json
// every 5s) and the ensure_running half of worker/client.py (attach to a
// live core, otherwise start one and wait up to 90s for its ready signal).
//
// Differences from the Python worker, by design: the supervised process is
// the Go core (cmd/musicops), not a Python worker; rendezvous is
// core.json/core-password under <profile>/state instead of an IPC socket;
// the supervisor lives in the desktop process itself, so there is no
// separate PowerShell script.
package desktop

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/vault"
)

// CoreHandle describes a running Go core.
type CoreHandle struct {
	URL         string // e.g. http://127.0.0.1:54321
	PID         int
	Password    string
	StartedByUs bool
}

// CoreStatusInfo is the result of CoreStatus: whether the rendezvous core
// is alive and where it listens.
type CoreStatusInfo struct {
	Running       bool
	URL           string
	PID           int
	StartedAtUnix int64
}

const (
	// readyTimeout is how long to wait for a freshly started core to print
	// its ready JSON and answer /healthz (mirrors client.ensure_running's
	// 120s deadline).
	readyTimeout = 120 * time.Second
	// healthProbeInterval is the /healthz poll interval while waiting for
	// readiness.
	healthProbeInterval = 200 * time.Millisecond
	// healthWriteInterval mirrors lifecycle.monitor's 5s health cadence.
	healthWriteInterval = 5 * time.Second
	// lifecycleMaxBytes mirrors lifecycle.append's 2MB rotation threshold.
	lifecycleMaxBytes = 2_000_000
	// maxRestartsPerWindow / restartWindow / restartBackoff mirror the
	// PowerShell supervisor: 5 starts in 10 minutes, then 30s between tries.
	maxRestartsPerWindow = 5
	restartWindow        = 10 * time.Minute
	restartBackoff       = 30 * time.Second
	// stopTimeout mirrors the graceful shutdown grace period before SIGKILL.
	stopTimeout = 10 * time.Second
	// failedStartRetry is the pause between failed restart attempts inside
	// the monitor loop (the initial start reports its error instead).
	failedStartRetry = 5 * time.Second
)

func stateDir(profile string) string  { return filepath.Join(profile, "state", "native") }
func backupDir(profile string) string { return filepath.Join(profile, "state", "native-backup") }
func coreJSONPath(profile string) string {
	return filepath.Join(profile, "state", "core.json")
}
func corePasswordPath(profile string) string {
	return filepath.Join(profile, "state", "core-password")
}
func healthPath(profile string) string {
	return filepath.Join(profile, "state", "worker-health.json")
}
func lifecyclePath(profile string) string {
	return filepath.Join(profile, "state", "lifecycle.jsonl")
}
func stopFilePath(profile string) string {
	return filepath.Join(profile, "state", "supervisor-stop")
}
func lockPath(profile string) string {
	return filepath.Join(profile, "state", "desktop.lock")
}
func coreLogPath(profile string) string {
	return filepath.Join(profile, "state", "core.log")
}

// coreLogMaxBytes bounds one detached run's log before the next start keeps
// it as core.previous.log. The core's stderr is redirected into this file and
// nothing rotates it while the process holds the handle, so the only safe
// point is startup.
const coreLogMaxBytes = 8 << 20

// rotateCoreLog keeps the previous run's log when it grew past the bound.
// Truncating unconditionally would throw away the only copy of whatever made
// the user restart a detached core.
func rotateCoreLog(profile string) {
	path := coreLogPath(profile)
	info, err := os.Stat(path)
	if err != nil || info.Size() < coreLogMaxBytes {
		return
	}
	previous := strings.TrimSuffix(path, ".log") + ".previous.log"
	_ = os.Remove(previous)
	_ = os.Rename(path, previous)
}

// rendezvous is the on-disk core.json record.
type rendezvous struct {
	URL           string `json:"url"`
	PID           int    `json:"pid"`
	StartedAtUnix int64  `json:"started_at_unix"`
}

// healthRecord is the worker-health.json record, written every 5 seconds.
type healthRecord struct {
	PID       int    `json:"pid"`
	URL       string `json:"url"`
	At        int64  `json:"at"`
	Restarts  int    `json:"restarts"`
	LastError string `json:"last_error,omitempty"`
}

// ensureCoreDirs creates the state and Go state/backup directories (0700 / private ACL).
func ensureCoreDirs(profile string) error {
	if err := privateDirectory(filepath.Join(profile, "state")); err != nil {
		return err
	}
	if err := privateDirectory(stateDir(profile)); err != nil {
		return err
	}
	return privateDirectory(backupDir(profile))
}

// CoreBinaryName returns the installed core executable name for this
// platform. Windows and macOS use musicops-core[.exe] because the desktop
// shell is MusicOps[.exe] and those filesystems are case-insensitive:
// musicops and MusicOps would be the same file, so a bundle holding both
// can only ever contain one of them. Linux keeps musicops.
func CoreBinaryName() string {
	switch runtime.GOOS {
	case "windows":
		return "musicops-core.exe"
	case "darwin":
		return "musicops-core"
	default:
		return "musicops"
	}
}

// ResolveCoreBinary resolves the core executable, in order: an explicit
// --core-binary value, $MUSICOPS_CORE_BINARY, the core binary next to the
// desktop executable, and the core binary on PATH.
func ResolveCoreBinary(explicit string) (string, error) {
	candidates := []string{}
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	if env := os.Getenv("MUSICOPS_CORE_BINARY"); env != "" {
		candidates = append(candidates, env)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), CoreBinaryName()))
	}
	for _, c := range candidates {
		if resolved, err := exec.LookPath(c); err == nil {
			return resolved, nil
		}
	}
	if resolved, err := exec.LookPath(CoreBinaryName()); err == nil {
		return resolved, nil
	}
	return "", errors.New("cannot locate the musicops core binary: pass --core-binary or set MUSICOPS_CORE_BINARY")
}

// toolsDirFor returns the bundle's tools directory for a core binary path,
// or "" when the layout has none. Windows/Linux bundles ship
// <core-dir>/tools; the macOS .app ships the core in Contents/MacOS and
// the tools in Contents/Resources/tools. The bundled ffmpeg/ffprobe live
// there, and the core finds them through PATH (exec.LookPath), so the
// supervisor must put this directory first when it launches the core.
func toolsDirFor(coreBinary string) string {
	dir := filepath.Dir(coreBinary)
	if runtime.GOOS == "darwin" && filepath.Base(dir) == "MacOS" {
		candidate := filepath.Join(dir, "..", "Resources", "tools")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		return ""
	}
	candidate := filepath.Join(dir, "tools")
	if st, err := os.Stat(candidate); err == nil && st.IsDir() {
		return candidate
	}
	return ""
}

// withPathPrefix returns env with dir prepended to PATH (replacing the
// existing PATH entry when present, appending one when absent). Duplicate
// PATH keys are left to the OS to resolve, so a plain append is not safe.
func withPathPrefix(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if key, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(key, "PATH") {
			out = append(out, "PATH="+dir+string(os.PathListSeparator)+kv[len(key)+1:])
			replaced = true
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, "PATH="+dir)
	}
	return out
}

// generatePassword returns n random alphanumeric characters (crypto/rand).
// The core requires a password of at least 16 characters.
func generatePassword(n int) (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf), nil
}

// probeHealth GETs url/healthz with the core's Basic credentials and
// reports whether it answers 200.
func probeHealth(url, password string) bool {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodGet, strings.TrimSuffix(url, "/")+"/healthz", nil)
	if err != nil {
		return false
	}
	req.SetBasicAuth("musicops", password)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// readRendezvous reads core.json and the vault-protected core-password.
// It returns nil, nil when no rendezvous exists.
func readRendezvous(profile string) (*rendezvous, string, error) {
	raw, err := readRendezvousFile(coreJSONPath(profile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	var rec rendezvous
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, "", fmt.Errorf("core.json is corrupt: %w", err)
	}
	blob, err := readRendezvousFile(corePasswordPath(profile))
	if err != nil {
		return nil, "", fmt.Errorf("core password file is missing: %w", err)
	}
	plain, err := vault.Unprotect(blob)
	if err != nil {
		return nil, "", fmt.Errorf("cannot decrypt the core password: %w", err)
	}
	return &rec, string(plain), nil
}

// readRendezvousFile tolerates the short Windows sharing window between an
// atomic rename and the antivirus/indexer releasing the previous core.json.
// Only I/O errors are retried; a complete but malformed file is returned to the
// caller immediately for an honest corrupt-state error.
func readRendezvousFile(path string) ([]byte, error) {
	var raw []byte
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		raw, err = os.ReadFile(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return raw, err
		}
		if attempt < 7 {
			delay := 25 * time.Millisecond << attempt
			if delay > 250*time.Millisecond {
				delay = 250 * time.Millisecond
			}
			time.Sleep(delay)
		}
	}
	return nil, err
}

// writeRendezvous atomically writes core.json and the vault-protected
// core-password (both 0600).
func writeRendezvous(profile string, handle *CoreHandle, startedAt int64) error {
	encoded, err := json.Marshal(rendezvous{URL: handle.URL, PID: handle.PID, StartedAtUnix: startedAt})
	if err != nil {
		return err
	}
	if err := atomicWriteFile(coreJSONPath(profile), encoded, 0600); err != nil {
		return err
	}
	blob, err := vault.Protect([]byte(handle.Password))
	if err != nil {
		return err
	}
	return atomicWriteFile(corePasswordPath(profile), blob, 0600)
}

// clearRendezvous removes core.json and core-password, ignoring missing
// files. The health file is deliberately kept (last known state).
func clearRendezvous(profile string) {
	_ = os.Remove(coreJSONPath(profile))
	_ = os.Remove(corePasswordPath(profile))
}

// appendLifecycle appends one JSON line to lifecycle.jsonl, rotating to
// lifecycle.previous.jsonl past 2MB, mirroring worker/lifecycle.py. It
// never fails the caller: lifecycle logging must not break supervision.
func appendLifecycle(profile, event string, fields map[string]any) {
	path := lifecyclePath(profile)
	if info, err := os.Stat(path); err == nil && info.Size() > lifecycleMaxBytes {
		previous := strings.TrimSuffix(path, ".jsonl") + ".previous.jsonl"
		_ = os.Remove(previous)
		_ = os.Rename(path, previous)
	}
	record := map[string]any{"at": float64(time.Now().UnixNano()) / 1e9, "pid": os.Getpid(), "event": event}
	for k, v := range fields {
		record[k] = v
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(encoded, '\n'))
	_ = f.Close()
}

// runningCore is a core process owned by this supervisor.
type runningCore struct {
	handle *CoreHandle
	cmd    *exec.Cmd  // nil when attached to an already-running core
	stdinW *os.File   // nil when attached; closing it asks the core to stop
	exited chan error // fed once by the reaper goroutine; nil when attached
	stderr boundedBuffer
}

// startCore launches a new core and waits up to 90s for its ready JSON and
// a 200 from /healthz. On success it writes the rendezvous files.
//
// When detached is true the core is started without --parent-pipe, in a
// new session/process group, with stdout/stderr redirected to core.log:
// a short-lived parent (the CLI) must not own the core's lifetime, and a
// pipe would break with SIGPIPE once that parent exits. The supervisor and
// the desktop always use detached=false, so their core still dies with them.
func startCore(profile, coreBinary string, detached bool) (*runningCore, error) {
	if err := ensureCoreDirs(profile); err != nil {
		return nil, err
	}
	binary, err := ResolveCoreBinary(coreBinary)
	if err != nil {
		return nil, err
	}
	password, err := generatePassword(32)
	if err != nil {
		return nil, err
	}
	args := []string{
		"--state-dir", stateDir(profile),
		"--backup-dir", backupDir(profile),
		"--listen", "127.0.0.1:0",
	}
	rc := &runningCore{exited: make(chan error, 1)}
	var stdinR, stdinW *os.File
	var stdoutR io.ReadCloser
	var logFile *os.File
	if detached {
		rotateCoreLog(profile)
		logFile, err = os.OpenFile(coreLogPath(profile), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
	} else {
		args = append(args, "--parent-pipe")
		stdinR, stdinW, err = os.Pipe()
		if err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(binary, args...)
	env := append(os.Environ(), "MUSICOPS_APP_PASSWORD="+password)
	// Bundled ffmpeg/ffprobe (and, later, the managed engines) live in
	// the bundle's tools directory; the core resolves them via PATH, so
	// the tools directory goes first. A dev checkout has no tools
	// directory and the PATH is left alone.
	if tools := toolsDirFor(binary); tools != "" {
		env = withPathPrefix(env, tools)
	}
	cmd.Env = env
	if detached {
		cmd.SysProcAttr = detachProcAttr()
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	} else {
		if attr := hideConsoleAttr(); attr != nil {
			cmd.SysProcAttr = attr
		}
		cmd.Stdin = stdinR
		stdoutR, err = cmd.StdoutPipe()
		if err != nil {
			_ = stdinR.Close()
			_ = stdinW.Close()
			return nil, err
		}
		rc.stdinW = stdinW
		// Stderr is captured for diagnostics through a bounded writer the command owns.
		cmd.Stderr = &rc.stderr
	}
	closeStdin := func() {
		if stdinW != nil {
			_ = stdinW.Close()
		}
	}
	if err := cmd.Start(); err != nil {
		if stdinR != nil {
			_ = stdinR.Close()
		}
		closeStdin()
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, fmt.Errorf("cannot start the core %q: %w", binary, err)
	}
	if stdinR != nil {
		_ = stdinR.Close() // the child owns the read end now
	}
	if logFile != nil {
		_ = logFile.Close() // the child owns its copy now
	}

	// Reap exactly once, in the background, so a started core never
	// becomes a zombie even if nobody waits on it yet.
	go func() { rc.exited <- cmd.Wait() }()

	deadline := time.Now().Add(readyTimeout)
	var url string
	if detached {
		url, err = waitReadyFromLog(profile, deadline, rc.exited, cmd)
		if err != nil {
			return nil, err
		}
	} else {
		readyCh := make(chan string, 1)
		go func() {
			scanner := bufio.NewScanner(stdoutR)
			scanner.Buffer(make([]byte, 64*1024), 1024*1024)
			for scanner.Scan() {
				var ready struct {
					Ready bool   `json:"ready"`
					URL   string `json:"url"`
				}
				if err := json.Unmarshal(scanner.Bytes(), &ready); err == nil && ready.Ready && ready.URL != "" {
					readyCh <- ready.URL
					return
				}
			}
		}()
		select {
		case url = <-readyCh:
		case err := <-rc.exited:
			closeStdin()
			return nil, fmt.Errorf("core exited before becoming ready: %v (stderr: %s)", err, strings.TrimSpace(rc.stderr.String()))
		case <-time.After(time.Until(deadline)):
			_ = cmd.Process.Kill()
			<-rc.exited
			closeStdin()
			return nil, fmt.Errorf("core did not become ready within %s (diagnostics: %s)", readyTimeout, strings.TrimSpace(rc.diagText(profile)))
		}
	}

	// Poll /healthz every 200ms until the core answers or the deadline
	// (shared with the ready wait) expires.
	for time.Now().Before(deadline) {
		if probeHealth(url, password) {
			break
		}
		select {
		case err := <-rc.exited:
			closeStdin()
			return nil, fmt.Errorf("core exited while waiting for /healthz: %v (diagnostics: %s)", err, strings.TrimSpace(rc.diagText(profile)))
		case <-time.After(healthProbeInterval):
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-rc.exited
			closeStdin()
			return nil, fmt.Errorf("core did not answer /healthz within %s (diagnostics: %s)", readyTimeout, strings.TrimSpace(rc.diagText(profile)))
		}
	}
	if !probeHealth(url, password) {
		_ = cmd.Process.Kill()
		<-rc.exited
		closeStdin()
		return nil, fmt.Errorf("core did not answer /healthz within %s (diagnostics: %s)", readyTimeout, strings.TrimSpace(rc.diagText(profile)))
	}

	handle := &CoreHandle{URL: url, PID: cmd.Process.Pid, Password: password, StartedByUs: true}
	rc.handle = handle
	rc.cmd = cmd
	startedAt := time.Now().Unix()
	if err := writeRendezvous(profile, handle, startedAt); err != nil {
		_ = cmd.Process.Kill()
		<-rc.exited
		closeStdin()
		return nil, fmt.Errorf("cannot write the core rendezvous: %w", err)
	}
	appendLifecycle(profile, "core_started", map[string]any{"url": url, "pid": handle.PID, "started_by_us": true, "detached": detached})
	return rc, nil
}

// diagText returns the best available diagnostics for a failed start: the
// captured stderr for a supervised core, the tail of core.log for a
// detached one.
func (rc *runningCore) diagText(profile string) string {
	if rc.stderr.Len() > 0 {
		return rc.stderr.String()
	}
	return logTail(profile)
}

// waitReadyFromLog polls <profile>/state/core.log for the core's ready
// JSON line, for detached starts where stdout is a file, not a pipe.
func waitReadyFromLog(profile string, deadline time.Time, exited chan error, cmd *exec.Cmd) (string, error) {
	for time.Now().Before(deadline) {
		if url := readyURLFromLog(profile); url != "" {
			return url, nil
		}
		select {
		case err := <-exited:
			return "", fmt.Errorf("core exited before becoming ready: %v (log tail: %s)", err, strings.TrimSpace(logTail(profile)))
		case <-time.After(100 * time.Millisecond):
		}
	}
	_ = cmd.Process.Kill()
	<-exited
	return "", fmt.Errorf("core did not become ready within %s (log tail: %s)", readyTimeout, strings.TrimSpace(logTail(profile)))
}

// readyURLFromLog scans core.log for a {"ready":true,"url":...} line.
func readyURLFromLog(profile string) string {
	raw, err := os.ReadFile(coreLogPath(profile))
	if err != nil {
		return ""
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		var ready struct {
			Ready bool   `json:"ready"`
			URL   string `json:"url"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &ready); err == nil && ready.Ready && ready.URL != "" {
			return ready.URL
		}
	}
	return ""
}

// logTail returns the last 4KB of core.log for diagnostics.
func logTail(profile string) string {
	raw, err := os.ReadFile(coreLogPath(profile))
	if err != nil {
		return ""
	}
	if len(raw) > 4096 {
		raw = raw[len(raw)-4096:]
	}
	return string(raw)
}

// coreProcessName reports whether an executable name belongs to a core this
// program starts. The shipped binary is musicops-core(.exe); the desktop
// tests build the same program under musicops-test, so the match is on the
// product prefix rather than the exact file name.
func coreProcessName(base string) bool {
	return strings.HasPrefix(strings.ToLower(base), "musicops")
}

// validCoreLoopbackURL verifies that a core.json URL points strictly to a
// local loopback HTTP endpoint without userinfo, preventing the core password
// from ever being sent to an arbitrary host.
func validCoreLoopbackURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.Host == "" {
		return false
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return false
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isLiveCoreHealthz probes /healthz on a loopback URL without following
// redirects and verifies that the response identifies a MusicOps Go core.
func isLiveCoreHealthz(rawURL string) bool {
	if !validCoreLoopbackURL(rawURL) {
		return false
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(strings.TrimSuffix(rawURL, "/") + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return false
	}
	var doc struct {
		OK          bool   `json:"ok"`
		Application string `json:"application"`
		Python      *bool  `json:"python"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return false
	}
	return doc.OK && doc.Application == "musicops" && doc.Python != nil && !*doc.Python
}

// attachCore tries to attach to the core described by the rendezvous files.
// It returns (nil, nil) when no rendezvous exists or the recorded process
// is gone. A live process that cannot be authenticated is an error: starting
// a second core on the same state directory would be worse than refusing.
func attachCore(profile string) (*runningCore, error) {
	raw, err := readRendezvousFile(coreJSONPath(profile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec rendezvous
	if err := json.Unmarshal(raw, &rec); err != nil {
		// Corrupt rendezvous JSON without a verifiable live core: clear stale
		// files so startup can recover cleanly.
		clearRendezvous(profile)
		_ = os.Remove(healthPath(profile))
		return nil, nil
	}
	if !pidAlive(rec.PID) {
		// The record is stale (including missing or undecryptable core-password
		// after a crash or vault key rotation): clear all rendezvous files so
		// the next start does not stay permanently wedged.
		clearRendezvous(profile)
		_ = os.Remove(healthPath(profile))
		return nil, nil
	}
	matched, known := inspectCoreProcess(rec.PID)
	if known && !matched {
		// Confirmed PID reuse by an unrelated executable: clear stale files.
		clearRendezvous(profile)
		_ = os.Remove(healthPath(profile))
		return nil, nil
	}
	if !known && !isLiveCoreHealthz(rec.URL) {
		// Process is alive but we could not inspect its executable name and
		// /healthz did not confirm it; refuse to delete rendezvous and spawn a
		// duplicate core against the same state directory.
		return nil, fmt.Errorf("core process %d is alive but its identity could not be verified", rec.PID)
	}
	blob, err := readRendezvousFile(corePasswordPath(profile))
	if err != nil {
		return nil, fmt.Errorf("core process %d is running but core password file is missing: %w", rec.PID, err)
	}
	plain, err := vault.Unprotect(blob)
	if err != nil {
		return nil, fmt.Errorf("core process %d is running but cannot decrypt the core password: %w", rec.PID, err)
	}
	password := string(plain)
	if password == "" {
		return nil, fmt.Errorf("core process %d is running but its password cannot be read", rec.PID)
	}
	if !validCoreLoopbackURL(rec.URL) {
		return nil, fmt.Errorf("core.json contains a non-loopback URL: %q", rec.URL)
	}
	if !probeHealth(rec.URL, password) {
		return nil, fmt.Errorf("core process %d is running but does not answer %s/healthz", rec.PID, rec.URL)
	}
	return &runningCore{
		handle: &CoreHandle{URL: rec.URL, PID: rec.PID, Password: password, StartedByUs: false},
	}, nil
}

func coreStartLockPath(profile string) string {
	return filepath.Join(profile, "state", "core-start.lock")
}

// acquireCoreStartLock serializes concurrent core startups (e.g. desktop
// Supervisor.Start racing with CLI EnsureCoreDetached) without blocking on the
// long-lived desktop.lock held by a running desktop shell.
func acquireCoreStartLock(profile string) (*os.File, error) {
	deadline := time.Now().Add(readyTimeout)
	for {
		f, err := acquireDesktopLock(coreStartLockPath(profile))
		if err == nil {
			return f, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for core startup lock: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// EnsureCore attaches to the live core for profile when the rendezvous
// files describe one, otherwise starts a new core. It performs a single
// attach-or-start; continuous supervision is Supervisor's job.
func EnsureCore(profile, coreBinary string) (*CoreHandle, error) {
	if err := ensureCoreDirs(profile); err != nil {
		return nil, err
	}
	if rc, err := attachCore(profile); err != nil {
		return nil, err
	} else if rc != nil {
		return rc.handle, nil
	}
	startLock, err := acquireCoreStartLock(profile)
	if err != nil {
		return nil, err
	}
	defer releaseDesktopLock(startLock)
	if rc, err := attachCore(profile); err != nil {
		return nil, err
	} else if rc != nil {
		return rc.handle, nil
	}
	rc, err := startCore(profile, coreBinary, false)
	if err != nil {
		return nil, err
	}
	return rc.handle, nil
}

// EnsureCoreDetached attaches to the live core for profile when the
// rendezvous files describe one, otherwise starts a new core that survives
// the calling process: no --parent-pipe, a new session/process group, and
// stdout/stderr in core.log. This is the CLI's start path: a short-lived
// CLI invocation must not kill the core it just started. The desktop
// supervisor uses EnsureCore/Supervisor instead, so its core still dies
// with it.
func EnsureCoreDetached(profile, coreBinary string) (*CoreHandle, error) {
	if err := ensureCoreDirs(profile); err != nil {
		return nil, err
	}
	if rc, err := attachCore(profile); err != nil {
		return nil, err
	} else if rc != nil {
		return rc.handle, nil
	}
	startLock, err := acquireCoreStartLock(profile)
	if err != nil {
		return nil, err
	}
	defer releaseDesktopLock(startLock)
	if rc, err := attachCore(profile); err != nil {
		return nil, err
	} else if rc != nil {
		return rc.handle, nil
	}
	rc, err := startCore(profile, coreBinary, true)
	if err != nil {
		return nil, err
	}
	return rc.handle, nil
}

// CoreStatus reads core.json and probes liveness, returning the rendezvous
// core's state. A missing or stale rendezvous reports Running=false.
func CoreStatus(profile string) (CoreStatusInfo, error) {
	raw, err := readRendezvousFile(coreJSONPath(profile))
	if err != nil {
		if os.IsNotExist(err) {
			return CoreStatusInfo{}, nil
		}
		return CoreStatusInfo{}, err
	}
	var rec rendezvous
	if err := json.Unmarshal(raw, &rec); err != nil {
		return CoreStatusInfo{}, fmt.Errorf("core.json is corrupt: %w", err)
	}
	if !pidAlive(rec.PID) {
		return CoreStatusInfo{PID: rec.PID, URL: rec.URL, StartedAtUnix: rec.StartedAtUnix}, nil
	}
	if matched, known := inspectCoreProcess(rec.PID); known && !matched {
		return CoreStatusInfo{PID: rec.PID, URL: rec.URL, StartedAtUnix: rec.StartedAtUnix}, nil
	}
	if !validCoreLoopbackURL(rec.URL) {
		return CoreStatusInfo{PID: rec.PID, URL: rec.URL, StartedAtUnix: rec.StartedAtUnix}, fmt.Errorf("core.json contains a non-loopback URL: %q", rec.URL)
	}
	// /healthz needs no credentials; verify the body belongs to MusicOps core
	// and never follow redirects.
	if !isLiveCoreHealthz(rec.URL) {
		return CoreStatusInfo{PID: rec.PID, URL: rec.URL, StartedAtUnix: rec.StartedAtUnix}, nil
	}
	return CoreStatusInfo{Running: true, URL: rec.URL, PID: rec.PID, StartedAtUnix: rec.StartedAtUnix}, nil
}

// StopCore terminates the rendezvous core: SIGTERM, up to 10s grace, then
// SIGKILL, then rendezvous cleanup. It is idempotent: a missing rendezvous
// or an already-dead core returns nil.
func StopCore(profile string) error {
	raw, err := readRendezvousFile(coreJSONPath(profile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var rec rendezvous
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("core.json is corrupt: %w", err)
	}
	// Record the intentional stop marker before signalling so a running
	// Supervisor.monitorLoop will not immediately respawn the core.
	_ = os.WriteFile(stopFilePath(profile), []byte("external stop"), 0600)
	if pidAlive(rec.PID) {
		matched, known := inspectCoreProcess(rec.PID)
		if known && !matched {
			// PID was reused by an unrelated process: never kill it, just clear
			// the stale rendezvous record.
			clearRendezvous(profile)
			return nil
		}
		if !known && !isLiveCoreHealthz(rec.URL) {
			return fmt.Errorf("refusing to signal process %d: cannot verify it is a MusicOps core", rec.PID)
		}
		_ = signalPID(rec.PID, sigTerm)
		deadline := time.Now().Add(stopTimeout)
		for pidAlive(rec.PID) && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if pidAlive(rec.PID) {
			_ = signalPID(rec.PID, sigKill)
			for i := 0; i < 50 && pidAlive(rec.PID); i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if pidAlive(rec.PID) {
				return fmt.Errorf("core process %d did not exit after SIGKILL", rec.PID)
			}
		}
	}
	clearRendezvous(profile)
	return nil
}

const maxStderrBytes = 64 * 1024

// boundedBuffer captures the most recent maxStderrBytes of a child process's
// stderr safely across goroutines so long-lived cores cannot grow memory
// without bound.
type boundedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= maxStderrBytes {
		b.buf = append(b.buf[:0], p[len(p)-maxStderrBytes:]...)
		return len(p), nil
	}
	if overflow := len(b.buf) + len(p) - maxStderrBytes; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *boundedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.buf)
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// Supervisor owns one core for a profile: it starts (or attaches to) the
// core, restarts it when it exits unexpectedly, writes the health file
// every 5s, and stops it cleanly on Stop.
type Supervisor struct {
	profile    string
	coreBinary string
	logger     *log.Logger

	mu       sync.Mutex
	lockFile *os.File
	stopCh   chan struct{}
	stopOnce sync.Once
	doneCh   chan struct{}
	current  *runningCore
	restarts []time.Time // start times in the last restartWindow
	total    int         // restarts since Start
	lastErr  string
	wg       sync.WaitGroup
	started  bool
}

// New returns a Supervisor for profile. coreBinary is passed through to
// ResolveCoreBinary ("" means auto-detect).
func New(profile, coreBinary string) *Supervisor {
	return &Supervisor{
		profile:    profile,
		coreBinary: coreBinary,
		logger:     log.New(os.Stderr, "musicops supervisor: ", log.LstdFlags),
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
}

// Handle returns the current core handle, or nil when no core is running.
func (s *Supervisor) Handle() *CoreHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil || s.current.handle == nil {
		return nil
	}
	h := *s.current.handle
	return &h
}

// Start acquires the desktop lock, removes any stale supervisor-stop file,
// attaches to or starts the core, and launches the monitor and health
// loops. A core that cannot be started (missing binary, 90s without
// readiness) is an explicit error, never a silent background state.
func (s *Supervisor) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("supervisor is already started")
	}
	s.mu.Unlock()

	if err := ensureCoreDirs(s.profile); err != nil {
		return err
	}
	lockFile, err := acquireDesktopLock(lockPath(s.profile))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.lockFile = lockFile
	s.mu.Unlock()
	cleanupLock := func() {
		s.mu.Lock()
		if s.lockFile != nil {
			releaseDesktopLock(s.lockFile)
			s.lockFile = nil
		}
		s.mu.Unlock()
	}

	_ = os.Remove(stopFilePath(s.profile))

	startLock, err := acquireCoreStartLock(s.profile)
	if err != nil {
		cleanupLock()
		return err
	}
	rc, err := attachCore(s.profile)
	if err != nil {
		releaseDesktopLock(startLock)
		cleanupLock()
		return err
	}
	if rc == nil {
		rc, err = startCore(s.profile, s.coreBinary, false)
		if err != nil {
			releaseDesktopLock(startLock)
			cleanupLock()
			return err
		}
	}
	releaseDesktopLock(startLock)
	s.mu.Lock()
	s.current = rc
	s.started = true
	s.mu.Unlock()

	appendLifecycle(s.profile, "supervisor_started", map[string]any{"pid": rc.handle.PID, "started_by_us": rc.handle.StartedByUs})

	s.wg.Add(2)
	go s.healthLoop()
	go s.monitorLoop(ctx)
	return nil
}

// Wait blocks until the supervisor has fully stopped (after Stop).
func (s *Supervisor) Wait() { <-s.doneCh }

// Stop writes the supervisor-stop file (intentional shutdown), terminates
// the core (SIGTERM, 10s grace, SIGKILL), clears the rendezvous files
// (core.json and core-password; the health file keeps its last record),
// releases the desktop lock, and waits for the monitor loops. It is
// idempotent.
func (s *Supervisor) Stop() error {
	var err error
	s.stopOnce.Do(func() {
		close(s.stopCh)
		_ = os.WriteFile(stopFilePath(s.profile), []byte("intentional shutdown"), 0600)
		s.mu.Lock()
		rc := s.current
		s.mu.Unlock()
		if rc != nil {
			err = s.terminateCore(rc)
		}
		s.wg.Wait()
		if err == nil {
			clearRendezvous(s.profile)
			s.mu.Lock()
			if s.lockFile != nil {
				releaseDesktopLock(s.lockFile)
				s.lockFile = nil
			}
			s.mu.Unlock()
			appendLifecycle(s.profile, "supervisor_stopped", nil)
		} else {
			appendLifecycle(s.profile, "supervisor_stop_failed", map[string]any{"error": err.Error()})
		}
		close(s.doneCh)
	})
	return err
}

// terminateCore stops one core process gracefully: close the parent pipe
// (the core watches stdin and shuts down when it closes), SIGTERM, up to
// 10s, then SIGKILL.
func (s *Supervisor) terminateCore(rc *runningCore) error {
	pid := rc.handle.PID
	if rc.stdinW != nil {
		_ = rc.stdinW.Close()
	}
	if !pidAlive(pid) {
		return nil
	}
	_ = signalPID(pid, sigTerm)
	deadline := time.Now().Add(stopTimeout)
	for pidAlive(pid) && time.Now().Before(deadline) {
		if rc.exited != nil {
			select {
			case <-rc.exited:
				return nil
			case <-time.After(100 * time.Millisecond):
			}
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !pidAlive(pid) {
		return nil
	}
	_ = signalPID(pid, sigKill)
	if rc.exited != nil {
		select {
		case <-rc.exited:
			return nil
		case <-time.After(5 * time.Second):
			return fmt.Errorf("core process %d did not exit after SIGKILL", pid)
		}
	}
	killDeadline := time.Now().Add(5 * time.Second)
	for pidAlive(pid) && time.Now().Before(killDeadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if pidAlive(pid) {
		return fmt.Errorf("core process %d did not exit after SIGKILL", pid)
	}
	return nil
}

// hasExternalStop reports whether an intentional stop marker exists on disk
// (written by Supervisor.Stop or an external StopCore call).
func (s *Supervisor) hasExternalStop() bool {
	_, err := os.Stat(stopFilePath(s.profile))
	return err == nil
}

// monitorLoop restarts the core whenever it exits unexpectedly, applying
// the PowerShell supervisor's backoff: more than 5 starts in 10 minutes
// means waiting 30s before each further try.
func (s *Supervisor) monitorLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		rc := s.currentHandle()
		if rc == nil {
			return
		}
		exited := s.waitForExit(ctx, rc)
		if exited == exitStopped {
			return
		}
		if exited == exitContextDone {
			return
		}
		if s.isStopping() || s.hasExternalStop() {
			appendLifecycle(s.profile, "supervisor_external_stop", map[string]any{
				"pid": rc.handle.PID, "url": rc.handle.URL,
			})
			return
		}
		// Unexpected exit.
		appendLifecycle(s.profile, "core_exited", map[string]any{
			"pid": rc.handle.PID, "url": rc.handle.URL, "started_by_us": rc.handle.StartedByUs,
		})
		s.logger.Printf("core %d exited unexpectedly; restarting", rc.handle.PID)
		for {
			if s.isStopping() || s.hasExternalStop() {
				return
			}
			s.mu.Lock()
			now := time.Now()
			recent := s.restarts[:0]
			for _, t := range s.restarts {
				if now.Sub(t) < restartWindow {
					recent = append(recent, t)
				}
			}
			s.restarts = recent
			backoff := time.Duration(0)
			if len(s.restarts) >= maxRestartsPerWindow {
				backoff = restartBackoff
			}
			s.mu.Unlock()
			if backoff > 0 {
				s.logger.Printf("core restarted %d times in %s; waiting %s", len(recent), restartWindow, backoff)
				if !s.sleepOrStop(backoff) {
					return
				}
			}
			next, err := startCore(s.profile, s.coreBinary, false)
			if err != nil {
				s.mu.Lock()
				s.lastErr = err.Error()
				s.mu.Unlock()
				appendLifecycle(s.profile, "core_restart_failed", map[string]any{"error": err.Error()})
				s.logger.Printf("core restart failed: %v", err)
				if !s.sleepOrStop(failedStartRetry) {
					return
				}
				continue
			}
			if s.isStopping() {
				// Stop raced a successful restart: terminate the core we
				// just started instead of leaking it.
				_ = s.terminateCore(next)
				return
			}
			s.mu.Lock()
			s.current = next
			s.restarts = append(s.restarts, time.Now())
			s.total++
			s.lastErr = ""
			s.mu.Unlock()
			appendLifecycle(s.profile, "core_restarted", map[string]any{"pid": next.handle.PID, "url": next.handle.URL})
			break
		}
	}
}

type exitReason int

const (
	exitStopped exitReason = iota
	exitContextDone
	exitDied
)

func (s *Supervisor) currentHandle() *runningCore {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *Supervisor) isStopping() bool {
	select {
	case <-s.stopCh:
		return true
	default:
		return false
	}
}

func (s *Supervisor) sleepOrStop(d time.Duration) bool {
	select {
	case <-s.stopCh:
		return false
	case <-time.After(d):
		return true
	}
}

// waitForExit waits for the current core to exit. Attached cores (no child
// handle) are polled by PID.
func (s *Supervisor) waitForExit(ctx context.Context, rc *runningCore) exitReason {
	if rc.exited != nil {
		select {
		case <-s.stopCh:
			return exitStopped
		case <-ctx.Done():
			return exitContextDone
		case <-rc.exited:
			return exitDied
		}
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return exitStopped
		case <-ctx.Done():
			return exitContextDone
		case <-ticker.C:
			if !pidAlive(rc.handle.PID) {
				return exitDied
			}
		}
	}
}

// healthLoop writes worker-health.json every 5s until Stop.
func (s *Supervisor) healthLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(healthWriteInterval)
	defer ticker.Stop()
	for {
		s.writeHealth()
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
		}
	}
}

func (s *Supervisor) writeHealth() {
	s.mu.Lock()
	rc := s.current
	restarts := s.total
	lastErr := s.lastErr
	s.mu.Unlock()
	if rc == nil {
		return
	}
	record := healthRecord{
		PID: rc.handle.PID, URL: rc.handle.URL,
		At: time.Now().Unix(), Restarts: restarts, LastError: lastErr,
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return
	}
	_ = atomicWriteFile(healthPath(s.profile), encoded, 0600)
}
