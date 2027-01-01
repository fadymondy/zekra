// Package schemacheck answers one question: has the database been given every table and column the
// binary's embedded schema files create?
//
// Why it exists. The API does not migrate at boot (DEPLOY.md, "schema before binary"). When a deploy
// skipped that step, /api/health stayed 200 and the handlers that touched the missing column failed
// one request at a time, silently. This package reads the same embedded schema.sql files the binary
// ships, lists the tables and columns they create, and compares that list with the live catalog, so
// the mismatch is one line at boot, a 503 on /api/health and a non-zero exit from `zekra schema-check`.
//
// What it covers: tables (CREATE TABLE) and columns (the CREATE TABLE body and ALTER TABLE ... ADD
// COLUMN). It does not compare types, indexes, constraints or functions: a missing table or column is
// what turns a request into an error, and reading those from SQL text needs no second source of truth.
// Statements inside DO blocks and function bodies ($$ ... $$) are skipped on purpose (they are
// conditional).
package schemacheck

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Source is one embedded schema file.
type Source struct {
	Name string // e.g. "brain"; only used in messages
	SQL  string
}

// Table is a table the schema files create, with its columns.
type Table struct {
	Schema  string // "" when the file leaves it unqualified (resolved on the search_path)
	Name    string
	Columns []string
	Source  string
}

func (t Table) String() string {
	if t.Schema != "" {
		return t.Schema + "." + t.Name
	}
	return t.Name
}

// Gap is what the database lacks for one table.
type Gap struct {
	Table        string   // schema-qualified as written in the schema file
	TableMissing bool     // the whole table is absent
	Columns      []string // missing columns (empty when TableMissing)
	Source       string
}

// Result is one comparison.
type Result struct {
	Checked   int // tables compared
	Gaps      []Gap
	CheckedAt time.Time
}

// Behind reports whether anything is missing.
func (r Result) Behind() bool { return len(r.Gaps) > 0 }

// Count is the number of missing tables plus missing columns.
func (r Result) Count() int {
	n := 0
	for _, g := range r.Gaps {
		if g.TableMissing {
			n++
		} else {
			n += len(g.Columns)
		}
	}
	return n
}

// Lines is the human-readable list, one line per gap: "notes: missing columns moderated_at, moderation_status".
func (r Result) Lines() []string {
	out := make([]string, 0, len(r.Gaps))
	for _, g := range r.Gaps {
		if g.TableMissing {
			out = append(out, fmt.Sprintf("%s: table missing (%s schema)", g.Table, g.Source))
		} else {
			out = append(out, fmt.Sprintf("%s: missing columns %s (%s schema)", g.Table, strings.Join(g.Columns, ", "), g.Source))
		}
	}
	return out
}

// ---- parsing ---------------------------------------------------------------------------------

// Expected lists the tables and columns the given schema files create. Order is stable.
func Expected(sources ...Source) []Table {
	type key struct{ schema, name string }
	idx := map[key]*Table{}
	var order []key
	get := func(k key, src string) *Table {
		if t, ok := idx[k]; ok {
			return t
		}
		t := &Table{Schema: k.schema, Name: k.name, Source: src}
		idx[k] = t
		order = append(order, k)
		return t
	}
	for _, s := range sources {
		for _, stmt := range splitStatements(stripNoise(s.SQL)) {
			switch {
			case createTableRE.MatchString(stmt):
				m := createTableRE.FindStringSubmatchIndex(stmt)
				schema, name := splitName(stmt[m[2]:m[3]])
				if name == "" {
					continue
				}
				t := get(key{schema, name}, s.Name)
				open := m[1] - 1 // the "(" the regexp consumed
				body, ok := parenBody(stmt, open)
				if !ok {
					continue
				}
				for _, item := range splitTop(body, ',') {
					if col := columnName(item); col != "" {
						t.Columns = appendUnique(t.Columns, col)
					}
				}
			case alterTableRE.MatchString(stmt):
				m := alterTableRE.FindStringSubmatchIndex(stmt)
				schema, name := splitName(stmt[m[2]:m[3]])
				if name == "" {
					continue
				}
				k := key{schema, name}
				rest := stmt[m[1]:]
				for _, clause := range splitTop(rest, ',') {
					clause = strings.TrimSpace(clause)
					if am := addColumnRE.FindStringSubmatch(clause); am != nil && !addsNonColumn(clause) {
						if t, ok := idx[k]; ok {
							t.Columns = appendUnique(t.Columns, unquote(am[1]))
						} else {
							// ALTER of a table created elsewhere (by another plugin or by hand): still expected.
							get(k, s.Name).Columns = append(get(k, s.Name).Columns, unquote(am[1]))
						}
					} else if dm := dropColumnRE.FindStringSubmatch(clause); dm != nil {
						if t, ok := idx[k]; ok {
							t.Columns = removeString(t.Columns, unquote(dm[1]))
						}
					}
				}
			}
		}
	}
	out := make([]Table, 0, len(order))
	for _, k := range order {
		out = append(out, *idx[k])
	}
	return out
}

