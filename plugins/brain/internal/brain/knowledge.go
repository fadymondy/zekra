package brain

/*
Knowledge banks: source documents kept verbatim, cited on recall, ranked by authority.

The idea comes from Hindsight (https://github.com/hindsightai/hindsight, MIT): a bank
keeps the documents it learned from, and an answer can point back at the exact text.
Nothing is copied from it; see docs/knowledge-banks.md.

A bank document is a source text in a brain. Ingesting one:

  - keeps the text VERBATIM in knowledge_documents.body (the one transformation is the
    secret redaction every write already gets, and the names are listed in `redacted`);
  - cuts it into chunks that are exact substrings (splitVerbatim: markdown headings,
    then paragraphs, then sentences, up to docChunkMax characters; the same policy as
    note chunking, but with offsets, no title prefix and no newline rewriting), and
    retains each chunk through the ordinary write pipeline as a memory
    (source_kind='knowledge_document', source_ref='kbdoc:<id>#<n>'), so recall, BM25, the
    L1 cache, derivations and conflicts work on chunks unchanged;
  - re-ingesting the same ref is a new version, and every ingest reconciles the index
    with the text: a chunk whose live memory already holds exactly its text keeps it,
    only new or changed chunks are re-embedded, chunks that no longer exist are
    invalidated (which marks whatever was derived from them stale, derivations.go),
    and chunks that are missing from recall (the embedder was down, someone forgot
    one) are written again. The decision vocabulary is the write-decision's:
    add | update | noop.

Recall: a hit that is a chunk carries a Citation (document id, title, chunk index,
character offsets, the exact quote). The citation is derived from the document row
and VERIFIED against the recalled text (the chunk's sha256 must match), so a memory
that merely claims to be a chunk gets neither a citation nor authority.

Authority: primary (official) > secondary > note. It decides three things:
  - ranking: a hit from a higher-authority document is nudged up (authorityBonus,
    BRAIN_AUTHORITY_BOOST scales it, 0 leaves only the tie-break), and equal scores
    are broken by authority. Memories that are not bank chunks rank as before;
  - conflicts: when two memories disagree, the side from the higher-authority
    document is the preferred one (preferredOf), and a plain write can never
    supersede or retract a bank chunk (it is kept as a separate memory and a
    conflict is recorded);
  - who may set it: `primary` needs brain-admin rights (knowledge_handlers.go).
*/

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// documentSourceKind marks a memory as a chunk of a bank document.
	documentSourceKind = "knowledge_document"
	documentRefPrefix  = "kbdoc:"

	docMaxBytes = 1 << 20 // 1 MiB of text per document, like a note
	docMaxTitle = 300
	docMaxRef   = 512
	docMaxURI   = 2048
	docMaxMeta  = 16 << 10
	// docChunkMax is the most characters in one chunk (the note chunk size), and
	// docChunkMin the size a chunk must reach before a heading may start a new one,
	// so a heading directly followed by a heading does not become a chunk of its own.
	docChunkMax = noteChunkMax
	docChunkMin = 200
	// docConflictScanMax bounds how many chunks of one ingest are checked against the
	// rest of the brain for contradictions (each check is a vector search + a judge).
	docConflictScanMax = 40
)

// Authority levels, strongest first.
const (
	AuthorityPrimary   = "primary"
	AuthoritySecondary = "secondary"
	AuthorityNote      = "note"
)

// normAuthority maps the accepted spellings onto a level; "" is the default
// (secondary) and "official" is primary.
func normAuthority(a string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "primary", "official":
		return AuthorityPrimary, true
	case "", "secondary":
		return AuthoritySecondary, true
	case "note":
		return AuthorityNote, true
	}
	return "", false
}

// authorityRank orders the levels; a memory that is not a bank chunk ranks 0, the
// same as a note-level document.
func authorityRank(a string) int {
	switch a {
	case AuthorityPrimary:
		return 2
	case AuthoritySecondary:
		return 1
	}
	return 0
}

func authorityName(rank int) string {
	switch rank {
	case 2:
		return AuthorityPrimary
	case 1:
		return AuthoritySecondary
	}
	return AuthorityNote
}

// authorityBonus is the fraction a hit's score is raised by (before
// BRAIN_AUTHORITY_BOOST scales it). Reciprocal-rank-fusion scores of neighbouring
// ranks differ by a few percent, so +10% lifts an official source a few places
// above equally relevant text, never above something clearly more relevant.
func authorityBonus(a string) float64 {
	switch a {
	case AuthorityPrimary:
		return 0.10
	case AuthoritySecondary:
		return 0.05
	}
	return 0
}

// authorityWeight is BRAIN_AUTHORITY_BOOST: a multiplier on authorityBonus
// (default 1; 0 turns the nudge off and leaves only the tie-break).
func authorityWeight() float64 {
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv("BRAIN_AUTHORITY_BOOST")), 64); err == nil && v >= 0 && v <= 10 {
		return v
	}
	return 1
}

// boostScore raises a score by `bonus`; a negative score (a raw reranker logit) is
// made less negative, so a boost never lowers a hit.
func boostScore(score, bonus float64) float64 {
	if bonus <= 0 {
		return score
	}
	if score >= 0 {
		return score * (1 + bonus)
	}
	return score / (1 + bonus)
}

// --- verbatim chunking (pure) -------------------------------------------------------

// docSpan is one chunk: the runes [Start, End) of the document.
type docSpan struct{ Start, End int }

// isHeadingLine is headingRE for one line: 1-6 '#', a space or tab, then text.
func isHeadingLine(line []rune) bool {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i == 0 || i > 6 || i >= len(line) || (line[i] != ' ' && line[i] != '\t') {
		return false
	}
	for ; i < len(line); i++ {
		if !unicode.IsSpace(line[i]) {
			return true
		}
	}
	return false
}

