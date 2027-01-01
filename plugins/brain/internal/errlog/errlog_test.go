package errlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// serve puts Middleware OUTSIDE a chi router, the way the togo kernel does (Kernel.Handler wraps the
// router with UseMiddleware), sends one request, and returns what was logged.
func serve(t *testing.T, setup func(r chi.Router), method, target string) string {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	mux := chi.NewRouter()
	setup(mux)
	h := Middleware(log)(mux)
	req := httptest.NewRequest(method, target, nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	return buf.String()
}

func fail(err error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		Record(w, err)
		w.WriteHeader(503)
	}
}

func TestLogsRouteTemplateAndTypedCause(t *testing.T) {
	AllowIdentifiers([]string{"notes", "moderation_status"})
	defer AllowIdentifiers(nil)
	out := serve(t, func(r chi.Router) {
		r.Get("/api/notes/{id}", fail(fmt.Errorf("list: %w", &pgconn.PgError{Code: "42703", TableName: "notes", ColumnName: "moderation_status"})))
	}, "GET", "/api/notes/0b3f1c2e-aaaa-bbbb-cccc-1234567890ab")
	for _, want := range []string{"level=ERROR", "request failed", "method=GET", "route=/api/notes/{id}", "status=503", "sqlstate=42703", "table=notes", "column=moderation_status"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "0b3f1c2e") || strings.Contains(out, "path=") {
		t.Errorf("the request path reached the log: %q", out)
	}
}

// The boundary: whatever a request or an error carries, none of it is in the line. Each case is a
// private string that an earlier version (raw path, scrubbed messages) could print.
func TestNoPrivateTextReachesTheLog(t *testing.T) {
	AllowIdentifiers([]string{"notes"})
	defer AllowIdentifiers(nil)
	const (
		email = "bob.private@example.com"
		note  = "my diary says the merger closes friday"
		token = "tok-AbCdEfGhIjKlMnOpQrStUv0123456789"
		slug  = "acme-internal-q3-layoffs"
	)
	pg := &pgconn.PgError{
		Code:           "23505",
		Severity:       "ERROR",
		Message:        `duplicate key value violates unique constraint "notes_owner_` + slug + `_key"`,
		Detail:         "Key (email)=(" + email + ") already exists.",
		Hint:           "try " + note,
		Where:          "SQL statement with " + token,
		SchemaName:     "tenant_" + slug,
		TableName:      "tenant_notes_" + slug, // not in the allowlist: a table of someone else's making
		ColumnName:     "col_" + slug,
		ConstraintName: "notes_owner_" + slug + "_key",
		Routine:        "_bt_check_unique",
	}
	cases := map[string]error{
		"pg message/detail/hint/constraint": pg,
		"pg class 22 quoting the value":     &pgconn.PgError{Code: "22P02", Message: `invalid input syntax for type uuid: "` + note + `"`},
		"plain error with a value":          errors.New("embedder failed for " + email),
		"wrapped chain with a value":        fmt.Errorf("retain %q: %w", note, fmt.Errorf("token %s: %w", token, errors.New("boom "+slug))),
		"network error with address":        &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 5432}, Err: errors.New("connect: refused for " + email)},
		"error whose type name is odd":      fmt.Errorf("%s", note),
		"diagnostic built from user data":   diag(note + " " + email),
		"joined errors":                     errors.Join(errors.New(email), errors.New(note)),
	}
	paths := []string{
		"/api/notes/" + slug + "?q=" + strings.ReplaceAll(note, " ", "+") + "&token=" + token,
		"/api/users/" + email + "/notes",
		"/oauth/callback?code=" + token,
	}
	for name, err := range cases {
		for _, p := range paths {
			out := serve(t, func(r chi.Router) {
				r.Get("/api/notes/{slug}", fail(err))
				r.Get("/api/users/{email}/notes", fail(err))
				r.Get("/oauth/callback", fail(err))
			}, "GET", p)
			if out == "" {
				t.Fatalf("%s %s: nothing logged", name, p)
			}
			for _, private := range []string{email, "bob.private", note, "diary", "merger", token, "tok-AbCd", slug, "acme", "10.9.8.7", "5432", "refused", "duplicate key", "Key (email)", "notes_owner", "tenant_", "col_", "_bt_check_unique"} {
				if strings.Contains(out, private) {
					t.Errorf("%s on %s: log leaks %q:\n%s", name, p, private, out)
				}
			}
		}
	}
}

type diag string

func (d diag) Error() string      { return string(d) }
func (d diag) Diagnostic() string { return string(d) }

func TestReviewedDiagnosticIsKeptButOnlyIfItLooksStatic(t *testing.T) {
	ok := fmt.Errorf("embed: %w", staticDiag("embedder_timeout"))
	if got := Cause(ok); got != "diagnostic=embedder_timeout" {
		t.Fatalf("got %q", got)
	}
	if got := Cause(staticDiag("Has Spaces And, Commas@x.com")); strings.Contains(got, "@") || strings.Contains(got, "Spaces") {
		t.Fatalf("a non-static diagnostic must be ignored: %q", got)
	}
}

type staticDiag string

