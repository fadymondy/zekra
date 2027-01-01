package errlog

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func logged(t *testing.T, h http.HandlerFunc, path string) string {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	srv := Middleware(log)(h)
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	return buf.String()
}

func TestLogsTheCauseOfA5xx(t *testing.T) {
	out := logged(t, func(w http.ResponseWriter, r *http.Request) {
		Record(w, fmt.Errorf("list: %w", &pgconn.PgError{Code: "42703", Message: `column "moderation_status" does not exist`}))
		w.WriteHeader(503)
	}, "/api/notes")
	for _, want := range []string{"level=ERROR", "request failed", "method=GET", "path=/api/notes", "status=503", "sqlstate=42703", "moderation_status"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
}

func TestA5xxWithoutACauseIsStillLogged(t *testing.T) {
	out := logged(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, "/x")
	if !strings.Contains(out, "no cause recorded") || !strings.Contains(out, "status=500") {
		t.Fatalf("log %q", out)
	}
}

func TestNon5xxIsNotLogged(t *testing.T) {
	if out := logged(t, func(w http.ResponseWriter, r *http.Request) { Record(w, errors.New("x")); w.WriteHeader(404) }, "/x"); out != "" {
		t.Fatalf("404 must not be logged, got %q", out)
	}
	if out := logged(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }, "/x"); out != "" {
		t.Fatalf("200 must not be logged, got %q", out)
	}
}

func TestNoUserDataInTheCause(t *testing.T) {
	cases := map[string]error{
		"class 22 by code only": &pgconn.PgError{Code: "22P02", Message: `invalid input syntax for type uuid: "secret-user-value"`},
		"quoted text":           errors.New(`embedder said "my private note text" and failed`),
		"email":                 errors.New("send failed for someone@example.com"),
		"token":                 errors.New("bad token abcdefghijklmnopqrstuvwxyz0123456789"),
		"pg detail not logged":  &pgconn.PgError{Code: "23505", Message: `duplicate key value violates unique constraint "notes_pkey"`, Detail: "Key (id)=(private) already exists.", ConstraintName: "notes_pkey"},
	}
	for name, err := range cases {
		got := Cause(err)
		for _, leak := range []string{"secret-user-value", "private note text", "someone@example.com", "abcdefghijklmnopqrstuvwxyz", "(private)"} {
			if strings.Contains(got, leak) {
				t.Errorf("%s: cause %q leaks %q", name, got, leak)
			}
		}
	}
	if got := Cause(&pgconn.PgError{Code: "42P01", Message: `relation "mental_models" does not exist`}); !strings.Contains(got, "mental_models") {
		t.Errorf("table names must survive: %q", got)
	}
}

func TestRecordWithoutMiddlewareLogsAtOnce(t *testing.T) {
	var buf bytes.Buffer
	Middleware(slog.New(slog.NewTextHandler(&buf, nil))) // sets the fallback logger
	Record(httptest.NewRecorder(), errors.New("boom"))
	if !strings.Contains(buf.String(), "boom") {
		t.Fatalf("log %q", buf.String())
	}
}

func TestFlushStillReachesTheWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	Middleware(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
	})).ServeHTTP(rec, httptest.NewRequest("GET", "/events", nil))
	if !rec.Flushed {
		t.Fatal("Flush was swallowed: SSE would stall")
	}
}

func TestHealthProbesAreNotLogged(t *testing.T) {
	if out := logged(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, "/api/health"); out != "" {
		t.Fatalf("got %q", out)
	}
}
