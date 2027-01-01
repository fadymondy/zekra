package schemacheck

import (
	"os"
	"reflect"
	"sort"
	"testing"
)

func cols(ts []Table, name string) []string {
	for _, t := range ts {
		if t.Name == name {
			c := append([]string(nil), t.Columns...)
			sort.Strings(c)
			return c
		}
	}
	return nil
}

func TestExpectedParsesTablesAndColumns(t *testing.T) {
	sql := `
-- a comment with CREATE TABLE fake (x int);
CREATE TABLE IF NOT EXISTS public.mental_models (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
  kinds text[] NOT NULL DEFAULT '{}',   -- trailing, with a comma, in a comment
  "Quoted Col" int,
  UNIQUE (id, name),
  CONSTRAINT mm_chk CHECK (name <> ''),
  PRIMARY KEY (id)
);
ALTER TABLE public.notes ADD COLUMN IF NOT EXISTS moderation_status text;
ALTER TABLE public.notes ADD COLUMN IF NOT EXISTS moderated_at timestamptz, ADD COLUMN IF NOT EXISTS moderated_by text;
ALTER TABLE public.notes ADD CONSTRAINT notes_moderation_chk CHECK (moderation_status IS NULL);
DO $$ BEGIN ALTER TABLE public.notes ADD COLUMN IF NOT EXISTS hidden_in_do text; END $$;
CREATE TABLE IF NOT EXISTS public.memories_2026 PARTITION OF public.memories FOR VALUES FROM (1) TO (2);
CREATE INDEX IF NOT EXISTS x ON public.notes (id);
INSERT INTO t VALUES ('a;b(c');
ALTER TABLE p ADD COLUMN gone text;
ALTER TABLE p DROP COLUMN IF EXISTS gone;
CREATE TABLE p (id int, gone2 text, LIKE other);
`
	got := Expected(Source{Name: "t", SQL: sql})
	if g, w := cols(got, "mental_models"), []string{"Quoted Col", "id", "kinds", "name"}; !reflect.DeepEqual(g, w) {
		t.Fatalf("mental_models columns = %v, want %v", g, w)
	}
	if g, w := cols(got, "notes"), []string{"moderated_at", "moderated_by", "moderation_status"}; !reflect.DeepEqual(g, w) {
		t.Fatalf("notes columns = %v, want %v (DO-block and constraint must be ignored)", g, w)
	}
	if g := cols(got, "memories_2026"); g != nil {
		t.Fatalf("a PARTITION OF table has no column list, got %v", g)
	}
	if g, w := cols(got, "p"), []string{"gone2", "id"}; !reflect.DeepEqual(g, w) {
		t.Fatalf("p columns = %v, want %v", g, w)
	}
}

func TestResultLines(t *testing.T) {
	r := Result{Gaps: []Gap{{Table: "public.mental_models", TableMissing: true, Source: "brain"}, {Table: "public.notes", Columns: []string{"a", "b"}, Source: "brain"}}}
	if !r.Behind() || r.Count() != 3 || len(r.Lines()) != 2 {
		t.Fatalf("unexpected: %+v %v", r, r.Lines())
	}
	if (Result{}).Behind() {
		t.Fatal("empty result must not be behind")
	}
}

// The shipped files must parse to the tables this fault was about, or the check protects nothing.
func TestExpectedOnTheShippedSchemas(t *testing.T) {
	var src []Source
	for name, path := range map[string]string{
		"brain":    "../../plugins/brain/internal/brain/schema.sql",
		"account":  "../account/schema/schema.sql",
		"circlexo": "../circlexo/schema.sql",
	} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, Source{Name: name, SQL: string(b)})
	}
	got := Expected(src...)
	if len(got) < 50 {
		t.Fatalf("only %d tables parsed", len(got))
	}
	has := func(table, col string) bool {
		for _, c := range cols(got, table) {
			if c == col {
				return true
			}
		}
		return false
	}
	for _, tc := range [][2]string{{"notes", "moderation_status"}, {"notes", "moderated_by"}, {"mental_models", "memory_id"}, {"knowledge_documents", "body_sha256"}, {"memory_conflicts", "preferred_id"}, {"moderation_audit", "report_id"}, {"account_profiles", "locale"}} {
		if !has(tc[0], tc[1]) {
			t.Errorf("%s.%s not parsed from the shipped schema", tc[0], tc[1])
		}
	}
}