// splitVerbatim cuts text into chunks of at most max characters (runes). Every
// span is trimmed of surrounding whitespace, the spans are in order and do not
// overlap, runes[Start:End] is the chunk EXACTLY as written, and everything between
// two spans is whitespace: no character of the text is dropped or rewritten.
//
// Blocks are paragraphs (runs of lines without a blank line) and headings (a
// heading line always starts a block). Blocks are packed into chunks up to max; a
// heading starts a new chunk once the current one has docChunkMin characters; a
// block longer than max is cut at a line break, a sentence end or a space, in that
// order of preference, and only as a last resort in the middle of a word.
func splitVerbatim(text string, max int) []docSpan {
	if max < 64 {
		max = 64
	}
	r := []rune(text)
	n := len(r)
	type block struct {
		start, end int
		heading    bool
	}
	var blocks []block
	open := false
	for i := 0; i < n; {
		j := i
		for j < n && r[j] != '\n' {
			j++
		}
		s, e := i, j
		for s < e && unicode.IsSpace(r[s]) {
			s++
		}
		for e > s && unicode.IsSpace(r[e-1]) {
			e--
		}
		switch {
		case s == e: // a blank line ends the paragraph
			open = false
		case isHeadingLine(r[i:j]):
			blocks = append(blocks, block{s, e, true})
			open = true
		case !open:
			blocks = append(blocks, block{s, e, false})
			open = true
		default:
			blocks[len(blocks)-1].end = e
		}
		i = j + 1
	}

	var spans []docSpan
	cur, have := docSpan{}, false
	flush := func() {
		if have {
			spans = append(spans, cur)
			have = false
		}
	}
	for _, b := range blocks {
		if b.end-b.start > max {
			flush()
			spans = append(spans, splitLong(r, b.start, b.end, max)...)
			continue
		}
		if have && b.end-cur.Start <= max && !(b.heading && cur.End-cur.Start >= docChunkMin) {
			cur.End = b.end
			continue
		}
		flush()
		cur, have = docSpan{b.start, b.end}, true
	}
	flush()
	return spans
}

// splitLong cuts r[start:end] (longer than max) into pieces of at most max runes.
func splitLong(r []rune, start, end, max int) []docSpan {
	var out []docSpan
	pos := start
	for pos < end {
		if end-pos <= max {
			out = append(out, docSpan{pos, end})
			break
		}
		cut := breakPoint(r, pos, pos+max)
		e := cut
		for e > pos && unicode.IsSpace(r[e-1]) {
			e--
		}
		if e > pos {
			out = append(out, docSpan{pos, e})
		}
		pos = cut
		for pos < end && unicode.IsSpace(r[pos]) {
			pos++
		}
	}
	return out
}

// breakPoint picks where to cut r[pos:hard]: the last line break, else the last
// sentence end, else the last space of the window's second half, else hard.
func breakPoint(r []rune, pos, hard int) int {
	mid := pos + (hard-pos)/2
	for k := hard - 1; k > mid; k-- {
		if r[k] == '\n' {
			return k + 1
		}
	}
	for k := hard - 1; k > mid; k-- {
		switch r[k] {
		case '.', '!', '?', '؟', '。', '؛', ';':
			if k+1 >= len(r) || unicode.IsSpace(r[k+1]) {
				return k + 1
			}
		}
	}
	for k := hard - 1; k > mid; k-- {
		if unicode.IsSpace(r[k]) {
			return k + 1
		}
	}
	return hard
}

// docChunkRec is one chunk of the current text as stored in knowledge_documents.chunks.
type docChunkRec struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	SHA256 string `json:"sha256"`
}

// planDocument cuts text and returns, per chunk, its span, exact text and hash.
func planDocument(text string) (spans []docSpan, texts, hashes []string) {
	r := []rune(text)
	spans = splitVerbatim(text, docChunkMax)
	texts = make([]string, len(spans))
	hashes = make([]string, len(spans))
	for i, sp := range spans {
		texts[i] = string(r[sp.Start:sp.End])
		hashes[i] = chunkHash(texts[i])
	}
	return spans, texts, hashes
}

func kbRef(id string, n int) string { return documentRefPrefix + id + "#" + strconv.Itoa(n) }

// parseKBRef reads 'kbdoc:<document id>#<chunk>'.
func parseKBRef(ref string) (docID string, chunk int, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(ref), documentRefPrefix)
	if !found {
		return "", 0, false
	}
	id, num, found := strings.Cut(rest, "#")
	if !found || !uuidRE.MatchString(id) {
		return "", 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return "", 0, false
	}
	return strings.ToLower(id), n, true
}

// --- types --------------------------------------------------------------------------

