package gamdl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const defaultGamdlRunTimeout = 4 * time.Minute

// ErrAuthExpired marks a gamdl run that failed because the Apple Music login
// is no longer valid. Callers turn it into the admin alert event.
var ErrAuthExpired = errors.New("Apple Music 登录态失效")

// Config is one gamdl invocation. Bin is resolved by the caller; CookiePath
// must point at a 0600 Netscape file when cookies authentication is used.
// WrapperV2 selects gamdl's native --auth-mode wrapper authentication and
// does not require a CookiePath.
type Config struct {
	Bin               string
	CookiePath        string
	OutputDir         string
	TempDir           string
	CodecPriority     string
	Storefront        string
	WrapperURL        string
	WrapperV2         bool
	WrapperAccountURL string
	ExtraArgs         []string
}

// Result is the successful part of one run.
type Result struct {
	Files  []string
	Output string
}

// DefaultCodecPriority asks for Hi-Res ALAC first and never downgrades to a
// lower lossless tier unless the requested Hi-Res track is unavailable.
const DefaultCodecPriority = "alac-hires,alac-lossless,alac"

var allowedCodecs = map[string]bool{
	"alac-hires":    true,
	"alac-lossless": true,
	"alac":          true,
	"aac-web":       true,
	"aac":           true,
	"aac-he":        true,
	"aac-he-web":    true,
	"aac-binaural":  true,
	"aac-downmix":   true,
	"atmos":         true,
	"ac3":           true,
}

// NormalizeCodecPriority keeps the known gamdl codec names in caller order
// and falls back to ALAC when nothing valid remains.
func NormalizeCodecPriority(raw string) string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		codec := strings.ToLower(strings.TrimSpace(part))
		if codec == "" || seen[codec] || !allowedCodecs[codec] {
			continue
		}
		seen[codec] = true
		out = append(out, codec)
	}
	if len(out) == 0 {
		return DefaultCodecPriority
	}
	// Older profiles may persist the legacy default "alac". Expand it to the
	// full Hi-Res-first chain so existing configurations never downgrade.
	if len(out) == 1 && out[0] == "alac" {
		return DefaultCodecPriority
	}
	return strings.Join(out, ",")
}

// BuildArgs renders the gamdl command line. The URL is always last so a
// leading dash in a catalogue id can never be read as an option.
func wrapperAuthEnabled(cfg Config) bool {
	return cfg.WrapperV2 && strings.TrimSpace(cfg.WrapperURL) != ""
}

func BuildArgs(cfg Config, url string) []string {
	codec := NormalizeCodecPriority(cfg.CodecPriority)
	args := []string{"--no-config-file"}
	if wrapperAuthEnabled(cfg) {
		args = append(args,
			"--auth-mode", "wrapper",
			"--wrapper-url", strings.TrimSpace(cfg.WrapperURL),
		)
	} else {
		args = append(args,
			"--auth-mode", "cookies",
			"--cookies-path", cfg.CookiePath,
		)
	}
	args = append(args,
		"--output-path", cfg.OutputDir,
		"--temp-path", cfg.TempDir,
		"--song-codec-priority", codec,
		"--synced-lyrics-format", "lrc",
		"--cover-size", "3000",
		"--overwrite",
		"--log-level", "ERROR",
	)
	args = append(args, cfg.ExtraArgs...)
	args = append(args, url)
	return args
}

// audioExtensions are the files gamdl may leave in its output directory.
var audioExtensions = map[string]bool{
	".flac": true,
	".m4a":  true,
	".alac": true,
	".mp4":  true,
}

