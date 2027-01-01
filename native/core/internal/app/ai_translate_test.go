package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

func newAITranslateTestApp(t *testing.T, handler http.Handler) *App {
	t.Helper()
	// The translation cache is process-global; clear it so an ephemeral test
	// server reusing an earlier port cannot turn the next request into a cache hit.
	aiTranslateCache.Lock()
	aiTranslateCache.entries = map[string]aiTranslateCacheEntry{}
	aiTranslateCache.Unlock()
	application := newApp(t)
	if os.Getenv("MUSICOPS_VAULT_KEY_FILE") == "" {
		t.Setenv("MUSICOPS_VAULT_KEY_FILE", filepath.Join(t.TempDir(), "vault.key"))
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	application.aiHTTPClient = server.Client()
	post(t, application, "/v1/settings/ai", map[string]any{
		"enabled": true, "base_url": server.URL, "model": "translator", "api_key": "translate-key",
	})
	return application
}

func writeAIResponsesOutput(w http.ResponseWriter, text string) {
	body, _ := json.Marshal(map[string]any{
		"status": "completed",
		"output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": text}}}},
	})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func userPromptFromAIRequest(r *http.Request) string {
	var req struct {
		Input []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	for _, m := range req.Input {
		if m.Role == "user" {
			return m.Content
		}
	}
	return ""
}

func TestAITranslateRateLimitedDoesNotFanOut(t *testing.T) {
	var calls atomic.Int32
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	rec := postCode(t, application, "/v1/ai/translate", map[string]any{
		"texts": []string{"rate-a-1", "rate-a-2", "rate-a-3", "rate-a-4"},
	})
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "AI_RATE_LIMITED") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("rate limited batch fans out to %d calls", got)
	}
}

func TestAITranslateMultilineUsesSinglePrompts(t *testing.T) {
	var mu sync.Mutex
	batched := 0
	singles := 0
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := userPromptFromAIRequest(r)
		mu.Lock()
		if strings.Contains(user, "每条一行") {
			batched++
		} else {
			singles++
		}
		mu.Unlock()
		writeAIResponsesOutput(w, "第一行\n第二行")
	}))
	decoded := post(t, application, "/v1/ai/translate", map[string]any{
		"texts": []string{"multi-line-one\nsecond line", "multi-line-two\nsecond line"},
	})
	translations, _ := decoded["translations"].([]any)
	if len(translations) != 2 || translations[0] != "第一行\n第二行" || translations[1] != "第一行\n第二行" {
		t.Fatalf("translations=%v", translations)
	}
	mu.Lock()
	defer mu.Unlock()
	if batched != 0 || singles != 2 {
		t.Fatalf("expected 2 single prompts for multiline texts, batched=%d singles=%d", batched, singles)
	}
}

func TestAITranslateCachesRepeatedText(t *testing.T) {
	var calls atomic.Int32
	application := newAITranslateTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeAIResponsesOutput(w, "缓存译文")
	}))
	text := "cache-probe-unique-text-20261216"
	first := post(t, application, "/v1/ai/translate", map[string]any{"text": text})
	second := post(t, application, "/v1/ai/translate", map[string]any{"text": text})
	if got := calls.Load(); got != 1 {
		t.Fatalf("repeated text reached upstream %d times", got)
	}
	for _, decoded := range []map[string]any{first, second} {
		translations, _ := decoded["translations"].([]any)
		if len(translations) != 1 || translations[0] != "缓存译文" {
			t.Fatalf("translations=%v", translations)
		}
	}
}