// KnowledgeDocument is a bank document as the REST surface shows it. Text and
// ChunkList are only set by GetDocument.
type KnowledgeDocument struct {
	ID         string          `json:"id"`
	Namespace  string          `json:"namespace"`
	Ref        string          `json:"ref,omitempty"`
	Title      string          `json:"title"`
	URI        string          `json:"uri,omitempty"`
	Authority  string          `json:"authority"`
	Version    int             `json:"version"`
	Chunks     int             `json:"chunks"`
	Length     int             `json:"length"` // characters (Unicode code points)
	SHA256     string          `json:"sha256"`
	Indexed    bool            `json:"indexed"` // every chunk of this version is in recall
	IndexError string          `json:"indexError,omitempty"`
	Redacted   []string        `json:"redacted,omitempty"` // vault names of secrets lifted out of the text
	Metadata   map[string]any  `json:"metadata,omitempty"`
	CreatedBy  string          `json:"createdBy,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	DeletedAt  *time.Time      `json:"deletedAt,omitempty"`
	Text       string          `json:"text,omitempty"`
	ChunkList  []DocumentChunk `json:"chunkList,omitempty"`
}

// DocumentChunk is one chunk of the current text.
type DocumentChunk struct {
	Index   int    `json:"index"`
	Start   int    `json:"start"`
	End     int    `json:"end"` // exclusive; characters, not bytes
	SHA256  string `json:"sha256"`
	Indexed bool   `json:"indexed"` // a live memory holds exactly this text
	Text    string `json:"text,omitempty"`
}

// Citation is where a recalled chunk came from. Start/End are character (code
// point) offsets into the document's text, End exclusive, and Quote is exactly
// text[Start:End].
type Citation struct {
	DocumentID string `json:"documentId"`
	Title      string `json:"title"`
	URI        string `json:"uri,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Authority  string `json:"authority"`
	Version    int    `json:"version"`
	Chunk      int    `json:"chunk"`
	Chunks     int    `json:"chunks"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Quote      string `json:"quote"`
}

// DocumentInput is one ingest.
type DocumentInput struct {
	Namespace string
	Ref       string // the caller's stable key; "" = the text itself is the identity
	Title     string
	URI       string
	Text      string
	Authority string // "" = keep (a known document) / secondary (a new one)
	Metadata  map[string]any
	ValidAt   *time.Time // event time of the chunk memories (a backfill)
	By        string     // agent id
	// PrimaryOK: the caller may create, change or demote a primary document (brain
	// admin / owner). Everyone with write access may ingest the other levels.
	PrimaryOK bool
}

// DocumentResult is what an ingest did.
type DocumentResult struct {
	KnowledgeDocument
	Decision  string        `json:"decision"`                // add | update | noop
	Retained  int           `json:"retainedChunks"`          // chunk memories written (new, changed or repaired)
	Removed   int           `json:"removedChunks,omitempty"` // chunk memories of an older text that no longer exist
	Conflicts []ConflictRef `json:"conflicts,omitempty"`     // contradictions the new chunks raised
}

// DocumentPatch changes a document's labels without touching its text.
type DocumentPatch struct {
	Title     *string
	URI       *string
	Authority *string
	Metadata  map[string]any // nil = unchanged
}

func (in *DocumentInput) validate() error {
	in.Namespace = strings.TrimSpace(in.Namespace)
	if in.Namespace == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidInput)
	}
	in.Ref, in.Title, in.URI = strings.TrimSpace(in.Ref), strings.TrimSpace(in.Title), strings.TrimSpace(in.URI)
	for _, f := range [...]struct{ name, v string }{{"namespace", in.Namespace}, {"ref", in.Ref}, {"title", in.Title}, {"uri", in.URI}} {
		if badLabel(f.v) {
			return labelErr(f.name)
		}
	}
	if len(in.Ref) > docMaxRef {
		return fmt.Errorf("%w: ref is longer than %d bytes", ErrInvalidInput, docMaxRef)
	}
	if utf8.RuneCountInString(in.Title) > docMaxTitle {
		return fmt.Errorf("%w: title is longer than %d characters", ErrInvalidInput, docMaxTitle)
	}
	if len(in.URI) > docMaxURI {
		return fmt.Errorf("%w: uri is longer than %d bytes", ErrInvalidInput, docMaxURI)
	}
	if strings.TrimSpace(in.Text) == "" {
		return fmt.Errorf("%w: text is required", ErrInvalidInput)
	}
	if len(in.Text) > docMaxBytes {
		return fmt.Errorf("%w: text is larger than 1 MiB", ErrInvalidInput)
	}
	if !utf8.ValidString(in.Text) || strings.ContainsRune(in.Text, 0) {
		return fmt.Errorf("%w: text must be valid UTF-8 without NUL characters", ErrInvalidInput)
	}
	if in.Authority != "" {
		a, ok := normAuthority(in.Authority)
		if !ok {
			return fmt.Errorf("%w: authority must be primary, secondary or note", ErrInvalidInput)
		}
		in.Authority = a
	}
	return validDocMeta(in.Metadata)
}

func validDocMeta(m map[string]any) error {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil || len(b) > docMaxMeta {
		return fmt.Errorf("%w: metadata must be a JSON object of at most %d bytes", ErrInvalidInput, docMaxMeta)
	}
	if metaHasNUL(m) {
		return fmt.Errorf("%w: metadata must not contain NUL characters", ErrInvalidInput)
	}
	return nil
}

// badLabel reports a title, ref, uri, namespace or filter that Postgres cannot
// store: invalid UTF-8 or a NUL byte (a text parameter cannot carry one, SQLSTATE
// 22021, which would otherwise surface as a 503).
func badLabel(s string) bool { return !utf8.ValidString(s) || strings.ContainsRune(s, 0) }

func labelErr(name string) error {
	return fmt.Errorf("%w: %s must be valid UTF-8 without NUL characters", ErrInvalidInput, name)
}

// metaHasNUL walks decoded JSON: jsonb cannot hold \u0000 in a string (SQLSTATE 22P05).
func metaHasNUL(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.ContainsRune(x, 0)
	case map[string]any:
		for k, e := range x {
			if strings.ContainsRune(k, 0) || metaHasNUL(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if metaHasNUL(e) {
				return true
			}
		}
	}
	return false
}

// defaultTitle: the first line of the text, without its heading marks.
func defaultTitle(ref, text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line != "" {
			return clipRunes(line, 120)
		}
	}
	if ref != "" {
		return clipRunes(ref, 120)
	}
	return "Untitled document"
}

func docJSON(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// errPrimary: a primary document is the brain's source of truth, so creating one,
// changing its text or labels, promoting a document to it or demoting it is
// reserved to whoever administers the brain (the same rule as sharing it).
func errPrimary() error {
	return fmt.Errorf("%w: creating or changing a primary document needs brain-admin rights", ErrPermission)
}

// reservedForBank refuses a plain write that claims to be a knowledge-bank chunk:
// the kbdoc: ref space and the bank's source kind belong to IngestDocument, so no
// one can plant a memory that passes for a chunk (or overwrite one by its ref).
func reservedForBank(in MemoryInput) error {
	if in.fromBank {
		return nil
	}
	if in.SourceKind == documentSourceKind || strings.HasPrefix(strings.TrimSpace(in.SourceRef), documentRefPrefix) {
		return fmt.Errorf("%w: source_kind %q and the %q source_ref prefix are reserved for knowledge-bank documents; use the documents API",
			ErrInvalidInput, documentSourceKind, documentRefPrefix)
	}
	return nil
}

// --- reading ------------------------------------------------------------------------

const docCols = `id::text, namespace, COALESCE(ref,''), title, COALESCE(uri,''), authority, version, body_sha256,
	jsonb_array_length(chunks), char_length(body), (indexed_version = version), COALESCE(index_error,''),
	redacted, metadata, COALESCE(created_by,''), created_at, updated_at, deleted_at`

func scanDocument(row rowScanner) (*KnowledgeDocument, error) {
	var d KnowledgeDocument
	var red stringArray
	var meta []byte
	var deleted sql.NullTime
	if err := row.Scan(&d.ID, &d.Namespace, &d.Ref, &d.Title, &d.URI, &d.Authority, &d.Version, &d.SHA256,
		&d.Chunks, &d.Length, &d.Indexed, &d.IndexError, &red, &meta, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt, &deleted); err != nil {
		return nil, err
	}
	d.Redacted = []string(red)
	d.Metadata = decodeJSONMap(meta)
	if len(d.Metadata) == 0 {
		d.Metadata = nil
	}
	if deleted.Valid {
		d.DeletedAt = &deleted.Time
	}
	return &d, nil
}

// GetDocument loads a document (a tombstone too). The chunk table (offsets, hashes,
// and whether a live memory holds each chunk) is always there; withText adds the
// full text and the text of every chunk.
func (s *Store) GetDocument(ctx context.Context, id string, withText bool) (*KnowledgeDocument, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	d, err := scanDocument(db.QueryRowContext(ctx, `SELECT `+docCols+` FROM knowledge_documents WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var rawChunks []byte
	var body string
	if err := db.QueryRowContext(ctx, `SELECT chunks, CASE WHEN $2 THEN body ELSE '' END
		FROM knowledge_documents WHERE id=$1`, id, withText).Scan(&rawChunks, &body); err != nil {
		return nil, err
	}
	var recs []docChunkRec
	_ = json.Unmarshal(rawChunks, &recs)
	liveHash := map[int]string{}
	if d.DeletedAt == nil {
		if live, err := s.liveChunks(ctx, db, d.Namespace, id); err == nil {
			for _, lc := range live {
				if _, dup := liveHash[lc.Index]; !dup {
					liveHash[lc.Index] = lc.Hash
				}
			}
		}
	}
	var runes []rune
	if withText {
		d.Text = body
		runes = []rune(body)
	}
	d.ChunkList = make([]DocumentChunk, len(recs))
	all := len(recs) > 0
	for i, c := range recs {
		ch := DocumentChunk{Index: i, Start: c.Start, End: c.End, SHA256: c.SHA256, Indexed: liveHash[i] == c.SHA256}
		all = all && ch.Indexed
		if withText && c.End <= len(runes) && c.Start <= c.End {
			ch.Text = string(runes[c.Start:c.End])
		}
		d.ChunkList[i] = ch
	}
	d.Indexed = all // what recall holds right now, not what the last ingest believed
	return d, nil
}

