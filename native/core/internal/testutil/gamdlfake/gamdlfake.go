// Package gamdlfake provides a portable, in-process stand-in for the gamdl
// CLI used by tests. Tests re-exec their own test binary with these
// environment variables set, so the fake works on Windows as well as Unix
// without shell scripts or exec permission bits.
package gamdlfake

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Environment variables read by Run. None start with MUSICOPS_, so
// gamdl.SanitizeEnv keeps them when the child process is launched.
const (
	ModeEnv     = "GAMDL_TEST_HELPER_MODE"
	OutputEnv   = "GAMDL_TEST_HELPER_OUTPUT"
	FixtureEnv  = "GAMDL_TEST_HELPER_FIXTURE"
	FileEnv     = "GAMDL_TEST_HELPER_FILE"
	EnvFileEnv  = "GAMDL_TEST_HELPER_ENVFILE"
	ArgsFileEnv = "GAMDL_TEST_HELPER_ARGSFILE"
)

const (
	ModeStage    = "stage"
	ModeAuthFail = "authfail"
)

const defaultStageFile = "Artist/Album/track.flac"

// Run executes the fake gamdl when ModeEnv is set. ok is false for ordinary
// test process startup.
func Run() (code int, ok bool) {
	mode := strings.TrimSpace(os.Getenv(ModeEnv))
	if mode == "" {
		return 0, false
	}
	if argsFile := os.Getenv(ArgsFileEnv); argsFile != "" {
		if err := os.WriteFile(argsFile, []byte(strings.Join(os.Args[1:], "\n")+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1, true
		}
	}
	if envFile := os.Getenv(EnvFileEnv); envFile != "" {
		content := strings.Join([]string{
			os.Getenv("MUSICOPS_GAMDL_WRAPPER_URL"),
			os.Getenv("MUSICOPS_WRAPPER_ACCOUNT_URL"),
			os.Getenv("MUSICOPS_GAMDL_CODEC_PRIORITY"),
		}, "\n") + "\n"
		if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1, true
		}
	}
	switch mode {
	case ModeAuthFail:
		fmt.Fprintln(os.Stdout, os.Getenv(OutputEnv))
		return 1, true
	case ModeStage:
		if err := stage(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1, true
		}
		return 0, true
	default:
		fmt.Fprintln(os.Stderr, "unknown fake gamdl mode:", mode)
		return 2, true
	}
}

func stage() error {
	out := ""
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		if args[i] == "--output-path" && i+1 < len(args) {
			out = args[i+1]
			i++
		}
	}
	if out == "" {
		return fmt.Errorf("fake gamdl: --output-path missing")
	}
	rel := os.Getenv(FileEnv)
	if rel == "" {
		rel = defaultStageFile
	}
	target := filepath.Join(out, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	data := []byte("fLaC")
	if fixture := os.Getenv(FixtureEnv); fixture != "" {
		raw, err := os.ReadFile(fixture)
		if err != nil {
			return err
		}
		data = raw
	}
	return os.WriteFile(target, data, 0o600)
}
