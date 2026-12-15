package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAITranslateUsesConfiguredProvider(t *testing.T) {
	application := newApp(t)
	if os.Getenv("MUSICOPS_VAULT_KEY_FILE") == "" {
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	}
	requests := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer translate-key" {
			http.Error(w, "unexpected", http.StatusUnauthorized)
			return
		}
		var req struct {
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		user := ""
		for _, m := range req.Input {
			if m.Role == "user" {
				user = m.Content
			}
		}
		requests = append(requests, user)
		reply := "译文：你好"
		if strings.Contains(user, "1|") {
			reply = "1|第一段译文\n2|第二段译文"
		}
		body, _ := json.Marshal(map[string]any{
			"status": "completed",
			"output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": reply}}}},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()
	application.aiHTTPClient = server.Client()
	post(t, application, "/v1/settings/ai", map[string]any{
		"enabled": true, "base_url": server.URL, "model": "translator", "api_key": "translate-key",
	})

	decoded := post(t, application, "/v1/ai/translate", map[string]any{"text": "Hello", "target_language": "zh-CN"})
	if decoded["ok"] != true {
		t.Fatal(decoded)
	}
	translations, _ := decoded["translations"].([]any)
	if len(translations) != 1 || translations[0] != "译文：你好" {
		t.Fatalf("single translate=%v", translations)
	}
	decoded = post(t, application, "/v1/ai/translate", map[string]any{"texts": []string{"First", "Second"}})
	translations, _ = decoded["translations"].([]any)
	if len(translations) != 2 || translations[0] != "第一段译文" || translations[1] != "第二段译文" {
		t.Fatalf("batch translate=%v", translations)
	}
	if len(requests) != 2 {
		t.Fatalf("expected 2 AI calls, got %d", len(requests))
	}
}

func TestAITranslateRequiresConfiguredAI(t *testing.T) {
	application := newApp(t)
	raw, _ := json.Marshal(map[string]any{"text": "Hello"})
	request := httptest.NewRequest(http.MethodPost, "/v1/ai/translate", bytes.NewReader(raw))
	request.SetBasicAuth("musicops", "test-password-16b")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	application.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "AI_NOT_CONFIGURED") {
		t.Fatalf("code=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
