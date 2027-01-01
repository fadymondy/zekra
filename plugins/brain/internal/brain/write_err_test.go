package brain

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// An unmapped error is a 503 whose body does not name database objects (the cause goes to the server log).
func TestWriteErrHidesDatabaseErrorText(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, fmt.Errorf("list notes: %w", &pgconn.PgError{Code: "42703", Message: `column "moderation_status" does not exist`}))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "moderation_status") {
		t.Fatalf("body leaks the database error: %s", rec.Body.String())
	}
}

// A provider that is not wired keeps its own honest message.
func TestWriteErrKeepsProviderMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, fmt.Errorf("recall: %w", ErrNoEmbedder))
	if !strings.Contains(rec.Body.String(), "no_embedder") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	_ = errors.New
}
