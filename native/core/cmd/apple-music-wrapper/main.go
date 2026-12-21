// Command apple-music-wrapper runs the optional Apple Music decryption
// wrapper. When the pinned real wrapper-v2 runtime and a verified Apple Music
// APK are present, it stages the private rootfs and execs wrapperd on the
// loopback listen address. Otherwise it serves a lightweight health endpoint
// that reports the missing APK honestly; it never simulates an Apple login.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
)

func main() {
	cfg, err := applemusicwrapper.ConfigFromEnv(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "apple-music-wrapper: invalid configuration:", err)
		os.Exit(2)
	}
	listen := flag.String("listen", cfg.Listen, "listen address (loopback, private or container wildcard)")
	healthcheck := flag.Bool("healthcheck", false, "probe the local health endpoint and exit")
	flag.Parse()

	cfg.Listen = *listen
	if err := applemusicwrapper.ValidateListen(cfg.Listen); err != nil {
		fmt.Fprintln(os.Stderr, "apple-music-wrapper: invalid listen address:", err)
		os.Exit(2)
	}
	if *healthcheck {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := wrapperHealthcheck(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "apple-music-wrapper: unhealthy:", err)
			os.Exit(1)
		}
		return
	}

	logger := log.New(os.Stderr, "apple-music-wrapper ", log.LstdFlags)
	// Log only capability booleans, never URLs, tokens or cookies.
	logger.Printf("listening=%s account_configured=%t decrypt_configured=%t",
		cfg.Listen, cfg.AccountURL != "", cfg.DecryptURL != "")

	if tryLaunchWrapperV2(cfg.Listen, logger) {
		// tryLaunchWrapperV2 only returns after a successful exec on Windows;
		// on Unix an exec failure is logged and the honest stub starts.
	}

	server := applemusicwrapper.New(cfg, nil, logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := server.Serve(ctx); err != nil {
		logger.Println("server stopped:", err)
		os.Exit(1)
	}
}

func tryLaunchWrapperV2(listen string, logger *log.Logger) bool {
	assets := applemusicwrapper.WrapperV2AssetsDir()
	if !applemusicwrapper.WrapperV2RuntimeReady(assets) {
		return false
	}
	apkPath := strings.TrimSpace(os.Getenv("MUSICOPS_WRAPPER_APK_PATH"))
	if apkPath == "" {
		return false
	}
	if info, err := os.Stat(apkPath); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	rootfs := applemusicwrapper.WrapperV2RootFSDir(apkPath)
	if err := applemusicwrapper.StageWrapperV2RootFS(apkPath, rootfs, assets); err != nil {
		logger.Printf("wrapper-v2 rootfs staging failed: %v", err)
		return false
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil || host == "" || port == "" {
		logger.Printf("wrapper-v2 listen address invalid")
		return false
	}
	arch := "x86_64"
	switch runtime.GOARCH {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "arm64-v8a"
	}
	wrapperd := filepath.Join(assets, "wrapperd")
	env := envWithOverrides(map[string]string{
		"WRAPPER_HOST":     host,
		"WRAPPER_PORT":     port,
		"WRAPPER_ARCH":     arch,
		"WRAPPER_LAUNCHER": filepath.Join(assets, "worker-launch"),
		"WRAPPER_ROOTFS":   rootfs,
		"WRAPPER_DNS":      firstNonEmptyEnv("MUSICOPS_WRAPPER_DNS", "WRAPPER_DNS", "1.1.1.1,8.8.8.8"),
		"RUST_LOG":         firstNonEmptyEnv("MUSICOPS_WRAPPER_LOG_LEVEL", "RUST_LOG", "info"),
	})
	logger.Printf("starting real wrapper-v2 on %s:%s profile=%s", host, port, arch)
	if err := execWrapperV2(wrapperd, env); err != nil {
		logger.Printf("wrapper-v2 start failed: %v", err)
		return false
	}
	return true
}

func firstNonEmptyEnv(keysAndFallback ...string) string {
	if len(keysAndFallback) < 2 {
		return ""
	}
	fallback := keysAndFallback[len(keysAndFallback)-1]
	for _, key := range keysAndFallback[:len(keysAndFallback)-1] {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return fallback
}

func envWithOverrides(overrides map[string]string) []string {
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

func wrapperHealthcheck(ctx context.Context, cfg applemusicwrapper.Config) error {
	if err := applemusicwrapper.Healthcheck(ctx, cfg); err == nil {
		return nil
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/health", nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("/health HTTP %d", response.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&payload); err != nil {
		return err
	}
	if payload.Status != "ok" {
		return fmt.Errorf("/health status %q", payload.Status)
	}
	return nil
}
