package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNeteaseCookieStatusReportsLoginState(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	saveNeteaseTestCookie(t, application)

	loggedIn := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/w/nuser/account/get" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Cookie") == "" {
			t.Errorf("status check did not forward saved cookie")
		}
		w.Header().Set("Content-Type", "application/json")
		if loggedIn {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"profile": map[string]any{
					"userId": 10001, "nickname": "tester", "vipType": 110,
				},
				"account": map[string]any{"id": 10001},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "profile": nil, "account": nil})
	}))
	defer server.Close()
	application.neteaseBases = map[string]string{"api": server.URL}

	recorder := getAuth(t, application, "/v1/settings/streaming/netease/status")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["saved"] != true || decoded["logged_in"] != true || decoded["vip_type"] != float64(110) {
		t.Fatalf("unexpected logged-in status: %v", decoded)
	}

	loggedIn = false
	recorder = getAuth(t, application, "/v1/settings/streaming/netease/status")
	decoded = nil
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["saved"] != true || decoded["logged_in"] != false || decoded["expired"] != true {
		t.Fatalf("unexpected expired status: %v", decoded)
	}
}

func TestNeteaseCookieStatusWithoutCookie(t *testing.T) {
	vaultKey(t)
	application := newApp(t)
	recorder := getAuth(t, application, "/v1/settings/streaming/netease/status")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["saved"] != false || decoded["logged_in"] != false {
		t.Fatalf("unexpected missing-cookie status: %v", decoded)
	}
}
