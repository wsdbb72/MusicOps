//go:build windows || darwin

// Thin Wails shell for the desktop app: window, single instance, tray menu
// data, update check, and supervisor lifecycle. All behaviour lives in the
// pure-Go desktop package or the Go core; this file only wires them to
// Wails (wails.Run, no CLI, no Node, no frontend build).
//
// The window renders the core's own WebUI through the reverse proxy, so
// the desktop and Docker interfaces are the same pages and the same API
// by construction.
package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsmac "github.com/wailsapp/wails/v2/pkg/options/mac"
	wailswindows "github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/wsdbb72/MusicOps/native/core/internal/configmigrate"
	"github.com/wsdbb72/MusicOps/native/core/internal/netproxy"
	"github.com/wsdbb72/MusicOps/native/core/internal/updater"
	"github.com/wsdbb72/MusicOps/native/core/internal/version"
)

// Options configures one desktop run.
type Options struct {
	Profile    string // "" means ResolveProfile
	CoreBinary string // "" means auto-detect
	Minimized  bool   // start minimized to the tray
	Logger     *log.Logger
}

// migrateProfileBestEffort 在启动核心前尽量迁移旧版配置。迁移失败只记录日志，
// 由核心启动后通过 /v1/migration 暴露真实状态，不能因为坏旧库阻断桌面窗口。
func migrateProfileBestEffort(profile string, logger *log.Logger) {
	if logger == nil {
		logger = log.New(os.Stderr, "musicops-desktop: ", log.LstdFlags)
	}
	if _, err := configmigrate.MaybeMigrate(profile); err != nil {
		logger.Printf("profile migration failed; continuing startup: %v", err)
	}
}