// DocumentQuery lists a brain's documents.
type DocumentQuery struct {
	Namespace string
	Authority string // "" = every level
	Q         string // substring of the title or ref
	Limit     int
	Cursor    string
}

// DocumentPage is a page of documents, newest change first.
type DocumentPage struct {
	Documents  []KnowledgeDocument `json:"documents"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

// ListDocuments lists live documents without their text.
func (s *Store) ListDocuments(ctx context.Context, q DocumentQuery) (*DocumentPage, error) {
	page := &DocumentPage{Documents: []KnowledgeDocument{}}
	if q.Namespace == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidInput)
	}
	if badLabel(q.Namespace) {
		return nil, labelErr("namespace")
	}
	if badLabel(q.Q) {
		return nil, labelErr("query")
	}
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	where := []string{"namespace = $1", "deleted_at IS NULL"}
	args := []any{q.Namespace}
	arg := func(v any) string { args = append(args, v); return "$" + itoa(len(args)) }
	if q.Authority != "" {
		a, ok := normAuthority(q.Authority)
		if !ok {
			return nil, fmt.Errorf("%w: authority must be primary, secondary or note", ErrInvalidInput)
		}
		where = append(where, "authority = "+arg(a))
	}
	if t := strings.TrimSpace(q.Q); t != "" {
		p := arg("%" + escapeLike(t) + "%")
		where = append(where, "(title ILIKE "+p+" OR COALESCE(ref,'') ILIKE "+p+")")
	}
	if q.Cursor != "" {
		ts, id, ok := decodeCursor(q.Cursor)
		if !ok {
			return nil, fmt.Errorf("%w: bad cursor", ErrInvalidInput)
		}
		where = append(where, "(updated_at, id) < ("+arg(ts)+"::timestamptz, "+arg(id)+"::uuid)")
	}
	rows, err := db.QueryContext(ctx, `SELECT `+docCols+` FROM knowledge_documents WHERE `+strings.Join(where, " AND ")+
		` ORDER BY updated_at DESC, id DESC LIMIT `+itoa(q.Limit+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		page.Documents = append(page.Documents, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Documents) > q.Limit {
		page.Documents = page.Documents[:q.Limit]
		last := page.Documents[q.Limit-1]
		page.NextCursor = encodeCursor(last.UpdatedAt, last.ID)
	}
	return page, nil
}

// --- ingest -------------------------------------------------------------------------

// docState is the document row an ingest worked on.
type docState struct {
	ID        string
	Namespace string
	Ref       string
	Title     string
	URI       string
	Authority string
	Version   int
}

type ingestOutcome struct {
	st          docState
	decision    string // add | update | noop
	textChanged bool   // a new version of the text
	authChanged bool
	labels      bool // title / uri changed
}

// ErrDocumentBusy: another ingest of the same document did not finish in time.
var ErrDocumentBusy = errors.New("brain: another ingest of this document is still running")

const docLockWait = 2 * time.Minute

// docIngestSlots bounds how many ingests hold a database connection for their lock
// at once, so a burst of them cannot starve the pool the chunk writes need.
var docIngestSlots = make(chan struct{}, 4)

// lockDocument serialises ingests of one document (a brain's ref, or the text's
// hash) on a dedicated connection with a session advisory lock, as AdoptDocuments
// does per brain: two clients sending the same ref at once would otherwise write
// their chunks side by side.
func (s *Store) lockDocument(ctx context.Context, db *sql.DB, key string) (func(), error) {
	t := time.NewTimer(docLockWait)
	defer t.Stop()
	select {
	case docIngestSlots <- struct{}{}:
	case <-t.C:
		return nil, ErrDocumentBusy
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		<-docIngestSlots
		return nil, err
	}
	lctx, cancel := context.WithTimeout(ctx, docLockWait)
	defer cancel()
	if _, err := conn.ExecContext(lctx, `SELECT pg_advisory_lock(hashtext($1))`, key); err != nil {
		_ = conn.Close()
		<-docIngestSlots
		if lctx.Err() != nil {
			return nil, ErrDocumentBusy
		}
		return nil, err
	}
	return func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext($1))`, key)
		_ = conn.Close()
		<-docIngestSlots
	}, nil
}

func docLockKey(ns, ref, sha string) string {
	// the namespace is length-prefixed, so no separator can be forged from a ref (and no NUL byte: a text parameter cannot carry one)
	head := "zekra:kbdoc:" + strconv.Itoa(len(ns)) + ":" + ns
	if ref != "" {
		return head + ":ref:" + ref
	}
	return head + ":sha:" + sha
}

// IngestDocument stores a document verbatim and brings its chunk memories in line
// with the text (see the file comment). The decision is add (a new document),
// update (a new version of the text, or new labels or authority) or noop (nothing
// changed). Whatever the decision, chunks that are missing from recall (the
// embedder was down, someone forgot one) are written again.
func (s *Store) IngestDocument(ctx context.Context, in DocumentInput) (*DocumentResult, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	ctx = context.WithoutCancel(ctx) // a client hanging up must not leave half an index
	// Secrets-first, like every write: lift them out of the text, once, before it is
	// cut, so the offsets are offsets into the text that is stored.
	var redacted []string
	if red, names := s.captureSecrets(ctx, in.Namespace, in.Text, in.Ref, in.By); len(names) > 0 {
		in.Text, redacted = red, names
	}
	spans, texts, hashes := planDocument(in.Text)
	if len(spans) == 0 {
		return nil, fmt.Errorf("%w: text is required", ErrInvalidInput)
	}
	recs := make([]docChunkRec, len(spans))
	for i, sp := range spans {
		recs[i] = docChunkRec{Start: sp.Start, End: sp.End, SHA256: hashes[i]}
	}
	sha := chunkHash(in.Text)

	release, err := s.lockDocument(ctx, db, docLockKey(in.Namespace, in.Ref, sha))
	if err != nil {
		return nil, err
	}
	defer release()

	out, err := s.ingestRow(ctx, db, in, sha, recs, redacted)
	if err != nil && isUniqueViolation(err) {
		out, err = s.ingestRow(ctx, db, in, sha, recs, redacted) // lost a race to a direct writer: look again
	}
	if err != nil {
		return nil, err
	}

	rec := s.reconcileDocument(ctx, db, out, in, spans, texts, hashes)
	msg := ""
	if rec.err != nil {
		msg = clipRunes(rec.err.Error(), 300)
	}
	s.setDocumentIndex(ctx, db, out.st.ID, out.st.Version, rec.complete, msg)
	res := &DocumentResult{Decision: out.decision, Retained: rec.retained, Removed: rec.removed}
	res.Conflicts = s.scanDocumentConflicts(ctx, db, out.st, in, rec.scan)
	if out.authChanged {
		s.refreshConflictPreferences(ctx, db, out.st)
	}
	if out.decision != "noop" || rec.retained > 0 || rec.removed > 0 {
		s.bumpEpoch(in.Namespace)
		s.eventMeta(ctx, db, "retain", in.Namespace, in.By, "document:"+out.decision, nil, int(time.Since(start).Milliseconds()),
			map[string]any{"document": out.st.ID, "version": out.st.Version, "chunks": len(texts),
				"retained": rec.retained, "removed": rec.removed})
	}
	d, err := s.GetDocument(ctx, out.st.ID, false)
	if err != nil {
		return nil, err
	}
	d.ChunkList = nil
	res.KnowledgeDocument = *d
	return res, nil
}

