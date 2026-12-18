package brain

/*
Knowledge banks, database-backed tests (TEST_DATABASE_URL, harness newFix): a document
is kept verbatim and cut into chunk memories, re-ingesting is incremental and
self-repairing, recall cites what it finds and ranks by authority, a primary document
needs brain-admin rights, a plain write cannot overwrite a chunk, and the REST surface
enforces who may do what. The pure parts are in knowledge_test.go.
*/

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// bankParts is a document of three chunks: a heading with a first paragraph (which
// carries multi-byte characters, so offsets that counted bytes would fail), and two
// more paragraphs of about 900 characters (each too long to share a chunk).
func bankParts(tag string) (head, a, b, c string) {
	return "# " + tag + " handbook", "قهوة ☕ café " + kbPara(tag+"a", 900), kbPara(tag+"b", 900), kbPara(tag+"c", 900)
}

func bankJoin(parts ...string) string { return strings.Join(parts, "\n\n") }

func (f *fix) ingest(in DocumentInput) *DocumentResult {
	f.t.Helper()
	res, err := f.svc.Store.IngestDocument(context.Background(), in)
	if err != nil {
		f.t.Fatalf("ingest %q: %v", in.Ref, err)
	}
	return res
}

// liveChunkIDs maps a chunk number to the memory that holds it in recall.
func (f *fix) liveChunkIDs(ns, docID string) map[int]string {
	f.t.Helper()
	db, err := f.svc.Store.db(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	live, err := f.svc.Store.liveChunks(context.Background(), db, ns, docID)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[int]string{}
	for _, lc := range live {
		if _, dup := out[lc.Index]; dup {
			f.t.Fatalf("chunk %d of %s has two live memories", lc.Index, docID)
		}
		out[lc.Index] = lc.ID
	}
	return out
}

func (f *fix) recallBank(ns, query string, limit int) []Recalled {
	f.t.Helper()
	out, err := f.svc.Store.Recall(context.Background(), RecallQuery{Namespace: ns, Query: query, Limit: limit})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fix) kbString(q string, args ...any) string {
	f.t.Helper()
	db, _ := f.svc.Store.db(context.Background())
	var s string
	if err := db.QueryRow(q, args...).Scan(&s); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func (f *fix) document(id string, withText bool) *KnowledgeDocument {
	f.t.Helper()
	d, err := f.svc.Store.GetDocument(context.Background(), id, withText)
	if err != nil {
		f.t.Fatalf("get document %s: %v", id, err)
	}
	return d
}

func TestKnowledgeIngestKeepsTheTextVerbatimAndRecallCitesIt(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-verbatim")
	head, a, b, c := bankParts("alpha")
	text := bankJoin(head, a, b, c) + "\n" // the trailing newline is kept too
	if _, texts, _ := planDocument(text); len(texts) != 3 || texts[0] != head+"\n\n"+a || texts[1] != b || texts[2] != c {
		t.Fatalf("the sample document is not cut as the test expects: %d chunks", len(texts))
	}

	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/alpha.md", URI: "https://docs.example.test/alpha", Text: text, By: "agent-1"})
	if res.Decision != "add" || res.Version != 1 || res.Chunks != 3 || res.Retained != 3 || res.Removed != 0 ||
		!res.Indexed || res.IndexError != "" || res.Authority != AuthoritySecondary || res.Title != "alpha handbook" ||
		res.Length != utf8.RuneCountInString(text) || res.SHA256 != chunkHash(text) || res.CreatedBy != "agent-1" {
		t.Fatalf("ingest result = %+v", res)
	}

	d := f.document(res.ID, true)
	if d.Text != text {
		t.Fatal("the stored text is not the ingested text")
	}
	if len(d.ChunkList) != 3 || !d.Indexed {
		t.Fatalf("chunk table = %+v, indexed %v", d.ChunkList, d.Indexed)
	}
	runes := []rune(text)
	ids := f.liveChunkIDs(ns, res.ID)
	if len(ids) != 3 {
		t.Fatalf("%d live chunk memories, want 3", len(ids))
	}
	db, _ := f.svc.Store.db(context.Background())
	for i, ch := range d.ChunkList {
		if ch.Index != i || !ch.Indexed || ch.Text != string(runes[ch.Start:ch.End]) {
			t.Fatalf("chunk %d = %+v", i, ch)
		}
		// Offsets are characters: the database's own substr agrees with them.
		if got := f.kbString(`SELECT substr(body, $2::int, $3::int) FROM knowledge_documents WHERE id = $1::uuid`, res.ID, ch.Start+1, ch.End-ch.Start); got != ch.Text {
			t.Fatalf("chunk %d: substr(body, start, end) = %.40q, not the chunk", i, got)
		}
		// The chunk memory holds exactly the chunk and says where it came from.
		var content, kind, ref, docID, owner string
		var start, end int
		if err := db.QueryRow(`SELECT content, source_kind, source_ref, metadata->>'documentId', (metadata->>'start')::int,
			(metadata->>'end')::int, COALESCE(owner_agent_id,'') FROM memories WHERE id = $1::uuid`, ids[i]).
			Scan(&content, &kind, &ref, &docID, &start, &end, &owner); err != nil {
			t.Fatal(err)
		}
		if content != ch.Text || kind != documentSourceKind || ref != kbRef(res.ID, i) || docID != res.ID ||
			start != ch.Start || end != ch.End || owner != "agent-1" {
			t.Fatalf("chunk %d memory = %q %s %s %s %d-%d %s", i, content, kind, ref, docID, start, end, owner)
		}
	}

	// Recall cites each chunk: document, place and the exact quote.
	for i, ch := range d.ChunkList {
		got := f.recallBank(ns, ch.Text, 3)
		if len(got) == 0 || got[0].SourceRef != kbRef(res.ID, i) {
			t.Fatalf("chunk %d: recall = %+v", i, got)
		}
		want := Citation{DocumentID: res.ID, Title: "alpha handbook", URI: "https://docs.example.test/alpha", Ref: "kb/alpha.md",
			Authority: AuthoritySecondary, Version: 1, Chunk: i, Chunks: 3, Start: ch.Start, End: ch.End, Quote: ch.Text}
		if got[0].Citation == nil || *got[0].Citation != want {
			t.Fatalf("chunk %d: citation = %+v, want %+v", i, got[0].Citation, want)
		}
		if got[0].Citation.Quote != string(runes[got[0].Citation.Start:got[0].Citation.End]) {
			t.Fatalf("chunk %d: the quote is not the text at the offsets", i)
		}
	}

	// A memory that is not a bank chunk is never cited.
	plain := f.retain(MemoryInput{Namespace: ns, Content: "the cafeteria opens at nine on weekdays", SourceKind: "manual"})
	got := f.recallBank(ns, "the cafeteria opens at nine on weekdays", 3)
	if len(got) == 0 || got[0].ID != plain.ID || got[0].Citation != nil {
		t.Fatalf("a plain memory was cited: %+v", got)
	}

	// Cross-brain search cites the same way.
	sr, err := f.svc.Store.Search(context.Background(), SearchQuery{Query: d.ChunkList[1].Text, Namespaces: []string{ns}, Limit: 3})
	if err != nil || len(sr.Results) == 0 || sr.Results[0].Citation == nil || sr.Results[0].Citation.Chunk != 1 ||
		sr.Results[0].Citation.DocumentID != res.ID {
		t.Fatalf("search: %+v, %v", sr, err)
	}
}

func TestKnowledgeReIngestIsIncremental(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-version")
	head, a, b, c := bankParts("beta")
	v1 := bankJoin(head, a, b, c)
	r1 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/beta.md", Text: v1})
	ids1 := f.liveChunkIDs(ns, r1.ID)
	if r1.Decision != "add" || len(ids1) != 3 {
		t.Fatalf("v1 = %+v", r1)
	}

	// The same text again changes nothing.
	again := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/beta.md", Text: v1})
	if again.ID != r1.ID || again.Decision != "noop" || again.Retained != 0 || again.Removed != 0 || again.Version != 1 {
		t.Fatalf("same text again = %+v", again)
	}

	// One paragraph changes: a new version, one chunk re-embedded, the others keep their memory.
	b2 := kbPara("betaB2", 900)
	v2 := bankJoin(head, a, b2, c)
	r2 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/beta.md", Text: v2})
	if r2.ID != r1.ID || r2.Decision != "update" || r2.Version != 2 || r2.Retained != 1 || r2.Removed != 0 || !r2.Indexed {
		t.Fatalf("v2 = %+v", r2)
	}
	ids2 := f.liveChunkIDs(ns, r1.ID)
	if len(ids2) != 3 || ids2[0] != ids1[0] || ids2[2] != ids1[2] || ids2[1] == ids1[1] {
		t.Fatalf("memories after v2 = %v, before %v: only chunk 1 may change", ids2, ids1)
	}
	if f.valid(ids1[1]) {
		t.Fatal("the old chunk memory is still valid")
	}
	d := f.document(r1.ID, true)
	if d.Text != v2 || d.Version != 2 || !d.Indexed || d.ChunkList[1].Text != b2 {
		t.Fatalf("document after v2: version %d, indexed %v", d.Version, d.Indexed)
	}
	// The old paragraph is gone from recall; every citation names the current version.
	for _, r := range f.recallBank(ns, b, 8) {
		if r.Content == b {
			t.Fatal("the replaced text is still recalled")
		}
	}
	got := f.recallBank(ns, b2, 3)
	if len(got) == 0 || got[0].Citation == nil || got[0].Citation.Version != 2 || got[0].Citation.Chunk != 1 {
		t.Fatalf("citation after v2 = %+v", got)
	}

	// A derived memory goes stale when its chunk leaves the document.
	f.retain(MemoryInput{Namespace: ns, Content: "summary of the third part of the beta handbook", SourceKind: "manual",
		DerivedFrom: []string{ids2[2]}, DerivedVia: "summary"})
	v3 := bankJoin(head, a, b2)
	r3 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/beta.md", Text: v3})
	if r3.Decision != "update" || r3.Version != 3 || r3.Retained != 0 || r3.Removed != 1 || r3.Chunks != 2 {
		t.Fatalf("v3 = %+v", r3)
	}
	if f.valid(ids2[2]) || len(f.liveChunkIDs(ns, r1.ID)) != 2 {
		t.Fatal("the removed chunk is still in recall")
	}
	if n := f.count(`SELECT count(*) FROM memory_derivations WHERE namespace = $1 AND source_id = $2::uuid AND stale_at IS NOT NULL`, ns, ids2[2]); n != 1 {
		t.Fatalf("%d derivations marked stale by the removed chunk, want 1", n)
	}

	// New labels are a change but not a new version; the chunks and citations follow.
	r4 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/beta.md", Text: v3, Title: "Beta, second edition", URI: "https://docs.example.test/beta"})
	if r4.Decision != "update" || r4.Version != 3 || r4.Retained != 0 || r4.Title != "Beta, second edition" {
		t.Fatalf("relabel = %+v", r4)
	}
	got = f.recallBank(ns, b2, 3)
	if len(got) == 0 || got[0].Citation == nil || got[0].Citation.Title != "Beta, second edition" || got[0].Citation.URI != "https://docs.example.test/beta" {
		t.Fatalf("citation after relabel = %+v", got)
	}
	if title := f.kbString(`SELECT metadata->>'title' FROM memories WHERE id = $1::uuid`, f.liveChunkIDs(ns, r1.ID)[0]); title != "Beta, second edition" {
		t.Fatalf("chunk memory title = %q", title)
	}
}

func TestKnowledgeWithoutARefTheTextIsTheIdentity(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-noref")
	head, a, b, _ := bankParts("gamma")
	t1, t2 := bankJoin(head, a), bankJoin(head, b)
	r1 := f.ingest(DocumentInput{Namespace: ns, Text: t1})
	r2 := f.ingest(DocumentInput{Namespace: ns, Text: t1})
	r3 := f.ingest(DocumentInput{Namespace: ns, Text: t2})
	r4 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/gamma.md", Text: t1})
	if r1.Decision != "add" || r2.Decision != "noop" || r2.ID != r1.ID || r3.Decision != "add" || r3.ID == r1.ID ||
		r4.Decision != "add" || r4.ID == r1.ID {
		t.Fatalf("decisions/ids: %s %s(%s) %s %s", r1.Decision, r2.Decision, r2.ID, r3.Decision, r4.Decision)
	}
	page, err := f.svc.Store.ListDocuments(context.Background(), DocumentQuery{Namespace: ns})
	if err != nil || len(page.Documents) != 3 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	// Another brain with the same text is a different document.
	other := f.ingest(DocumentInput{Namespace: f.ns("kb-noref-other"), Text: t1})
	if other.Decision != "add" || other.ID == r1.ID {
		t.Fatalf("the same text in another brain: %+v", other)
	}
}

func TestKnowledgeIngestRepairsChunksMissingFromRecall(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-repair")
	head, a, b, c := bankParts("delta")
	text := bankJoin(head, a, b, c)
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/delta.md", Text: text})
	ids := f.liveChunkIDs(ns, res.ID)

	// The embedder was down, or someone forgot a chunk: recall no longer holds chunk 1.
	f.exec(`UPDATE memories SET invalid_at = now() WHERE id = $1::uuid`, ids[1])
	d := f.document(res.ID, false)
	if d.Indexed || !d.ChunkList[0].Indexed || d.ChunkList[1].Indexed || !d.ChunkList[2].Indexed {
		t.Fatalf("the document does not show the hole: indexed %v, chunks %+v", d.Indexed, d.ChunkList)
	}
	for _, r := range f.recallBank(ns, b, 5) {
		if r.Content == b {
			t.Fatal("a forgotten chunk is still recalled")
		}
	}

	// Ingesting the same text again writes what is missing, and only that.
	fixed := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/delta.md", Text: text})
	if fixed.Decision != "noop" || fixed.Retained != 1 || fixed.Removed != 0 || !fixed.Indexed || fixed.IndexError != "" || fixed.Version != 1 {
		t.Fatalf("repair = %+v", fixed)
	}
	ids2 := f.liveChunkIDs(ns, res.ID)
	if len(ids2) != 3 || ids2[0] != ids[0] || ids2[2] != ids[2] || ids2[1] == ids[1] {
		t.Fatalf("memories after the repair = %v, before %v", ids2, ids)
	}
	if got := f.recallBank(ns, b, 3); len(got) == 0 || got[0].Content != b || got[0].Citation == nil {
		t.Fatalf("the repaired chunk is not recalled with its citation: %+v", got)
	}

	// A duplicate memory for one chunk (two writers racing) is cleaned up the same way.
	f.exec(`INSERT INTO memories (namespace, owner_agent_id, visibility, network, memory_type, content, source_kind, source_ref,
		embedding, importance, tier, metadata, valid_at)
		SELECT namespace, owner_agent_id, visibility, network, memory_type, content, source_kind, source_ref,
		       embedding, importance, tier, metadata, now()
		  FROM memories WHERE id = $1::uuid`, ids2[0])
	db, _ := f.svc.Store.db(context.Background())
	if live, _ := f.svc.Store.liveChunks(context.Background(), db, ns, res.ID); len(live) != 4 {
		t.Fatalf("the test could not plant a duplicate chunk memory (%d live)", len(live))
	}
	cleaned := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/delta.md", Text: text})
	if cleaned.Removed != 1 || len(f.liveChunkIDs(ns, res.ID)) != 3 {
		t.Fatalf("duplicate chunk memory: removed %d", cleaned.Removed)
	}
}

func TestKnowledgeSecretsAreLiftedBeforeTheTextIsCut(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-secret")
	text := "# Ops runbook\n\nAdmin password: " + fakePass9182 + "\n\n" + kbPara("ops", 900)
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/ops.md", Text: text})
	if len(res.Redacted) == 0 {
		t.Fatalf("no secret was lifted out of the text: %+v", res)
	}
	d := f.document(res.ID, true)
	if strings.Contains(d.Text, fakePass9182) || !strings.Contains(d.Text, "[secret:") {
		t.Fatalf("the stored text still holds the secret: %.120q", d.Text)
	}
	for _, table := range []string{"memories", "knowledge_documents"} {
		col := map[string]string{"memories": "content", "knowledge_documents": "body"}[table]
		if n := f.count(`SELECT count(*) FROM `+table+` WHERE namespace = $1 AND position($2::text in `+col+`) > 0`, ns, fakePass9182); n != 0 {
			t.Fatalf("%s still holds the secret", table)
		}
	}
	// The offsets are into the text that was stored, so every citation still checks out.
	runes := []rune(d.Text)
	for i, ch := range d.ChunkList {
		if ch.Text != string(runes[ch.Start:ch.End]) || !ch.Indexed {
			t.Fatalf("chunk %d does not match the stored text", i)
		}
	}
	if v, err := f.svc.Store.RevealSecret(context.Background(), ns, res.Redacted[0]); err != nil || v != fakePass9182 {
		t.Fatalf("the vault does not hold the secret: %q, %v", v, err)
	}
	// Re-ingesting the original text (secret and all) is the same document again.
	if again := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/ops.md", Text: text}); again.Decision != "noop" {
		t.Fatalf("the same source text was not recognised: %+v", again)
	}
}

func TestKnowledgePrimaryNeedsBrainAdminRights(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-primary")
	ctx := context.Background()
	st := f.svc.Store
	head, a, b, _ := bankParts("epsilon")

	if _, err := st.IngestDocument(ctx, DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, a), Authority: "primary"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer created a primary document: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM knowledge_documents WHERE namespace = $1`, ns); n != 0 {
		t.Fatalf("the refused document left %d rows behind", n)
	}
	pri := f.ingest(DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, a), Authority: "official", PrimaryOK: true})
	if pri.Authority != AuthorityPrimary {
		t.Fatalf("authority = %s", pri.Authority)
	}
	// Anyone may re-send the same text (nothing changes), nobody but an admin may change it.
	if same := f.ingest(DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, a)}); same.Decision != "noop" || same.Authority != AuthorityPrimary {
		t.Fatalf("re-sending a primary document unchanged: %+v", same)
	}
	if _, err := st.IngestDocument(ctx, DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, b)}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer changed the text of a primary document: %v", err)
	}
	if _, err := st.IngestDocument(ctx, DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, a), Authority: "note"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer demoted a primary document: %v", err)
	}
	if _, err := st.IngestDocument(ctx, DocumentInput{Namespace: ns, Ref: "p", Text: bankJoin(head, a), Title: "Renamed"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer renamed a primary document: %v", err)
	}
	note, noteAuth := "Renamed", AuthorityNote
	if _, err := st.UpdateDocument(ctx, pri.ID, DocumentPatch{Title: &note}, false); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer patched a primary document: %v", err)
	}
	if _, err := st.DeleteDocument(ctx, pri.ID, false); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer deleted a primary document: %v", err)
	}
	if d := f.document(pri.ID, false); d.Title != "epsilon handbook" || d.Authority != AuthorityPrimary || d.DeletedAt != nil {
		t.Fatalf("a refused change went through: %+v", d)
	}

	// Promotion is reserved too; demotion by an admin is fine.
	sec := f.ingest(DocumentInput{Namespace: ns, Ref: "s", Text: bankJoin(head, b)})
	primary := AuthorityPrimary
	if _, err := st.UpdateDocument(ctx, sec.ID, DocumentPatch{Authority: &primary}, false); !errors.Is(err, ErrPermission) {
		t.Fatalf("a writer promoted a document: %v", err)
	}
	if d, err := st.UpdateDocument(ctx, sec.ID, DocumentPatch{Authority: &primary}, true); err != nil || d.Authority != AuthorityPrimary {
		t.Fatalf("an admin could not promote: %+v, %v", d, err)
	}
	if d, err := st.UpdateDocument(ctx, sec.ID, DocumentPatch{Authority: &noteAuth}, true); err != nil || d.Authority != AuthorityNote {
		t.Fatalf("an admin could not demote: %+v, %v", d, err)
	}
	if _, err := st.UpdateDocument(ctx, sec.ID, DocumentPatch{Authority: new(string)}, true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("an empty authority was accepted: %v", err)
	}
	if d, err := st.DeleteDocument(ctx, pri.ID, true); err != nil || d.DeletedAt == nil {
		t.Fatalf("an admin could not delete: %+v, %v", d, err)
	}
}

func TestKnowledgeRecallRanksByAuthority(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-rank")
	text := kbPara("policy", 700) // one chunk, identical in all three documents
	// Written in the order that would put them last-first without authority.
	note := f.ingest(DocumentInput{Namespace: ns, Ref: "c-note", Text: text, Authority: "note"})
	pri := f.ingest(DocumentInput{Namespace: ns, Ref: "b-primary", Text: text, Authority: "primary", PrimaryOK: true})
	sec := f.ingest(DocumentInput{Namespace: ns, Ref: "a-secondary", Text: text, Authority: "secondary"})

	ranked := func() []string {
		var out []string
		for _, r := range f.recallBank(ns, text, 5) {
			if r.Citation == nil {
				t.Fatalf("a chunk hit without a citation: %+v", r)
			}
			out = append(out, r.Citation.DocumentID)
		}
		return out
	}
	if got := ranked(); strings.Join(got, ",") != strings.Join([]string{pri.ID, sec.ID, note.ID}, ",") {
		t.Fatalf("order = %v, want primary, secondary, note", got)
	}
	// Demoting the primary document moves it down at once (no stale cache, no re-index).
	noteLevel := AuthorityNote
	if _, err := f.svc.Store.UpdateDocument(context.Background(), pri.ID, DocumentPatch{Authority: &noteLevel}, true); err != nil {
		t.Fatal(err)
	}
	if got := ranked(); len(got) != 3 || got[0] != sec.ID {
		t.Fatalf("order after the demotion = %v, want the secondary document first", got)
	}
	got := f.recallBank(ns, text, 5)
	if got[0].Citation.Authority != AuthoritySecondary || got[1].Citation.Authority != AuthorityNote {
		t.Fatalf("citations after the demotion: %s, %s", got[0].Citation.Authority, got[1].Citation.Authority)
	}
}

func TestKnowledgeAChunkCannotBeForgedOrEdited(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-forge")
	ctx := context.Background()
	st := f.svc.Store
	head, a, _, _ := bankParts("zeta")
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/zeta.md", Text: bankJoin(head, a), Authority: "primary", PrimaryOK: true})
	chunkID := f.liveChunkIDs(ns, res.ID)[0]
	chunk := f.document(res.ID, true).ChunkList[0]

	// The bank's source kind and ref space are reserved: a plain write cannot claim
	// them, and cannot overwrite a chunk through its ref.
	for _, in := range []MemoryInput{
		{Namespace: ns, Content: "forged", SourceKind: documentSourceKind},
		{Namespace: ns, Content: "forged", SourceKind: "manual", SourceRef: kbRef(res.ID, 0)},
		{Namespace: ns, Content: "forged", SourceKind: documentSourceKind, SourceRef: kbRef(res.ID, 0)},
	} {
		if _, err := st.Retain(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%+v: err = %v, want ErrInvalidInput", in, err)
		}
	}
	// A chunk's text changes only by ingesting the document again.
	if err := st.EditMemory(ctx, ns, chunkID, "edited", 0, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("EditMemory on a chunk: %v", err)
	}
	if err := st.EditMemory(ctx, ns, chunkID, "", 0, map[string]any{"documentId": "x"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("EditMemory of a chunk's metadata: %v", err)
	}

	// A memory that merely claims to be a chunk gets no citation: the text must hash to
	// the chunk's recorded sha256, in the same brain, of a live document.
	db, _ := st.db(ctx)
	claim := func(key, claimNS, ref, content string) bool {
		_, ok := st.verifyChunks(ctx, db, []chunkClaim{{Key: key, NS: claimNS, Ref: ref, Content: content}})[key]
		return ok
	}
	if !claim("k", ns, kbRef(res.ID, 0), chunk.Text) {
		t.Fatal("the genuine chunk was not verified")
	}
	if claim("k", ns, kbRef(res.ID, 0), chunk.Text+" (edited)") {
		t.Fatal("a chunk with other text was verified")
	}
	if claim("k", ns, kbRef(res.ID, 0), " "+chunk.Text) {
		t.Fatal("a chunk with a space added was verified")
	}
	if claim("k", f.ns("kb-forge-elsewhere"), kbRef(res.ID, 0), chunk.Text) {
		t.Fatal("a chunk was verified in another brain")
	}
	if claim("k", ns, kbRef(res.ID, 5), chunk.Text) || claim("k", ns, kbRef(res.ID, 1), chunk.Text) {
		t.Fatal("a chunk number the document does not have was verified")
	}
	if claim("k", ns, "kbdoc:00000000-0000-4000-8000-000000000000#0", chunk.Text) || claim("k", ns, "note:"+res.ID+"#0", chunk.Text) {
		t.Fatal("an unknown document or a different ref space was verified")
	}
	if _, err := st.DeleteDocument(ctx, res.ID, true); err != nil {
		t.Fatal(err)
	}
	if claim("k", ns, kbRef(res.ID, 0), chunk.Text) {
		t.Fatal("a chunk of a deleted document was verified")
	}
}

func TestKnowledgeAPlainWriteNeverSupersedesAChunk(t *testing.T) {
	f := conflictFix(t, 0.3, &fakeJudge{verdict: contradicts}) // sim ≈ 0.92: a plain write would be an UPDATE
	ns := f.ns("kb-nosupersede")
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/train.md", Text: "the release train leaves on friday", Authority: "primary", PrimaryOK: true})
	chunkID := f.liveChunkIDs(ns, res.ID)[0]

	neu := f.retain(MemoryInput{Namespace: ns, Content: "the release train leaves on tuesday", SourceKind: "manual"})
	if neu.Decision != "add" || neu.SupersededID != "" || !f.valid(chunkID) || !f.valid(neu.ID) {
		t.Fatalf("a plain write touched the chunk: %+v (chunk valid: %v)", neu, f.valid(chunkID))
	}
	if len(neu.Conflicts) != 1 || neu.Conflicts[0].Status != ConflictOpen || neu.Conflicts[0].With != chunkID || neu.Conflicts[0].Preferred != chunkID {
		t.Fatalf("conflicts = %+v, want one open conflict that prefers the primary document", neu.Conflicts)
	}
	// An explicit retraction ("no longer") is kept beside a chunk as well (a brain of its own,
	// so the first write above is not what the retraction is compared with).
	ns2 := f.ns("kb-noretract")
	res2 := f.ingest(DocumentInput{Namespace: ns2, Ref: "kb/train.md", Text: "the release train leaves on friday"})
	chunk2 := f.liveChunkIDs(ns2, res2.ID)[0]
	neg := f.retain(MemoryInput{Namespace: ns2, Content: "the release train correction: it no longer leaves on friday", SourceKind: "manual"})
	if neg.Decision == "invalidate" || neg.Decision == "update" || !f.valid(chunk2) || !f.valid(neg.ID) {
		t.Fatalf("a retraction removed the chunk: %+v (chunk valid: %v)", neg, f.valid(chunk2))
	}
	// Only ingesting the document again changes the chunk.
	r2 := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/train.md", Text: "the release train leaves on tuesday", PrimaryOK: true})
	if r2.Decision != "update" || r2.Retained != 1 || f.valid(chunkID) {
		t.Fatalf("re-ingest = %+v, old chunk valid: %v", r2, f.valid(chunkID))
	}
}

func TestKnowledgeConflictsPreferTheHigherAuthority(t *testing.T) {
	f := conflictFix(t, 0.6, &fakeJudge{verdict: contradicts}) // sim ≈ 0.74: judged, kept as an ADD
	ns := f.ns("kb-conflict")
	ctx := context.Background()
	old := f.retain(MemoryInput{Namespace: ns, Content: "the deploy window is friday 18:00 utc", SourceKind: "manual"})
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/deploy.md", Text: "the deploy window is monday 09:00 utc",
		Authority: "primary", PrimaryOK: true})
	chunkID := f.liveChunkIDs(ns, res.ID)[0]
	if len(res.Conflicts) != 1 {
		t.Fatalf("ingest raised %d conflicts, want 1: %+v", len(res.Conflicts), res.Conflicts)
	}
	cf := res.Conflicts[0]
	if cf.Status != ConflictOpen || cf.With != old.ID || cf.Preferred != chunkID {
		t.Fatalf("conflict = %+v, want open, with the manual memory, preferring the primary chunk", cf)
	}
	if !f.valid(old.ID) || !f.valid(chunkID) {
		t.Fatal("both facts must stay valid while the conflict is open")
	}
	preferred := func() string {
		return f.kbString(`SELECT preferred_id::text FROM memory_conflicts WHERE id = $1::uuid`, cf.ID)
	}
	if preferred() != chunkID {
		t.Fatalf("stored preference = %s", preferred())
	}

	// Demoting the document re-decides the OPEN conflict: at note level the hand-written memory wins again.
	noteLevel, primary := AuthorityNote, AuthorityPrimary
	if _, err := f.svc.Store.UpdateDocument(ctx, res.ID, DocumentPatch{Authority: &noteLevel}, true); err != nil {
		t.Fatal(err)
	}
	if preferred() != old.ID {
		t.Fatalf("after the demotion the preference is %s, want the manual memory %s", preferred(), old.ID)
	}
	if _, err := f.svc.Store.UpdateDocument(ctx, res.ID, DocumentPatch{Authority: &primary}, true); err != nil {
		t.Fatal(err)
	}
	if preferred() != chunkID {
		t.Fatalf("after the promotion the preference is %s, want the chunk", preferred())
	}

	// Recall shows the conflict on both sides and ranks the preferred one first.
	got := f.recallBank(ns, "the deploy window is monday 09:00 utc", 5)
	pos := map[string]int{}
	for i, r := range got {
		pos[r.ID] = i
		if len(r.Conflicts) != 1 {
			t.Fatalf("result %s carries %d conflicts", r.ID, len(r.Conflicts))
		}
	}
	if len(pos) != 2 || pos[chunkID] > pos[old.ID] {
		t.Fatalf("recall order = %v, want the primary chunk first", pos)
	}
}

func TestKnowledgeDeleteLeavesATombstone(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-delete")
	ctx := context.Background()
	head, a, b, _ := bankParts("eta")
	text := bankJoin(head, a, b)
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/eta.md", Text: text})
	ids := f.liveChunkIDs(ns, res.ID)

	d, err := f.svc.Store.DeleteDocument(ctx, res.ID, false)
	if err != nil || d.DeletedAt == nil {
		t.Fatalf("delete = %+v, %v", d, err)
	}
	for i, id := range ids {
		if f.valid(id) {
			t.Fatalf("chunk %d is still in recall", i)
		}
	}
	for _, r := range f.recallBank(ns, a, 5) {
		if r.SourceKind == documentSourceKind {
			t.Fatalf("a chunk of a deleted document is recalled: %+v", r)
		}
	}
	// The text stays in the row; nothing is hard-deleted.
	if got := f.document(res.ID, true); got.Text != text || got.DeletedAt == nil {
		t.Fatalf("tombstone = %+v", got)
	}
	if _, err := f.svc.Store.DeleteDocument(ctx, res.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}
	title := "x"
	if _, err := f.svc.Store.UpdateDocument(ctx, res.ID, DocumentPatch{Title: &title}, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("patching a tombstone: %v", err)
	}
	if page, _ := f.svc.Store.ListDocuments(ctx, DocumentQuery{Namespace: ns}); len(page.Documents) != 0 {
		t.Fatalf("the list shows a deleted document: %+v", page.Documents)
	}
	// The ref is free again: the same ref is a new document.
	again := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/eta.md", Text: text})
	if again.Decision != "add" || again.ID == res.ID || again.Version != 1 || again.Retained != 2 || len(f.liveChunkIDs(ns, again.ID)) != 2 {
		t.Fatalf("re-ingest after the delete = %+v", again)
	}
	// Deleting the brain takes the documents with it.
	if _, err := f.svc.Store.DeleteBrain(ctx, ns); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM knowledge_documents WHERE namespace = $1`, ns); n != 0 {
		t.Fatalf("%d documents survive their brain", n)
	}
}

