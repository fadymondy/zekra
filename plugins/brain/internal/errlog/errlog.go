// Package errlog logs why a request ended in a 5xx.
//
// The brain handlers turn an unexpected error into a 503 and the kernel's request line says
// "status=503" and nothing else, so a missing column looked like an unresponsive API for a week with
// no line in the API log. Handlers now hand the error to Record; the middleware logs it once, with the
// method, route and status, after the handler returns. A 5xx nobody recorded a cause for is logged too
// ("no cause recorded"), so no server error is silent.
//
// The privacy boundary is an allowlist, not a filter. A log line contains ONLY:
//   - the method, if it is one of the standard HTTP methods (else "OTHER");
//   - the route TEMPLATE the router matched ("/api/notes/{id}"), never the request path, which
//     carries ids, slugs, tokens and search text; an unmatched route is "unmatched";
//   - the status;
//   - a cause made of typed fields: the Postgres SQLSTATE, a table or column name only if it is in the
//     identifier allowlist the server sets from its own embedded schema, a fixed kind for context and
//     network errors, the Go type name of the innermost error, or a reviewed static string an error
//     supplies through Diagnostic().
//
// No error message text is ever logged: not the driver's message or detail, not a wrapped error's
// text, not the constraint name (a unique index can be named after the values it covers). Earlier
// versions scrubbed messages with patterns; a pattern cannot tell a value a user typed from a name.
package errlog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type recorder struct {
	http.ResponseWriter
	mu     sync.Mutex
	status int
	err    error
}

func (r *recorder) WriteHeader(code int) {
	r.mu.Lock()
	if r.status == 0 {
		r.status = code
	}
	r.mu.Unlock()
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.mu.Unlock()
	return r.ResponseWriter.Write(b)
}

// Flush keeps server-sent events working through the wrapper.
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer (hijack, deadlines).
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) record(err error) {
	r.mu.Lock()
	if r.err == nil {
		r.err = err
	}
	r.mu.Unlock()
}

var (
	fallbackMu  sync.RWMutex
	fallbackLog *slog.Logger
)

// Record tells the middleware which error is behind the response about to be written. Call it where a
// handler maps an unexpected error to a 5xx. Without the middleware in front it logs straight away.
func Record(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	for cur := w; cur != nil; {
		if rec, ok := cur.(*recorder); ok {
			rec.record(err)
			return
		}
		u, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	fallbackMu.RLock()
	l := fallbackLog
	fallbackMu.RUnlock()
	if l == nil {
		l = slog.Default()
	}
	l.Error("server error", "cause", Cause(err))
}

// Middleware logs every response with a status of 500 or more.
func Middleware(log *slog.Logger) func(http.Handler) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	fallbackMu.Lock()
	fallbackLog = log
	fallbackMu.Unlock()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The kernel wraps the router from outside, so no route context exists yet. Give the router
			// one to fill (chi reuses a context it finds), and read the matched template from it after.
			rctx := chi.RouteContext(r.Context())
			if rctx == nil {
				rctx = chi.NewRouteContext()
				r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			}
			rec := &recorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			rec.mu.Lock()
			status, err := rec.status, rec.err
			rec.mu.Unlock()
			// /api/health says why itself (and at boot); logging every probe of it would bury the rest.
			route := Route(rctx)
			if status < 500 || route == "/api/health" {
				return
			}
			cause := "no cause recorded by the handler"
			if err != nil {
				cause = Cause(err)
			}
			log.LogAttrs(context.Background(), slog.LevelError, "request failed",
				slog.String("method", Method(r.Method)), slog.String("route", route),
				slog.Int("status", status), slog.String("cause", cause))
		})
	}
}

var (
	routeRE = regexp.MustCompile(`^/[A-Za-z0-9/_.{}*:\-]{0,200}$`)
	typeRE  = regexp.MustCompile(`^[*A-Za-z0-9_.\[\]]{1,80}$`)
	diagRE  = regexp.MustCompile(`^[a-z0-9_.:\-]{1,64}$`)
	codeRE  = regexp.MustCompile(`^[0-9A-Z]{5}$`)
)

// Route is the route template the router matched for this request, or "unmatched". It is written by
// the developer in the route table, so it holds parameter names ("{id}"), never their values.
func Route(rctx *chi.Context) string {
	if rctx == nil {
		return "unmatched"
	}
	p := rctx.RoutePattern()
	if p == "" || !routeRE.MatchString(p) {
		return "unmatched"
	}
	return p
}

// Method returns the request method if it is a standard one. The method is client-chosen text.
func Method(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions:
		return m
	}
	return "OTHER"
}

// allowed is the set of table and column names that may appear in a log line: the names in the
// server's own embedded schema files. Nothing else (a tenant-created table, a name taken from user
// input) is ever logged.
var allowed atomic.Pointer[map[string]struct{}]

// AllowIdentifiers sets the table and column names a cause may name. Call it once at boot with the
// names the schema files create. Without a call, no table or column is named.
func AllowIdentifiers(names []string) {
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		m[n] = struct{}{}
	}
	allowed.Store(&m)
}

func allowedName(n string) bool {
	m := allowed.Load()
	if m == nil || n == "" {
		return false
	}
	_, ok := (*m)[n]
	return ok
}

// Diagnostic lets an error supply a reviewed, static, lowercase label for the log ("embedder_timeout").
// It must never be built from request data; anything outside [a-z0-9_.:-]{1,64} is ignored.
type Diagnostic interface{ Diagnostic() string }

// Cause describes err for a log line from typed fields only (see the package comment). It never
// includes err.Error() or any wrapped error's text.
func Cause(err error) string {
	if err == nil {
		return ""
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		code := "unknown"
		if codeRE.MatchString(pg.Code) {
			code = pg.Code
		}
		parts := []string{"postgres sqlstate=" + code}
		if allowedName(pg.TableName) {
			parts = append(parts, "table="+pg.TableName)
		}
		if allowedName(pg.ColumnName) {
			parts = append(parts, "column="+pg.ColumnName)
		}
		return strings.Join(parts, " ")
	}
	var d Diagnostic
	if errors.As(err, &d) {
		if s := d.Diagnostic(); diagRE.MatchString(s) {
			return "diagnostic=" + s
		}
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.As(err, &ne):
		return fmt.Sprintf("network error (timeout=%v)", ne.Timeout())
	}
	return "error type=" + innerType(err)
}

// innerType is the Go type name of the innermost error in a single-wrapped chain (a type name is
// written by the developer, not by a user). Anything that does not look like one is "unknown".
func innerType(err error) string {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			break
		}
		err = u
	}
	t := fmt.Sprintf("%T", err)
	if !typeRE.MatchString(t) {
		return "unknown"
	}
	return t
}