var (
	createTableRE = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:UNLOGGED\s+|GLOBAL\s+|LOCAL\s+|TEMP(?:ORARY)?\s+)*TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?((?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)(?:\s*\.\s*(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?)\s*\(`)
	alterTableRE  = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?((?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)(?:\s*\.\s*(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?)\s+`)
	addColumnRE   = regexp.MustCompile(`(?is)^ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?("[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)\s+\S`)
	dropColumnRE  = regexp.MustCompile(`(?is)^DROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?("[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)`)
	nonColumnKW   = map[string]bool{"constraint": true, "primary": true, "unique": true, "check": true, "foreign": true, "exclude": true, "like": true, "period": true}
	addNonColumn  = map[string]bool{"constraint": true, "primary": true, "unique": true, "check": true, "foreign": true, "exclude": true}
)

func columnName(item string) string {
	item = strings.TrimSpace(item)
	if item == "" {
		return ""
	}
	tok := item
	if item[0] == '"' {
		if j := strings.Index(item[1:], `"`); j >= 0 {
			tok = item[:j+2]
		}
	} else if i := strings.IndexAny(item, " \t\n("); i >= 0 {
		tok = item[:i]
	}
	if !strings.HasPrefix(tok, `"`) && nonColumnKW[strings.ToLower(tok)] {
		return ""
	}
	return unquote(tok)
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return strings.ToLower(s)
}

// splitName splits "schema.name" (each part bare or "quoted", optional spaces around the dot).
// A dot inside a quoted part is part of the name.
func splitName(s string) (schema, name string) {
	s = strings.TrimSpace(s)
	first, rest := takeIdent(s)
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, ".") {
		second, _ := takeIdent(strings.TrimSpace(rest[1:]))
		return unquote(first), unquote(second)
	}
	return "", unquote(first)
}

