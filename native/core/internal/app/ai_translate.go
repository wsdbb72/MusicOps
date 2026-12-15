package app

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wsdbb72/MusicOps/native/core/internal/aiclient"
)

type aiTranslateRequest struct {
	Text           string   `json:"text"`
	Texts          []string `json:"texts"`
	TargetLanguage string   `json:"target_language"`
	Context        string   `json:"context"`
	Instruction    string   `json:"instruction"`
}

var numberedTranslationLine = regexp.MustCompile(`^\s*(\d+)\s*[|｜.:：、]\s*(.+?)\s*$`)

// configuredAIClient builds the AI client from the saved MusicOps AI settings
// and Vault-stored key, sharing the exact provider/model/timeout used by
// review and alias research.
func (a *App) configuredAIClient() (*aiclient.Client, aiSettings, error) {
	settings, err := a.loadAISettings()
	if err != nil {
		return nil, settings, err
	}
	if !settings.Enabled || strings.TrimSpace(settings.BaseURL) == "" || strings.TrimSpace(settings.Model) == "" || a.vault == nil {
		return nil, settings, errors.New("AI_NOT_CONFIGURED")
	}
	_, host, err := cleanURL(settings.BaseURL, false)
	if err != nil || host == "" {
		return nil, settings, errors.New("AI_NOT_CONFIGURED")
	}
	key, found, err := a.vault.Get(aiKeyRef, host)
	if err != nil || !found || strings.TrimSpace(key) == "" {
		return nil, settings, errors.New("AI_NOT_CONFIGURED")
	}
	client, err := aiclient.New(settings.BaseURL, settings.Model, key)
	if err != nil {
		return nil, settings, err
	}
	a.useAIHTTPClient(client)
	client.Timeout = time.Duration(settings.Timeout) * time.Second
	client.MaxOutputTokens = settings.MaxOutputTokens
	client.Temperature = settings.Temperature
	return client, settings, nil
}

func cleanTranslatedText(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, "\"“”")
	return strings.TrimSpace(value)
}

func parseNumberedTranslations(text string, expected int) map[int]string {
	out := map[int]string{}
	for _, line := range strings.Split(text, "\n") {
		m := numberedTranslationLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if idx >= 1 && idx <= expected {
			if val := cleanTranslatedText(m[2]); val != "" {
				out[idx-1] = val
			}
		}
	}
	return out
}

func (a *App) translateAIHandler(w http.ResponseWriter, r *http.Request) {
	var body aiTranslateRequest
	if err := decode(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST"})
		return
	}
	texts := make([]string, 0, len(body.Texts)+1)
	if strings.TrimSpace(body.Text) != "" {
		texts = append(texts, body.Text)
	}
	for _, text := range body.Texts {
		if strings.TrimSpace(text) != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 || len(texts) > 12 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "texts 数量须为 1-12"})
		return
	}
	totalRunes := 0
	for _, text := range texts {
		totalRunes += utf8.RuneCountInString(text)
	}
	if totalRunes > 12000 || utf8.RuneCountInString(body.Instruction) > 500 || utf8.RuneCountInString(body.Context) > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_REQUEST", "error": "翻译请求过长"})
		return
	}
	target := strings.TrimSpace(body.TargetLanguage)
	if target == "" {
		target = "zh-CN"
	}
	client, settings, err := a.configuredAIClient()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "code": "AI_NOT_CONFIGURED", "error": err.Error()})
		return
	}
	timeout := time.Duration(settings.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout*2)
	defer cancel()
	system := "你是 MusicOps 的专业翻译助手。请忠实翻译用户给定的文本，保留人名、曲名、专辑名等专有名词及原文事实，不添加原文没有的信息；只输出译文。"
	extra := ""
	if strings.TrimSpace(body.Context) != "" {
		extra += "上下文：" + strings.TrimSpace(body.Context) + "\n"
	}
	if strings.TrimSpace(body.Instruction) != "" {
		extra += "额外要求：" + strings.TrimSpace(body.Instruction) + "\n"
	}
	translateOne := func(text string) (string, error) {
		prompt := extra + "目标语言：" + target + "\n请翻译以下文本，只输出译文正文：\n" + text
		out, err := client.CompleteText(ctx, system, prompt)
		if err != nil {
			return "", err
		}
		return cleanTranslatedText(out), nil
	}
	out := make([]string, len(texts))
	if len(texts) == 1 {
		translated, err := translateOne(texts[0])
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "AI_UNAVAILABLE", "error": err.Error()})
			return
		}
		out[0] = translated
	} else {
		var sb strings.Builder
		sb.WriteString(extra)
		sb.WriteString("目标语言：" + target + "\n请把下面每条文本翻译，每条一行输出 序号|译文，不要输出其它内容：\n\n")
		for i, text := range texts {
			if i > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(strconv.Itoa(i+1) + "| " + strings.TrimSpace(strings.ReplaceAll(text, "\n", " ")))
		}
		parsed := map[int]string{}
		if batchOut, err := client.CompleteText(ctx, system, sb.String()); err == nil {
			parsed = parseNumberedTranslations(batchOut, len(texts))
		}
		for i, text := range texts {
			if value := parsed[i]; value != "" {
				out[i] = value
				continue
			}
			translated, err := translateOne(text)
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "code": "AI_UNAVAILABLE", "error": err.Error()})
				return
			}
			out[i] = translated
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "translations": out, "target_language": target, "model": settings.Model})
}
