package app

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/qobuz"
)

const (
	qobuzStreamingRef = "vault://streaming/qobuz"
	qobuzHost         = "www.qobuz.com"
)

var qobuzSettingsKey = []byte("app/settings/qobuz")

// qobuzSettings persists non-secret Qobuz preferences in Pebble.
// Secrets (user_auth_token, email, password) live exclusively in Vault.
type qobuzSettings struct {
	Enabled     bool   `json:"enabled"`
	UserID      string `json:"user_id,omitempty"`
	MaxFormatID int    `json:"max_format_id,omitempty"`
	UpdatedNS   int64  `json:"updated_ns"`
}

func (a *App) loadQobuzSettings() (qobuzSettings, error) {
	var out qobuzSettings
	_, err := a.loadJSONSetting(qobuzSettingsKey, &out)
	if err != nil {
		return qobuzSettings{}, err
	}
	out.MaxFormatID = qobuz.NormalizeMaxFormatID(out.MaxFormatID)
	return out, nil
}

func decodeQobuzSettings(found bool, raw []byte) (qobuzSettings, error) {
	var out qobuzSettings
	if !found || len(raw) == 0 {
		out.MaxFormatID = qobuz.NormalizeMaxFormatID(out.MaxFormatID)
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return qobuzSettings{}, err
	}
	out.MaxFormatID = qobuz.NormalizeMaxFormatID(out.MaxFormatID)
	return out, nil
}

func (a *App) updateQobuzSettingsRecord(mutate func(*qobuzSettings) error) error {
	_, err := updateTypedSetting(a, qobuzSettingsKey, decodeQobuzSettings, func(v *qobuzSettings) error {
		if err := mutate(v); err != nil {
			return err
		}
		v.MaxFormatID = qobuz.NormalizeMaxFormatID(v.MaxFormatID)
		v.UpdatedNS = a.now().UnixNano()
		return nil
	})
	return err
}

func (a *App) saveQobuzSettingsRecord(in qobuzSettings) error {
	return a.updateQobuzSettingsRecord(func(cur *qobuzSettings) error {
		*cur = in
		return nil
	})
}

func (a *App) loadQobuzCredentials() (qobuz.Credentials, bool) {
	if a == nil || a.vault == nil {
		return qobuz.Credentials{}, false
	}
	raw, found, err := a.vault.Get(qobuzStreamingRef, qobuzHost)
	if err != nil || !found || strings.TrimSpace(raw) == "" {
		return qobuz.Credentials{}, false
	}
	var creds qobuz.Credentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		return qobuz.Credentials{}, false
	}
	if strings.TrimSpace(creds.UserAuthToken) == "" && (strings.TrimSpace(creds.Email) == "" || creds.Password == "") {
		return qobuz.Credentials{}, false
	}
	if settings, err := a.loadQobuzSettings(); err == nil {
		creds.MaxFormatID = qobuz.NormalizeMaxFormatID(settings.MaxFormatID)
		if creds.UserID == "" && settings.UserID != "" {
			creds.UserID = settings.UserID
		}
	}
	return creds, true
}

func (a *App) qobuzSaved() bool {
	_, ok := a.loadQobuzCredentials()
	return ok
}

func (a *App) qobuzEnabledAndSaved() bool {
	settings, err := a.loadQobuzSettings()
	if err != nil || !settings.Enabled {
		return false
	}
	return a.qobuzSaved()
}

func (a *App) qobuzViewPayload() map[string]any {
	settings, _ := a.loadQobuzSettings()
	creds, saved := a.loadQobuzCredentials()
	userID := strings.TrimSpace(settings.UserID)
	if userID == "" {
		userID = strings.TrimSpace(creds.UserID)
	}
	return map[string]any{
		"ok":            true,
		"enabled":       settings.Enabled,
		"saved":         saved,
		"has_token":     strings.TrimSpace(creds.UserAuthToken) != "",
		"has_email":     strings.TrimSpace(creds.Email) != "" && creds.Password != "",
		"user_id":       userID,
		"max_format_id": qobuz.NormalizeMaxFormatID(settings.MaxFormatID),
		"priority":      "highest",
		"note":          "启用并保存有效 Qobuz 凭据后，下载按最高优先级执行：1. Qobuz 无损/Hi-Res FLAC → 2. 四站 PT（若已启用；服务器保持禁用） → 3. 其他流媒体回退。推荐填写浏览器 play.qobuz.com Local Storage 中的 user_auth_token。",
	}
}

// qobuzSettingsView reports Qobuz configuration state without leaking secrets.
func (a *App) qobuzSettingsView(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.qobuzViewPayload())
}

