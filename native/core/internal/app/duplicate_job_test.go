package app

import (
	"net/http"
	"testing"
)

// Issue #9 P2: resubmitting the same job_id used to remember the new cookie,
// fail to start, then forget it, leaving the running job without its cookie.
func TestDuplicateSearchJobIDKeepsRunningJobCredentials(t *testing.T) {
	application := newApp(t)
	body := searchBody("album-dup", "http://127.0.0.1:9", []string{"dicmusic"}, false)
	body["cookie"] = "session=first-cookie"
	post(t, application, "/v1/search", body)
	if got := application.secret("album-dup"); got != "session=first-cookie" {
		t.Fatalf("first submit did not remember its cookie: %q", got)
	}

	second := searchBody("album-dup", "http://127.0.0.1:9", []string{"dicmusic"}, false)
	second["cookie"] = "session=second-cookie"
	recorder := postCode(t, application, "/v1/search", second)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("duplicate job id code = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if got := application.secret("album-dup"); got != "session=first-cookie" {
		t.Fatalf("duplicate submit changed the running job cookie: %q", got)
	}
	if job, err := application.flows.Job("album-dup"); err != nil || job == nil {
		t.Fatalf("running job disappeared: %+v err=%v", job, err)
	}
}
