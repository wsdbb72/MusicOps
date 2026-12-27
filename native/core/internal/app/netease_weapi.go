package app

// Standard NetEase Cloud Music weapi encryption and QR-login session cookies.
//
// The legacy /api/login/qrcode endpoints are unencrypted and rejected by the
// service as soon as a phone confirms the scan ("请切换其他登录方式或升级新版本再试").
// The web client instead posts to /weapi/... with AES-128-CBC + RSA encrypted
// params and carries the device cookies issued during qr/start (including
// NMTID) on every qr/poll request.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	neteaseWeapiPresetKey = "0CoJUm6Qyw8W8jud"
	neteaseWeapiIV        = "0102030405060708"
	neteaseWeapiModulus   = "00e0b509f6259df8642dbc35662901477df22677ec152b5ff68ace615bb7b725152b3ab17a876aea8a5aa76d2e417629ec4ee341f56135fccf695280104e0312ecbda92557c93870114af6c9d05c4f7f0c3685b7a46bee255932575cce10b424d813cfe4875d3e82047b97ddef52741d546b8e289dc6935b3ece0462db0a22b8e7"
	neteaseWeapiExponent  = 65537

	// neteaseQRDesktopAppver is the desktop-client version NetEase checks
	// before allowing QR login.
	neteaseQRDesktopAppver = "3.0.18.203152"
	neteaseQRDesktopUA     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	neteaseQRSessionTTL    = 10 * time.Minute
)

type neteaseQRSession struct {
	cookie    string
	expiresAt time.Time
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padding := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(padding)}, padding)...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, fmt.Errorf("netease weapi: invalid padded length")
	}
	padding := int(data[len(data)-1])
	if padding <= 0 || padding > blockSize || padding > len(data) {
		return nil, fmt.Errorf("netease weapi: invalid padding")
	}
	for _, b := range data[len(data)-padding:] {
		if int(b) != padding {
			return nil, fmt.Errorf("netease weapi: invalid padding")
		}
	}
	return data[:len(data)-padding], nil
}

func neteaseAESCBCEncrypt(plain, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plain, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

func neteaseAESCBCDecrypt(encoded, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(encoded) == 0 || len(encoded)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("netease weapi: invalid ciphertext length")
	}
	out := make([]byte, len(encoded))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, encoded)
	return pkcs7Unpad(out, aes.BlockSize)
}

func neteaseWeapiRSASecret(secret []byte) string {
	reversed := make([]byte, len(secret))
	for i := range secret {
		reversed[len(secret)-1-i] = secret[i]
	}
	modulus, ok := new(big.Int).SetString(neteaseWeapiModulus, 16)
	if !ok {
		return ""
	}
	value := new(big.Int).SetBytes(reversed)
	value.Exp(value, big.NewInt(neteaseWeapiExponent), modulus)
	out := value.Text(16)
	if len(out) < 256 {
		out = strings.Repeat("0", 256-len(out)) + out
	}
	return out
}

// neteaseWeapiEncryptWithSecret produces the params/encSecKey form for one
// JSON payload with a caller-supplied 16-byte secret key (tests inject a fixed
// key to verify the ciphertext; production uses neteaseWeapiEncrypt).
func neteaseWeapiEncryptWithSecret(payload any, secret []byte) (url.Values, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(secret) != aes.BlockSize {
		return nil, fmt.Errorf("netease weapi: secret must be 16 bytes")
	}
	first, err := neteaseAESCBCEncrypt(raw, []byte(neteaseWeapiPresetKey), []byte(neteaseWeapiIV))
	if err != nil {
		return nil, err
	}
	firstB64 := base64.StdEncoding.EncodeToString(first)
	second, err := neteaseAESCBCEncrypt([]byte(firstB64), secret, []byte(neteaseWeapiIV))
	if err != nil {
		return nil, err
	}
	return url.Values{
		"params":    {base64.StdEncoding.EncodeToString(second)},
		"encSecKey": {neteaseWeapiRSASecret(secret)},
	}, nil
}

func (a *App) neteaseWeapiEncrypt(payload any) (url.Values, error) {
	if a != nil && len(a.neteaseWeapiTestSecret) == aes.BlockSize {
		return neteaseWeapiEncryptWithSecret(payload, a.neteaseWeapiTestSecret)
	}
	secret := make([]byte, aes.BlockSize)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	// Keep the secret in the alphanumeric alphabet like the web client does.
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for i := range secret {
		secret[i] = alphabet[int(secret[i])%len(alphabet)]
	}
	return neteaseWeapiEncryptWithSecret(payload, secret)
}

