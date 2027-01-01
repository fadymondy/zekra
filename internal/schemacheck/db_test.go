package schemacheck

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Against a real Postgres (TEST_DATABASE_URL, a server where the test may create a database, like the
// brain harness): a scratch database has a table without one column and lacks another table; the check
// names exactly those, and passes once they exist.
func TestCheckAgainstPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("schemacheck_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Skipf("cannot create a scratch database: %v", err)
	}
	defer admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "CREATE TABLE notes (id int, title text)"); err != nil {
		t.Fatal(err)
	}

	want := Expected(Source{Name: "test", SQL: `
CREATE TABLE IF NOT EXISTS notes (id int, title text);
ALTER TABLE notes ADD COLUMN IF NOT EXISTS moderation_status text;
CREATE TABLE IF NOT EXISTS mental_models (id int);`})
	res, err := Check(ctx, db, want)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(res.Lines(), " | ")
	if len(res.Gaps) != 2 || !strings.Contains(got, "notes: missing columns moderation_status") || !strings.Contains(got, "mental_models: table missing") {
		t.Fatalf("gaps = %s", got)
	}
	for _, q := range []string{"ALTER TABLE notes ADD COLUMN moderation_status text", "CREATE TABLE mental_models (id int)"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	res, err = Check(ctx, db, want)
	if err != nil || res.Behind() {
		t.Fatalf("after applying: %v %v", err, res.Lines())
	}
}
