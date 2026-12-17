// Package pathcomponent validates one path component with cross-platform
// rules: Windows uses strict portability rules (reserved device names, illegal
// characters, trailing dots/spaces); POSIX only rejects genuinely dangerous
// names so common titles such as "AC:DC" or "Why?" can still be published.
package pathcomponent

import (
	"errors"
	"runtime"
	"strings"
	"unicode/utf8"
)

var errUnsafe = errors.New("unsafe path component")

var reservedWindowsNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// ValidateComponent validates a component for the current platform.
func ValidateComponent(name string) error {
	return ValidateComponentForOS(name, runtime.GOOS)
}

// ValidateRawComponent validates the caller-supplied raw spelling before
// trimming. On Windows a trailing space is unsafe and must not be hidden by
// trimming; POSIX trims and validates the trimmed name.
func ValidateRawComponent(raw string) error {
	return ValidateRawComponentForOS(raw, runtime.GOOS)
}

func ValidateRawComponentForOS(raw, goos string) error {
	if IsWindows(goos) && (strings.HasSuffix(raw, " ") || strings.HasSuffix(raw, "\t")) {
		return errUnsafe
	}
	return ValidateComponentForOS(strings.TrimSpace(raw), goos)
}

// IsWindows reports whether the target GOOS needs strict Windows file-name rules.
func IsWindows(goos string) bool {
	return strings.EqualFold(strings.TrimSpace(goos), "windows")
}

// ValidateComponentForOS validates one component for an explicit GOOS. All
// platforms reject empty/dot names, separators (/ and \), invalid UTF-8 and
// ASCII control characters (0x00-0x1F, 0x7F); backslash and controls are
// rejected on POSIX too because exported files may later be read on Windows or
// over SMB/NAS, where they would become path separators or invisible names.
// Windows additionally rejects reserved device names, forbidden characters and
// trailing dots/spaces; POSIX still allows :?*<>| etc.
func ValidateComponentForOS(name, goos string) error {
	if !utf8.ValidString(name) {
		return errUnsafe
	}
	if name == "" || name == "." || name == ".." {
		return errUnsafe
	}
	if len(name) > 255 {
		return errUnsafe
	}
	if strings.ContainsAny(name, "/\\") {
		return errUnsafe
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errUnsafe
		}
	}
	if !IsWindows(goos) {
		return nil
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return errUnsafe
	}
	if strings.ContainsAny(name, `<>:"\|?*`) {
		return errUnsafe
	}
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	if reservedWindowsNames[strings.ToUpper(stem)] {
		return errUnsafe
	}
	return nil
}