// neteaseWeapiDecryptWithSecret reverses neteaseWeapiEncryptWithSecret; it is
// used by tests and diagnostics to confirm the payload round-trips.
func neteaseWeapiDecryptWithSecret(values url.Values, secret []byte) ([]byte, error) {
	second, err := base64.StdEncoding.DecodeString(values.Get("params"))
	if err != nil {
		return nil, err
	}
	firstB64, err := neteaseAESCBCDecrypt(second, secret, []byte(neteaseWeapiIV))
	if err != nil {
		return nil, err
	}
	first, err := base64.StdEncoding.DecodeString(string(firstB64))
	if err != nil {
		return nil, err
	}
	return neteaseAESCBCDecrypt(first, []byte(neteaseWeapiPresetKey), []byte(neteaseWeapiIV))
}

func neteaseQRDeviceNMTID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func neteaseQRDefaultDeviceCookie() string {
	return "os=" + neteaseDesktopOS + "; appver=" + neteaseQRDesktopAppver + "; channel=netease; NMTID=" + neteaseQRDeviceNMTID()
}

// neteaseCookieHeaderValues parses a Cookie header into ordered name/value pairs.
func neteaseCookieHeaderValues(header string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(header, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" || value == "" {
			continue
		}
		out = append(out, [2]string{name, value})
	}
	return out
}

// neteaseMergeCookieHeader overlays response Set-Cookie values onto an existing
// header, preserving the original order and replacing same-name cookies.
func neteaseMergeCookieHeader(header string, respCookies []*http.Cookie) string {
	order := make([]string, 0, 8)
	values := map[string]string{}
	add := func(name, value string) {
		if name == "" || value == "" {
			return
		}
		if _, exists := values[name]; !exists {
			order = append(order, name)
		}
		values[name] = value
	}
	for _, pair := range neteaseCookieHeaderValues(header) {
		add(pair[0], pair[1])
	}
	for _, c := range respCookies {
		if c == nil || c.MaxAge < 0 {
			continue
		}
		add(strings.TrimSpace(c.Name), c.Value)
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, name+"="+values[name])
	}
	return strings.Join(parts, "; ")
}

func (a *App) neteaseNow() time.Time {
	if a != nil && a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *App) neteaseQRPutSession(key, cookie string) {
	if a == nil || key == "" {
		return
	}
	now := a.neteaseNow()
	a.neteaseQRMu.Lock()
	defer a.neteaseQRMu.Unlock()
	if a.neteaseQRSessions == nil {
		a.neteaseQRSessions = map[string]neteaseQRSession{}
	}
	for k, session := range a.neteaseQRSessions {
		if !session.expiresAt.After(now) {
			delete(a.neteaseQRSessions, k)
		}
	}
	a.neteaseQRSessions[key] = neteaseQRSession{cookie: cookie, expiresAt: now.Add(neteaseQRSessionTTL)}
}

func (a *App) neteaseQRGetSession(key string) (string, bool) {
	if a == nil || key == "" {
		return "", false
	}
	now := a.neteaseNow()
	a.neteaseQRMu.Lock()
	defer a.neteaseQRMu.Unlock()
	for k, session := range a.neteaseQRSessions {
		if !session.expiresAt.After(now) {
			delete(a.neteaseQRSessions, k)
		}
	}
	session, ok := a.neteaseQRSessions[key]
	if !ok {
		return "", false
	}
	return session.cookie, true
}

func (a *App) neteaseQRDeleteSession(key string) {
	if a == nil || key == "" {
		return
	}
	a.neteaseQRMu.Lock()
	defer a.neteaseQRMu.Unlock()
	delete(a.neteaseQRSessions, key)
}

// neteaseWeapiPost posts one encrypted weapi request with the desktop browser
// headers and returns the JSON body plus the response Set-Cookie list.
func (a *App) neteaseWeapiPost(ctx context.Context, path string, payload any, cookie string) ([]byte, []*http.Cookie, error) {
	form, err := a.neteaseWeapiEncrypt(payload)
	if err != nil {
		return nil, nil, err
	}
	endpoint := a.neteaseBase() + "/weapi" + path
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", "application/json, text/plain, */*")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://"+neteaseHost)
	request.Header.Set("Referer", "https://"+neteaseHost+"/")
	request.Header.Set("User-Agent", neteaseQRDesktopUA)
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := neteaseHTTPClient.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil, &neteaseHTTPError{operation: "服务", status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, nil, err
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil, nil, errNeteaseUnexpectedJSON
	}
	if body[0] == '<' {
		return nil, nil, errNeteaseUnexpectedHTML
	}
	if !json.Valid(body) {
		return nil, nil, errNeteaseUnexpectedJSON
	}
	if body[0] != '{' {
		return nil, nil, neteaseContractError("顶层必须是 JSON 对象")
	}
	return body, response.Cookies(), nil
}