// ingestRow decides add / update / noop and writes the document row, in one
// transaction (the row of a known document is locked).
func (s *Store) ingestRow(ctx context.Context, db *sql.DB, in DocumentInput, sha string, recs []docChunkRec, redacted []string) (*ingestOutcome, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	chunksJSON, _ := json.Marshal(recs)

	var cur struct {
		id, title, uri, authority, sha string
		version                        int
		meta                           []byte
	}
	err = tx.QueryRowContext(ctx, `
		SELECT id::text, title, COALESCE(uri,''), authority, body_sha256, version, metadata
		  FROM knowledge_documents
		 WHERE namespace = $1 AND deleted_at IS NULL
		   AND (($2 <> '' AND ref = $2) OR ($2 = '' AND ref IS NULL AND body_sha256 = $3))
		 FOR UPDATE`, in.Namespace, in.Ref, sha).
		Scan(&cur.id, &cur.title, &cur.uri, &cur.authority, &cur.sha, &cur.version, &cur.meta)
	out := &ingestOutcome{}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		authority := in.Authority
		if authority == "" {
			authority = AuthoritySecondary
		}
		if authority == AuthorityPrimary && !in.PrimaryOK {
			return nil, errPrimary()
		}
		title := in.Title
		if title == "" {
			title = defaultTitle(in.Ref, in.Text)
		}
		var id string
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO knowledge_documents (namespace, ref, title, uri, authority, body, body_sha256, version,
			                                 chunks, redacted, metadata, created_by)
			VALUES ($1, NULLIF($2,''), $3, NULLIF($4,''), $5, $6, $7, 1, $8::jsonb, $9, $10::jsonb, NULLIF($11,''))
			RETURNING id::text`, in.Namespace, in.Ref, title, in.URI, authority, in.Text, sha, string(chunksJSON),
			stringArray(nonNil(redacted)), docJSON(in.Metadata), in.By).Scan(&id); err != nil {
			return nil, err
		}
		out.st = docState{ID: id, Namespace: in.Namespace, Ref: in.Ref, Title: title, URI: in.URI, Authority: authority, Version: 1}
		out.decision, out.textChanged = "add", true
	case err != nil:
		return nil, err
	default:
		title, uri, authority := cur.title, cur.uri, cur.authority
		if in.Title != "" {
			title = in.Title
		}
		if in.URI != "" {
			uri = in.URI
		}
		if in.Authority != "" {
			authority = in.Authority
		}
		metaJSON := string(cur.meta)
		metaChanged := false
		if in.Metadata != nil {
			metaJSON = docJSON(in.Metadata)
			metaChanged = metaJSON != docJSON(decodeJSONMap(cur.meta))
		}
		out.textChanged = cur.sha != sha
		out.authChanged = authority != cur.authority
		out.labels = title != cur.title || uri != cur.uri
		out.st = docState{ID: cur.id, Namespace: in.Namespace, Ref: in.Ref, Title: title, URI: uri, Authority: authority, Version: cur.version}
		changes := out.textChanged || out.authChanged || out.labels || metaChanged
		if changes && (cur.authority == AuthorityPrimary || authority == AuthorityPrimary) && !in.PrimaryOK {
			return nil, errPrimary()
		}
		switch {
		case out.textChanged:
			out.decision = "update"
			if err := tx.QueryRowContext(ctx, `
				UPDATE knowledge_documents SET title=$2, uri=NULLIF($3,''), authority=$4, body=$5, body_sha256=$6,
				       version=version+1, chunks=$7::jsonb, redacted=$8, metadata=$9::jsonb, index_error=NULL, updated_at=now()
				 WHERE id=$1 RETURNING version`, cur.id, title, uri, authority, in.Text, sha, string(chunksJSON),
				stringArray(nonNil(redacted)), metaJSON).Scan(&out.st.Version); err != nil {
				return nil, err
			}
		case out.authChanged || out.labels || metaChanged:
			out.decision = "update"
			if _, err := tx.ExecContext(ctx, `
				UPDATE knowledge_documents SET title=$2, uri=NULLIF($3,''), authority=$4, metadata=$5::jsonb, updated_at=now()
				 WHERE id=$1`, cur.id, title, uri, authority, metaJSON); err != nil {
				return nil, err
			}
		default:
			out.decision = "noop"
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// chunkMeta is what a chunk memory carries about where it came from. The document
// row is the authority for citations; this is for people reading the memory.
func chunkMeta(st docState, i, n int, sp docSpan) map[string]any {
	m := map[string]any{
		"type": "document", "documentId": st.ID, "title": st.Title,
		"chunk": i, "chunks": n, "start": sp.Start, "end": sp.End, "version": st.Version,
	}
	if st.URI != "" {
		m["uri"] = st.URI
	}
	if st.Ref != "" {
		m["documentRef"] = st.Ref
	}
	return m
}

// newChunk is a chunk memory an ingest wrote, to be checked for contradictions.
type newChunk struct {
	ID   string
	Text string
}

type reconcileResult struct {
	retained, removed int
	scan              []newChunk
	complete          bool  // every chunk of the text is in recall
	err               error // the first chunk that could not be written
}

// liveChunk is a live chunk memory of a document: its row, chunk number and the
// hash of the text it holds.
type liveChunk struct {
	ID    string
	Index int
	Hash  string
}

// liveChunks reads a document's live chunk memories, newest first. One scan of the
// brain's live rows (the same LIKE the note re-index uses).
func (s *Store) liveChunks(ctx context.Context, db *sql.DB, ns, id string) ([]liveChunk, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id::text, source_ref, content FROM memories
		 WHERE namespace = $1 AND source_kind = $2 AND invalid_at IS NULL AND source_ref LIKE $3
		 ORDER BY ingested_at DESC, valid_at DESC`, ns, documentSourceKind, documentRefPrefix+id+"#%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []liveChunk
	for rows.Next() {
		var mid, ref, content string
		if err := rows.Scan(&mid, &ref, &content); err != nil {
			return nil, err
		}
		if docID, n, ok := parseKBRef(ref); ok && docID == id {
			out = append(out, liveChunk{ID: mid, Index: n, Hash: chunkHash(content)})
		}
	}
	return out, rows.Err()
}

