// Package sqliteuri builds SQLite URI DSNs safely.
package sqliteuri

import (
	"path/filepath"
	"strings"
)

// ReadOnlyDSN returns a read-only SQLite URI DSN. SQLite treats the part after
// "file:" as a URI, so %, ? and # in the filesystem path must be percent-encoded;
// otherwise a path containing those characters is truncated or fails to open.
func ReadOnlyDSN(path string) string {
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(path))
	return "file:" + escaped + "?mode=ro&_pragma=query_only(1)"
}
