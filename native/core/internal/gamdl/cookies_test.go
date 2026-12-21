package gamdl

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const cookieJSON = `[
 {"name":"media-user-token","value":"secret-token-value","domain":".music.apple.com","path":"/","secure":true,"httpOnly":true,"expirationDate":2000000000,"sameSite":"lax"},
 {"name":"dsid","value":"12345","domain":"music.apple.com","path":"/","secure":true,"expirationDate":2000000100},
 {"name":"unrelated","value":"nope","domain":"example.com","path":"/","secure":false}
]`

func TestConvertJSONProducesNetscapeRows(t *testing.T) {
	text, err := ConvertJSON([]byte(cookieJSON), "music.apple.com")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "unrelated") || strings.Contains(text, "nope") {
		t.Fatalf("cookie for another host leaked: %s", text)
	}
	if !strings.Contains(text, "#HttpOnly_.music.apple.com\tTRUE\t/\tTRUE\t2000000000\tmedia-user-token\tsecret-token-value") {
		t.Fatalf("unexpected media-user-token row: %s", text)
	}
	if !strings.Contains(text, ".music.apple.com\tTRUE\t/\tTRUE\t2000000100\tdsid\t12345") {
		t.Fatalf("missing dsid row: %s", text)
	}
	rows := ParseNetscape(text)
	if got := MediaUserToken(rows); got != "secret-token-value" {
		t.Fatalf("media-user-token=%q", got)
	}
	if len(rows) != 2 || !rows[0].HTTPOnly || !rows[0].Secure || rows[0].Expires != 2000000000 {
		t.Fatalf("parsed rows=%+v", rows)
	}
}

func TestDecodeCookieFileAcceptsJSONAndNetscape(t *testing.T) {
	text, converted, err := DecodeCookieFile([]byte(cookieJSON), "music.apple.com")
	if err != nil || !converted || !strings.Contains(text, "media-user-token") {
		t.Fatalf("json decode: converted=%v err=%v text=%q", converted, err, text)
	}
	netscape := "# Netscape HTTP Cookie File\n.music.apple.com\tTRUE\t/\tTRUE\t0\tmedia-user-token\tabc\n"
	text, converted, err = DecodeCookieFile([]byte(netscape), "music.apple.com")
	if err != nil || converted || text != netscape {
		t.Fatalf("netscape decode: converted=%v err=%v", converted, err)
	}
	if _, _, err := DecodeCookieFile(nil, "music.apple.com"); err == nil {
		t.Fatal("empty cookie file must fail")
	}
}

func TestWriteTempCookieFileIsPrivateAndRemovable(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteTempCookieFile(dir, "secret")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no POSIX mode bits; the file still must exist and be
	// removable, and os.CreateTemp already keeps it in the private temp dir.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("path=%s dir=%s", path, dir)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestRedactRemovesEverySecretValue(t *testing.T) {
	secrets := []string{"secret-token-value", "12345", "ab"}
	got := Redact("token=secret-token-value id=12345 short=ab", secrets)
	if strings.Contains(got, "secret-token-value") || strings.Contains(got, "12345") {
		t.Fatalf("secret survived: %s", got)
	}
	if !strings.Contains(got, "short=ab") {
		t.Fatalf("short value should be left alone: %s", got)
	}
}
