package sources

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/platform/egress"
)

func TestMusicReadRecovery(t *testing.T) {
	const interval = 1100 * time.Millisecond
	for _, tc := range []struct {
		name     string
		attempts int
		wantErr  error
		logCode  string
	}{
		{"slow_response", 1, nil, ""},
		{"reset_then_success", 2, nil, "connection_reset"},
		{"twice_disconnected", 2, ErrUnavailable, "connection_closed"},
		{"no_headers", 1, ErrUnavailable, "response_header_timeout"},
		{"body_timeout", 1, ErrUnavailable, "response_body_timeout"},
		{"second_attempt_timeout", 2, ErrUnavailable, "response_header_timeout"},
		{"late_disconnect", 1, ErrUnavailable, "connection_closed"},
		{"policy_denied", 1, ErrUnavailable, "address_not_allowed"},
		{"proxy_auth", 1, ErrUnavailable, "proxy_auth"},
		{"cancelled", 1, context.Canceled, ""},
		{"invalid_response", 1, ErrUnavailable, ""},
		{"not_found", 1, ErrNotFound, ""},
		{"retry_after", 1, ErrUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(WithMusicReadRetry(t.Context()))
				defer cancel()
				var calls []time.Time
				var logs bytes.Buffer
				transport := requesterTestTransport(func(r *http.Request) (*http.Response, error) {
					calls = append(calls, time.Now())
					resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}
					switch tc.name {
					case "slow_response":
						select {
						case <-r.Context().Done():
							return nil, r.Context().Err()
						case <-time.After(33 * time.Second):
						}
					case "reset_then_success":
						if len(calls) == 1 {
							return nil, syscall.ECONNRESET
						}
					case "late_disconnect":
						time.Sleep(3 * time.Second)
						return nil, io.EOF
					case "body_timeout":
						reader, writer := io.Pipe()
						resp.Body = reader
						go func() {
							<-r.Context().Done()
							_ = writer.CloseWithError(r.Context().Err())
						}()
					case "twice_disconnected":
						return nil, io.EOF
					case "policy_denied":
						return nil, &egress.Error{Code: egress.CodeAddressNotAllowed}
					case "proxy_auth":
						return nil, &egress.Error{Code: egress.CodeProxyAuth}
					case "second_attempt_timeout", "no_headers":
						if tc.name == "second_attempt_timeout" && len(calls) == 1 {
							return nil, io.EOF
						}
						httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "cancelled":
						cancel()
						return nil, context.Canceled
					case "retry_after":
						resp.StatusCode = http.StatusServiceUnavailable
						resp.Header.Set("Retry-After", "120")
					case "not_found":
						resp.StatusCode = http.StatusNotFound
					}
					return resp, nil
				})
				requester := NewRequester(Declaration{ID: "musicbrainz"}, Options{
					Limiter: NewLimiter(interval, nil, nil),
					Logger:  slog.New(slog.NewJSONHandler(&logs, nil)),
					NewClient: func(egress.Options) (*http.Client, error) {
						return &http.Client{Transport: transport}, nil
					},
				})
				start := time.Now()
				const privateQuery = "synthetic-private-album"
				err := requester.GetJSON(ctx, "https://music.example/?query="+privateQuery, func([]byte) (bool, bool) {
					return false, tc.name != "invalid_response"
				})
				if !errors.Is(err, tc.wantErr) || len(calls) != tc.attempts {
					t.Fatalf("错误 %v，出站 %d 次，期望 %v/%d", err, len(calls), tc.wantErr, tc.attempts)
				}
				if len(calls) == 2 && calls[1].Sub(calls[0]) < interval {
					t.Fatalf("两次出站未遵守来源限速：%v", calls)
				}
				if (tc.name == "no_headers" || tc.name == "body_timeout" || tc.name == "second_attempt_timeout") && time.Since(start) != 45*time.Second {
					t.Fatalf("读取总耗时 %s，期望 45 秒", time.Since(start))
				}
				if tc.name == "retry_after" && time.Since(start) != 0 {
					t.Fatalf("来源要求等待两分钟时，应结束本次查询，实际等待 %v", time.Since(start))
				}
				if tc.logCode != "" && !strings.Contains(logs.String(), tc.logCode) || strings.Contains(logs.String(), privateQuery) {
					t.Fatalf("来源日志类别或脱敏有误：%s", logs.String())
				}
			})
		})
	}
}