// reconcileDocument brings the chunk memories in line with the document's current
// text, comparing what recall actually holds with what the text now says (not what
// an earlier ingest believed): a chunk whose live memory holds exactly its text is
// kept (its offsets are refreshed when the text or labels changed), a new, changed
// or missing one is retained at its kbdoc: ref (the write-decision's identity
// path: it supersedes the old row, which marks whatever was derived from it stale),
// and live memories that no longer match any chunk (a shorter text, a duplicate)
// are invalidated. Best-effort per chunk.
func (s *Store) reconcileDocument(ctx context.Context, db *sql.DB, out *ingestOutcome, in DocumentInput, spans []docSpan,
	texts, hashes []string) reconcileResult {
	var rr reconcileResult
	st := out.st
	live, err := s.liveChunks(ctx, db, st.Namespace, st.ID)
	if err != nil {
		rr.err = err
		return rr
	}
	byIdx := map[int]liveChunk{}
	var extras []string
	for _, lc := range live { // newest first
		if _, dup := byIdx[lc.Index]; dup || lc.Index >= len(texts) {
			extras = append(extras, lc.ID)
			continue
		}
		byIdx[lc.Index] = lc
	}
	refresh := out.textChanged || out.labels
	ok := 0
	for i := range texts {
		meta := chunkMeta(st, i, len(texts), spans[i])
		if lc, found := byIdx[i]; found && lc.Hash == hashes[i] {
			if refresh {
				_, _ = db.ExecContext(ctx, `UPDATE memories SET metadata = metadata || $2::jsonb WHERE id = $1::uuid`, lc.ID, docJSON(meta))
			}
			ok++
			continue
		}
		r, err := s.Retain(ctx, MemoryInput{
			Namespace: in.Namespace, Content: texts[i], SourceKind: documentSourceKind, SourceRef: kbRef(st.ID, i),
			OwnerAgentID: in.By, MemoryType: "semantic", Network: "fact", Metadata: meta, ValidAt: in.ValidAt,
			fromBank: true, authority: authorityRank(st.Authority),
		})
		if err != nil {
			if rr.err == nil {
				rr.err = err
			}
			continue // retried by the next ingest of this document
		}
		rr.retained++
		ok++
		if r != nil && r.ID != "" {
			rr.scan = append(rr.scan, newChunk{ID: r.ID, Text: texts[i]})
		}
	}
	rr.removed = s.invalidateMemories(ctx, db, st.Namespace, extras, "document chunk removed")
	rr.complete = ok == len(texts)
	return rr
}

// setDocumentIndex records how far indexing got for this version: complete marks
// the version as fully in recall, otherwise the last error is kept for the caller.
func (s *Store) setDocumentIndex(ctx context.Context, db *sql.DB, id string, version int, complete bool, errMsg string) {
	if complete {
		_, _ = db.ExecContext(ctx, `UPDATE knowledge_documents SET indexed_version = $2, index_error = NULL
			WHERE id = $1 AND version = $2`, id, version)
		return
	}
	_, _ = db.ExecContext(ctx, `UPDATE knowledge_documents SET index_error = NULLIF($3,'') WHERE id = $1 AND version = $2`,
		id, version, errMsg)
}

// invalidateMemories soft-invalidates memories by id (memory_forget semantics:
// never a hard delete) and marks whatever was derived from them stale.
func (s *Store) invalidateMemories(ctx context.Context, db *sql.DB, ns string, ids []string, reason string) int {
	if len(ids) == 0 {
		return 0
	}
	rows, err := db.QueryContext(context.WithoutCancel(ctx), `
		UPDATE memories
		   SET invalid_at = now(),
		       metadata = metadata || jsonb_build_object('forget_reason', $3::text)
		 WHERE namespace = $1 AND invalid_at IS NULL AND id = ANY($2::text[]::uuid[])
		RETURNING id::text`, ns, stringArray(ids), reason)
	if err != nil {
		return 0
	}
	var done []string
	for rows.Next() {
		var mid string
		if rows.Scan(&mid) == nil {
			done = append(done, mid)
		}
	}
	rows.Close()
	if len(done) > 0 {
		s.bumpEpoch(ns)
		s.event(ctx, db, "forget", ns, "", reason, nil, 0)
		s.markDependentsStale(ctx, db, done, "invalidated")
	}
	return len(done)
}

// patchChunkLabels rewrites the title / uri / ref on a document's live chunk
// memories after they changed without the text changing.
func (s *Store) patchChunkLabels(ctx context.Context, db *sql.DB, st docState) {
	live, err := s.liveChunks(ctx, db, st.Namespace, st.ID)
	if err != nil || len(live) == 0 {
		return
	}
	ids := make([]string, len(live))
	for i, lc := range live {
		ids[i] = lc.ID
	}
	patch := map[string]any{"title": st.Title, "uri": st.URI, "documentRef": st.Ref}
	_, _ = db.ExecContext(ctx, `UPDATE memories SET metadata = metadata || $2::jsonb WHERE id = ANY($1::text[]::uuid[])`,
		stringArray(ids), docJSON(patch))
	s.bumpEpoch(st.Namespace)
}

