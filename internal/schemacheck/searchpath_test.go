package schemacheck

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// scratch creates a database on TEST_DATABASE_URL's server and returns a function that opens it with
// the given search_path ("" = the server default) and the base URL.
func scratch(t *testing.T) (open func(searchPath string) *sql.DB, ctx context.Context) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("schemacheck_sp_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Skipf("cannot create a scratch database: %v", err)
	}
	t.Cleanup(func() { admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)") })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	open = func(searchPath string) *sql.DB {
		uu := *u
		q := uu.Query()
		if searchPath != "" {
			q.Set("search_path", searchPath)
		}
		uu.RawQuery = q.Encode()
		db, err := sql.Open("pgx", uu.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	return open, ctx
}

func mustExec(t *testing.T, ctx context.Context, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

var notesWant = Expected(Source{Name: "test", SQL: `CREATE TABLE IF NOT EXISTS notes (id int, title text, moderation_status text);`})

// The review's case: a table of the same name sits in public, but the connection's effective
// search_path does not include public. The application's queries cannot see that table, so the check
// must not pass because of it.
func TestCheckDoesNotFallBackToPublic(t *testing.T) {
	open, ctx := scratch(t)
	root := open("")
	mustExec(t, ctx, root, `CREATE SCHEMA app`)
	mustExec(t, ctx, root, `CREATE TABLE public.notes (id int, title text, moderation_status text)`)

	// default search_path: public is reachable -> healthy
	if res, err := Check(ctx, root, notesWant); err != nil || res.Behind() {
		t.Fatalf("default path: %v %v", err, res.Lines())
	}
	// search_path = app only: public.notes is not reachable -> the table is missing for this app
	app := open("app")
	res, err := Check(ctx, app, notesWant)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Lines(), "|"); !strings.Contains(got, "notes: table missing") {
		t.Fatalf("search_path=app with notes only in public must be behind, got %q", got)
	}
	// the table appears in app -> healthy
	mustExec(t, ctx, root, `CREATE TABLE app.notes (id int, title text, moderation_status text)`)
	if res, err := Check(ctx, app, notesWant); err != nil || res.Behind() {
		t.Fatalf("notes in app: %v %v", err, res.Lines())
	}
	// app.notes lacks a column while public.notes has it: the column is missing, public does not help
	mustExec(t, ctx, root, `ALTER TABLE app.notes DROP COLUMN moderation_status`)
	res, err = Check(ctx, app, notesWant)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Lines(), "|"); !strings.Contains(got, "notes: missing columns moderation_status") {
		t.Fatalf("column missing in app.notes must be reported, got %q", got)
	}
}

// First schema on the path wins, as PostgreSQL resolves it: "a, public" with a.notes present but
// incomplete and public.notes complete is behind.
func TestCheckFirstSchemaOnThePathWins(t *testing.T) {
	open, ctx := scratch(t)
	root := open("")
	mustExec(t, ctx, root, `CREATE SCHEMA a`)
	mustExec(t, ctx, root, `CREATE TABLE a.notes (id int)`)
	mustExec(t, ctx, root, `CREATE TABLE public.notes (id int, title text, moderation_status text)`)
	res, err := Check(ctx, open("a,public"), notesWant)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Lines(), "|"); !strings.Contains(got, "missing columns moderation_status, title") {
		t.Fatalf("got %q", got)
	}
	if res, err := Check(ctx, open("public,a"), notesWant); err != nil || res.Behind() {
		t.Fatalf("public first: %v %v", err, res.Lines())
	}
}

// A schema-qualified name is looked up where it says, whatever the search_path is; a view or an
// index of the same name is not a table.
func TestCheckQualifiedNamesAndNonTables(t *testing.T) {
	open, ctx := scratch(t)
	root := open("")
	mustExec(t, ctx, root, `CREATE SCHEMA "Mixed.Case"`)
	mustExec(t, ctx, root, `CREATE TABLE "Mixed.Case"."My Table" (id int, "Title" text)`)
	want := Expected(Source{Name: "q", SQL: `CREATE TABLE IF NOT EXISTS "Mixed.Case"."My Table" (id int, "Title" text);
		CREATE TABLE IF NOT EXISTS vw (id int);`})
	if len(want) != 2 || want[0].Schema != "Mixed.Case" || want[0].Name != "My Table" {
		t.Fatalf("parsed %+v", want)
	}
	mustExec(t, ctx, root, `CREATE VIEW vw AS SELECT 1 AS id`)
	res, err := Check(ctx, open("pg_catalog"), want)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Lines(), "|"); got != "vw: table missing (q schema)" {
		t.Fatalf("got %q (a view is not the table; the qualified table is found)", got)
	}
}

// A catalog that cannot be read is an error, never a pass, and the error carries no driver text.
func TestCheckErrorIsNotAPassAndIsFixedText(t *testing.T) {
	open, ctx := scratch(t)
	db := open("")
	db.Close() // every later call fails
	res, err := Check(ctx, db, notesWant)
	if err == nil {
		t.Fatalf("a closed database must be an error, got %+v", res)
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Stage != "connect" {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), "closed") || strings.Contains(err.Error(), "sql:") {
		t.Fatalf("driver text leaked: %q", err.Error())
	}

	// a statement the server rejects (a name that is not valid UTF-8): only the SQLSTATE is reported
	db2 := open("")
	_, err = Check(ctx, db2, []Table{{Name: "bad\xffname"}})
	if !errors.As(err, &ce) || ce.Stage != "catalog" || ce.Kind != "sqlstate" || ce.Code == "" {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "byte") {
		t.Fatalf("server text leaked: %q", err.Error())
	}

	// an expired context is a timeout
	tctx, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	time.Sleep(2 * time.Millisecond)
	if _, err := Check(tctx, db2, notesWant); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expired context: %v", err)
	}
}

// The Checker: an unreadable catalog is "unverified", except for a recent good result.
func TestCheckerUnverifiedUntilAGoodReadAndStaleWindow(t *testing.T) {
	open, ctx := scratch(t)
	db := open("")
	mustExec(t, ctx, db, `CREATE TABLE notes (id int, title text, moderation_status text)`)
	c := &Checker{DB: db, Want: notesWant, TTL: time.Millisecond, MaxStale: 200 * time.Millisecond}
	if res, err := c.Status(ctx); err != nil || res.Behind() {
		t.Fatalf("first read: %v %v", err, res.Lines())
	}
	db.Close()
	time.Sleep(5 * time.Millisecond)
	if res, err := c.Status(ctx); err != nil || res.Behind() || res.Checked != 1 {
		t.Fatalf("within MaxStale the last good result stands in: %v %+v", err, res)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := c.Status(ctx); err == nil {
		t.Fatal("after MaxStale an unreadable catalog must be an error")
	}
	// never had a good read: error at once
	fresh := &Checker{DB: db, Want: notesWant}
	if _, err := fresh.Status(ctx); err == nil {
		t.Fatal("no good read yet + unreadable = error")
	}
}