func (d staticDiag) Error() string      { return "private text that is never logged" }
func (d staticDiag) Diagnostic() string { return string(d) }

func TestCauseKinds(t *testing.T) {
	AllowIdentifiers([]string{"notes"})
	defer AllowIdentifiers(nil)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "context deadline exceeded"},
		{fmt.Errorf("x: %w", context.Canceled), "context canceled"},
		{&net.OpError{Op: "read", Err: context.DeadlineExceeded}, "context deadline exceeded"},
		{&pgconn.PgError{Code: "42P01", TableName: "notes"}, "postgres sqlstate=42P01 table=notes"},
		{&pgconn.PgError{Code: "42P01", TableName: "not_in_schema"}, "postgres sqlstate=42P01"},
		{&pgconn.PgError{Code: "weird code\nwith text"}, "postgres sqlstate=unknown"},
		{errors.New("x"), "error type=*errors.errorString"},
		{fmt.Errorf("a: %w", fmt.Errorf("b: %w", errors.New("c"))), "error type=*errors.errorString"},
	} {
		if got := Cause(tc.err); got != tc.want {
			t.Errorf("Cause(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	// without an allowlist no table or column is named
	AllowIdentifiers(nil)
	if got := Cause(&pgconn.PgError{Code: "42P01", TableName: "notes"}); got != "postgres sqlstate=42P01" {
		t.Errorf("got %q", got)
	}
}

func TestMethodIsAnAllowlist(t *testing.T) {
	for in, want := range map[string]string{"GET": "GET", "POST": "POST", "DELETE": "DELETE", "BOB@EXAMPLE.COM": "OTHER", "get": "OTHER", "": "OTHER", "PROPFIND": "OTHER"} {
		if got := Method(in); got != want {
			t.Errorf("Method(%q) = %q, want %q", in, got, want)
		}
	}
	var buf bytes.Buffer
	Middleware(slog.New(slog.NewTextHandler(&buf, nil)))(fail(errors.New("x"))).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("BOB-SECRET", "/x", nil))
	out := buf.String()
	if !strings.Contains(out, "method=OTHER") || strings.Contains(out, "BOB") {
		t.Fatalf("got %q", out)
	}
}

func TestUnmatchedRouteAndUnsafePatternAreNotEchoed(t *testing.T) {
	// a 5xx from a middleware that answered before routing: no template known
	var buf bytes.Buffer
	h := Middleware(slog.New(slog.NewTextHandler(&buf, nil)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/notes/secret-slug?x=1", nil))
	out := buf.String()
	if !strings.Contains(out, "route=unmatched") || strings.Contains(out, "secret-slug") || !strings.Contains(out, "no cause recorded") {
		t.Fatalf("got %q", out)
	}
	rc := chi.NewRouteContext()
	rc.RoutePatterns = []string{"/weird path with spaces@x.com"}
	if got := Route(rc); got != "unmatched" {
		t.Fatalf("Route = %q", got)
	}
	if got := Route(nil); got != "unmatched" {
		t.Fatalf("Route(nil) = %q", got)
	}
}

func TestNon5xxIsNotLogged(t *testing.T) {
	if out := serve(t, func(r chi.Router) {
		r.Get("/x", func(w http.ResponseWriter, _ *http.Request) { Record(w, errors.New("x")); w.WriteHeader(404) })
	}, "GET", "/x"); out != "" {
		t.Fatalf("404 must not be logged, got %q", out)
	}
	if out := serve(t, func(r chi.Router) {
		r.Get("/x", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	}, "GET", "/x"); out != "" {
		t.Fatalf("200 must not be logged, got %q", out)
	}
}

func TestA5xxWithoutACauseIsStillLogged(t *testing.T) {
	out := serve(t, func(r chi.Router) { r.Get("/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }) }, "GET", "/x")
	if !strings.Contains(out, "no cause recorded") || !strings.Contains(out, "status=500") || !strings.Contains(out, "route=/x") {
		t.Fatalf("log %q", out)
	}
}

func TestRecordWithoutMiddlewareLogsTypedCauseOnly(t *testing.T) {
	var buf bytes.Buffer
	Middleware(slog.New(slog.NewTextHandler(&buf, nil))) // sets the fallback logger
	Record(httptest.NewRecorder(), errors.New("boom for bob@example.com"))
	out := buf.String()
	if !strings.Contains(out, "error type=*errors.errorString") || strings.Contains(out, "boom") || strings.Contains(out, "bob@") {
		t.Fatalf("log %q", out)
	}
}

// The middleware hands the router a route context; handlers behind it must still read URL params.
func TestRouterStillSeesItsParams(t *testing.T) {
	var got string
	mux := chi.NewRouter()
	mux.Get("/api/notes/{id}", func(w http.ResponseWriter, r *http.Request) { got = chi.URLParam(r, "id") })
	Middleware(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/notes/42", nil))
	if got != "42" {
		t.Fatalf("URLParam = %q", got)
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
	if out := serve(t, func(r chi.Router) {
		r.Get("/api/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	}, "GET", "/api/health"); out != "" {
		t.Fatalf("got %q", out)
	}
}
