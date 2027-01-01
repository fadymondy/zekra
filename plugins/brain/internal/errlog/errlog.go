// Package errlog logs why a request ended in a 5xx.
//
// The brain handlers turn an unexpected error into a 503 and the kernel's request line says
// "status=503" and nothing else, so a missing column looked like an unresponsive API for a week with
// no line in the API log. Handlers now hand the error to Record; the middleware logs it once, with the
// method, route and status, after the handler returns. A 5xx nobody recorded a cause for is logged too
// ("no cause recorded"), so no server error is silent.
//
// No user data: the log carries the error's kind and, for Postgres, the SQLSTATE and the names of the
// table, column and constraint. Messages are scrubbed of quoted text, e-mail addresses and long tokens
// and cut at 300 characters; a Postgres data-exception (class 22), whose message can quote the value a
// user sent, is logged by code only.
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
			rec := &recorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			rec.mu.Lock()
			status, err := rec.status, rec.err
			rec.mu.Unlock()
			// /api/health says why itself (and at boot); logging every probe of it would bury the rest.
			if status < 500 || r.URL.Path == "/api/health" {
				return
			}
			cause := "no cause recorded by the handler"
			if err != nil {
				cause = Cause(err)
			}
			log.LogAttrs(context.Background(), slog.LevelError, "request failed",
				slog.String("method", r.Method), slog.String("path", r.URL.Path),
				slog.Int("status", status), slog.String("cause", cause))
		})
	}
}

var (
	quotedRE = regexp.MustCompile(`"[^"]*"|'[^']*'`)
	emailRE  = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+`)
	tokenRE  = regexp.MustCompile(`[A-Za-z0-9_\-+/=]{24,}`)
	identRE  = regexp.MustCompile(`^[a-z_][a-z0-9_.]*$`)
)

// Cause describes err for a log line: what kind of failure it is, without anything a user typed.
func Cause(err error) string {
	if err == nil {
		return ""
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		parts := []string{"postgres sqlstate=" + pg.Code}
		if !strings.HasPrefix(pg.Code, "22") { // class 22 messages can quote the offending value
			parts = append(parts, "msg="+scrub(pg.Message))
		}
		for _, kv := range [][2]string{{"table", pg.TableName}, {"column", pg.ColumnName}, {"constraint", pg.ConstraintName}} {
			if kv[1] != "" {
				parts = append(parts, kv[0]+"="+kv[1])
			}
		}
		return strings.Join(parts, " ")
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.As(err, &ne):
		return fmt.Sprintf("network error (timeout=%v): %s", ne.Timeout(), scrub(err.Error()))
	}
	return fmt.Sprintf("%s: %s", innerType(err), scrub(err.Error()))
}

func innerType(err error) string {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			return fmt.Sprintf("%T", err)
		}
		err = u
	}
}

// scrub keeps identifiers (table and column names) and drops quoted text, e-mail addresses and tokens.
func scrub(s string) string {
	s = quotedRE.ReplaceAllStringFunc(s, func(m string) string {
		inner := m[1 : len(m)-1]
		if identRE.MatchString(inner) && len(inner) <= 63 {
			return m
		}
		return `"…"`
	})
	s = emailRE.ReplaceAllString(s, "<email>")
	s = tokenRE.ReplaceAllString(s, "<token>")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}
