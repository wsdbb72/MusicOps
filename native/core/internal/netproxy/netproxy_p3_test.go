package netproxy

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestSanitizedEnvironmentCaseInsensitive(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"Http_Proxy=http://127.0.0.1:7890",
		"Https_Proxy=http://127.0.0.1:7890",
		"No_Proxy=localhost",
		"All_Proxy=socks5://127.0.0.1:7891",
		"KEEP_ME=1",
	}
	got := SanitizedEnvironment(env)
	for _, entry := range got {
		if strings.Contains(strings.ToLower(entry), "proxy") {
			t.Fatalf("mixed-case proxy env leaked: %q", entry)
		}
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 non-proxy vars, got %v", got)
	}
}

func TestCheckConnectivityRedactsCredentialsOnError(t *testing.T) {
	res := CheckConnectivity(context.Background(), "http://alice:super-secret-pass@127.0.0.1:7890")
	if res.OK {
		t.Fatal("expected credentials proxy to fail normalization")
	}
	if strings.Contains(res.Proxy, "super-secret-pass") || strings.Contains(res.Error, "super-secret-pass") {
		t.Fatalf("password leaked in ConnectivityResult: %+v", res)
	}
}

func TestInstallIdempotent(t *testing.T) {
	Install()
	first := http.DefaultTransport
	Install()
	if http.DefaultTransport != first {
		t.Fatal("expected repeated Install() not to replace http.DefaultTransport")
	}
}
