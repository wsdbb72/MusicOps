// Settings storage: one Pebble JSON document per section under
// app/settings/<section>. Secrets never live here: keys, cookies and
// tokens go to the Vault (see vault.go) and only their refs or saved-state
// live in these documents. Every save is a compare-and-swap loop, the same
// shape the site and download settings already use.
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
)

// loadJSONSetting reads one settings document. found=false when the key was
// never saved; a corrupt document is an error, never a silent default.
func (a *App) loadJSONSetting(key []byte, out any) (bool, error) {
	var raw []byte
	var found bool
	err := a.engine.View(func(v *dataengine.View) error {
		var err error
		raw, found, err = v.Get(key)
		return err
	})
	if err != nil || !found {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

// casSaveJSON stores one fully precomputed document with compare-and-swap.
// Callers whose value was read, modified and written back (RMW) must use
// casMutateJSON/updateJSONSetting instead so a concurrent change is never
// clobbered by a stale snapshot; keep this only for exact, non-RMW keys.
func (a *App) casSaveJSON(key, encoded []byte) error {
	return a.casMutateJSON(key, func(found bool, current []byte) ([]byte, error) {
		return encoded, nil
	})
}

// settingsValidationError carries a user-facing 4xx message from inside a
// compare-and-swap mutate callback without leaking the callback loop.
type settingsValidationError struct{ message string }

func (e *settingsValidationError) Error() string { return e.message }

func settingsInvalid(message string) error {
	return &settingsValidationError{message: message}
}

func settingsValidationMessage(err error) (string, bool) {
	var validation *settingsValidationError
	if errors.As(err, &validation) {
		return validation.message, true
	}
	return "", false
}

// updateTypedSetting re-reads the latest document on every CAS retry, decodes
// it with decode, applies mutate, and stores the freshly encoded result.
func updateTypedSetting[T any](a *App, key []byte, decode func(found bool, raw []byte) (T, error), mutate func(*T) error) (T, error) {
	var out T
	err := a.updateJSONSetting(key, func(found bool, raw []byte) ([]byte, error) {
		value, err := decode(found, raw)
		if err != nil {
			return nil, err
		}
		if err := mutate(&value); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		out = value
		return encoded, nil
	})
	return out, err
}

// casMutateJSON 在每次 CAS 重试时基于最新读取到的 current 重新计算最终字节，
// 避免用入口处的旧快照覆盖并发更新（例如扫描缓存条目被并发失效）。
func (a *App) casMutateJSON(key []byte, mutate func(found bool, current []byte) ([]byte, error)) error {
	return a.updateJSONSetting(key, mutate)
}

// updateJSONSetting applies mutate to the stored document and writes the
// result with compare-and-swap. The document is re-read on every attempt, so a
// concurrent writer's change is never clobbered by a stale copy.
func (a *App) updateJSONSetting(key []byte, mutate func(found bool, raw []byte) ([]byte, error)) error {
	for attempt := 0; attempt < 8; attempt++ {
		var current []byte
		var present bool
		if err := a.engine.View(func(v *dataengine.View) error {
			var err error
			current, present, err = v.Get(key)
			return err
		}); err != nil {
			return err
		}
		encoded, err := mutate(present, current)
		if err != nil {
			return err
		}
		if len(encoded) == 0 {
			if !present {
				// 回调表示缺失时无需写入；绝不能创建一个空值 key，否则后续
				// JSON 解析会把它当成损坏文档。
				return nil
			}
			// 已存在的文档被回调返回空值时删除它，同样避免残留不可解析的空值。
			ok, err := a.engine.CompareAndSwap(
				[]dataengine.Condition{{Key: key, Value: current}},
				[]dataengine.Mutation{{Key: key, Delete: true}},
			)
			if err != nil {
				return err
			}
			if ok {
				return nil
			}
			continue
		}
		conditions := []dataengine.Condition{{Key: key, Absent: true}}
		if present {
			conditions = []dataengine.Condition{{Key: key, Value: current}}
		}
		ok, err := a.engine.CompareAndSwap(conditions, []dataengine.Mutation{{Key: key, Value: encoded}})
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return errors.New("settings changed under the write")
}

// cleanURL parses a service URL the way the Python config validators do: a
// bare origin (or origin + path for the AI/lyrics services), never with
// embedded credentials, a query string or a fragment. It returns the
// cleaned URL and its hostname. httpsOnly rejects plain HTTP, which is
// what the Python AI client and the lyrics primary service require.
func cleanURL(raw string, httpsOnly bool) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", errors.New("service url is required")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", "", errors.New("service url must not carry credentials, a query or a fragment")
	}
	if httpsOnly && parsed.Scheme != "https" {
		return "", "", errors.New("service url must use https")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", "", errors.New("service url must use http or https")
	}
	host := parsed.Hostname()
	if host == "" {
		return "", "", errors.New("service url host is required")
	}
	return strings.TrimSuffix(parsed.String(), "/"), host, nil
}

// cleanOrigin is cleanURL for services that take an origin only: the path
// must be empty or "/".
func cleanOrigin(raw string) (string, string, error) {
	cleaned, host, err := cleanURL(raw, false)
	if err != nil {
		return "", "", err
	}
	parsed, err := url.Parse(cleaned)
	if err != nil {
		return "", "", err
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", "", errors.New("service url must be an origin without a path")
	}
	parsed.Path = ""
	return parsed.String(), host, nil
}

// isLoopbackHost reports whether host is a loopback name or address, the
// only hosts the Python FlareSolverr validator accepts.
func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// vaultUserRef builds the Python setup.py secret() reference for a
// host-bound user secret: vault://user/<kind>/<sha256(host)[:12]>.
func vaultUserRef(kind, host string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(host)))
	return "vault://user/" + kind + "/" + hex.EncodeToString(sum[:])[:12]
}