// UpdateDocument changes a document's title, uri, authority or metadata. The text is
// not touched; to change it, ingest it again under the same ref.
func (s *Store) UpdateDocument(ctx context.Context, id string, p DocumentPatch, primaryOK bool) (*KnowledgeDocument, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	if p.Authority != nil {
		a, ok := normAuthority(*p.Authority)
		if !ok || strings.TrimSpace(*p.Authority) == "" {
			return nil, fmt.Errorf("%w: authority must be primary, secondary or note", ErrInvalidInput)
		}
		p.Authority = &a
	}
	if p.Title != nil {
		t := strings.TrimSpace(*p.Title)
		if t == "" || utf8.RuneCountInString(t) > docMaxTitle {
			return nil, fmt.Errorf("%w: title must be 1-%d characters", ErrInvalidInput, docMaxTitle)
		}
		if badLabel(t) {
			return nil, labelErr("title")
		}
		p.Title = &t
	}
	if p.URI != nil {
		u := strings.TrimSpace(*p.URI)
		if len(u) > docMaxURI {
			return nil, fmt.Errorf("%w: uri is longer than %d bytes", ErrInvalidInput, docMaxURI)
		}
		if badLabel(u) {
			return nil, labelErr("uri")
		}
		p.URI = &u
	}
	if err := validDocMeta(p.Metadata); err != nil {
		return nil, err
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	var st docState
	var meta []byte
	err = tx.QueryRowContext(ctx, `SELECT id::text, namespace, COALESCE(ref,''), title, COALESCE(uri,''), authority, version, metadata
		FROM knowledge_documents WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).
		Scan(&st.ID, &st.Namespace, &st.Ref, &st.Title, &st.URI, &st.Authority, &st.Version, &meta)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	was := st
	if p.Title != nil {
		st.Title = *p.Title
	}
	if p.URI != nil {
		st.URI = *p.URI
	}
	if p.Authority != nil {
		st.Authority = *p.Authority
	}
	if (was.Authority == AuthorityPrimary || st.Authority == AuthorityPrimary) && !primaryOK {
		return nil, errPrimary()
	}
	metaJSON := string(meta)
	if p.Metadata != nil {
		metaJSON = docJSON(p.Metadata)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE knowledge_documents SET title=$2, uri=NULLIF($3,''), authority=$4, metadata=$5::jsonb,
		updated_at=now() WHERE id=$1`, id, st.Title, st.URI, st.Authority, metaJSON); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if st.Title != was.Title || st.URI != was.URI {
		s.patchChunkLabels(ctx, db, st)
	}
	if st.Authority != was.Authority {
		s.refreshConflictPreferences(ctx, db, st)
	}
	s.bumpEpoch(st.Namespace) // titles and authority are part of what recall shows
	return s.GetDocument(ctx, id, false)
}

// DeleteDocument tombstones a document and invalidates its chunk memories. The text
// stays in the row; nothing is hard-deleted.
func (s *Store) DeleteDocument(ctx context.Context, id string, primaryOK bool) (*KnowledgeDocument, error) {
	d, err := s.GetDocument(ctx, id, false)
	if err != nil {
		return nil, err
	}
	if d.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if d.Authority == AuthorityPrimary && !primaryOK {
		return nil, errPrimary()
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	release, err := s.lockDocument(ctx, db, docLockKey(d.Namespace, d.Ref, d.SHA256))
	if err != nil {
		return nil, err
	}
	defer release()
	if _, err := db.ExecContext(ctx, `UPDATE knowledge_documents SET deleted_at=now(), updated_at=now()
		WHERE id=$1 AND deleted_at IS NULL`, id); err != nil {
		return nil, err
	}
	if live, err := s.liveChunks(ctx, db, d.Namespace, id); err == nil {
		ids := make([]string, len(live))
		for i, lc := range live {
			ids[i] = lc.ID
		}
		s.invalidateMemories(ctx, db, d.Namespace, ids, "document deleted")
	}
	s.bumpEpoch(d.Namespace)
	return s.GetDocument(ctx, id, false)
}

// --- citations and authority at recall ------------------------------------------------

// chunkClaim is a memory that says it is a bank chunk: its ref names a document and
// a chunk, its content is what it holds.
type chunkClaim struct{ Key, NS, Ref, Content string }

// docInfo is what a verified bank chunk is: the document's labels and authority and
// the chunk's place in its text.
type docInfo struct {
	Cite Citation
}

// verifyChunks resolves claims against knowledge_documents and keeps the ones that
// hold up: the document is live, in the same brain, the chunk exists, and the text
// the memory holds hashes to the chunk's recorded sha256. Nothing else (a memory
// that only copies a ref or a document id) gets a citation or an authority.
func (s *Store) verifyChunks(ctx context.Context, db *sql.DB, claims []chunkClaim) map[string]docInfo {
	out := map[string]docInfo{}
	if len(claims) == 0 {
		return out
	}
	type claimRef struct {
		claim chunkClaim
		chunk int
	}
	byDoc := map[string][]claimRef{}
	ids := []string{}
	for _, c := range claims {
		id, n, ok := parseKBRef(c.Ref)
		if !ok {
			continue
		}
		if _, seen := byDoc[id]; !seen {
			ids = append(ids, id)
		}
		byDoc[id] = append(byDoc[id], claimRef{c, n})
	}
	if len(ids) == 0 {
		return out
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id::text, namespace, title, COALESCE(uri,''), COALESCE(ref,''), authority, version, chunks
		  FROM knowledge_documents WHERE id = ANY($1::text[]::uuid[]) AND deleted_at IS NULL`, stringArray(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, ns, title, uri, ref, authority string
		var version int
		var raw []byte
		if rows.Scan(&id, &ns, &title, &uri, &ref, &authority, &version, &raw) != nil {
			continue
		}
		var recs []docChunkRec
		if json.Unmarshal(raw, &recs) != nil {
			continue
		}
		for _, cr := range byDoc[id] {
			if cr.claim.NS != ns || cr.chunk >= len(recs) || chunkHash(cr.claim.Content) != recs[cr.chunk].SHA256 {
				continue
			}
			rec := recs[cr.chunk]
			out[cr.claim.Key] = docInfo{Cite: Citation{
				DocumentID: id, Title: title, URI: uri, Ref: ref, Authority: authority, Version: version,
				Chunk: cr.chunk, Chunks: len(recs), Start: rec.Start, End: rec.End, Quote: cr.claim.Content,
			}}
		}
	}
	return out
}

// bankHits verifies the bank chunks among a recall pool, by memory id.
func (s *Store) bankHits(ctx context.Context, db *sql.DB, ns string, pool []Recalled) map[string]docInfo {
	var claims []chunkClaim
	for _, r := range pool {
		if r.SourceKind == documentSourceKind {
			hitNS := r.Namespace
			if hitNS == "" {
				hitNS = ns
			}
			claims = append(claims, chunkClaim{Key: r.ID, NS: hitNS, Ref: r.SourceRef, Content: r.Content})
		}
	}
	return s.verifyChunks(ctx, db, claims)
}

// applyAuthority nudges hits from higher-authority documents up and orders equal
// scores by authority. head is how many leading hits were scored by the reranker
// (their scores are on another scale than the rest, so the two parts are ordered
// separately). A pool without bank chunks is returned as it was.
func applyAuthority(pool []Recalled, docs map[string]docInfo, head int) []Recalled {
	if len(docs) == 0 {
		return pool
	}
	w := authorityWeight()
	order := func(seg []Recalled) {
		for i := range seg {
			if d, ok := docs[seg[i].ID]; ok {
				seg[i].Score = boostScore(seg[i].Score, authorityBonus(d.Cite.Authority)*w)
			}
		}
		sort.SliceStable(seg, func(i, j int) bool {
			if seg[i].Score != seg[j].Score {
				return seg[i].Score > seg[j].Score
			}
			return authorityRank(docs[seg[i].ID].Cite.Authority) > authorityRank(docs[seg[j].ID].Cite.Authority)
		})
	}
	if head < 0 {
		head = 0
	}
	if head > len(pool) {
		head = len(pool)
	}
	order(pool[:head])
	order(pool[head:])
	return pool
}

// attachCitations sets Citation on every hit that is a verified bank chunk. docs is
// what bankHits already verified for the pool; hits it did not cover (entity
// expansion) are verified here.
func (s *Store) attachCitations(ctx context.Context, db *sql.DB, ns string, pool []Recalled, docs map[string]docInfo) []Recalled {
	var missing []Recalled
	for _, r := range pool {
		if r.SourceKind != documentSourceKind {
			continue
		}
		if _, ok := docs[r.ID]; !ok {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		extra := s.bankHits(ctx, db, ns, missing)
		merged := make(map[string]docInfo, len(docs)+len(extra))
		for k, v := range docs {
			merged[k] = v
		}
		for k, v := range extra {
			merged[k] = v
		}
		docs = merged
	}
	for i := range pool {
		if d, ok := docs[pool[i].ID]; ok {
			c := d.Cite
			pool[i].Citation = &c
		}
	}
	return pool
}

// fillNeighborAuthority marks the neighbours that are verified bank chunks and
// gives them their document's authority.
func (s *Store) fillNeighborAuthority(ctx context.Context, db *sql.DB, ns string, neigh []neighbor) {
	var claims []chunkClaim
	for _, n := range neigh {
		if n.SourceKind == documentSourceKind {
			claims = append(claims, chunkClaim{Key: n.ID, NS: ns, Ref: n.Ref, Content: n.Content})
		}
	}
	if len(claims) == 0 {
		return
	}
	docs := s.verifyChunks(ctx, db, claims)
	for i := range neigh {
		if d, ok := docs[neigh[i].ID]; ok {
			neigh[i].Bank = true
			neigh[i].Authority = authorityRank(d.Cite.Authority)
		}
	}
}

// --- contradictions ---------------------------------------------------------------------

// scanDocumentConflicts checks the chunks an ingest just wrote against the rest of
// the brain with the same judge a plain write uses, and records what contradicts.
// The side from the higher-authority document is the preferred one. Bounded
// (docConflictScanMax chunks) and fail-open: it never fails an ingest.
func (s *Store) scanDocumentConflicts(ctx context.Context, db *sql.DB, st docState, in DocumentInput, scan []newChunk) []ConflictRef {
	if len(scan) == 0 {
		return nil
	}
	if len(scan) > docConflictScanMax {
		scan = scan[:docConflictScanMax]
	}
	var refs []ConflictRef
	for _, c := range scan {
		var vec string
		if err := db.QueryRowContext(ctx, `SELECT embedding::text FROM memories WHERE id = $1::uuid AND embedding IS NOT NULL`, c.ID).Scan(&vec); err != nil {
			continue
		}
		var neigh []neighbor
		for _, n := range s.nearNeighbors(ctx, db, st.Namespace, vec, conflictTopK+8) {
			if n.ID == c.ID || strings.HasPrefix(n.Ref, documentRefPrefix+st.ID+"#") {
				continue // itself, or another chunk of the same document
			}
			neigh = append(neigh, n)
			if len(neigh) == conflictTopK {
				break
			}
		}
		if len(neigh) == 0 {
			continue
		}
		s.fillNeighborAuthority(ctx, db, st.Namespace, neigh)
		mi := MemoryInput{Namespace: st.Namespace, Content: c.Text, SourceKind: documentSourceKind,
			OwnerAgentID: in.By, ValidAt: in.ValidAt, authority: authorityRank(st.Authority)}
		_, _, found := s.detectConflicts(ctx, neigh, mi, "add", "")
		refs = append(refs, s.recordConflicts(ctx, db, mi, c.ID, 0.5, found)...)
	}
	return refs
}

// refreshConflictPreferences re-decides the preferred side of a document's open
// conflicts after its authority changed. A person's resolution is left alone: only
// open conflicts are touched.
func (s *Store) refreshConflictPreferences(ctx context.Context, db *sql.DB, st docState) {
	rows, err := db.QueryContext(ctx, `
		SELECT c.id::text, c.memory_a::text, c.memory_b::text
		  FROM memory_conflicts c
		 WHERE c.namespace = $1 AND c.status = 'open'
		   AND EXISTS (SELECT 1 FROM memories m
		                WHERE m.id IN (c.memory_a, c.memory_b) AND m.source_kind = $3 AND m.source_ref LIKE $2)`,
		st.Namespace, documentRefPrefix+st.ID+"#%", documentSourceKind)
	if err != nil {
		return
	}
	type conf struct{ id, a, b string }
	var list []conf
	for rows.Next() {
		var c conf
		if rows.Scan(&c.id, &c.a, &c.b) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	for _, c := range list {
		facts := s.factsOf(ctx, db, st.Namespace, []string{c.a, c.b})
		a, aok := facts[c.a]
		b, bok := facts[c.b]
		if !aok || !bok {
			continue
		}
		pref, cred := preferredOf(a, b, time.Now())
		raw, _ := json.Marshal(cred)
		_, _ = db.ExecContext(ctx, `UPDATE memory_conflicts SET preferred_id = $2::uuid, credibility = $3::jsonb
			WHERE id = $1 AND status = 'open'`, c.id, pref, string(raw))
	}
	if len(list) > 0 {
		s.bumpEpoch(st.Namespace)
	}
}

// factsOf loads what the credibility rule looks at for some memories, with the
// authority of the ones that are verified bank chunks.
func (s *Store) factsOf(ctx context.Context, db *sql.DB, ns string, ids []string) map[string]memFacts {
	out := map[string]memFacts{}
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT ON (id) id::text, COALESCE(source_kind,''), COALESCE(source_ref,''), content,
		       COALESCE(owner_agent_id,''), importance, valid_at
		  FROM memories WHERE namespace = $1 AND id = ANY($2::text[]::uuid[]) ORDER BY id, valid_at DESC`, ns, stringArray(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	var claims []chunkClaim
	refs := map[string]string{}
	for rows.Next() {
		var f memFacts
		var ref, content string
		if rows.Scan(&f.ID, &f.SourceKind, &ref, &content, &f.Owner, &f.Importance, &f.ValidAt) != nil {
			continue
		}
		out[f.ID] = f
		if f.SourceKind == documentSourceKind {
			claims = append(claims, chunkClaim{Key: f.ID, NS: ns, Ref: ref, Content: content})
			refs[f.ID] = ref
		}
	}
	for id, d := range s.verifyChunks(ctx, db, claims) {
		f := out[id]
		f.Authority = authorityRank(d.Cite.Authority)
		out[id] = f
	}
	return out
}