// FindAudioFiles lists the audio files below dir, largest first. Covers,
// lyrics and playlists are ignored.
func FindAudioFiles(dir string) ([]string, error) {
	files := make([]string, 0, 4)
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !audioExtensions[strings.ToLower(filepath.Ext(entry.Name()))] {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(files, func(i, j int) bool {
		left, leftErr := os.Stat(files[i])
		right, rightErr := os.Stat(files[j])
		if leftErr != nil || rightErr != nil {
			return files[i] < files[j]
		}
		if left.Size() != right.Size() {
			return left.Size() > right.Size()
		}
		return files[i] < files[j]
	})
	return files, nil
}

var (
	authStatusPattern = regexp.MustCompile(`(?i)\b(401|403)\b`)
	authPhrasePattern = regexp.MustCompile(`(?i)(cookies?\s+expired|expired\s+cookies?|invalid\s+cookies?|` +
		`not\s+logged\s+in|login\s+required|unauthori[sz]ed|forbidden|` +
		`media-user-token|authentication\s+(failed|required)|token\s+expired|` +
		`no\s+active\s+subscription|active\s+subscription)`)
)

// ClassifyFailure turns gamdl's exit status and output into ErrAuthExpired
// when the text proves the login is gone, otherwise a bounded summary.
func ClassifyFailure(output string, exitErr error) error {
	clean := strings.TrimSpace(output)
	if authPhrasePattern.MatchString(clean) || authStatusPattern.MatchString(clean) {
		return fmt.Errorf("%w: %s", ErrAuthExpired, firstLine(clean))
	}
	if exitErr == nil {
		return nil
	}
	if clean == "" {
		return fmt.Errorf("gamdl 退出失败：%w", exitErr)
	}
	return fmt.Errorf("gamdl 退出失败：%s", firstLine(clean))
}

func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if index := strings.IndexAny(text, "\r\n"); index >= 0 {
		text = text[:index]
	}
	if len(text) > 400 {
		text = text[:400] + "…"
	}
	return text
}

// Run executes gamdl once. Output is capped so a chatty subprocess cannot
// exhaust memory, and every secret value is redacted before it is returned.
func Run(ctx context.Context, cfg Config, url string, secrets []string) (Result, error) {
	if strings.TrimSpace(cfg.Bin) == "" {
		return Result{}, errors.New("未配置 gamdl 可执行程序")
	}
	if wrapperAuthEnabled(cfg) {
		if err := ValidateWrapperURL(cfg.WrapperURL); err != nil {
			return Result{}, errors.New("Apple Music wrapper 地址无效")
		}
	} else if strings.TrimSpace(cfg.CookiePath) == "" {
		return Result{}, errors.New("未准备 gamdl Cookie 文件")
	}
	if strings.TrimSpace(cfg.OutputDir) == "" || strings.TrimSpace(cfg.TempDir) == "" {
		return Result{}, errors.New("gamdl 输出目录为空")
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o700); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(cfg.TempDir, 0o700); err != nil {
		return Result{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, defaultGamdlRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, cfg.Bin, BuildArgs(cfg, url)...)
	cmd.Dir = cfg.TempDir
	cmd.Env = append(SanitizeEnv(os.Environ()), WrapperEnv(cfg)...)
	var buffer limitedBuffer
	buffer.limit = 64 << 10
	cmd.Stdout = &buffer
	cmd.Stderr = &buffer
	err := cmd.Run()
	output := Redact(buffer.String(), secrets)
	if err != nil {
		if ctx.Err() != nil {
			return Result{Files: nil, Output: output}, ctx.Err()
		}
		if classified := ClassifyFailure(output, err); classified != nil {
			return Result{Files: nil, Output: output}, classified
		}
		return Result{Files: nil, Output: output}, err
	}
	files, findErr := FindAudioFiles(cfg.OutputDir)
	if findErr != nil {
		return Result{Output: output}, findErr
	}
	if len(files) == 0 {
		return Result{Output: output}, errors.New("gamdl 没有产出音频文件")
	}
	return Result{Files: files, Output: output}, nil
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	_, _ = b.Buffer.Write(p)
	return len(p), nil
}

// ValidateOutputURL accepts only public Apple Music track/album URLs. gamdl
// must never be pointed at a loopback or metadata address.
func ValidateOutputURL(raw string) error {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if !strings.HasPrefix(lower, "https://music.apple.com/") {
		return errors.New("gamdl 只接受 https://music.apple.com/ 链接")
	}
	return nil
}
