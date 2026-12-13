package brain

/*
Reporting and moderation (moderation.go), end to end against a real database (TEST_DATABASE_URL, see harness_test.go).

User A shares a brain and a note; user B (a member) reports the note; a moderator disables it; B can no longer reach it
through the web/REST API, sync, the graph, REST recall, MCP recall (ACL token AND OAuth-connected app) — while A still can.
Also: the brain-level disable, remove, dismiss, restore, rate limit, duplicate, own-content, role gates, owner notice with the
appeal address, the audit log, and that a presentation share link of a disabled brain stops opening.
*/

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const modNeedle = "Offending" // appears only in the offending note's title (recall results start with the title)

// modClean empties the moderation tables of earlier runs (the rate limit counts rows per reporter) and again when the test ends.
func (f *fix) modClean() {
	f.t.Helper()
	wipe := func() {
		db, _ := f.svc.Store.db(context.Background())
		for _, q := range []string{
			`DELETE FROM content_reports WHERE reporter_user_id IN ('u-alice','u-bob','u-carol') OR namespace LIKE $1`,
			`DELETE FROM moderation_audit WHERE namespace LIKE $1`,
			`DELETE FROM brain_moderation WHERE namespace LIKE $1`,
		} {
			if strings.Count(q, "$1") > 0 {
				_, _ = db.Exec(q, f.prefix+"%")
			} else {
				_, _ = db.Exec(q)
			}
		}
	}
	wipe()
	f.t.Cleanup(wipe)
}

func (f *fix) modNote(ns, user, title string) Note {
	f.t.Helper()
	rec := f.do(req{method: "POST", path: "/api/notes", user: user,
		body: map[string]any{"namespace": ns, "title": title, "body": "The quokka schedule is confidential. " + title}})
	if rec.Code != http.StatusCreated {
		f.t.Fatalf("create note: %d %s", rec.Code, rec.Body)
	}
	return noteOf(f.t, rec.Body.Bytes())
}

func (f *fix) recallBody(user, ns string) string {
	f.t.Helper()
	rec := f.do(req{method: "POST", path: "/api/brain/recall", user: user, body: map[string]any{"namespace": ns, "query": "quokka", "limit": 10}})
	return http.StatusText(rec.Code) + " " + rec.Body.String() // the status stays in the haystack: a denial never looks like "nothing found"
}

func (f *fix) report(user, kind, target, reason string) *httptest.ResponseRecorder {
	return f.do(req{method: "POST", path: "/api/reports", user: user,
		body: map[string]any{"targetKind": kind, "targetId": target, "reason": reason, "details": "test"}})
}

func (f *fix) mcpToken(token, tool string, args map[string]any) string {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	hr := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(string(body)))
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("X-Zekra-Token", token)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, hr)
	return w.Body.String()
}

