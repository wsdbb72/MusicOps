package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
)

const (
	appleMusicWrapperDefaultListen = "127.0.0.1:18080"
	appleMusicWrapperRetryCooldown = 2 * time.Second
)

// appleMusicWrapperProcess tracks one built-in wrapper child. The wrapper is
// always launched on a loopback address so it can never be reached from a
// public interface.
type appleMusicWrapperProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	apkSig string
}

// appleMusicWrapperAPKSignature cheaply fingerprints the uploaded APK so a
// manually copied package in the persistent directory is detected without
// re-hashing the whole file on every request.
func (a *App) appleMusicWrapperAPKSignature() string {
	path := a.appleMusicWrapperAPKPath()
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return ""
	}
	return strconv.FormatInt(info.Size(), 10) + ":" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
}

func (a *App) appleMusicWrapperExternalURL() string {
	return strings.TrimSpace(os.Getenv("MUSICOPS_GAMDL_WRAPPER_URL"))
}

func envFlagDisabled(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

// appleMusicWrapperBuiltinEnabled reports whether the core should manage a
// local wrapper child. An explicit external MUSICOPS_GAMDL_WRAPPER_URL always
// wins; otherwise the built-in wrapper is enabled by default and can be
// disabled with MUSICOPS_WRAPPER_ENABLED=0.
func (a *App) appleMusicWrapperBuiltinEnabled() bool {
	if a.appleMusicWrapperExternalURL() != "" {
		return false
	}
	return !envFlagDisabled("MUSICOPS_WRAPPER_ENABLED")
}

// appleMusicWrapperBinary locates the bundled wrapper executable. It prefers
// MUSICOPS_WRAPPER_BIN, then a sibling of the running core (container /opt
// layout and desktop bundles), then the fixed container path and PATH.
func (a *App) appleMusicWrapperBinary() string {
	candidates := make([]string, 0, 4)
	if raw := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_BIN")); raw != "" {
		candidates = append(candidates, raw)
		if resolved, err := exec.LookPath(raw); err == nil {
			candidates = append(candidates, resolved)
		}
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "apple-music-wrapper"+exeSuffix()),
			filepath.Join(dir, "apple-music-wrapper"),
		)
	}
	candidates = append(candidates, "/opt/musicops/apple-music-wrapper")
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	for _, name := range []string{"apple-music-wrapper", "apple-music-wrapper.exe"} {
		if resolved, err := exec.LookPath(name); err == nil {
			if info, statErr := os.Stat(resolved); statErr == nil && info.Mode().IsRegular() {
				return resolved
			}
		}
	}
	return ""
}

func exeSuffix() string {
	if filepath.Separator == '\\' {
		return ".exe"
	}
	return ""
}

// appleMusicWrapperAPKPath returns the controlled data path for the uploaded
// Apple Music APK. The path is derived only from the app state directory, so
// an upload can never choose a destination outside that directory.
func (a *App) appleMusicWrapperAPKPath() string {
	if a == nil || strings.TrimSpace(a.Dir) == "" {
		return ""
	}
	return filepath.Join(a.Dir, "applemusic-wrapper", "apple-music.apk")
}

func (a *App) appleMusicWrapperAPKReady() bool {
	path := a.appleMusicWrapperAPKPath()
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// validateBuiltinWrapperListen restricts the managed wrapper to loopback.
// Container sidecar overrides use a different process and are not affected.
func validateBuiltinWrapperListen(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("内置 wrapper 监听地址无效: %w", err)
	}
	parsedPort, err := strconv.Atoi(port)
	if err != nil || parsedPort < 1 || parsedPort > 65535 {
		return fmt.Errorf("内置 wrapper 监听端口无效: %q", port)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("内置 wrapper 仅允许监听回环地址，拒绝 %q", host)
	}
	return nil
}

func (a *App) appleMusicWrapperBuiltinListen() (string, error) {
	listen := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_INTERNAL_LISTEN"))
	if listen == "" {
		listen = strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_LISTEN"))
	}
	if listen == "" {
		listen = appleMusicWrapperDefaultListen
	}
	if err := validateBuiltinWrapperListen(listen); err != nil {
		return "", err
	}
	return listen, nil
}