// Run resolves the profile, runs any config migration, starts the core
// supervisor, and runs the Wails window until it closes. The supervisor is
// stopped on shutdown (and again on return; Stop is idempotent).
func Run(opts Options) error {
	logger := opts.Logger
	if logger == nil {
		logger = log.New(os.Stderr, "musicops-desktop: ", log.LstdFlags)
	}
	profile := opts.Profile
	if profile == "" {
		resolved, err := ResolveProfile("")
		if err != nil {
			return fmt.Errorf("cannot resolve profile: %w", err)
		}
		profile = resolved
	}
	// Linux-only no-op on Windows/macOS; kept for the shared flow.
	LinuxDefaultKeyFile()

	migrateProfileBestEffort(profile, logger)

	sup := New(profile, opts.CoreBinary)
	if err := sup.Start(context.Background()); err != nil {
		return fmt.Errorf("cannot start the core: %w", err)
	}
	handle := sup.Handle()
	if handle == nil {
		_ = sup.Stop()
		return fmt.Errorf("core started but no handle is available")
	}
	proxy := NewDynamicProxy(sup.Handle)
	if err := syncDesktopProxy(context.Background(), handle); err != nil {
		logger.Printf("core proxy settings unavailable at startup: %v", err)
	}

	var appCtx context.Context
	stopTray := func() {}
	showWindow := func(ctx context.Context) {
		if ctx != nil {
			wailsruntime.WindowUnminimise(ctx)
			wailsruntime.WindowShow(ctx)
		}
		bringNativeWindowToFront()
	}
	trayActions := TrayActions{
		Show: func() { showWindow(appCtx) },
		OpenInBrowser: func() {
			if appCtx == nil {
				return
			}
			if current := sup.Handle(); current != nil && current.URL != "" {
				wailsruntime.BrowserOpenURL(appCtx, current.URL)
			}
		},
		CheckUpdates: func() {
			if appCtx == nil {
				return
			}
			if current := sup.Handle(); current != nil {
				checkForUpdates(appCtx, logger, current)
			}
		},
		AutostartEnabled: func() bool {
			on, err := Enabled()
			if err != nil {
				logger.Printf("autostart query failed: %v", err)
				return false
			}
			return on
		},
		ToggleAutostart: func(enable bool) {
			if enable {
				exe, err := os.Executable()
				if err != nil {
					logger.Printf("autostart resolve executable failed: %v", err)
					return
				}
				if err := Enable(exe); err != nil {
					logger.Printf("autostart enable failed: %v", err)
				}
				return
			}
			if err := Disable(); err != nil {
				logger.Printf("autostart disable failed: %v", err)
			}
		},
		Quit: func() {
			if appCtx != nil {
				wailsruntime.Quit(appCtx)
			}
		},
	}
	app := &options.App{
		Title:             "MusicOps",
		Width:             1280,
		Height:            800,
		MinWidth:          900,
		MinHeight:         600,
		Frameless:         runtime.GOOS == "windows",
		HideWindowOnClose: runtime.GOOS == "windows",
		BackgroundColour:  options.NewRGB(0x15, 0x1a, 0x18),
		Windows: &wailswindows.Options{
			Theme: wailswindows.Dark,
			CustomTheme: &wailswindows.ThemeSettings{
				DarkModeTitleBar:   wailswindows.RGB(21, 26, 24),
				DarkModeTitleText:  wailswindows.RGB(236, 234, 228),
				DarkModeBorder:     wailswindows.RGB(44, 54, 50),
				LightModeTitleBar:  wailswindows.RGB(243, 241, 236),
				LightModeTitleText: wailswindows.RGB(27, 31, 29),
				LightModeBorder:    wailswindows.RGB(214, 210, 200),
			},
		},
		Mac: &wailsmac.Options{
			TitleBar:   wailsmac.TitleBarHiddenInset(),
			Appearance: wailsmac.NSAppearanceNameDarkAqua,
		},
		// Assets is nil, so every GET falls through to Handler and every
		// non-GET request goes to Handler too (assetserver.Options docs).
		AssetServer: &assetserver.Options{Handler: proxy},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: singleInstanceKey(),
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				showWindow(appCtx)
			},
		},
		OnStartup: func(ctx context.Context) {
			appCtx = ctx
			_ = BuildTrayMenu(trayActions)
			stopTray = startNativeTray(trayActions, logger)
			go func() {
				if err := applyNativeWindowIconWithRetry(ctx, applyNativeWindowIcon, 30, 100*time.Millisecond); err != nil {
					logger.Printf("native window icon startup retry failed: %v", err)
				}
			}()
		},
		OnDomReady: func(ctx context.Context) {
			// Re-apply the DPI-matched DIB icon once WebView2 is ready so both
			// the title-bar corner icon and taskbar button remain crisp.
			go func() {
				if err := applyNativeWindowIconWithRetry(ctx, applyNativeWindowIcon, 20, 100*time.Millisecond); err != nil {
					logger.Printf("native window icon unavailable: %v", err)
				}
			}()
		},
		OnShutdown: func(ctx context.Context) {
			stopTray()
			_ = sup.Stop()
		},
	}
	if runtime.GOOS == "darwin" {
		app.Menu = BuildAppMenu(trayActions)
	}
	if opts.Minimized {
		app.WindowStartState = options.Minimised
	}
	if err := wails.Run(app); err != nil {
		_ = sup.Stop()
		return err
	}
	_ = sup.Stop()
	return nil
}

// applyNativeWindowIconWithRetry waits for the platform window to become
// available without blocking Wails' UI thread. It is a separate function so
// the startup retry policy can be tested without Win32.
func applyNativeWindowIconWithRetry(ctx context.Context, apply func() error, attempts int, delay time.Duration) error {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := apply(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt+1 == attempts {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w (before retry: %v)", ctx.Err(), lastErr)
		case <-timer.C:
		}
	}
	return lastErr
}

// singleInstanceKey isolates QA, portable and alternate-profile runs without
// changing the one-window guarantee for normal installations. The override is
// hashed so it remains a bounded, opaque lock id on every platform.
func singleInstanceKey() string {
	override := strings.TrimSpace(os.Getenv("MUSICOPS_SINGLE_INSTANCE_ID"))
	if override == "" {
		return "musicops-desktop"
	}
	sum := sha256.Sum256([]byte(override))
	return "musicops-desktop-" + hex.EncodeToString(sum[:8])
}

