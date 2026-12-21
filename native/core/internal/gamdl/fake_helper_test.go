package gamdl

import (
	"os"
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/testutil/gamdlfake"
)

func TestMain(m *testing.M) {
	if code, ok := gamdlfake.Run(); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func fakeGamdlExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}
