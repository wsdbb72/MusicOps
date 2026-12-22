package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/wsdbb72/MusicOps/native/core/internal/applemusicwrapper"
)

const (
	// appleMusicWrapperCredentialsRef stores the Apple ID and password used
	// to start wrapper-v2 logins, encrypted in the profile Vault and bound to
	// the official Apple Music host. It is never written to settings files.
	appleMusicWrapperCredentialsRef = "vault://streaming/applemusic/wrapper/credentials"
	// appleMusicSavedCredentialsMissingMessage is returned when a login is
	// started without credentials and no saved Vault record exists.
	appleMusicSavedCredentialsMissingMessage = "尚未保存 Apple 账号凭据，请先输入一次账号密码或通过 /am_auth 绑定"
)

type appleMusicWrapperCredentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func validAppleMusicWrapperAccount(email string) bool {
	return email != "" && strings.Contains(email, "@") && len(email) <= 254
}

func validAppleMusicWrapperPassword(password string) bool {
	return password != "" && len(password) <= 4096
}

func (a *App) saveAppleMusicWrapperCredentials(email, password string) error {
	if a == nil || a.vault == nil {
		return errors.New("Apple 账号凭据存储不可用")
	}
	email = strings.TrimSpace(email)
	if !validAppleMusicWrapperAccount(email) || !validAppleMusicWrapperPassword(password) {
		return errors.New("Apple 账号凭据无效")
	}
	raw, err := json.Marshal(appleMusicWrapperCredentials{Email: email, Password: password})
	if err != nil {
		return err
	}
	_, err = a.vault.Set(appleMusicWrapperCredentialsRef, string(raw), applemusicHost)
	return err
}

func (a *App) loadAppleMusicWrapperCredentials() (appleMusicWrapperCredentials, bool, error) {
	if a == nil || a.vault == nil {
		return appleMusicWrapperCredentials{}, false, nil
	}
	raw, found, err := a.vault.Get(appleMusicWrapperCredentialsRef, applemusicHost)
	if err != nil {
		return appleMusicWrapperCredentials{}, false, err
	}
	if !found || strings.TrimSpace(raw) == "" {
		return appleMusicWrapperCredentials{}, false, nil
	}
	var creds appleMusicWrapperCredentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		return appleMusicWrapperCredentials{}, false, nil
	}
	creds.Email = strings.TrimSpace(creds.Email)
	if !validAppleMusicWrapperAccount(creds.Email) || !validAppleMusicWrapperPassword(creds.Password) {
		return appleMusicWrapperCredentials{}, false, nil
	}
	return creds, true, nil
}

func (a *App) deleteAppleMusicWrapperCredentials() error {
	if a == nil || a.vault == nil {
		return errors.New("Apple 账号凭据存储不可用")
	}
	_, err := a.vault.Delete(appleMusicWrapperCredentialsRef)
	return err
}

// appleMusicWrapperCredentialsStatus returns only a boolean and a masked
// account; the password and full account never leave the Vault.
func (a *App) appleMusicWrapperCredentialsStatus() (bool, string) {
	creds, found, err := a.loadAppleMusicWrapperCredentials()
	if err != nil || !found {
		return false, ""
	}
	return true, applemusicwrapper.MaskEmail(creds.Email)
}

func (a *App) appleMusicWrapperCredentialsSaveAPI(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeLimit(r, &body, appleMusicWrapperMaxLogin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	email := strings.TrimSpace(body.Email)
	if !validAppleMusicWrapperAccount(email) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "邮箱格式无效"})
		return
	}
	if !validAppleMusicWrapperPassword(body.Password) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "密码不能为空"})
		return
	}
	if err := a.saveAppleMusicWrapperCredentials(email, body.Password); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE", "error": "Apple 账号凭据保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                           true,
		"saved_credentials_configured": true,
		"saved_account_masked":         applemusicwrapper.MaskEmail(email),
	})
}

func (a *App) appleMusicWrapperCredentialsDeleteAPI(w http.ResponseWriter, _ *http.Request) {
	if err := a.deleteAppleMusicWrapperCredentials(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "SETTINGS_UNAVAILABLE", "error": "Apple 账号凭据清除失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                           true,
		"saved_credentials_configured": false,
		"saved_account_masked":         "",
	})
}