// appleMusicWrapperV2Configured reports whether a real wrapper-v2 endpoint is
// configured (external URL or bundled runtime with a verified APK). It does
// not start the wrapper or probe its health.
func (a *App) appleMusicWrapperV2Configured() bool {
	if a.appleMusicWrapperExternalURL() != "" {
		return true
	}
	if !a.appleMusicWrapperBuiltinEnabled() || !a.appleMusicWrapperAPKReady() {
		return false
	}
	return applemusicwrapper.WrapperV2RuntimeReady(applemusicwrapper.WrapperV2AssetsDir())
}

// appleMusicWrapperConfigured reports whether a wrapper endpoint exists or is
// expected. It never starts the process.
func (a *App) appleMusicWrapperConfigured() bool {
	if a.appleMusicWrapperExternalURL() != "" {
		return true
	}
	if !a.appleMusicWrapperBuiltinEnabled() {
		return false
	}
	a.appleMusicWrapperMu.Lock()
	running := a.appleMusicWrapperProc != nil
	a.appleMusicWrapperMu.Unlock()
	return running || a.appleMusicWrapperBinary() != ""
}

// appleMusicWrapperActiveBaseURL returns an already configured or running
// wrapper base URL without starting a new process. Best-effort cancellation
// uses it so cancelling a session never spawns a wrapper.
func (a *App) appleMusicWrapperActiveBaseURL() string {
	if external := a.appleMusicWrapperExternalURL(); external != "" {
		return external
	}
	a.appleMusicWrapperMu.Lock()
	defer a.appleMusicWrapperMu.Unlock()
	return a.appleMusicWrapperBase
}

// ensureAppleMusicWrapperBaseURL returns the wrapper base URL, starting the
// loopback built-in child lazily when no external URL is configured.
func (a *App) ensureAppleMusicWrapperBaseURL() string {
	if external := a.appleMusicWrapperExternalURL(); external != "" {
		return external
	}
	if !a.appleMusicWrapperBuiltinEnabled() {
		return ""
	}
	a.appleMusicWrapperMu.Lock()
	defer a.appleMusicWrapperMu.Unlock()
	if a.appleMusicWrapperProc != nil && a.appleMusicWrapperBase != "" {
		return a.appleMusicWrapperBase
	}
	binary := a.appleMusicWrapperBinary()
	if binary == "" {
		return ""
	}
	now := time.Now()
	if !a.appleMusicWrapperLastAttempt.IsZero() && now.Sub(a.appleMusicWrapperLastAttempt) < appleMusicWrapperRetryCooldown {
		return ""
	}
	a.appleMusicWrapperLastAttempt = now
	listen, err := a.appleMusicWrapperBuiltinListen()
	if err != nil {
		a.appleMusicWrapperLastErr = err.Error()
		return ""
	}
	apkPath := a.appleMusicWrapperAPKPath()
	env := wrapperChildEnv(listen, apkPath)
	cmd := exec.Command(binary, "--listen", listen)
	cmd.Env = env
	// The wrapper logs only method/path/status and sanitized structured codes,
	// never credentials, codes, cookies or bodies. Forward it to the core log
	// stream so real wrapper-v2 startup/login diagnostics remain available.
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	hideChildWindow(cmd)
	configureManagedCommand(cmd)
	if err := prepareManagedChild(); err != nil {
		a.appleMusicWrapperLastErr = "内置 wrapper 清理组初始化失败"
		return ""
	}
	if err := cmd.Start(); err != nil {
		a.appleMusicWrapperLastErr = "内置 wrapper 启动失败"
		return ""
	}
	if err := attachManagedChild(cmd.Process); err != nil {
		_ = killManagedProcess(cmd.Process)
		_ = cmd.Wait()
		a.appleMusicWrapperLastErr = "内置 wrapper 进程托管失败"
		return ""
	}
	proc := &appleMusicWrapperProcess{cmd: cmd, done: make(chan struct{}), apkSig: a.appleMusicWrapperAPKSignature()}
	a.appleMusicWrapperProc = proc
	a.appleMusicWrapperBase = "http://" + listen
	a.appleMusicWrapperLastErr = ""
	go a.waitAppleMusicWrapper(proc)
	return a.appleMusicWrapperBase
}