// syncDesktopProxy mirrors the core's persisted outbound proxy into the
// desktop process. The Wails shell is separate from the core child process,
// so a default transport installed in the core does not cover update checks.
func syncDesktopProxy(ctx context.Context, handle *CoreHandle) error {
	netproxy.Install()
	if handle == nil || strings.TrimSpace(handle.URL) == "" {
		return fmt.Errorf("core handle is unavailable")
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, strings.TrimSuffix(handle.URL, "/")+"/v1/settings/proxy", nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth("musicops", handle.Password)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("core returned HTTP %d", response.StatusCode)
	}
	var body struct {
		OK    bool `json:"ok"`
		Proxy struct {
			URL string `json:"url"`
		} `json:"proxy"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body); err != nil {
		return err
	}
	if !body.OK {
		return fmt.Errorf("core rejected the proxy settings response")
	}
	_, err = netproxy.Configure(body.Proxy.URL)
	return err
}

// checkForUpdates runs one manual update check: Check, ask the user, then
// Stage (with progress in the log), Verify, Launch (waiting for this
// process), and quit so the installer can take over.
func checkForUpdates(ctx context.Context, logger *log.Logger, handle *CoreHandle) {
	if err := syncDesktopProxy(ctx, handle); err != nil {
		logger.Printf("update proxy settings unavailable: %v", err)
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: fmt.Sprintf("读取出站代理设置失败：%v", err),
			Buttons: []string{"确定"},
		})
		return
	}
	dataRoot := strings.TrimSpace(UserDataRoot())
	if dataRoot == "" {
		logger.Printf("update directory unavailable: empty user data root")
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: "无法确定用户数据目录，已取消检查更新。",
			Buttons: []string{"确定"},
		})
		return
	}
	u := &updater.Updater{
		HTTP:      &http.Client{Timeout: 10 * time.Minute},
		Directory: filepath.Join(dataRoot, "MusicOps", "updates"),
		Current:   version.Version,
		// System and Machine are left empty: the updater resolves them
		// from runtime ("win32"/"darwin", "amd64"/"arm64").
		TrustedHosts: []string{"api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com"},
	}
	checkCtx, cancelCheck := context.WithTimeout(ctx, 30*time.Second)
	rel, err := u.Check(checkCtx)
	cancelCheck()
	if err != nil {
		logger.Printf("update check failed: %v", err)
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: fmt.Sprintf("检查更新失败：%v", err),
			Buttons: []string{"确定"},
		})
		return
	}
	if rel == nil {
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.InfoDialog,
			Title:   "MusicOps 更新",
			Message: "已是最新版本。",
			Buttons: []string{"确定"},
		})
		return
	}
	answer, err := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
		Type:          wailsruntime.QuestionDialog,
		Title:         "MusicOps 更新",
		Message:       fmt.Sprintf("发现新版本 %s，是否下载并安装？", rel.Version),
		Buttons:       []string{"下载并安装", "稍后"},
		DefaultButton: "下载并安装",
		CancelButton:  "稍后",
	})
	if err != nil || !isUpdateInstallConfirmed(answer) {
		logger.Printf("update %s dismissed (answer=%q, err=%v)", rel.Version, answer, err)
		return
	}
	logger.Printf("user confirmed update %s (answer=%q), starting download", rel.Version, answer)
	staged, err := u.Stage(ctx, rel, func(percent int) {
		logger.Printf("downloading update %s: %d%%", rel.Version, percent)
	})
	if err != nil {
		logger.Printf("update download failed: %v", err)
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: fmt.Sprintf("下载更新失败：%v", err),
			Buttons: []string{"确定"},
		})
		return
	}
	if err := updater.Verify(staged); err != nil {
		logger.Printf("update verification failed: %v", err)
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: fmt.Sprintf("更新校验失败：%v", err),
			Buttons: []string{"确定"},
		})
		return
	}
	if err := u.Launch(staged, os.Getpid(), ""); err != nil {
		logger.Printf("update launch failed: %v", err)
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "MusicOps 更新",
			Message: fmt.Sprintf("启动安装器失败：%v", err),
			Buttons: []string{"确定"},
		})
		return
	}
	wailsruntime.Quit(ctx)
}