func TestModerationEndToEndNote(t *testing.T) {
	f := newOAuthFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.brain
	f.dir.users["u-mod"] = []string{"moderator"}
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "viewer", "u-alice")
	_ = f.svc.Store.SetMember(ctx, ns, "u-carol", "viewer", "u-alice")

	n1 := f.modNote(ns, "u-alice", "Offending note")
	n2 := f.modNote(ns, "u-alice", "Harmless note")

	// B's ACL token for MCP, and B's OAuth-connected app.
	agent := f.ns("bobbot")
	tok, _ := f.svc.Store.CreateToken(ctx, agent, "bob-bot", false)
	_, _ = f.svc.Store.Share(ctx, ns, agent, true, false)
	f.owner = "u-bob"
	_, bobAccess, _ := f.fullFlow(ScopeRead, []string{ns})
	f.owner = "u-alice"

	// Before: B sees everything, everywhere.
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-bob"}); rec.Code != 200 {
		t.Fatalf("before: B GET note %d", rec.Code)
	}
	if b := f.recallBody("u-bob", ns); !strings.Contains(b, modNeedle) {
		t.Fatalf("before: REST recall misses the note: %s", b)
	}
	if b := f.mcpToken(tok.Token, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); !strings.Contains(b, modNeedle) {
		t.Fatalf("before: MCP (token) recall misses the note: %s", b)
	}
	if res, isErr := f.call(bobAccess, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); isErr || !strings.Contains(toJSON(res), modNeedle) {
		t.Fatalf("before: MCP (OAuth) recall misses the note: %v", res)
	}

	// --- report -----------------------------------------------------------------------------------------------
	if rec := f.report("u-alice", "note", n1.ID, "spam"); rec.Code != http.StatusForbidden {
		t.Errorf("reporting your own note: %d, want 403", rec.Code)
	}
	if rec := f.report("u-bob", "note", n1.ID, "bogus"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad reason: %d, want 400", rec.Code)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/reports", token: tok.Token, body: map[string]any{"targetKind": "note", "targetId": n1.ID, "reason": "spam"}}); rec.Code != http.StatusForbidden {
		t.Errorf("a token cannot report: %d, want 403", rec.Code)
	}
	rec := f.report("u-bob", "note", n1.ID, "harassment")
	if rec.Code != http.StatusCreated {
		t.Fatalf("B reports: %d %s", rec.Code, rec.Body)
	}
	rep := decodeMap(t, rec)
	repID, _ := rep["id"].(string)
	if rec := f.report("u-bob", "note", n1.ID, "harassment"); rec.Code != http.StatusOK || decodeMap(t, rec)["duplicate"] != true {
		t.Errorf("same reporter, same target: %d %s, want the same report back", rec.Code, rec.Body)
	}
	if n := f.count(`SELECT count(*) FROM content_reports WHERE target_id=$1`, n1.ID); n != 1 {
		t.Fatalf("%d report rows, want 1", n)
	}
	if rec := f.report("u-carol", "note", n1.ID, "other"); rec.Code != http.StatusCreated {
		t.Errorf("a second reporter: %d", rec.Code)
	}
	// The report records reason, details, reporter, target and time.
	var reason, details, reporter, kind, target string
	var at any
	db, _ := f.svc.Store.db(ctx)
	_ = db.QueryRow(`SELECT reason, details, reporter_user_id, target_kind, target_id, created_at FROM content_reports WHERE id=$1`, repID).Scan(&reason, &details, &reporter, &kind, &target, &at)
	if reason != "harassment" || details != "test" || reporter != "u-bob" || kind != "note" || target != n1.ID || at == nil {
		t.Fatalf("stored report: %s %s %s %s %s %v", reason, details, reporter, kind, target, at)
	}

	// --- the queue is for moderators ---------------------------------------------------------------------------
	for _, u := range []string{"u-bob", "u-alice", "u-carol"} {
		if rec := f.fix.do(req{method: "GET", path: "/api/moderation/reports", user: u}); rec.Code != http.StatusForbidden {
			t.Errorf("%s lists the queue: %d, want 403", u, rec.Code)
		}
		if rec := f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + repID + "/resolve", user: u, body: map[string]any{"action": "disable"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s resolves: %d, want 403", u, rec.Code)
		}
	}
	rec = f.fix.do(req{method: "GET", path: "/api/moderation/reports", user: "u-mod"})
	var q struct {
		Reports []Report `json:"reports"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &q)
	if rec.Code != 200 || len(q.Reports) < 2 || q.Reports[0].Target == nil || q.Reports[0].Target.Title == "" {
		t.Fatalf("moderator queue: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/moderation/reports/" + repID, user: "u-mod"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Offending note") {
		t.Fatalf("open the target: %d %s", rec.Code, rec.Body)
	}

	// --- DISABLE ------------------------------------------------------------------------------------------------
	rec = f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + repID + "/resolve", user: "u-mod",
		body: map[string]any{"action": "disable", "note": "harassing text"}})
	if rec.Code != 200 {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body)
	}
	if n := f.count(`SELECT count(*) FROM content_reports WHERE target_id=$1 AND status='disabled'`, n1.ID); n != 2 {
		t.Errorf("both open reports of the note must close with the decision, got %d", n)
	}

	// B: nothing, anywhere.
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-bob"}); rec.Code != http.StatusNotFound {
		t.Errorf("B GET note: %d, want 404", rec.Code)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID + "/versions", user: "u-bob"}); rec.Code != http.StatusNotFound {
		t.Errorf("B GET versions: %d, want 404", rec.Code)
	}
	list := f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: "u-bob"}).Body.String()
	if strings.Contains(list, n1.ID) || strings.Contains(list, "Offending") || !strings.Contains(list, n2.ID) {
		t.Errorf("B note list must hide the disabled note and keep the other: %s", list)
	}
	sync := f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns + "&since=1970-01-01T00:00:00Z", user: "u-bob"}).Body.String()
	var pg struct{ Notes []Note }
	_ = json.Unmarshal([]byte(sync), &pg)
	seen := false
	for _, n := range pg.Notes {
		if n.ID == n1.ID {
			seen = true
			if !n.Deleted || n.Title != "" || n.Body != "" {
				t.Errorf("the sync entry of the disabled note must be a bare tombstone: %+v", n)
			}
		}
	}
	if !seen || strings.Contains(sync, modNeedle) {
		t.Errorf("B sync must carry a tombstone for the disabled note and no trace of its text: %s", sync)
	}
	if b := f.recallBody("u-bob", ns); strings.Contains(b, modNeedle) {
		t.Errorf("B REST recall still returns the note: %s", b)
	}
	if b := f.mcpToken(tok.Token, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); strings.Contains(b, modNeedle) {
		t.Errorf("B MCP (token) recall still returns the note: %s", b)
	}
	if res, _ := f.call(bobAccess, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); strings.Contains(toJSON(res), modNeedle) {
		t.Errorf("B MCP (OAuth) recall still returns the note: %v", res)
	}
	if g := f.fix.do(req{method: "GET", path: "/api/brain/graph?namespace=" + ns, user: "u-bob"}).Body.String(); strings.Contains(g, "Offending") {
		t.Errorf("B graph still shows the note node: %s", g)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/brain/memories?namespace=" + ns, user: "u-bob"}); strings.Contains(rec.Body.String(), modNeedle) {
		t.Errorf("B memory explorer still returns the note")
	}
	if rec := f.report("u-bob", "note", n1.ID, "spam"); rec.Code != http.StatusNotFound {
		t.Errorf("reporting a note you can no longer see: %d, want 404", rec.Code)
	}

	// A: still can (the note, her notes), but not write to it.
	rec = f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-alice"})
	if rec.Code != 200 || noteOf(t, rec.Body.Bytes()).ModerationStatus != ModDisabled {
		t.Errorf("A GET note: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "PUT", path: "/api/notes/" + n1.ID, user: "u-alice", body: map[string]any{"body": "edited"}}); rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), appealEmail()) {
		t.Errorf("A edits a disabled note: %d %s, want 423 naming the appeal address", rec.Code, rec.Body)
	}
	if !strings.Contains(f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: "u-alice"}).Body.String(), n1.ID) {
		t.Errorf("A's own list must keep the note")
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-admin"}); rec.Code != 200 {
		t.Errorf("admin GET note: %d", rec.Code)
	}
	// The other note is untouched, for B too.
	if b := f.recallBody("u-bob", ns); !strings.Contains(b, "Harmless") {
		t.Errorf("the other note must still be recalled by B: %s", b)
	}

	// The owner was told, with the appeal address, in English and Arabic; the audit log has every step.
	var texts string
	f.svc.pusher().wg.Wait()
	_ = db.QueryRow(`SELECT texts::text FROM brain_notifications WHERE user_id='u-alice' AND kind='moderation' ORDER BY created_at DESC LIMIT 1`).Scan(&texts)
	if !strings.Contains(texts, appealEmail()) || !strings.Contains(texts, "Offending note") || !strings.Contains(texts, "تعطيل") {
		t.Errorf("owner notice: %q", texts)
	}
	if n := f.count(`SELECT count(*) FROM moderation_audit WHERE target_id=$1 AND action IN ('report','disable')`, n1.ID); n != 4 {
		t.Errorf("audit rows (2 reports + 2 disables) = %d", n)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/moderation/audit", user: "u-mod"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "disable") {
		t.Errorf("audit endpoint: %d", rec.Code)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/me/moderation", user: "u-alice"}); !strings.Contains(rec.Body.String(), n1.ID) || !strings.Contains(rec.Body.String(), appealEmail()) {
		t.Errorf("the owner's moderation page: %s", rec.Body)
	}

	// --- RESTORE (an upheld appeal) -----------------------------------------------------------------------------
	rec = f.fix.do(req{method: "POST", path: "/api/moderation/restore", user: "u-mod", body: map[string]any{"targetKind": "note", "targetId": n1.ID, "note": "appeal upheld"}})
	if rec.Code != 200 {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-bob"}); rec.Code != 200 {
		t.Errorf("after restore B GET note: %d", rec.Code)
	}
	if b := f.recallBody("u-bob", ns); !strings.Contains(b, modNeedle) {
		t.Errorf("after restore the note must be recalled again: %s", b)
	}

	// --- REMOVE: the author does not see it either ---------------------------------------------------------------
	rec = f.report("u-carol", "note", n1.ID, "illegal")
	rid2, _ := decodeMap(t, rec)["id"].(string)
	if rec := f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + rid2 + "/resolve", user: "u-admin", body: map[string]any{"action": "remove"}}); rec.Code != 200 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-alice"}); rec.Code != http.StatusNotFound {
		t.Errorf("a REMOVED note is hidden from its author too: %d", rec.Code)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n1.ID, user: "u-admin"}); rec.Code != 200 {
		t.Errorf("an admin still opens a removed note: %d", rec.Code)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/moderation/reports/" + rid2, user: "u-mod"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Offending note") {
		t.Errorf("a moderator still opens a removed note's report: %d %s", rec.Code, rec.Body)
	}

	// --- DISMISS leaves content alone ----------------------------------------------------------------------------
	rec = f.report("u-bob", "note", n2.ID, "spam")
	rid3, _ := decodeMap(t, rec)["id"].(string)
	if rec := f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + rid3 + "/resolve", user: "u-mod", body: map[string]any{"action": "dismiss"}}); rec.Code != 200 {
		t.Fatalf("dismiss: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes/" + n2.ID, user: "u-bob"}); rec.Code != 200 {
		t.Errorf("a dismissed report must leave the note visible: %d", rec.Code)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + rid3 + "/resolve", user: "u-mod", body: map[string]any{"action": "dismiss"}}); rec.Code != http.StatusConflict {
		t.Errorf("resolving twice: %d, want 409", rec.Code)
	}
}

func TestModerationEndToEndBrain(t *testing.T) {
	f := newOAuthFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.brain
	f.dir.users["u-mod"] = []string{"moderator"}
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "editor", "u-alice")
	f.modNote(ns, "u-alice", "Brain note")
	agent := f.ns("brainbot")
	tok, _ := f.svc.Store.CreateToken(ctx, agent, "brain-bot", false)
	_, _ = f.svc.Store.Share(ctx, ns, agent, true, true)
	f.owner = "u-bob"
	_, bobAccess, _ := f.fullFlow(ScopeRead+" "+ScopeWrite, []string{ns + "+w"})
	f.owner = "u-alice"

	// a public share link of the brain's presentation opens until the brain is disabled
	t.Setenv("PRESENTATIONS_SHARE_BASE", "https://app.zekra.test")
	t.Setenv("VAULT_KEY", strings.Repeat("0a", 32))
	t.Cleanup(func() { f.exec(`DELETE FROM presentations WHERE namespace LIKE $1`, f.prefix+"%") })
	code, deck := f.createPres("u-alice", ns, "deck", presFixture(t, "deck"))
	if code != 201 {
		t.Fatalf("presentation fixture: %d %v", code, deck)
	}
	shRec := f.fix.do(req{method: "POST", path: "/api/presentations/" + deck["id"].(string) + "/share", user: "u-alice", body: map[string]any{"label": "public"}})
	if shRec.Code != 201 {
		t.Fatalf("share fixture: %d %s", shRec.Code, shRec.Body)
	}
	linkTok := decodeMap(t, shRec)["token"].(string)
	pubN := 0
	pub := func() int {
		pubN++
		return f.fix.do(req{method: "GET", path: "/api/p/" + linkTok, headers: map[string]string{"X-Forwarded-For": "10.9.0." + string(rune('0'+pubN))}}).Code
	}
	if pub() != 200 {
		t.Fatalf("before: the public link must open: %d", pub())
	}

	rec := f.report("u-bob", "brain", ns, "illegal")
	if rec.Code != http.StatusCreated {
		t.Fatalf("report brain: %d %s", rec.Code, rec.Body)
	}
	repID, _ := decodeMap(t, rec)["id"].(string)
	if rec := f.report("u-alice", "brain", ns, "spam"); rec.Code != http.StatusForbidden {
		t.Errorf("owner reports own brain: %d, want 403", rec.Code)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/moderation/reports/" + repID + "/resolve", user: "u-mod", body: map[string]any{"action": "disable"}}); rec.Code != 200 {
		t.Fatalf("disable brain: %d %s", rec.Code, rec.Body)
	}

	// B (editor) and every credential of B: out.
	for _, c := range []struct{ name, path string }{
		{"notes", "/api/notes?namespace=" + ns}, {"graph", "/api/brain/graph?namespace=" + ns},
	} {
		if rec := f.fix.do(req{method: "GET", path: c.path, user: "u-bob"}); rec.Code != http.StatusForbidden {
			t.Errorf("B %s: %d, want 403", c.name, rec.Code)
		}
	}
	if st := f.fix.do(req{method: "GET", path: "/api/brain/stats", user: "u-bob"}).Body.String(); strings.Contains(st, ns) {
		t.Errorf("B stats still list the disabled brain: %s", st)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/brain/recall", user: "u-bob", body: map[string]any{"namespace": ns, "query": "quokka"}}); rec.Code != http.StatusForbidden {
		t.Errorf("B REST recall: %d, want 403", rec.Code)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/notes", user: "u-bob", body: map[string]any{"namespace": ns, "title": "x", "body": "y"}}); rec.Code != http.StatusForbidden {
		t.Errorf("B write: %d, want 403", rec.Code)
	}
	if b := f.mcpToken(tok.Token, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); strings.Contains(b, modNeedle) {
		t.Errorf("token MCP recall reaches a disabled brain: %s", b)
	}
	if _, isErr := f.call(bobAccess, "memory_recall", map[string]any{"namespace": ns, "query": "quokka"}); !isErr {
		t.Errorf("OAuth MCP recall must be refused for a disabled brain")
	}
	if b := f.fix.do(req{method: "GET", path: "/api/brain/mine", user: "u-bob"}).Body.String(); strings.Contains(b, ns) {
		t.Errorf("B's brain list still has the disabled brain: %s", b)
	}
	if pub() == 200 {
		t.Errorf("the public share link of a disabled brain must stop opening")
	}
	// A (owner): can still read, not write; the admin sees everything.
	if rec := f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: "u-alice"}); rec.Code != 200 {
		t.Errorf("owner reads a disabled brain: %d", rec.Code)
	}
	if rec := f.fix.do(req{method: "POST", path: "/api/notes", user: "u-alice", body: map[string]any{"namespace": ns, "title": "x", "body": "y"}}); rec.Code != http.StatusForbidden {
		t.Errorf("owner writes to a disabled brain: %d, want 403", rec.Code)
	}
	if !strings.Contains(f.fix.do(req{method: "GET", path: "/api/brain/mine", user: "u-alice"}).Body.String(), `"moderation":"disabled"`) {
		t.Errorf("owner's brain list must flag the disabled brain")
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: "u-admin"}); rec.Code != 200 {
		t.Errorf("admin reads a disabled brain: %d", rec.Code)
	}

	// restore: everything returns, the link opens again
	if rec := f.fix.do(req{method: "POST", path: "/api/moderation/restore", user: "u-mod", body: map[string]any{"targetKind": "brain", "targetId": ns}}); rec.Code != 200 {
		t.Fatalf("restore brain: %d %s", rec.Code, rec.Body)
	}
	if rec := f.fix.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: "u-bob"}); rec.Code != 200 {
		t.Errorf("after restore B reads again: %d", rec.Code)
	}
	if pub() != 200 {
		t.Errorf("after restore the public link opens again")
	}
}

func TestModerationReportRateLimit(t *testing.T) {
	f := newFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.ns("rl")
	_ = f.svc.Store.SetMember(ctx, ns, "u-alice", "owner", "")
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "viewer", "")
	var ids []string
	for i := 0; i < reportsPerHour+1; i++ {
		ids = append(ids, f.modNote(ns, "u-alice", "rl note "+string(rune('a'+i))).ID)
	}
	for i := 0; i < reportsPerHour; i++ {
		if rec := f.report("u-bob", "note", ids[i], "spam"); rec.Code != http.StatusCreated {
			t.Fatalf("report %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := f.report("u-bob", "note", ids[reportsPerHour], "spam"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over the hourly limit: %d, want 429", rec.Code)
	}
	// a stranger (no access to the brain) cannot even probe it
	if rec := f.report("u-carol", "note", ids[0], "spam"); rec.Code != http.StatusNotFound {
		t.Errorf("a non-member reporting: %d, want 404", rec.Code)
	}
}

// ---- review round: fail closed, atomic decisions, serialized rate limit ---------------------------------------------

// A lookup fault must close a brain, not reopen it: with the moderation table unreadable, no one reads the brain.
func TestModerationLookupFaultFailsClosed(t *testing.T) {
	f := newFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.ns("fc")
	_ = f.svc.Store.SetMember(ctx, ns, "u-alice", "owner", "")
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "viewer", "")
	n := f.modNote(ns, "u-alice", "Closed on fault")
	tok, _ := f.svc.Store.CreateToken(ctx, f.ns("fcbot"), "fc-bot", false)
	_, _ = f.svc.Store.Share(ctx, ns, f.ns("fcbot"), true, false)
	if rec := f.do(req{method: "GET", path: "/api/notes/" + n.ID, user: "u-bob"}); rec.Code != 200 {
		t.Fatalf("before the fault B reads: %d", rec.Code)
	}
	f.exec(`ALTER TABLE brain_moderation RENAME TO brain_moderation_off`)
	t.Cleanup(func() { f.exec(`ALTER TABLE IF EXISTS brain_moderation_off RENAME TO brain_moderation`) })
	if st := f.svc.Store.brainModeration(ctx, ns); st == "" {
		t.Fatalf("a failed lookup answered \"not moderated\"")
	}
	for _, c := range []struct{ name, user string }{{"viewer", "u-bob"}, {"owner", "u-alice"}} {
		if rec := f.do(req{method: "GET", path: "/api/notes?namespace=" + ns, user: c.user}); rec.Code == 200 {
			t.Errorf("%s still lists notes while the moderation lookup is failing: %d", c.name, rec.Code)
		}
	}
	if ok, _ := f.svc.Store.CanRead(ctx, f.ns("fcbot"), ns); ok {
		t.Errorf("an access token reads a brain whose moderation status is unknown")
	}
	if b := f.mcpToken(tok.Token, "memory_recall", map[string]any{"namespace": ns, "query": "fault"}); strings.Contains(b, "Closed on fault") {
		t.Errorf("MCP recall answers while the moderation lookup is failing: %s", b)
	}
	f.exec(`ALTER TABLE brain_moderation_off RENAME TO brain_moderation`)
	if rec := f.do(req{method: "GET", path: "/api/notes/" + n.ID, user: "u-bob"}); rec.Code != 200 {
		t.Errorf("after the fault is gone B reads again: %d", rec.Code)
	}
}

// Two moderators resolving at once: exactly one wins, and the target, every report and the audit log agree on the outcome.
func TestModerationConcurrentResolution(t *testing.T) {
	f := newFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.ns("cc")
	f.dir.users["u-mod"] = []string{"moderator"}
	f.dir.users["u-mod2"] = []string{"moderator"}
	_ = f.svc.Store.SetMember(ctx, ns, "u-alice", "owner", "")
	for _, u := range []string{"u-bob", "u-carol"} {
		_ = f.svc.Store.SetMember(ctx, ns, u, "viewer", "")
	}
	resolve := func(mod, id, action string) int {
		return f.do(req{method: "POST", path: "/api/moderation/reports/" + id + "/resolve", user: mod, body: map[string]any{"action": action}}).Code
	}
	for i := 0; i < reportsPerHour-1; i++ { // one report per person per round stays under the hourly cap
		n := f.modNote(ns, "u-alice", "Race "+string(rune('a'+i)))
		r1 := decodeMap(t, f.report("u-bob", "note", n.ID, "spam"))["id"].(string)
		r2 := decodeMap(t, f.report("u-carol", "note", n.ID, "spam"))["id"].(string)
		acts := [][2]string{{"disable", "remove"}, {"disable", "dismiss"}}[i%2]
		ids := [][2]string{{r1, r2}, {r1, r1}}[i%2] // different reports of one target, then the SAME report
		var wg sync.WaitGroup
		codes := make([]int, 2)
		for j, mod := range []string{"u-mod", "u-mod2"} {
			wg.Add(1)
			go func() { defer wg.Done(); codes[j] = resolve(mod, ids[j], acts[j]) }()
		}
		wg.Wait()
		ok, conflict := 0, 0
		for _, c := range codes {
			switch c {
			case 200:
				ok++
			case 409:
				conflict++
			default:
				t.Fatalf("round %d: resolve answered %d", i, c)
			}
		}
		// dismiss + disable on DIFFERENT outcomes of the same report: one winner; for two reports of one target the
		// first decision closes both, so the second is a conflict too.
		if i%2 == 0 && (ok != 1 || conflict != 1) {
			t.Fatalf("round %d (two reports, one target): %d ok, %d conflict, want 1 and 1", i, ok, conflict)
		}
		if i%2 == 1 && (ok != 1 || conflict != 1) {
			t.Fatalf("round %d (one report twice): %d ok, %d conflict, want 1 and 1", i, ok, conflict)
		}
		var noteStatus string
		_ = f.svc.Store.mustDB(t).QueryRow(`SELECT COALESCE(moderation_status,'') FROM notes WHERE id=$1`, n.ID).Scan(&noteStatus)
		rows := f.countStrings(`SELECT status FROM content_reports WHERE target_id=$1 ORDER BY created_at`, n.ID)
		for k, st := range rows {
			switch {
			case st == "open":
				// only a dismissal of ONE report leaves the other reporter's report open
				if !(i%2 == 1 && noteStatus == "" && k == 1) {
					t.Fatalf("round %d: a report is still open after the decision: %v (note %q)", i, rows, noteStatus)
				}
			case noteStatus != "" && st != noteStatus:
				t.Fatalf("round %d: note is %q but a report says %q", i, noteStatus, st)
			case noteStatus == "" && st != "dismissed":
				t.Fatalf("round %d: note is visible but a report says %q", i, st)
			}
		}
		decisions := f.count(`SELECT count(*) FROM moderation_audit WHERE target_id=$1 AND action IN ('disable','remove','dismiss')`, n.ID)
		closed := f.count(`SELECT count(*) FROM content_reports WHERE target_id=$1 AND status<>'open'`, n.ID)
		if decisions != closed {
			t.Fatalf("round %d: %d audit rows for %d closed reports", i, decisions, closed)
		}
	}
}

// An audit failure undoes the decision: nothing is hidden, the report stays open, no audit row is left.
func TestModerationAuditFailureRollsBack(t *testing.T) {
	f := newFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.ns("af")
	f.dir.users["u-mod"] = []string{"moderator"}
	_ = f.svc.Store.SetMember(ctx, ns, "u-alice", "owner", "")
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "viewer", "")
	f.exec(`ALTER TABLE moderation_audit DROP CONSTRAINT IF EXISTS moderation_audit_boom`)
	f.exec(`ALTER TABLE moderation_audit ADD CONSTRAINT moderation_audit_boom CHECK (note <> 'boom-audit') NOT VALID`)
	t.Cleanup(func() { f.exec(`ALTER TABLE moderation_audit DROP CONSTRAINT IF EXISTS moderation_audit_boom`) })

	n := f.modNote(ns, "u-alice", "Audit boom note")
	rid := decodeMap(t, f.report("u-bob", "note", n.ID, "spam"))["id"].(string)
	rec := f.do(req{method: "POST", path: "/api/moderation/reports/" + rid + "/resolve", user: "u-mod", body: map[string]any{"action": "disable", "note": "boom-audit"}})
	if rec.Code < 500 {
		t.Fatalf("an audit failure must fail the decision, got %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "GET", path: "/api/notes/" + n.ID, user: "u-bob"}); rec.Code != 200 {
		t.Errorf("the note was hidden although the decision failed: %d", rec.Code)
	}
	if st := f.count(`SELECT count(*) FROM content_reports WHERE id=$1::uuid AND status='open'`, rid); st != 1 {
		t.Errorf("the report must stay open")
	}
	if n := f.count(`SELECT count(*) FROM moderation_audit WHERE report_id=$1::uuid AND action='disable'`, rid); n != 0 {
		t.Errorf("a failed decision left %d audit rows", n)
	}
	if b := f.recallBody("u-bob", ns); !strings.Contains(b, "Audit boom note") {
		t.Errorf("recall lost the note although the decision failed: %s", b)
	}
	// with the failure gone the same report resolves normally
	f.exec(`ALTER TABLE moderation_audit DROP CONSTRAINT moderation_audit_boom`)
	if rec := f.do(req{method: "POST", path: "/api/moderation/reports/" + rid + "/resolve", user: "u-mod", body: map[string]any{"action": "disable", "note": "boom-audit"}}); rec.Code != 200 {
		t.Fatalf("retry after the failure: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "GET", path: "/api/notes/" + n.ID, user: "u-bob"}); rec.Code != 404 {
		t.Errorf("after the retry the note must be hidden: %d", rec.Code)
	}
	// a failing audit also undoes a restore
	f.exec(`ALTER TABLE moderation_audit ADD CONSTRAINT moderation_audit_boom CHECK (note <> 'boom-audit') NOT VALID`)
	rec = f.do(req{method: "POST", path: "/api/moderation/restore", user: "u-mod", body: map[string]any{"targetKind": "note", "targetId": n.ID, "note": "boom-audit"}})
	if rec.Code < 500 {
		t.Fatalf("restore with a failing audit: %d", rec.Code)
	}
	if rec := f.do(req{method: "GET", path: "/api/notes/" + n.ID, user: "u-bob"}); rec.Code != 404 {
		t.Errorf("a failed restore must leave the note hidden: %d", rec.Code)
	}
	// and a failing report audit means no report row
	f.exec(`DELETE FROM content_reports WHERE namespace=$1`, ns)
	f.exec(`ALTER TABLE moderation_audit DROP CONSTRAINT moderation_audit_boom`)
	f.exec(`ALTER TABLE moderation_audit ADD CONSTRAINT moderation_audit_boom CHECK (note <> 'spam') NOT VALID`)
	n2 := f.modNote(ns, "u-alice", "Second note")
	if rec := f.report("u-bob", "note", n2.ID, "spam"); rec.Code < 500 {
		t.Fatalf("report with a failing audit: %d", rec.Code)
	}
	if c := f.count(`SELECT count(*) FROM content_reports WHERE target_id=$1`, n2.ID); c != 0 {
		t.Errorf("a report without its audit row was stored")
	}
}

// Parallel submissions from one person cannot get past the hourly cap.
func TestModerationReportRateLimitParallel(t *testing.T) {
	f := newFix(t)
	f.modClean()
	ctx := context.Background()
	ns := f.ns("rlp")
	_ = f.svc.Store.SetMember(ctx, ns, "u-alice", "owner", "")
	_ = f.svc.Store.SetMember(ctx, ns, "u-bob", "viewer", "")
	const tries = 20
	testHookReportCounted = func() { time.Sleep(40 * time.Millisecond) }
	t.Cleanup(func() { testHookReportCounted = nil })
	ids := make([]string, tries)
	for i := range ids {
		ids[i] = f.modNote(ns, "u-alice", "rlp note "+string(rune('a'+i))).ID
	}
	codes := make([]int, tries)
	var wg sync.WaitGroup
	start := make(chan struct{}) // everyone fires at once
	for i := range ids {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; codes[i] = f.report("u-bob", "note", ids[i], "spam").Code }()
	}
	close(start)
	wg.Wait()
	created, limited := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("unexpected status %d in %v", c, codes)
		}
	}
	if created != reportsPerHour || limited != tries-reportsPerHour {
		t.Fatalf("%d created, %d limited, want exactly %d created: %v", created, limited, reportsPerHour, codes)
	}
	if n := f.count(`SELECT count(*) FROM content_reports WHERE reporter_user_id='u-bob' AND namespace=$1`, ns); n != reportsPerHour {
		t.Fatalf("%d report rows, want %d", n, reportsPerHour)
	}
}

func (s *Store) mustDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := s.db(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func (f *fix) countStrings(q string, args ...any) []string {
	f.t.Helper()
	rows, err := f.svc.Store.mustDB(f.t).Query(q, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}
