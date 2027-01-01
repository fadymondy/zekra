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
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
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

func splitName(s string) (schema, name string) {
	parts := strings.SplitN(s, ".", 2)
	if len(parts) == 2 {
		return unquote(parts[0]), unquote(parts[1])
	}
	return "", unquote(parts[0])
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

// Check compares the expected tables with the database, as the connection sees it (its search_path
// decides where an unqualified name lives, exactly as it does for the application's own queries).
func Check(ctx context.Context, db *sql.DB, want []Table) (Result, error) {
	res := Result{CheckedAt: time.Now()}
	if len(want) == 0 {
		return res, nil
	}
	names := make([]string, 0, len(want))
	for _, t := range want {
		names = append(names, t.Name)
	}
	rows, err := db.QueryContext(ctx, `
		SELECT n.nspname, c.relname, a.attname
		  FROM pg_attribute a
		  JOIN pg_class c ON c.oid = a.attrelid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE a.attnum > 0 AND NOT a.attisdropped
		   AND c.relkind IN ('r','p')
		   AND c.relname = ANY($1::text[])
		   AND (n.nspname = ANY(current_schemas(false)) OR n.nspname = 'public')`, names)
	if err != nil {
		return res, fmt.Errorf("schemacheck: reading the catalog: %w", err)
	}
	defer rows.Close()
	have := map[string]map[string]map[string]bool{} // relname -> schema -> set of columns
	for rows.Next() {
		var sch, rel, col string
		if err := rows.Scan(&sch, &rel, &col); err != nil {
			return res, fmt.Errorf("schemacheck: %w", err)
		}
		if have[rel] == nil {
			have[rel] = map[string]map[string]bool{}
		}
		if have[rel][sch] == nil {
			have[rel][sch] = map[string]bool{}
		}
		have[rel][sch][col] = true
	}
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("schemacheck: %w", err)
	}
	search := currentSchemas(ctx, db)
	for _, t := range want {
		res.Checked++
		cols := findColumns(have[t.Name], t.Schema, search)
		if cols == nil {
			res.Gaps = append(res.Gaps, Gap{Table: t.String(), TableMissing: true, Source: t.Source})
			continue
		}
		var missing []string
		for _, c := range t.Columns {
			if !cols[c] {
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

// findColumns picks the schema the application would resolve the table to: the named one, or the
// first search_path entry that has it.
func findColumns(bySchema map[string]map[string]bool, schema string, search []string) map[string]bool {
	if len(bySchema) == 0 {
		return nil
	}
	if schema != "" {
		return bySchema[schema]
	}
	for _, s := range search {
		if c, ok := bySchema[s]; ok {
			return c
		}
	}
	return bySchema["public"]
}

func currentSchemas(ctx context.Context, db *sql.DB) []string {
	rows, err := db.QueryContext(ctx, `SELECT unnest(current_schemas(false))`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// ---- the checker the server keeps -----------------------------------------------------------

// Checker runs Check against one database and caches the answer briefly, so /api/health can be
// polled often without a catalog query each time.
type Checker struct {
	DB   *sql.DB
	Want []Table
	TTL  time.Duration // how long a result is reused; 0 = 30s

	mu   sync.Mutex
	last Result
	err  error
	at   time.Time
}

// NewChecker builds a Checker for the given schema files.
func NewChecker(db *sql.DB, sources ...Source) *Checker {
	return &Checker{DB: db, Want: Expected(sources...)}
}

// Status returns the cached result, refreshing it when it is older than TTL. A database error is
// returned as err with the previous result kept: the caller decides what an unreadable catalog means.
func (c *Checker) Status(ctx context.Context) (Result, error) {
	ttl := c.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < ttl {
		return c.last, c.err
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := Check(cctx, c.DB, c.Want)
	c.at = time.Now()
	if err != nil {
		c.err = err
		return c.last, err // keep the last good result
	}
	c.last, c.err = res, nil
	return res, nil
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