func TestKnowledgeConcurrentIngestsOfOneRefMakeOneDocument(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-race")
	head, a, b, c := bankParts("theta")
	text := bankJoin(head, a, b, c)
	const n = 6
	res := make([]*DocumentResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i], errs[i] = f.svc.Store.IngestDocument(context.Background(), DocumentInput{Namespace: ns, Ref: "kb/theta.md", Text: text})
		}(i)
	}
	wg.Wait()
	adds := 0
	for i := range res {
		if errs[i] != nil {
			t.Fatalf("ingest %d: %v", i, errs[i])
		}
		if res[i].ID != res[0].ID {
			t.Fatalf("two documents for one ref: %s and %s", res[0].ID, res[i].ID)
		}
		if res[i].Decision == "add" {
			adds++
		}
	}
	if adds != 1 {
		t.Fatalf("%d of %d ingests created the document, want exactly 1", adds, n)
	}
	if rows := f.count(`SELECT count(*) FROM knowledge_documents WHERE namespace = $1`, ns); rows != 1 {
		t.Fatalf("%d document rows", rows)
	}
	if len(f.liveChunkIDs(ns, res[0].ID)) != 3 {
		t.Fatal("the racing ingests left a wrong set of chunk memories")
	}
	if d := f.document(res[0].ID, false); !d.Indexed || d.Version != 1 {
		t.Fatalf("document after the race: version %d, indexed %v", d.Version, d.Indexed)
	}
}

