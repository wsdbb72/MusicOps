package sqliteuri

import "testing"

func TestReadOnlyDSNEscapesSpecialCharacters(t *testing.T) {
	dsn := ReadOnlyDSN("/tmp/dir#1/a?b%20/source.sqlite")
	for _, want := range []string{"%23", "%3F", "%25"} {
		if !contains(dsn, want) {
			t.Fatalf("DSN %q missing escaped %q", dsn, want)
		}
	}
	if dsn != "file:/tmp/dir%231/a%3Fb%2520/source.sqlite?mode=ro&_pragma=query_only(1)" {
		t.Fatalf("unexpected DSN %q", dsn)
	}
}

func contains(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