// saveQobuzSettings updates Qobuz preferences and encrypted Vault credentials.
func (a *App) saveQobuzSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled       *bool   `json:"enabled"`
		UserID        *string `json:"user_id"`
		UserAuthToken *string `json:"user_auth_token"`
		Email         *string `json:"email"`
		Password      *string `json:"password"`
		MaxFormatID   *int    `json:"max_format_id"`
		Clear         bool    `json:"clear"`
	}
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	if a.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}

	creds, _ := a.loadQobuzCredentials()

	if body.Clear {
		creds = qobuz.Credentials{}
		if _, err := a.vault.Set(qobuzStreamingRef, "{}", qobuzHost); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		if err := a.updateQobuzSettingsRecord(func(cur *qobuzSettings) error {
			cur.Enabled = false
			cur.UserID = ""
			return nil
		}); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		writeJSON(w, http.StatusOK, a.qobuzViewPayload())
		return
	}

	if body.UserID != nil {
		creds.UserID = strings.TrimSpace(*body.UserID)
	}
	secretUpdated := false
	if body.UserAuthToken != nil && strings.TrimSpace(*body.UserAuthToken) != "" {
		creds.UserAuthToken = strings.TrimSpace(*body.UserAuthToken)
		secretUpdated = true
	}
	if body.Email != nil && strings.TrimSpace(*body.Email) != "" {
		creds.Email = strings.TrimSpace(*body.Email)
		secretUpdated = true
	}
	if body.Password != nil && *body.Password != "" {
		creds.Password = *body.Password
		secretUpdated = true
	}
	var prevVaultVal string
	var prevVaultFound bool
	if secretUpdated {
		prevVaultVal, prevVaultFound, _ = a.vault.Get(qobuzStreamingRef, qobuzHost)
		encoded, err := json.Marshal(creds)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
		if _, err := a.vault.Set(qobuzStreamingRef, string(encoded), qobuzHost); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
			return
		}
	}
	if err := a.updateQobuzSettingsRecord(func(cur *qobuzSettings) error {
		if body.MaxFormatID != nil {
			cur.MaxFormatID = *body.MaxFormatID
		}
		if body.UserID != nil {
			cur.UserID = strings.TrimSpace(*body.UserID)
		}
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
		} else if secretUpdated {
			// Automatically enable Qobuz priority when credentials are newly saved
			// unless the caller explicitly asked to keep it disabled.
			cur.Enabled = true
		}
		return nil
	}); err != nil {
		if secretUpdated {
			if prevVaultFound {
				_, _ = a.vault.Set(qobuzStreamingRef, prevVaultVal, qobuzHost)
			} else {
				_, _ = a.vault.Delete(qobuzStreamingRef)
			}
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE"})
		return
	}
	writeJSON(w, http.StatusOK, a.qobuzViewPayload())
}

// testQobuzSettings verifies the saved (or transiently supplied) Qobuz
// credentials against Qobuz's API. Secrets are never echoed in the response.
func (a *App) testQobuzSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID        string `json:"user_id"`
		UserAuthToken string `json:"user_auth_token"`
		Email         string `json:"email"`
		Password      string `json:"password"`
		MaxFormatID   int    `json:"max_format_id"`
	}
	_ = decode(r, &body)
	creds, saved := a.loadQobuzCredentials()
	if strings.TrimSpace(body.UserAuthToken) != "" {
		creds.UserAuthToken = strings.TrimSpace(body.UserAuthToken)
		saved = true
	}
	if strings.TrimSpace(body.UserID) != "" {
		creds.UserID = strings.TrimSpace(body.UserID)
	}
	if strings.TrimSpace(body.Email) != "" {
		creds.Email = strings.TrimSpace(body.Email)
	}
	if body.Password != "" {
		creds.Password = body.Password
		if creds.Email != "" {
			saved = true
		}
	}
	if body.MaxFormatID != 0 {
		creds.MaxFormatID = qobuz.NormalizeMaxFormatID(body.MaxFormatID)
	}
	if !saved {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "code": "INVALID_REQUEST", "error": "尚未保存 Qobuz 凭据，请先填写 user_auth_token 或账号密码",
		})
		return
	}
	result := a.qobuzClientFor().Verify(r.Context(), creds)
	status := http.StatusOK
	if !result.OK {
		status = http.StatusBadGateway
		if result.Class == "auth" {
			status = http.StatusUnauthorized
		}
	}
	writeJSON(w, status, map[string]any{
		"ok":           result.OK,
		"app_id":       result.AppID,
		"user_id":      result.UserID,
		"lossless":     result.Lossless,
		"hires":        result.HiRes,
		"secret_ready": result.SecretReady,
		"class":        result.Class,
		"message":      result.Message,
	})
}
