package app

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Issue #23-3: HEAD is served by GET routes, so it must not bypass the
// cross-site check for side-effect endpoints.
func TestCrossSiteHEADOnSideEffectGETIsBlocked(t *testing.T) {
	for _, path := range []string{"/v1/library/duplicates", "/v1/library/tools/scan", "/v1/qobuz/direct-download"} {
		cross := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8080"+path, nil)
		cross.Host = "127.0.0.1:8080"
		cross.Header.Set("Sec-Fetch-Site", "cross-site")
		if sameOriginMutationAllowed(cross) {
			t.Fatalf("cross-site HEAD %s was allowed", path)
		}
		evil := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8080"+path, nil)
		evil.Host = "127.0.0.1:8080"
		evil.Header.Set("Origin", "https://evil.example")
		if sameOriginMutationAllowed(evil) {
			t.Fatalf("foreign-origin HEAD %s was allowed", path)
		}
		same := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8080"+path, nil)
		same.Host = "127.0.0.1:8080"
		same.Header.Set("Sec-Fetch-Site", "same-origin")
		if !sameOriginMutationAllowed(same) {
			t.Fatalf("same-origin HEAD %s was blocked", path)
		}
	}
	// Ordinary reads stay open for HEAD and GET.
	plain := httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8080/v1/jobs", nil)
	plain.Header.Set("Sec-Fetch-Site", "cross-site")
	if !sameOriginMutationAllowed(plain) {
		t.Fatal("plain HEAD read was blocked")
	}
}

// Issue #23-4: a reverse proxy that only rewrites Host must keep working for
// real same-origin browser requests, without trusting a foreign Origin.
func TestReverseProxyHostRewriteAllowsBrowserSameOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "https://music.example.com")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if !sameOriginMutationAllowed(req) {
		t.Fatal("browser same-origin POST behind a Host-rewriting proxy was blocked")
	}
	foreign := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
	foreign.Host = "127.0.0.1:8080"
	foreign.Header.Set("Origin", "https://evil.example")
	foreign.Header.Set("Sec-Fetch-Site", "same-site")
	if sameOriginMutationAllowed(foreign) {
		t.Fatal("same-site but foreign origin POST was allowed")
	}
}

func TestAllowedOriginsNormalizesDefaultPortAndPinsScheme(t *testing.T) {
	post := func(origin string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/settings/download", nil)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Origin", origin)
		return req
	}
	t.Setenv("MUSICOPS_ALLOWED_ORIGINS", "https://music.example.com:443, lan.example:80")
	if !sameOriginMutationAllowed(post("https://music.example.com")) {
		t.Fatal("explicit :443 in allow-list did not match browser origin without port")
	}
	if sameOriginMutationAllowed(post("http://music.example.com")) {
		t.Fatal("https allow-list entry unlocked an http origin")
	}
	if !sameOriginMutationAllowed(post("http://lan.example")) {
		t.Fatal("bare host:80 allow-list entry did not match http origin")
	}
	if sameOriginMutationAllowed(post("https://music.example.com.evil.example")) {
		t.Fatal("suffix host matched the allow-list")
	}
	// Previously supported spellings keep working.
	t.Setenv("MUSICOPS_ALLOWED_ORIGINS", "https://ops.internal:8443,ops2.internal")
	if !sameOriginMutationAllowed(post("https://ops.internal:8443")) || !sameOriginMutationAllowed(post("https://ops2.internal")) {
		t.Fatal("existing allow-list spellings stopped matching")
	}
	// Explicit default port in the Host header still matches.
	req := post("https://music.example.com")
	req.Host = "music.example.com:443"
	t.Setenv("MUSICOPS_ALLOWED_ORIGINS", "")
	if !sameOriginMutationAllowed(req) {
		t.Fatal("Host with explicit default port did not match origin")
	}
}

func xlsxFixture(t *testing.T, shared []string, sheetRows string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if shared != nil {
		w, err := zw.Create("xl/sharedStrings.xml")
		if err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
		for _, s := range shared {
			sb.WriteString("<si><t>" + s + "</t></si>")
		}
		sb.WriteString("</sst>")
		_, _ = w.Write([]byte(sb.String()))
	}
	w, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + sheetRows + `</sheetData></worksheet>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func columnName(col int) string {
	name := ""
	for col > 0 {
		col--
		name = string(rune('A'+col%26)) + name
		col /= 26
	}
	return name
}

// Issue #23-2: the size limit must trip before a huge row is materialized.
func TestXLSXToTableRejectsSharedStringAmplification(t *testing.T) {
	big := strings.Repeat("x", 40<<10)
	var row strings.Builder
	row.WriteString(`<row r="1">`)
	for col := 1; col <= maxXLSXCol; col++ {
		fmt.Fprintf(&row, `<c r="%s1" t="s"><v>0</v></c>`, columnName(col))
	}
	row.WriteString(`</row>`)
	if _, err := xlsxToTable(xlsxFixture(t, []string{big}, row.String())); err == nil {
		t.Fatal("amplified shared-string row was accepted")
	}
}

func TestXLSXToTableKeepsNormalOutput(t *testing.T) {
	rows := `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="C1" t="s"><v>1</v></c></row>` +
		`<row r="3"><c r="B3" t="inlineStr"><is><t>inline</t></is></c></row>`
	got, err := xlsxToTable(xlsxFixture(t, []string{"Title", "Artist"}, rows))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Title\t\tArtist\n\tinline\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
