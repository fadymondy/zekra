package server

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fadymondy/zekra/internal/schemacheck"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type fakeStatus struct {
	res schemacheck.Result
	err error
}

func (f fakeStatus) Status(context.Context) (schemacheck.Result, error) { return f.res, f.err }

func probe(t *testing.T, c schemaStatus) (int, string, string) {
	t.Helper()
	var logs bytes.Buffer
	h := healthHandler(slog.New(slog.NewTextHandler(&logs, nil)), c)
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	return rec.Code, rec.Body.String(), logs.String()
}

// The review's point: "could not look" must not read as healthy, because the deploy platform swaps
// traffic on a 2xx from this endpoint.
func TestHealthIsNotOKWhenTheSchemaCannotBeVerified(t *testing.T) {
	code, body, logs := probe(t, fakeStatus{err: &schemacheck.Error{Stage: "catalog", Kind: "sqlstate", Code: "57P01"}})
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"schema_unverified"`) {
		t.Fatalf("unreadable catalog: %d %s", code, body)
	}
	if !strings.Contains(logs, "catalog failed (sqlstate 57P01)") {
		t.Fatalf("log = %s", logs)
	}
	// an unverifiable check never answers "ok"
	if strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("body says ok: %s", body)
	}
}

func TestHealthBehindOKAndNoCheck(t *testing.T) {
	behind := schemacheck.Result{Gaps: []schemacheck.Gap{{Table: "notes", Columns: []string{"a", "b"}}, {Table: "t", TableMissing: true}}}
	code, body, _ := probe(t, fakeStatus{res: behind})
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"schema_behind"`) || !strings.Contains(body, `"gaps":3`) {
		t.Fatalf("behind: %d %s", code, body)
	}
	if strings.Contains(body, "notes") { // names stay out of a public endpoint
		t.Fatalf("names leaked: %s", body)
	}
	code, body, _ = probe(t, fakeStatus{res: schemacheck.Result{Checked: 4}})
	if code != http.StatusOK || !strings.Contains(body, `"schema":"ok"`) {
		t.Fatalf("ok: %d %s", code, body)
	}
	code, body, _ = probe(t, nil)
	if code != http.StatusOK || !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("no check: %d %s", code, body)
	}
}

// A nil *Checker (the server's variable when the check is off) must read as "no check", not as a
// non-nil interface holding nil (which would panic on Status).
func TestSchemaOrNilIsNilWhenTheCheckIsOff(t *testing.T) {
	old := schema
	defer func() { schema = old }()
	schema = nil
	if schemaOrNil() != nil {
		t.Fatal("typed nil leaked into the interface")
	}
}

// Boot: an unreadable catalog is "unverified", logged as an error without driver text (no host, no
// role), and in fail mode the process must not start on it.
func TestBootStopsInFailModeWhenTheSchemaCannotBeRead(t *testing.T) {
	old := schema
	defer func() { schema = old }()
	db, err := sql.Open("pgx", "postgres://someuser:s3cret@127.0.0.1:1/zekra_private?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema = schemacheck.NewChecker(db, SchemaSources()...)
	for mode, wantStop := range map[string]bool{"fail": true, "warn": false} {
		t.Setenv("ZEKRA_SCHEMA_CHECK", mode)
		schema = schemacheck.NewChecker(db, SchemaSources()...)
		var logs bytes.Buffer
		if got := CheckSchemaAtBoot(context.Background(), slog.New(slog.NewTextHandler(&logs, nil))); got != wantStop {
			t.Fatalf("mode %s: stop = %v, want %v", mode, got, wantStop)
		}
		out := logs.String()
		if !strings.Contains(out, "unverified") || !strings.Contains(out, "connect failed (") {
			t.Fatalf("mode %s: log = %s", mode, out)
		}
		for _, private := range []string{"someuser", "s3cret", "zekra_private", "127.0.0.1", "refused"} {
			if strings.Contains(out, private) {
				t.Fatalf("mode %s: log leaks %q: %s", mode, private, out)
			}
		}
	}
}

// The 5xx log may name only tables and columns of our own schema files.
func TestSchemaIdentifiersComeFromTheEmbeddedSchema(t *testing.T) {
	names := SchemaIdentifiers()
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, want := range []string{"notes", "moderation_status"} {
		if !have[want] {
			t.Errorf("%q missing from the allowlist (%d names)", want, len(names))
		}
	}
	if have["bob@example.com"] {
		t.Error("impossible name")
	}
}
