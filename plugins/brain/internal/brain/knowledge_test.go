package brain

/*
Knowledge banks, pure tests (no database): the verbatim chunker, the reference
format, the authority arithmetic, input validation and the reservation of the bank's
source kind. The database-backed tests are in knowledge_db_test.go.
*/

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"
)

// kbPara builds a paragraph of about n characters out of distinct words
// (tag0 tag1 tag2 …), so paragraphs with different tags never share a chunk text.
func kbPara(tag string, n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%s%d ", tag, i)
	}
	return strings.TrimSpace(b.String())
}

// cutText returns the chunk texts splitVerbatim makes.
func cutText(text string, max int) []string {
	r := []rune(text)
	var out []string
	for _, sp := range splitVerbatim(text, max) {
		out = append(out, string(r[sp.Start:sp.End]))
	}
	return out
}

// checkSpans asserts the splitVerbatim contract: ordered, non-overlapping, trimmed,
// at most max characters, only whitespace between two spans (and around them), and
// every character that is not whitespace survives, in order.
func checkSpans(t *testing.T, text string, max int, spans []docSpan) {
	t.Helper()
	r := []rune(text)
	prev := 0
	var joined strings.Builder
	for i, sp := range spans {
		if sp.Start < prev || sp.End <= sp.Start || sp.End > len(r) {
			t.Fatalf("span %d = %+v is out of order or out of range (previous end %d, %d characters)", i, sp, prev, len(r))
		}
		if sp.End-sp.Start > max {
			t.Fatalf("span %d has %d characters, more than %d", i, sp.End-sp.Start, max)
		}
		chunk := string(r[sp.Start:sp.End])
		if strings.TrimSpace(chunk) != chunk {
			t.Fatalf("span %d is not trimmed: %q", i, chunk)
		}
		for _, c := range r[prev:sp.Start] {
			if !unicode.IsSpace(c) {
				t.Fatalf("the character %q before span %d was dropped", c, i)
			}
		}
		joined.WriteString(chunk)
		prev = sp.End
	}
	for _, c := range r[prev:] {
		if !unicode.IsSpace(c) {
			t.Fatalf("the character %q after the last span was dropped", c)
		}
	}
	if want, got := strings.Join(strings.Fields(text), ""), strings.Join(strings.Fields(joined.String()), ""); want != got {
		t.Fatalf("the chunks do not add up to the text:\n want %q\n  got %q", want, got)
	}
}

var splitSamples = map[string]string{
	"markdown": "# Handbook\n\n" + kbPara("intro", 400) + "\n\n## Leave\n\n" + kbPara("leave", 900) +
		"\n\n## Pay\n\n" + kbPara("pay", 2500) + "\n\n- item one\n- item two\n",
	"arabic": "## السياسة\n\nيجب أن تكون كل الفواتير مدفوعة خلال ثلاثين يوما؟ نعم؛ هذا هو الاتفاق.\n\n" +
		strings.Repeat("ثم تُراجَع الفواتير كل شهر. ", 150),
	"emoji":         "Launch 🚀 plan\n\n" + strings.Repeat("The team 👩‍💻 ships café ☕ daily. ", 120),
	"crlf":          "Title\r\n\r\nFirst paragraph line one\r\nline two\r\n\r\n" + kbPara("crlf", 1800) + "\r\n",
	"one long word": strings.Repeat("x", 5000),
	"nbsp and tabs": "  padded  \n\n\t" + kbPara("tab", 700) + "\t\n",
	"short":         "One line.",
}

func TestSplitVerbatimContract(t *testing.T) {
	for name, text := range splitSamples {
		for _, max := range []int{64, 120, 500, docChunkMax} {
			t.Run(fmt.Sprintf("%s/%d", name, max), func(t *testing.T) {
				spans := splitVerbatim(text, max)
				if len(spans) == 0 {
					t.Fatal("no chunks")
				}
				checkSpans(t, text, max, spans)
			})
		}
	}
	if spans := splitVerbatim("  \n\t\n  ", docChunkMax); len(spans) != 0 {
		t.Fatalf("whitespace made %d chunks", len(spans))
	}
	// A limit below the floor is raised to it (64), never to a loop.
	if spans := splitVerbatim(strings.Repeat("y", 200), 1); len(spans) != 4 {
		t.Fatalf("a max of 1 made %d chunks, want 4 of at most 64", len(spans))
	}
}

