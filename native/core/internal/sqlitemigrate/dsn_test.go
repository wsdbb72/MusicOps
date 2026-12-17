package sqlitemigrate

import (
	"strings"
	"testing"
)

func TestSQLiteDSNEscapesSpecialCharacters(t *testing.T) {
	dsn := sqliteDSN("/tmp/dir#1/a?b%20/source.sqlite")
	if !strings.Contains(dsn, "%23") || !strings.Contains(dsn, "%3F") || !strings.Contains(dsn, "%25") {
		t.Fatalf("DSN did not escape URI special characters: %q", dsn)
	}
}
