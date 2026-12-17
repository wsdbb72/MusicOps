package livemigrate

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/taskrepo"
	"github.com/wsdbb72/MusicOps/native/core/internal/workflow"
)

func TestImportJobsScrubsLegacyCredentialsFromLabelAndMessage(t *testing.T) {
	engine, err := dataengine.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE evidence (id TEXT PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	payload := `{"stage":"searching","label":"token=label-secret","message":"authkey=abc123 torrent_pass=xyz password=p secret=s"}`
	if _, err := db.Exec(`INSERT INTO evidence (id, payload) VALUES ('workflow:legacy-secret', ?)`, payload); err != nil {
		t.Fatal(err)
	}
	flows := workflow.New(engine, taskrepo.New(engine))
	ids, err := importJobs(flows, db, time.Now())
	if err != nil || len(ids) != 1 {
		t.Fatalf("importJobs ids=%v err=%v", ids, err)
	}
	job, err := flows.Job(ids[0])
	if err != nil || job == nil {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	for _, leaked := range []string{"label-secret", "abc123", "torrent_pass=xyz", "password=p", "secret=s"} {
		if strings.Contains(job.Label, leaked) || strings.Contains(job.Message, leaked) {
			t.Fatalf("legacy credential %q leaked: label=%q message=%q", leaked, job.Label, job.Message)
		}
	}
	if !strings.Contains(job.Message, "已省略可能含凭据的内容") {
		t.Fatalf("scrubbed message marker missing: %q", job.Message)
	}
}
