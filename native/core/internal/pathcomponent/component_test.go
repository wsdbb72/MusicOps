package pathcomponent

import (
	"strings"
	"testing"
)

func TestValidateComponentForOSWindowsRules(t *testing.T) {
	for _, valid := range []string{"Artist", "群星", "A.B", "CONcert"} {
		if err := ValidateComponentForOS(valid, "windows"); err != nil {
			t.Fatalf("windows ValidateComponentForOS(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", ".", "..", "CON", "con.txt", "NUL", "COM1", "LPT9", "AC:DC", "a/b", "a\\b", "a?b", "tail.", "tail ", "bad\x01"} {
		if err := ValidateComponentForOS(invalid, "windows"); err == nil {
			t.Fatalf("windows ValidateComponentForOS(%q) accepted unsafe component", invalid)
		}
	}
}

func TestValidateComponentForOSPosixAllowsCommonTitleCharacters(t *testing.T) {
	for _, valid := range []string{"Artist", "群星", "AC:DC", "Why?", "CON", "tail.", "a*b", "a<b>c|d", "100% Pure"} {
		if err := ValidateComponentForOS(valid, "darwin"); err != nil {
			t.Fatalf("darwin ValidateComponentForOS(%q) = %v, want nil", valid, err)
		}
		if err := ValidateComponentForOS(valid, "linux"); err != nil {
			t.Fatalf("linux ValidateComponentForOS(%q) = %v, want nil", valid, err)
		}
	}
	// 反斜杠与 ASCII 控制字符在所有平台都拒绝，避免跨平台路径逃逸或不可见文件名。
	for _, invalid := range []string{
		"", ".", "..", "a/b", "a\\b", "..\\..\\x", "bad\x00name", "bad\nname", "bad\rname",
		"bad\tname", "bad\x1fname", "bad\x7fname", "\xff", strings.Repeat("x", 256),
	} {
		for _, goos := range []string{"darwin", "linux", "windows"} {
			if err := ValidateComponentForOS(invalid, goos); err == nil {
				t.Fatalf("%s ValidateComponentForOS(%q) accepted dangerous component", goos, invalid)
			}
		}
	}
	if ValidateRawComponentForOS("Trailing ", "windows") == nil {
		t.Fatal("windows raw trailing space was accepted")
	}
	if ValidateRawComponentForOS("Trailing ", "darwin") != nil {
		t.Fatal("posix trimmed trailing space was rejected")
	}
}