func TestSplitVerbatimHeadings(t *testing.T) {
	// A heading after a SHORT chunk stays with it; after a chunk of docChunkMin
	// characters or more it starts a new one.
	long := kbPara("alpha", 300)
	text := "# Title\n\nShort intro.\n\n## Part one\n\n" + long + "\n\n## Part two\n\nTail text."
	got := cutText(text, docChunkMax)
	if len(got) != 2 || !strings.HasPrefix(got[0], "# Title\n\nShort intro.\n\n## Part one\n\n") ||
		!strings.HasSuffix(got[0], long) || got[1] != "## Part two\n\nTail text." {
		t.Fatalf("headings split the text wrongly: %q", got)
	}
	// A heading directly followed by a heading does not become a chunk of its own.
	got = cutText(long+"\n\n## A\n\n## B\n\nbody", docChunkMax)
	if len(got) != 2 || got[0] != long || got[1] != "## A\n\n## B\n\nbody" {
		t.Fatalf("two headings in a row: %q", got)
	}
	// '#' without a following space, or seven of them, is not a heading.
	got = cutText(long+"\n\n#hashtag and more words\n\n####### seven\n\nbody", docChunkMax)
	if len(got) != 1 {
		t.Fatalf("a line that only looks like a heading started a chunk: %q", got)
	}
}