func wrapperChildEnv(listen, apkPath string) []string {
	overrides := map[string]string{
		"MUSICOPS_WRAPPER_LISTEN": listen,
	}
	if strings.TrimSpace(apkPath) != "" {
		overrides["MUSICOPS_WRAPPER_APK_PATH"] = apkPath
	}
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if found {
			if _, replaced := overrides[key]; replaced {
				continue
			}
		}
		out = append(out, entry)
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

func (a *App) waitAppleMusicWrapper(proc *appleMusicWrapperProcess) {
	err := proc.cmd.Wait()
	close(proc.done)
	a.appleMusicWrapperMu.Lock()
	if a.appleMusicWrapperProc == proc {
		a.appleMusicWrapperProc = nil
		a.appleMusicWrapperBase = ""
		a.appleMusicWrapperLastAttempt = time.Now()
		if err != nil && a.appleMusicWrapperLastErr == "" {
			a.appleMusicWrapperLastErr = "内置 wrapper 已退出"
		}
	}
	a.appleMusicWrapperMu.Unlock()
}

// maybeHotSwitchAppleMusicWrapper transparently replaces a running stub when
// an authorized APK appears in the persistent upload directory (for example
// copied by an operator or the Telegram bot while the container stays up).
func (a *App) maybeHotSwitchAppleMusicWrapper() {
	if a.appleMusicWrapperExternalURL() != "" || !a.appleMusicWrapperBuiltinEnabled() {
		return
	}
	sig := a.appleMusicWrapperAPKSignature()
	if sig == "" {
		return
	}
	if !applemusicwrapper.WrapperV2RuntimeReady(applemusicwrapper.WrapperV2AssetsDir()) {
		return
	}
	a.appleMusicWrapperMu.Lock()
	proc := a.appleMusicWrapperProc
	changed := proc != nil && proc.apkSig != sig
	a.appleMusicWrapperMu.Unlock()
	if changed {
		_ = a.restartAppleMusicWrapper()
	}
}

// restartAppleMusicWrapper safely stops the old built-in child (stub or
// wrapperd), starts a fresh one from the staged APK, and probes health so the
// real wrapper-v2 is ready without a container restart. External wrappers are
// left untouched.
func (a *App) restartAppleMusicWrapper() error {
	if a.appleMusicWrapperExternalURL() != "" {
		return nil
	}
	a.appleMusicWrapperOpMu.Lock()
	defer a.appleMusicWrapperOpMu.Unlock()
	a.stopAppleMusicWrapper()
	if !a.appleMusicWrapperBuiltinEnabled() {
		return nil
	}
	if a.appleMusicWrapperBinary() == "" {
		return errors.New("未找到内置 apple-music-wrapper 可执行文件")
	}
	a.appleMusicWrapperMu.Lock()
	a.appleMusicWrapperLastAttempt = time.Time{}
	a.appleMusicWrapperLastErr = ""
	a.appleMusicWrapperMu.Unlock()
	base := a.ensureAppleMusicWrapperBaseURL()
	if base == "" {
		a.appleMusicWrapperMu.Lock()
		lastErr := a.appleMusicWrapperLastErr
		a.appleMusicWrapperMu.Unlock()
		if lastErr != "" {
			return errors.New(lastErr)
		}
		return errors.New("内置 wrapper 未能启动")
	}
	assets := applemusicwrapper.WrapperV2AssetsDir()
	expectV2 := applemusicwrapper.WrapperV2RuntimeReady(assets) && a.appleMusicWrapperAPKReady()
	if err := waitAppleMusicWrapperHealthy(base, expectV2, 45*time.Second); err != nil {
		return err
	}
	return nil
}

func waitAppleMusicWrapperHealthy(base string, expectV2 bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		protocol, err := detectAppleMusicWrapperProtocol(ctx, base)
		cancel()
		if err == nil {
			if !expectV2 || protocol == appleMusicWrapperProtocolV2 {
				return nil
			}
			lastErr = errors.New("真实 wrapper-v2 尚未就绪")
		} else {
			lastErr = err
		}
		if !time.Now().Before(deadline) {
			if lastErr != nil {
				return fmt.Errorf("重新探测内置 wrapper 健康失败：%s", lastErr.Error())
			}
			return errors.New("重新探测内置 wrapper 健康失败")
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func (a *App) stopAppleMusicWrapper() {
	a.appleMusicWrapperMu.Lock()
	proc := a.appleMusicWrapperProc
	a.appleMusicWrapperProc = nil
	a.appleMusicWrapperBase = ""
	a.appleMusicWrapperMu.Unlock()
	if proc == nil {
		return
	}
	if proc.cmd.Process != nil {
		_ = killManagedProcess(proc.cmd.Process)
	}
	select {
	case <-proc.done:
	case <-time.After(2 * time.Second):
	}
}
