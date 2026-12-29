//go:build darwin

package vault

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	macKeychainService = "com.musicops.desktop.vault"
	macKeychainAccount = "master-key-v1"
)

var (
	macKeyMu     sync.Mutex
	macKeyFileMu sync.Mutex
	macKeyCache  = map[string][]byte{}
)

// platformProtect encrypts/decrypts with the macOS Keychain master key.
func platformProtect(data []byte, decrypt bool) ([]byte, error) {
	if keyFile := os.Getenv("MUSICOPS_VAULT_KEY_FILE"); keyFile != "" {
		key, err := darwinKeyFileMasterKey(keyFile, !decrypt)
		if err != nil {
			return nil, err
		}
		if decrypt {
			return open(macMagic, key, data)
		}
		return seal(macMagic, key, data)
	}
	key, err := macMasterKey(!decrypt)
	if err != nil {
		return nil, err
	}
	if decrypt {
		return open(macMagic, key, data)
	}
	return seal(macMagic, key, data)
}

// darwinKeyFileMasterKey loads or atomically creates a 32-byte master key file
// when MUSICOPS_VAULT_KEY_FILE is set on macOS, mirroring protect_linux.go.
func darwinKeyFileMasterKey(path string, create bool) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("macOS credential key path must be absolute")
	}
	macKeyFileMu.Lock()
	defer macKeyFileMu.Unlock()
	if err := privateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(filepath.Dir(path), filepath.Base(path)+".lock")
	release, err := lockFile(lockPath)
	if err != nil {
		return nil, err
	}
	defer release()
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && create {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		tmpPath := path + ".tmp"
		_ = os.Remove(tmpPath)
		fd, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		writeOK := false
		defer func() {
			if !writeOK {
				_ = os.Remove(tmpPath)
			}
		}()
		if _, err := fd.Write(key); err != nil {
			_ = fd.Close()
			return nil, err
		}
		if err := fd.Sync(); err != nil {
			_ = fd.Close()
			return nil, err
		}
		if err := fd.Close(); err != nil {
			return nil, err
		}
		if err := os.Rename(tmpPath, path); err != nil {
			return nil, err
		}
		writeOK = true
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("macOS credential master key is missing; restore the original key, a new key cannot decrypt old credentials")
		}
		return nil, err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("macOS credential key must belong to the current user with 0600 permissions")
	}
	buf := make([]byte, 33)
	n, err := io.ReadFull(fd, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	if n != 32 {
		return nil, errors.New("macOS credential master key is corrupt")
	}
	return buf[:32], nil
}

// macMasterKey returns the 32-byte master key from the macOS Keychain,
// creating it when create is true. It shells out to /usr/bin/security, the
// same mechanism the Python vault uses, so both sides share one key.
func macMasterKey(create bool) ([]byte, error) {
	selected := os.Getenv("MUSICOPS_KEYCHAIN_PATH")
	if selected != "" {
		abs, err := filepath.Abs(selected)
		if err != nil {
			return nil, errors.New("the specified macOS keychain does not exist")
		}
		if info, err := os.Stat(abs); err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("the specified macOS keychain does not exist")
		}
		selected = abs
	}
	macKeyMu.Lock()
	defer macKeyMu.Unlock()
	if key, ok := macKeyCache[selected]; ok {
		return key, nil
	}
	query := []string{"find-generic-password", "-s", macKeychainService, "-a", macKeychainAccount, "-w"}
	out, code := runSecurity(query, selected)
	if code == 44 && create {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		encoded := base64.StdEncoding.EncodeToString(raw)
		// Pass the secret via security's interactive stdin mode (-i) instead of
		// argv so the base64 master key never appears in process listings.
		line := "add-generic-password -s " + macKeychainService + " -a " + macKeychainAccount + " -w " + encoded
		if selected != "" {
			line += " " + strconv.Quote(selected)
		}
		_, _ = runSecurityStdin(line + "\n")
		out, code = runSecurity(query, selected)
	}
	if code != 0 {
		return nil, errors.New("macOS keychain master key is unavailable; unlock the keychain or re-enter the credentials")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil || len(key) != 32 {
		return nil, errors.New("macOS keychain master key has an invalid format")
	}
	macKeyCache[selected] = key
	return key, nil
}

// runSecurity runs /usr/bin/security and returns its stdout and exit code.
// The keychain path, when set, is appended as the final argument, matching
// the Python call.
func runSecurity(args []string, keychain string) (string, int) {
	full := args
	if keychain != "" {
		full = append(append([]string{}, args...), keychain)
	}
	cmd := exec.Command("/usr/bin/security", full...)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		return "", -1
	}
	return string(out), 0
}

// runSecurityStdin runs /usr/bin/security in interactive mode (-i) with the
// command supplied via stdin so secrets never appear in argv.
func runSecurityStdin(input string) (string, int) {
	cmd := exec.Command("/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		return "", -1
	}
	return string(out), 0
}