func TestSplitVerbatimCutPreference(t *testing.T) {
	t.Run("a line break first", func(t *testing.T) {
		a, b := strings.Repeat("a", 150), strings.Repeat("b", 150)
		if got := cutText(a+"\n"+b, 200); len(got) != 2 || got[0] != a || got[1] != b {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("then a sentence end", func(t *testing.T) {
		s1, s2, s3 := strings.Repeat("abc ", 40), "End of sentence. ", strings.Repeat("xyz ", 40)
		got := cutText(s1+s2+s3, 200)
		if len(got) != 2 || got[0] != strings.TrimSpace(s1+"End of sentence.") || got[1] != strings.TrimSpace(s3) {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("then a space", func(t *testing.T) {
		text := strings.TrimSpace(strings.Repeat("abcd ", 100))
		got := cutText(text, 200)
		if len(got) < 3 {
			t.Fatalf("got %d chunks", len(got))
		}
		for i, c := range got {
			for _, w := range strings.Fields(c) {
				if w != "abcd" {
					t.Fatalf("chunk %d cuts a word: %q", i, w)
				}
			}
		}
	})
	t.Run("only then the middle of a word", func(t *testing.T) {
		got := cutText(strings.Repeat("a", 500), 200)
		if len(got) != 3 || len(got[0]) != 200 || len(got[1]) != 200 || len(got[2]) != 100 {
			t.Fatalf("got %d chunks of %d, %d, ...", len(got), len(got[0]), len(got[1]))
		}
	})
}

func TestPlanDocumentOffsetsAreCharacters(t *testing.T) {
	text := "مرحبا بالعالم 👩‍💻\n\n" + kbPara("café", 2000) + " ☕ and ü"
	if len(text) == len([]rune(text)) {
		t.Fatal("the sample must contain multi-byte characters")
	}
	spans, texts, hashes := planDocument(text)
	if len(spans) < 2 || len(spans) != len(texts) || len(texts) != len(hashes) {
		t.Fatalf("plan = %d spans, %d texts, %d hashes", len(spans), len(texts), len(hashes))
	}
	r := []rune(text)
	for i, sp := range spans {
		if string(r[sp.Start:sp.End]) != texts[i] {
			t.Fatalf("chunk %d: offsets are not character offsets of the text", i)
		}
		if hashes[i] != chunkHash(texts[i]) {
			t.Fatalf("chunk %d: hash mismatch", i)
		}
	}
	checkSpans(t, text, docChunkMax, spans)
}

func TestKBRefRoundTrip(t *testing.T) {
	id := "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	ref := kbRef(id, 7)
	if ref != "kbdoc:"+id+"#7" {
		t.Fatalf("ref = %q", ref)
	}
	if gotID, n, ok := parseKBRef(ref); !ok || gotID != id || n != 7 {
		t.Fatalf("parse = %q %d %v", gotID, n, ok)
	}
	// Surrounding spaces are ignored and the id is normalised to lower case.
	if gotID, n, ok := parseKBRef("  kbdoc:" + strings.ToUpper(id) + "#0 "); !ok || gotID != id || n != 0 {
		t.Fatalf("parse of the padded upper-case ref = %q %d %v", gotID, n, ok)
	}
	for _, bad := range []string{
		"", "kbdoc:", "kbdoc:" + id, "kbdoc:" + id + "#", "kbdoc:" + id + "#-1", "kbdoc:" + id + "#x",
		"kbdoc:not-a-uuid#1", "KBDOC:" + id + "#1", "note:" + id + "#1", "x kbdoc:" + id + "#1", id + "#1",
	} {
		if _, _, ok := parseKBRef(bad); ok {
			t.Errorf("parseKBRef(%q) accepted it", bad)
		}
	}
}

func TestNormAuthority(t *testing.T) {
	for in, want := range map[string]string{
		"": AuthoritySecondary, "secondary": AuthoritySecondary, " SECONDARY ": AuthoritySecondary,
		"primary": AuthorityPrimary, " Primary": AuthorityPrimary, "official": AuthorityPrimary, "Official": AuthorityPrimary,
		"note": AuthorityNote, "NOTE": AuthorityNote,
	} {
		if got, ok := normAuthority(in); !ok || got != want {
			t.Errorf("normAuthority(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"tertiary", "root", "primary,note", "0", "p"} {
		if got, ok := normAuthority(bad); ok {
			t.Errorf("normAuthority(%q) accepted it as %q", bad, got)
		}
	}
}

func TestAuthorityOrder(t *testing.T) {
	levels := []string{AuthorityNote, AuthoritySecondary, AuthorityPrimary}
	for i, l := range levels {
		if authorityName(authorityRank(l)) != l {
			t.Errorf("name(rank(%s)) = %s", l, authorityName(authorityRank(l)))
		}
		if i > 0 && (authorityRank(l) <= authorityRank(levels[i-1]) || authorityBonus(l) <= authorityBonus(levels[i-1])) {
			t.Errorf("%s does not outrank %s", l, levels[i-1])
		}
	}
	// Anything that is not a verified bank chunk ranks as a note: 0, no bonus.
	if authorityRank("") != 0 || authorityRank("bogus") != 0 || authorityBonus("") != 0 || authorityBonus(AuthorityNote) != 0 {
		t.Error("an unknown level must rank 0 with no bonus")
	}
}

func TestBoostScore(t *testing.T) {
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	if !near(boostScore(1, 0.10), 1.10) || !near(boostScore(0.5, 0), 0.5) || !near(boostScore(-1, 0), -1) || boostScore(0, 0.1) != 0 {
		t.Fatal("boostScore arithmetic")
	}
	// A negative score (a raw reranker logit) moves toward zero, never away from it.
	if got := boostScore(-2, 0.10); !near(got, -2/1.10) || got <= -2 {
		t.Fatalf("boostScore(-2, 0.1) = %v", got)
	}
	for _, s := range []float64{-5, -1, -0.01, 0, 0.01, 1, 5} {
		for _, b := range []float64{0, 0.05, 0.10, -0.2} {
			if boostScore(s, b) < s {
				t.Errorf("boostScore(%v, %v) = %v lowered the score", s, b, boostScore(s, b))
			}
		}
	}
}

func TestAuthorityWeightEnv(t *testing.T) {
	for in, want := range map[string]float64{"": 1, "0": 0, "2.5": 2.5, " 3 ": 3, "10": 10, "-1": 1, "11": 1, "abc": 1, "NaN": 1} {
		t.Setenv("BRAIN_AUTHORITY_BOOST", in)
		if got := authorityWeight(); got != want {
			t.Errorf("BRAIN_AUTHORITY_BOOST=%q → %v, want %v", in, got, want)
		}
	}
}

func poolOf(items ...any) []Recalled {
	var out []Recalled
	for i := 0; i < len(items); i += 2 {
		out = append(out, Recalled{ID: items[i].(string), Score: items[i+1].(float64)})
	}
	return out
}

func poolIDs(pool []Recalled) string {
	ids := make([]string, len(pool))
	for i, r := range pool {
		ids[i] = r.ID
	}
	return strings.Join(ids, ",")
}

func bankDoc(authority string) docInfo { return docInfo{Cite: Citation{Authority: authority}} }

func TestApplyAuthorityNudgesUp(t *testing.T) {
	t.Setenv("BRAIN_AUTHORITY_BOOST", "")
	docs := map[string]docInfo{"sec": bankDoc(AuthoritySecondary), "pri": bankDoc(AuthorityPrimary), "nt": bankDoc(AuthorityNote)}
	// Close in relevance: official first, then secondary, then the rest.
	got := applyAuthority(poolOf("plain", 1.00, "sec", 0.97, "pri", 0.93, "nt", 0.99), docs, 0)
	if poolIDs(got) != "pri,sec,plain,nt" {
		t.Fatalf("order = %s", poolIDs(got))
	}
	// Never above something clearly more relevant.
	got = applyAuthority(poolOf("plain", 1.30, "pri", 1.00), docs, 0)
	if poolIDs(got) != "plain,pri" {
		t.Fatalf("a primary hit overtook a clearly better one: %s", poolIDs(got))
	}
	// A negative reranker score is nudged toward zero too.
	got = applyAuthority(poolOf("plain", -1.9, "pri", -2.0), docs, 0)
	if poolIDs(got) != "pri,plain" {
		t.Fatalf("negative scores: %s", poolIDs(got))
	}
}

func TestApplyAuthorityTieBreakAndOff(t *testing.T) {
	t.Setenv("BRAIN_AUTHORITY_BOOST", "0") // nudge off: only the tie-break is left
	docs := map[string]docInfo{"sec": bankDoc(AuthoritySecondary), "pri": bankDoc(AuthorityPrimary), "nt": bankDoc(AuthorityNote)}
	pool := poolOf("plain", 1.0, "nt", 1.0, "sec", 1.0, "pri", 1.0, "low", 0.5)
	got := applyAuthority(pool, docs, 0)
	if poolIDs(got) != "pri,sec,plain,nt,low" {
		t.Fatalf("tie-break order = %s", poolIDs(got))
	}
	for _, r := range got {
		want := 1.0
		if r.ID == "low" {
			want = 0.5
		}
		if r.Score != want {
			t.Fatalf("%s: the score moved to %v with the nudge off", r.ID, r.Score)
		}
	}
}

func TestApplyAuthorityKeepsTheRerankedHeadFirst(t *testing.T) {
	t.Setenv("BRAIN_AUTHORITY_BOOST", "")
	// The first two hits were scored by the reranker (logits), the rest by fusion:
	// the two scales are ordered separately, a boosted tail hit cannot jump the head.
	pool := poolOf("a", 3.0, "b", -1.0, "c", 0.02, "d", 0.019)
	got := applyAuthority(pool, map[string]docInfo{"d": bankDoc(AuthorityPrimary), "b": bankDoc(AuthorityPrimary)}, 2)
	if poolIDs(got) != "a,b,d,c" {
		t.Fatalf("order = %s", poolIDs(got))
	}
	// head out of range is clamped, never a panic
	_ = applyAuthority(poolOf("a", 1.0), map[string]docInfo{"a": bankDoc(AuthorityPrimary)}, 99)
	_ = applyAuthority(poolOf("a", 1.0), map[string]docInfo{"a": bankDoc(AuthorityPrimary)}, -3)
}

func TestApplyAuthorityWithoutBankChunksIsUntouched(t *testing.T) {
	pool := poolOf("a", 0.3, "b", 0.9, "c", 0.1)
	got := applyAuthority(pool, nil, 0)
	if poolIDs(got) != "a,b,c" || got[0].Score != 0.3 || got[1].Score != 0.9 {
		t.Fatalf("a pool without bank chunks was changed: %v", got)
	}
}

func TestDocumentInputValidate(t *testing.T) {
	ok := DocumentInput{Namespace: "ns", Text: "hello"}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	if exact := (DocumentInput{Namespace: "ns", Text: strings.Repeat("a", docMaxBytes)}); exact.validate() != nil {
		t.Fatal("a text of exactly 1 MiB must be accepted")
	}
	if exact := (DocumentInput{Namespace: "ns", Text: "x", Title: strings.Repeat("é", docMaxTitle)}); exact.validate() != nil {
		t.Fatal("a title is limited in characters, not bytes")
	}
	bad := map[string]DocumentInput{
		"no namespace":    {Text: "x"},
		"blank namespace": {Namespace: "  ", Text: "x"},
		"no text":         {Namespace: "ns"},
		"blank text":      {Namespace: "ns", Text: " \n\t "},
		"NUL":             {Namespace: "ns", Text: "a\x00b"},
		"invalid UTF-8":   {Namespace: "ns", Text: "a\xffb"},
		"over 1 MiB":      {Namespace: "ns", Text: strings.Repeat("a", docMaxBytes+1)},
		"long ref":        {Namespace: "ns", Text: "x", Ref: strings.Repeat("r", docMaxRef+1)},
		"long title":      {Namespace: "ns", Text: "x", Title: strings.Repeat("é", docMaxTitle+1)},
		"long uri":        {Namespace: "ns", Text: "x", URI: strings.Repeat("u", docMaxURI+1)},
		"bad authority":   {Namespace: "ns", Text: "x", Authority: "supreme"},
		"huge metadata":   {Namespace: "ns", Text: "x", Metadata: map[string]any{"k": strings.Repeat("v", docMaxMeta)}},
		"unencodable":     {Namespace: "ns", Text: "x", Metadata: map[string]any{"k": make(chan int)}},
		// Postgres cannot store a NUL byte in a text parameter (22021) or \u0000 in jsonb
		// (22P05): both must be a 400 here, not a 503 from the database.
		"NUL namespace": {Namespace: "n\x00s", Text: "x"},
		"NUL ref":       {Namespace: "ns", Text: "x", Ref: "a\x00b"},
		"NUL title":     {Namespace: "ns", Text: "x", Title: "a\x00b"},
		"NUL uri":       {Namespace: "ns", Text: "x", URI: "http://a\x00b"},
		"bad UTF-8 ref": {Namespace: "ns", Text: "x", Ref: "a\xffb"},
		"NUL in meta":   {Namespace: "ns", Text: "x", Metadata: map[string]any{"k": "a\x00b"}},
		"NUL meta key":  {Namespace: "ns", Text: "x", Metadata: map[string]any{"a\x00b": 1}},
		"NUL nested":    {Namespace: "ns", Text: "x", Metadata: map[string]any{"k": []any{map[string]any{"j": "\x00"}}}},
	}
	for name, in := range bad {
		if err := in.validate(); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	// the same limits hold for a label change and for the list filter (both fail before the database is used)
	nul, id := "a\x00b", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	var st Store
	for name, p := range map[string]DocumentPatch{
		"patch NUL title": {Title: &nul},
		"patch NUL uri":   {URI: &nul},
		"patch NUL meta":  {Metadata: map[string]any{"k": nul}},
	} {
		if _, err := st.UpdateDocument(context.Background(), id, p, true); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	for name, q := range map[string]DocumentQuery{
		"list NUL query":     {Namespace: "ns", Q: nul},
		"list NUL namespace": {Namespace: nul},
	} {
		if _, err := st.ListDocuments(context.Background(), q); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	n := DocumentInput{Namespace: " ns ", Ref: " r ", Title: " t ", URI: " u ", Text: "x", Authority: "Official"}
	if err := n.validate(); err != nil || n.Namespace != "ns" || n.Ref != "r" || n.Title != "t" || n.URI != "u" || n.Authority != AuthorityPrimary {
		t.Fatalf("normalisation: %+v, %v", n, err)
	}
}

func TestReservedForBank(t *testing.T) {
	id := "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	for _, in := range []MemoryInput{
		{SourceKind: documentSourceKind},
		{SourceRef: kbRef(id, 0)},
		{SourceRef: "  kbdoc:whatever"},
		{SourceKind: documentSourceKind, SourceRef: "x"},
	} {
		if err := reservedForBank(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%+v: err = %v, want ErrInvalidInput", in, err)
		}
	}
	for _, in := range []MemoryInput{
		{}, {SourceKind: "manual"}, {SourceKind: "note", SourceRef: "note:abc"}, {SourceRef: "db:release:42"},
		{SourceRef: "kbdoc"}, {SourceRef: "x kbdoc:y"}, {SourceKind: "Knowledge_Document2"},
	} {
		if err := reservedForBank(in); err != nil {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if err := reservedForBank(MemoryInput{SourceKind: documentSourceKind, SourceRef: kbRef(id, 0), fromBank: true}); err != nil {
		t.Errorf("the bank's own write was refused: %v", err)
	}
}

func TestPreferredOfPutsAuthorityFirst(t *testing.T) {
	now := time.Now()
	old := memFacts{ID: "old", SourceKind: documentSourceKind, Importance: 0.3, ValidAt: now.AddDate(-2, 0, 0), Authority: 2}
	fresh := memFacts{ID: "fresh", SourceKind: "manual", Importance: 0.9, ValidAt: now}
	// A primary document beats a newer, more important, hand-written memory…
	pref, cred := preferredOf(old, fresh, now)
	if pref != "old" {
		t.Fatalf("preferred = %s, want the primary document", pref)
	}
	if a, _ := cred["authority"].(map[string]string); a["a"] != AuthorityPrimary || a["b"] != AuthorityNote {
		t.Fatalf("the credibility breakdown does not show the authority: %v", cred)
	}
	if rule, _ := cred["rule"].(string); !strings.HasPrefix(rule, "authority first") {
		t.Fatalf("rule = %q", rule)
	}
	// …in either position…
	if pref, _ := preferredOf(fresh, old, now); pref != "old" {
		t.Fatalf("preferred = %s with the sides swapped", pref)
	}
	// …a secondary one beats a note-level one…
	old.Authority, fresh.Authority = 1, 0
	if pref, _ := preferredOf(old, fresh, now); pref != "old" {
		t.Fatalf("secondary did not beat note level: %s", pref)
	}
	// …and equal authority falls back to the credibility score.
	old.Authority = 0
	pref, cred = preferredOf(old, fresh, now)
	if pref != "fresh" || cred["authority"] != nil {
		t.Fatalf("equal authority: preferred %s, breakdown %v", pref, cred)
	}
}

func TestDefaultTitle(t *testing.T) {
	long := strings.Repeat("é", 200)
	for _, c := range []struct{ ref, text, want string }{
		{"", "# Heading one\nbody", "Heading one"},
		{"", "\n\n   ## Spaces  \n", "Spaces"},
		{"kb/p.md", "  \n", "kb/p.md"},
		{"", "", "Untitled document"},
		{"", long, strings.Repeat("é", 120)},
	} {
		if got := defaultTitle(c.ref, c.text); got != c.want {
			t.Errorf("defaultTitle(%q, %.20q) = %q, want %q", c.ref, c.text, got, c.want)
		}
	}
}

func TestDocLockKey(t *testing.T) {
	keys := map[string]bool{}
	for _, k := range []string{
		docLockKey("ns", "r", "sha"), docLockKey("ns", "r2", "sha"), docLockKey("ns2", "r", "sha"),
		docLockKey("ns", "", "sha"), docLockKey("ns", "", "sha2"), docLockKey("ns", "", "r"),
	} {
		if keys[k] {
			t.Errorf("duplicate lock key %q", k)
		}
		keys[k] = true
	}
	// With a ref the text does not matter (a new version of the same document waits
	// for the old one); without a ref the text is the identity.
	if docLockKey("ns", "r", "a") != docLockKey("ns", "r", "b") {
		t.Error("two versions of one ref must share a lock")
	}
	if docLockKey("ns", "", "a") == docLockKey("ns", "", "b") {
		t.Error("two different ref-less texts must not share a lock")
	}
}
