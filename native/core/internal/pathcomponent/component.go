// Package pathcomponent validates one path component with cross-platform
// Windows-safe rules so published library paths cannot collide or fail on
// Windows (illegal characters, trailing dots/spaces, reserved device names).
package pathcomponent

import (
	"errors"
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

// ValidateComponent rejects empty/dot names, invalid UTF-8, trailing dot or
// space, Windows-forbidden characters and reserved device names. The rules
// mirror qbittorrent.validateComponent and are enforced on every platform to
// keep libraries portable.
func ValidateComponent(name string) error {
	if !utf8.ValidString(name) {
		return errUnsafe
	}
	if name == "" || name == "." || name == ".." ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return errUnsafe
	}
	if strings.ContainsAny(name, `<>:"/\|?*`) {
		return errUnsafe
	}
	for _, r := range name {
		if r < 0x20 {
			return errUnsafe
		}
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