func TestKnowledgeChunksAreNotAdoptedIntoNotes(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-adopt")
	head, a, b, _ := bankParts("iota")
	res := f.ingest(DocumentInput{Namespace: ns, Ref: "kb/iota.md", Text: bankJoin(head, a, b)})
	got, err := f.svc.Store.AdoptDocuments(context.Background(), ns, true)
	if err != nil || got.Memories != 0 {
		t.Fatalf("adoption touched the bank: %+v, %v", got, err)
	}
	if n := f.count(`SELECT count(*) FROM notes WHERE namespace = $1`, ns); n != 0 {
		t.Fatalf("%d notes made from a document's chunks", n)
	}
	if ids := f.liveChunkIDs(ns, res.ID); len(ids) != 2 {
		t.Fatalf("%d chunk memories after adoption", len(ids))
	}
	db, _ := f.svc.Store.db(context.Background())
	names, err := UnadoptedNamespaces(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n == ns {
			t.Fatal("a brain that only holds bank documents is listed as needing adoption")
		}
	}
}

func TestKnowledgeREST(t *testing.T) {
	f := newFix(t)
	ns := f.ns("kb-rest")
	f.exec(`INSERT INTO brain_members (namespace, user_id, role) VALUES ($1,'u-alice','owner'), ($1,'u-bob','editor')`, ns)
	head, a, b, c := bankParts("rest")
	text := bankJoin(head, a, b, c)
	policy := bankJoin("# REST policy", kbPara("policy", 600))

	post := func(user string, body map[string]any) map[string]any {
		t.Helper()
		body["namespace"] = ns
		rec := f.do(req{method: "POST", path: "/api/brain/documents", user: user, body: body})
		out := decodeMap(t, rec)
		out["_code"] = float64(rec.Code)
		return out
	}
	code := func(m map[string]any) int { return int(m["_code"].(float64)) }
	errCode := func(m map[string]any) string {
		e, _ := m["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}

	// An editor adds a secondary document.
	doc := post("u-bob", map[string]any{"text": text, "ref": "kb/rest.md", "title": "REST handbook"})
	id, _ := doc["id"].(string)
	if code(doc) != http.StatusCreated || id == "" || doc["decision"] != "add" || doc["authority"] != "secondary" ||
		doc["version"] != float64(1) || doc["retainedChunks"] != float64(3) || doc["indexed"] != true {
		t.Fatalf("ingest = %v", doc)
	}
	if same := post("u-bob", map[string]any{"text": text, "ref": "kb/rest.md"}); code(same) != http.StatusOK || same["decision"] != "noop" || same["id"] != id {
		t.Fatalf("the same text again = %v", same)
	}

	// Only a brain owner (or an admin) may create a primary document.
	if refused := post("u-bob", map[string]any{"text": policy, "ref": "kb/policy.md", "authority": "primary"}); code(refused) != http.StatusForbidden || errCode(refused) != "permission_denied" {
		t.Fatalf("an editor created a primary document: %v", refused)
	}
	pol := post("u-alice", map[string]any{"text": policy, "ref": "kb/policy.md", "authority": "official"})
	polID, _ := pol["id"].(string)
	if code(pol) != http.StatusCreated || pol["authority"] != "primary" || polID == "" {
		t.Fatalf("the owner could not create a primary document: %v", pol)
	}

	// Who may write, and bad input.
	if r := post("u-carol", map[string]any{"text": text, "ref": "x"}); code(r) != http.StatusForbidden {
		t.Fatalf("a stranger ingested: %v", r)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/documents", body: map[string]any{"namespace": ns, "text": "x"}}); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("an anonymous ingest: %d", rec.Code)
	}
	for name, body := range map[string]map[string]any{
		"no text":       {"text": ""},
		"bad authority": {"text": "x", "authority": "emperor"},
		"too long":      {"text": strings.Repeat("a", docMaxBytes+1)},
		"bad meta":      {"text": "x", "metadata": map[string]any{"k": strings.Repeat("v", docMaxMeta)}},
	} {
		if r := post("u-bob", body); code(r) != http.StatusBadRequest || errCode(r) != "invalid_argument" {
			t.Fatalf("%s: %v", name, r)
		}
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/documents", user: "u-bob", body: map[string]any{"text": "x"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("no namespace: %d", rec.Code)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/documents", user: "u-bob", body: "{not json"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", rec.Code)
	}

	// List: newest change first, filters, paging, no text, members only.
	list := func(user, query string) (int, []any, string) {
		rec := f.do(req{method: "GET", path: "/api/brain/documents?namespace=" + ns + query, user: user})
		m := decodeMap(t, rec)
		docs, _ := m["documents"].([]any)
		next, _ := m["nextCursor"].(string)
		return rec.Code, docs, next
	}
	if code, docs, _ := list("u-bob", ""); code != 200 || len(docs) != 2 || docs[0].(map[string]any)["id"] != polID || docs[0].(map[string]any)["text"] != nil {
		t.Fatalf("list = %d %v", code, docs)
	}
	if _, docs, _ := list("u-bob", "&authority=primary"); len(docs) != 1 || docs[0].(map[string]any)["id"] != polID {
		t.Fatalf("authority filter = %v", docs)
	}
	if _, docs, _ := list("u-bob", "&q=handbook"); len(docs) != 1 || docs[0].(map[string]any)["id"] != id {
		t.Fatalf("title filter = %v", docs)
	}
	if code, docs, _ := list("u-bob", "&authority=bogus"); code != http.StatusBadRequest || docs != nil {
		t.Fatalf("a bad authority filter: %d", code)
	}
	_, page1, next := list("u-bob", "&limit=1")
	if len(page1) != 1 || next == "" {
		t.Fatalf("first page = %v, next %q", page1, next)
	}
	if _, page2, next2 := list("u-bob", "&limit=1&cursor="+url.QueryEscape(next)); len(page2) != 1 || next2 != "" || page2[0].(map[string]any)["id"] != id {
		t.Fatalf("second page = %v, next %q", page2, next2)
	}
	if code, _, _ := list("u-carol", ""); code != http.StatusForbidden {
		t.Fatalf("a stranger listed: %d", code)
	}

	// Get: the chunk table always, the text on request, hidden from strangers.
	get := func(user, path string) (int, map[string]any) {
		rec := f.do(req{method: "GET", path: path, user: user})
		return rec.Code, decodeMap(t, rec)
	}
	if code, m := get("u-bob", "/api/brain/documents/"+id); code != 200 || m["text"] != nil || len(m["chunkList"].([]any)) != 3 || m["indexed"] != true {
		t.Fatalf("get = %d %v", code, m)
	}
	if code, m := get("u-bob", "/api/brain/documents/"+id+"?text=1"); code != 200 || m["text"] != text ||
		m["chunkList"].([]any)[1].(map[string]any)["text"] != b {
		t.Fatalf("get with text = %d", code)
	}
	if code, _ := get("u-carol", "/api/brain/documents/"+id); code != http.StatusNotFound {
		t.Fatalf("a stranger saw that the document exists: %d", code)
	}
	if code, _ := get("u-bob", "/api/brain/documents/not-a-uuid"); code != http.StatusNotFound {
		t.Fatalf("a bad id: %d", code)
	}

	// Recall over HTTP carries the citation.
	rec := f.do(req{method: "POST", path: "/api/brain/recall", user: "u-bob",
		body: map[string]any{"namespace": ns, "query": b, "expandEntity": false}})
	var out struct{ Results []Recalled }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) == 0 || out.Results[0].Citation == nil ||
		out.Results[0].Citation.DocumentID != id || out.Results[0].Citation.Chunk != 1 || out.Results[0].Citation.Quote != b {
		t.Fatalf("recall = %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"citation":{"documentId":"`+id+`"`) {
		t.Fatalf("the citation is not in the JSON: %s", rec.Body)
	}

	// Patch: labels, authority and metadata, never the text.
	patch := func(user, docID string, body any) (int, map[string]any) {
		rec := f.do(req{method: "PATCH", path: "/api/brain/documents/" + docID, user: user, body: body})
		return rec.Code, decodeMap(t, rec)
	}
	if code, m := patch("u-bob", id, map[string]any{"title": "Handbook v2", "metadata": map[string]any{"team": "ops"}}); code != 200 || m["title"] != "Handbook v2" ||
		m["metadata"].(map[string]any)["team"] != "ops" || m["version"] != float64(1) {
		t.Fatalf("patch = %d %v", code, m)
	}
	if code, _ := patch("u-bob", id, map[string]any{"authority": "primary"}); code != http.StatusForbidden {
		t.Fatalf("an editor promoted a document: %d", code)
	}
	if code, _ := patch("u-bob", id, map[string]any{"authority": "bogus"}); code != http.StatusBadRequest {
		t.Fatalf("a bad authority: %d", code)
	}
	if code, _ := patch("u-bob", id, map[string]any{"title": "  "}); code != http.StatusBadRequest {
		t.Fatalf("a blank title: %d", code)
	}
	if code, _ := patch("u-bob", polID, map[string]any{"title": "Mine now"}); code != http.StatusForbidden {
		t.Fatalf("an editor changed a primary document: %d", code)
	}
	if code, _ := patch("u-carol", id, map[string]any{"title": "x"}); code != http.StatusNotFound {
		t.Fatalf("a stranger patched: %d", code)
	}
	got := f.recallBank(ns, b, 3)
	if len(got) == 0 || got[0].Citation == nil || got[0].Citation.Title != "Handbook v2" {
		t.Fatalf("the new title is not in the citation: %+v", got)
	}

	// Delete: an editor may delete a secondary document, not a primary one.
	del := func(user, docID string) (int, map[string]any) {
		rec := f.do(req{method: "DELETE", path: "/api/brain/documents/" + docID, user: user})
		return rec.Code, decodeMap(t, rec)
	}
	if code, _ := del("u-bob", polID); code != http.StatusForbidden {
		t.Fatalf("an editor deleted a primary document: %d", code)
	}
	if code, _ := del("u-carol", id); code != http.StatusNotFound {
		t.Fatalf("a stranger deleted: %d", code)
	}
	if code, m := del("u-bob", id); code != 200 || m["deletedAt"] == nil {
		t.Fatalf("delete = %d %v", code, m)
	}
	if code, _ := del("u-bob", id); code != http.StatusNotFound {
		t.Fatalf("deleting twice: %d", code)
	}
	if code, m := get("u-bob", "/api/brain/documents/"+id); code != 200 || m["deletedAt"] == nil {
		t.Fatalf("the tombstone is not readable by a member: %d %v", code, m)
	}
	if code, m := del("u-alice", polID); code != 200 || m["deletedAt"] == nil {
		t.Fatalf("the owner could not delete the primary document: %d %v", code, m)
	}
	if _, docs, _ := list("u-bob", ""); len(docs) != 0 {
		t.Fatalf("the list still shows %d documents", len(docs))
	}
	// A plain write over HTTP cannot claim the bank's source kind either.
	if rec := f.do(req{method: "POST", path: "/api/brain/retain", user: "u-bob",
		body: map[string]any{"namespace": ns, "content": "forged", "sourceKind": documentSourceKind}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("retain with the reserved source kind: %d %s", rec.Code, rec.Body)
	}
}
