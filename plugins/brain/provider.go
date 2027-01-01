package brain

// Public provider contract for driver plugins (brain-tei, brain-cognee, …).
// External plugins import github.com/togo-framework/brain and register their
// implementation on the kernel; brain reads it lazily on the hot path. This
// re-exports the internal contract so external code never imports internal/.

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/togo-framework/togo"

	ib "github.com/togo-framework/brain/internal/brain"
	"github.com/togo-framework/brain/internal/errlog"
)

// Provider interfaces (aliases to the internal contract).
type (
	Embedder = ib.Embedder
	Reranker = ib.Reranker
	Engine   = ib.Engine
	// Reflector writes the text of a mental model from the experiences behind it (see docs/learning.md).
	Reflector = ib.Reflector

	MediaReader  = ib.MediaReader
	MediaText    = ib.MediaText
	MediaSegment = ib.MediaSegment
	MediaLine    = ib.MediaLine
)

// RegisterMediaReader publishes the media → text driver (e.g. brain-ocr) onto the kernel.
func RegisterMediaReader(k *togo.Kernel, m MediaReader) { ib.RegisterMediaReader(k, m) }

// RegisterEmbedder publishes the embeddings driver (e.g. brain-tei) onto the kernel.
func RegisterEmbedder(k *togo.Kernel, e Embedder) { ib.RegisterEmbedder(k, e) }

// RegisterReranker publishes the rerank driver (e.g. brain-tei) onto the kernel.
func RegisterReranker(k *togo.Kernel, r Reranker) { ib.RegisterReranker(k, r) }

// RegisterReflector publishes the driver that writes mental-model text (an LLM, say). Without one,
// a deterministic extractive reflector is used and nothing leaves the process.
func RegisterReflector(k *togo.Kernel, r Reflector) { ib.RegisterReflector(k, r) }

// RegisterEngine publishes the cognify-engine driver (e.g. brain-cognee) onto the kernel.
func RegisterEngine(k *togo.Kernel, e Engine) { ib.RegisterEngine(k, e) }

// --- Schema / migration surface (for ops tooling, e.g. cmd/zekractl) ----------

// Migrate applies the brain schema (SPEC §3) then the BM25 layer against db.
func Migrate(ctx context.Context, db *sql.DB) error { return ib.Migrate(ctx, db) }

// ApplyBM25 applies just the vchord_bm25 tokenizer/column/index (idempotent).
func ApplyBM25(ctx context.Context, db *sql.DB) error { return ib.ApplyBM25(ctx, db) }

// ErrBM25Skipped marks a non-fatal BM25-layer failure during Migrate (schema
// applied; recall degrades to vector-only). Distinguish with errors.Is.
var ErrBM25Skipped = ib.ErrBM25Skipped

// SchemaSQL / BM25SQL expose the embedded DDL for inspection.
func SchemaSQL() string { return ib.SchemaSQL() }
func BM25SQL() string   { return ib.BM25SQL() }

// BackfillNotesGraph makes every existing note a graph node (entity, derived
// wikilink/tag edges, memory links). Idempotent; returns the notes synced.
func BackfillNotesGraph(ctx context.Context, db *sql.DB) (int, error) {
	return ib.BackfillNotesGraph(ctx, db)
}

// AdoptResult is what one document-adoption run did.
type AdoptResult = ib.AdoptResult

// AdoptDocuments turns a namespace's existing documents (data-source / CLI /
// memory_retain chunks) into notes, re-pointing their memories instead of
// re-ingesting. Idempotent; needs no embedder. wait=false fails fast when an
// adoption of the same namespace is running.
func AdoptDocuments(ctx context.Context, db *sql.DB, ns string, wait bool) (*AdoptResult, error) {
	return ib.AdoptDocuments(ctx, db, ns, wait)
}

// UnadoptedNamespaces lists the namespaces that still have un-adopted documents.
func UnadoptedNamespaces(ctx context.Context, db *sql.DB) ([]string, error) {
	return ib.UnadoptedNamespaces(ctx, db)
}

// PublicPreflight answers CORS preflights for the public MCP and OAuth endpoints. Register it
// with Kernel.UseMiddleware ahead of any CORS middleware (MH-459).
func PublicPreflight(next http.Handler) http.Handler { return ib.PublicPreflight(next) }

// ErrorLog logs every 5xx response with its cause (method, route, status; for the handlers that record
// one, the error's kind and SQLSTATE, without user data). Register it after the other middleware so the
// handlers see its writer.
func ErrorLog(k *togo.Kernel) { k.UseMiddleware(errlog.Middleware(k.Log)) }

// ErrorLogAllow sets the table and column names the 5xx log may name: the names the server's own
// embedded schema files create. Any other table or column is left out of the log line.
func ErrorLogAllow(names []string) { errlog.AllowIdentifiers(names) }
