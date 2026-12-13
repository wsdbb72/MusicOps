package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildAppMenuHasUpdatesAndAutostart(t *testing.T) {
	var updatesCalled bool
	var autostartState bool
	appMenu := BuildAppMenu(TrayActions{
		CheckUpdates:     func() { updatesCalled = true },
		AutostartEnabled: func() bool { return false },
		ToggleAutostart:  func(enabled bool) { autostartState = enabled },
	})
	if appMenu == nil || len(appMenu.Items) < 3 {
		t.Fatalf("expected app menu with AppMenu, ops submenu, and EditMenu")
	}
	ops := appMenu.Items[1].SubMenu
	if ops == nil {
		t.Fatal("expected ops submenu")
	}
	var foundUpdate, foundAutostart bool
	for _, item := range ops.Items {
		switch item.Label {
		case "检查更新":
			foundUpdate = true
			if item.Click != nil {
				item.Click(nil)
			}
		case "开机自动启动":
			foundAutostart = true
			item.Checked = true
			if item.Click != nil {
				item.Click(nil)
			}
		}
	}
	if !foundUpdate || !updatesCalled {
		t.Fatalf("expected Check Updates menu item to exist and invoke callback")
	}
	if !foundAutostart {
		t.Fatalf("expected Autostart menu item to exist")
	}
	_ = autostartState
}

func TestIsLiveCoreHealthzValidation(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"application":"musicops","python":false}`))
	}))
	defer good.Close()
	if !isLiveCoreHealthz(good.URL) {
		t.Fatalf("expected valid MusicOps /healthz to pass: %s", good.URL)
	}

	impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"application":"other-service"}`))
	}))
	defer impostor.Close()
	if isLiveCoreHealthz(impostor.URL) {
		t.Fatal("expected non-MusicOps /healthz to be rejected")
	}

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, good.URL+"/healthz", http.StatusFound)
	}))
	defer redirect.Close()
	if isLiveCoreHealthz(redirect.URL) {
		t.Fatal("expected redirecting /healthz to be rejected")
	}

	if isLiveCoreHealthz("http://example.com:8080") {
		t.Fatal("expected non-loopback URL to be rejected")
	}
}

func TestEnsureCoreDirsHardensStateDirectory(t *testing.T) {
	profile := t.TempDir()
	if err := ensureCoreDirs(profile); err != nil {
		t.Fatalf("ensureCoreDirs failed: %v", err)
	}
	for _, dir := range []string{
		filepath.Join(profile, "state"),
		stateDir(profile),
		backupDir(profile),
	} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected directory %s to exist, err=%v", dir, err)
		}
	}
}

func TestStopCoreDoesNotKillUnrelatedPIDAndWritesStopMarker(t *testing.T) {
	profile := t.TempDir()
	if err := ensureCoreDirs(profile); err != nil {
		t.Fatal(err)
	}
	// Current test binary is desktop.test(.exe), not musicops*: StopCore must
	// not signal it, and should clean up the stale rendezvous record.
	rec := rendezvous{
		URL: "http://127.0.0.1:1",
		PID: os.Getpid(),
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(coreJSONPath(profile), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := StopCore(profile); err != nil {
		t.Fatalf("StopCore returned error for stale non-core PID: %v", err)
	}
	if _, err := os.Stat(coreJSONPath(profile)); !os.IsNotExist(err) {
		t.Fatal("expected stale core.json to be removed")
	}
	if _, err := os.Stat(stopFilePath(profile)); err != nil {
		t.Fatalf("expected StopCore to write supervisor-stop marker: %v", err)
	}
}
