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
	for _, valid := range []string{"Artist", "群星", "AC:DC", "Why?", "CON", "tail.", "a\\b", "100% Pure"} {
		if err := ValidateComponentForOS(valid, "darwin"); err != nil {
			t.Fatalf("darwin ValidateComponentForOS(%q) = %v, want nil", valid, err)
		}
		if err := ValidateComponentForOS(valid, "linux"); err != nil {
			t.Fatalf("linux ValidateComponentForOS(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", ".", "..", "a/b", "bad\x00name", "\xff", strings.Repeat("x", 256)} {
		if err := ValidateComponentForOS(invalid, "linux"); err == nil {
			t.Fatalf("posix ValidateComponentForOS(%q) accepted dangerous component", invalid)
		}
	}
	if ValidateRawComponentForOS("Trailing ", "windows") == nil {
		t.Fatal("windows raw trailing space was accepted")
	}
	if ValidateRawComponentForOS("Trailing ", "darwin") != nil {
		t.Fatal("posix trimmed trailing space was rejected")
	}
}