// takeIdent returns the identifier at the start of s (with its quotes) and what follows it.
func takeIdent(s string) (ident, rest string) {
	if s == "" {
		return "", ""
	}
	if s[0] == '"' {
		for i := 1; i < len(s); i++ {
			if s[i] == '"' {
				if i+1 < len(s) && s[i+1] == '"' { // "" is a quote inside the name
					i++
					continue
				}
				return s[:i+1], s[i+1:]
			}
		}
		return s, ""
	}
	if i := strings.IndexAny(s, ". \t\r\n("); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func removeString(list []string, s string) []string {
	out := list[:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// stripNoise removes comments and dollar-quoted bodies (DO blocks, function bodies) and blanks the
// contents of single-quoted strings, so the statement splitter cannot be fooled by a ";" or "(" in text.
func stripNoise(sqlText string) string {
	var b strings.Builder
	n := len(sqlText)
	for i := 0; i < n; {
		c := sqlText[i]
		switch {
		case c == '-' && i+1 < n && sqlText[i+1] == '-': // line comment
			for i < n && sqlText[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sqlText[i+1] == '*': // block comment (not nested: schema files do not nest)
			i += 2
			for i+1 < n && !(sqlText[i] == '*' && sqlText[i+1] == '/') {
				i++
			}
			i += 2
		case c == '\'': // string literal: keep the quotes, drop the text
			b.WriteString("''")
			i++
			for i < n {
				if sqlText[i] == '\'' {
					if i+1 < n && sqlText[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '$': // $$ ... $$ or $tag$ ... $tag$
			if tag, ok := dollarTag(sqlText[i:]); ok {
				end := strings.Index(sqlText[i+len(tag):], tag)
				if end < 0 {
					i = n
				} else {
					b.WriteString("''") // the whole body is one opaque literal
					i += len(tag) + end + len(tag)
				}
			} else {
				b.WriteByte(c)
				i++
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func dollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || (i > 1 && c >= '0' && c <= '9')) {
			return "", false
		}
	}
	return "", false
}

// splitStatements splits on ";" outside parentheses.
func splitStatements(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				if st := strings.TrimSpace(s[start:i]); st != "" {
					out = append(out, st)
				}
				start = i + 1
			}
		}
	}
	if st := strings.TrimSpace(s[start:]); st != "" {
		out = append(out, st)
	}
	return out
}

// parenBody returns the text inside the parentheses that open at s[open].
func parenBody(s string, open int) (string, bool) {
	if open < 0 || open >= len(s) || s[open] != '(' {
		return "", false
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[open+1 : i], true
			}
		}
	}
	return "", false
}

// splitTop splits on sep outside parentheses.
func splitTop(s string, sep byte) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// ---- comparing -------------------------------------------------------------------------------

// Error is what a failed check reports: the stage that failed and a fixed kind, never the driver's
// message. Those messages can carry host names, role names and statement text, and this error ends
// up in logs, in `zekra schema-check` output and in a health response's neighbourhood.
type Error struct {
	Stage string // "connect" or "catalog"
	Kind  string // "timeout", "canceled", "dns", "network", "unreachable", "sqlstate" or "error"
	Code  string // the SQLSTATE when Kind is "sqlstate"
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("schemacheck: %s failed (%s %s)", e.Stage, e.Kind, e.Code)
	}
	return fmt.Sprintf("schemacheck: %s failed (%s)", e.Stage, e.Kind)
}

func wrap(stage string, err error) *Error {
	e := &Error{Stage: stage, Kind: "error"}
	var pg *pgconn.PgError
	var ne net.Error
	var dns *net.DNSError
	var ce *pgconn.ConnectError
	switch {
	case errors.As(err, &pg):
		e.Kind, e.Code = "sqlstate", pg.Code
	case errors.Is(err, context.DeadlineExceeded):
		e.Kind = "timeout"
	case errors.Is(err, context.Canceled):
		e.Kind = "canceled"
	case errors.As(err, &dns):
		e.Kind = "dns"
	case errors.As(err, &ne):
		e.Kind = "network"
	case errors.As(err, &ce):
		e.Kind = "unreachable"
	}
	return e
}

// Check compares the expected tables with the database the way the application's own queries see
// it: on ONE connection, each name is resolved by PostgreSQL itself (to_regclass), so an unqualified
// name lives where that connection's search_path puts it, and a schema-qualified name where it says.
// There is no fallback to "public": a same-named table in a schema the search_path does not reach
// cannot make the check pass, because the application's queries cannot reach it either.
// Any error reading the catalog is returned (as *Error); a partial answer is never a pass.
func Check(ctx context.Context, db *sql.DB, want []Table) (Result, error) {
	res := Result{CheckedAt: time.Now()}
	if len(want) == 0 {
		return res, nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, wrap("connect", err)
	}
	defer conn.Close()

	names := make([]string, len(want))
	for i, t := range want {
		names[i] = quoteIdent(t.Name)
		if t.Schema != "" {
			names[i] = quoteIdent(t.Schema) + "." + names[i]
		}
	}
	// One statement, one snapshot: each wanted name -> the table it resolves to (NULL relkind when
	// nothing, or something that is not a table, is found) -> its live columns.
	rows, err := conn.QueryContext(ctx, `
		SELECT w.n, c.relkind::text, a.attname::text
		  FROM unnest($1::text[]) AS w(n)
		  LEFT JOIN pg_class c ON c.oid = to_regclass(w.n) AND c.relkind IN ('r','p')
		  LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped`, names)
	if err != nil {
		return res, wrap("catalog", err)
	}
	defer rows.Close()
	isTable := map[string]bool{}
	cols := map[string]map[string]bool{}
	for rows.Next() {
		var n string
		var kind, col sql.NullString
		if err := rows.Scan(&n, &kind, &col); err != nil {
			return res, wrap("catalog", err)
		}
		if !kind.Valid {
			continue
		}
		isTable[n] = true
		if cols[n] == nil {
			cols[n] = map[string]bool{}
		}
		if col.Valid {
			cols[n][col.String] = true
		}
	}
	if err := rows.Err(); err != nil {
		return res, wrap("catalog", err)
	}
	for i, t := range want {
		res.Checked++
		if !isTable[names[i]] {
			res.Gaps = append(res.Gaps, Gap{Table: t.String(), TableMissing: true, Source: t.Source})
			continue
		}
		var missing []string
		for _, c := range t.Columns {
			if !cols[names[i]][c] {
				missing = append(missing, c)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			res.Gaps = append(res.Gaps, Gap{Table: t.String(), Columns: missing, Source: t.Source})
		}
	}
	return res, nil
}

// quoteIdent quotes one identifier exactly (the parser keeps a name's real case: folded when it was
// written bare, as written when it was quoted).
func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// ---- the checker the server keeps -----------------------------------------------------------

// Checker runs Check against one database and caches the answer briefly, so /api/health can be
// polled often without a catalog query each time.
type Checker struct {
	DB       *sql.DB
	Want     []Table
	TTL      time.Duration // how long an answer is reused; 0 = 30s
	MaxStale time.Duration // how long the last GOOD result may stand in for a failed read; 0 = 2m

	mu     sync.Mutex
	good   Result    // the last result a successful read produced
	goodAt time.Time // when (zero = never)
	ans    Result    // the answer given for the current window
	err    error
	until  time.Time // the answer above is reused until then (zero = no answer yet)

	// seams for tests: a clock, and the catalog read
	now   func() time.Time
	check func(context.Context, *sql.DB, []Table) (Result, error)
}

// NewChecker builds a Checker for the given schema files.
func NewChecker(db *sql.DB, sources ...Source) *Checker {
	return &Checker{DB: db, Want: Expected(sources...)}
}

// Status returns the answer for now. A read that fails is an error ("could not verify"), never a
// pass: the only exception is a last good result that is no older than MaxStale, which stands in
// until that age is reached. The cap applies to the cached answer too: a fallback is reused for the
// TTL only up to goodAt+MaxStale, so a persistent failure never keeps a "healthy" answer longer than
// MaxStale after the last successful read. With no good result yet, or an old one, the error is
// returned and the caller must treat the schema as unverified.
func (c *Checker) Status(ctx context.Context) (Result, error) {
	ttl := c.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	stale := c.MaxStale
	if stale <= 0 {
		stale = 2 * time.Minute
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	check := Check
	if c.check != nil {
		check = c.check
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.until.IsZero() && now().Before(c.until) {
		return c.ans, c.err
	}
	// A caller that gives up (a probe that times out) must not poison the cached answer for the others.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	res, err := check(cctx, c.DB, c.Want)
	at := now()
	c.until = at.Add(ttl)
	switch {
	case err == nil:
		c.good, c.goodAt = res, at
		c.ans, c.err = res, nil
	case !c.goodAt.IsZero() && at.Sub(c.goodAt) <= stale:
		c.ans, c.err = c.good, nil
		if limit := c.goodAt.Add(stale); limit.Before(c.until) {
			c.until = limit // never reuse the fallback past the age it is allowed to have
		}
	default:
		c.ans, c.err = Result{}, err
	}
	return c.ans, c.err
}

// addsNonColumn reports an "ADD CONSTRAINT / PRIMARY KEY / UNIQUE / CHECK / FOREIGN KEY" clause.
func addsNonColumn(clause string) bool {
	f := strings.Fields(clause)
	if len(f) < 2 {
		return false
	}
	w := strings.ToLower(f[1])
	return addNonColumn[w] && !strings.EqualFold(f[1], "column")
}
