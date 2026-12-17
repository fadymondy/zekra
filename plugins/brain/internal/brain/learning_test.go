package brain

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Database-backed tests of the learning layer (TEST_DATABASE_URL, see harness_test.go).

func (f *fix) experience(ns, kind, subject, summary, lesson string) *ExperienceResult {
	f.t.Helper()
	res, err := f.svc.Store.RecordExperience(context.Background(), ExperienceInput{
		Namespace: ns, Kind: kind, Subject: subject, Summary: summary, Lesson: lesson, OwnerAgentID: "tester",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func TestRecordExperienceValidatesAndRedacts(t *testing.T) {
	f := newFix(t)
	ns, ctx := f.ns("exp"), context.Background()
	for name, in := range map[string]ExperienceInput{
		"no namespace": {Kind: ExpToolFailure, Subject: "x", Summary: "y"},
		"bad kind":     {Namespace: ns, Kind: "fact", Subject: "x", Summary: "y"},
		"no subject":   {Namespace: ns, Kind: ExpToolFailure, Summary: "y"},
		"no summary":   {Namespace: ns, Kind: ExpToolFailure, Subject: "x"},
		"bad outcome":  {Namespace: ns, Kind: ExpToolFailure, Subject: "x", Summary: "y", Outcome: "meh"},
	} {
		if _, err := f.svc.Store.RecordExperience(ctx, in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	secret := "sk-ant-api03-" + strings.Repeat("Ab1", 12)
	res, err := f.svc.Store.RecordExperience(ctx, ExperienceInput{
		Namespace: ns, Kind: ExpToolFailure, Subject: "deploy-cli", Summary: "401 with token " + secret,
		Lesson: "rotate the key", Outcome: "failed", Evidence: map[string]string{"code": "401", "header": "Authorization: " + secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	var content, meta string
	db, _ := f.svc.Store.db(ctx)
	if err := db.QueryRow(`SELECT content, metadata::text FROM memories WHERE id = $1::uuid`, res.ID).Scan(&content, &meta); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, secret) || strings.Contains(meta, secret) {
		t.Fatalf("a secret reached the stored experience:\ncontent=%s\nmeta=%s", content, meta)
	}
	if !strings.HasPrefix(content, "[tool_failure] deploy-cli:") || !strings.Contains(meta, `"experience_kind": "tool_failure"`) {
		t.Errorf("stored as %q / %s", content, meta)
	}
	var network, ntype string
	_ = db.QueryRow(`SELECT network, memory_type FROM memories WHERE id = $1::uuid`, res.ID).Scan(&network, &ntype)
	if network != "experience" || ntype != "episodic" {
		t.Errorf("network/type = %s/%s", network, ntype)
	}
}

func TestListExperiencesFilters(t *testing.T) {
	f := newFix(t)
	ns, ctx := f.ns("explist"), context.Background()
	f.experience(ns, ExpToolFailure, "Playwright", "timeout", "wait")
	f.experience(ns, ExpToolFailure, "curl", "tls", "cacert")
	f.experience(ns, ExpUserCorrection, "playwright", "wrong port", "ask")
	f.seedMemory(ns, "an ordinary memory that is not an experience")

	all, err := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: ns})
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %d, %v (an ordinary memory is not an experience)", len(all), err)
	}
	byKind, _ := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: ns, Kinds: []string{ExpToolFailure}})
	bySubject, _ := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: ns, Subjects: []string{" PLAYWRIGHT"}})
	both, _ := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: ns, Kinds: []string{ExpToolFailure}, Subjects: []string{"playwright"}})
	other, _ := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: f.ns("elsewhere")})
	if len(byKind) != 2 || len(bySubject) != 2 || len(both) != 1 || len(other) != 0 {
		t.Fatalf("by kind %d, by subject %d, both %d, other brain %d", len(byKind), len(bySubject), len(both), len(other))
	}
	if both[0].Lesson != "wait" || both[0].Kind != ExpToolFailure {
		t.Errorf("read back %+v", both[0])
	}
	if _, err := f.svc.Store.ListExperiences(ctx, ExperienceFilter{Namespace: ns, Kinds: []string{"nope"}}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("bad kind filter: %v", err)
	}
}

func TestMentalModelLifecycle(t *testing.T) {
	f := newFix(t)
	ns, ctx := f.ns("mm"), context.Background()
	st := f.svc.Store

	if _, err := st.DefineMentalModel(ctx, MentalModelInput{Namespace: ns, Name: "Bad Name"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := st.DefineMentalModel(ctx, MentalModelInput{Namespace: ns, Name: "ok", Kinds: []string{"fact"}}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad kind: %v", err)
	}
	m, err := st.DefineMentalModel(ctx, MentalModelInput{Namespace: ns, Name: "tool-pitfalls", Question: "Which tools fail?", Kinds: []string{ExpToolFailure}})
	if err != nil || m.Version != 0 || m.Content != "" {
		t.Fatalf("define: %+v %v", m, err)
	}

	// Nothing recorded yet: nothing to write.
	res, err := st.Reflect(ctx, ns, "tool-pitfalls", "tester")
	if err != nil || len(res) != 1 || res[0].Changed || res[0].Reason != "no_experiences" {
		t.Fatalf("empty reflect: %+v %v", res, err)
	}

	f.experience(ns, ExpToolFailure, "playwright", "timeout on click", "wait for the selector first")
	e2 := f.experience(ns, ExpToolFailure, "playwright", "timeout again", "wait for the selector first")
	f.experience(ns, ExpUserCorrection, "dates", "wrong format", "use 17 Dec 2026") // out of this model's scope
	if e2.ModelsToRefresh != 1 {
		t.Errorf("modelsToRefresh = %d, want 1", e2.ModelsToRefresh)
	}
	if list, _ := st.ListMentalModels(ctx, ns); len(list) != 1 || list[0].Pending != 2 || list[0].Content != "" {
		t.Fatalf("list = %+v (2 pending in scope, no text in a list)", list)
	}

	res, err = st.Reflect(ctx, ns, "tool-pitfalls", "tester")
	if err != nil || !res[0].Changed || res[0].Version != 1 || res[0].SourceCount != 2 || res[0].Engine != "extractive" {
		t.Fatalf("first reflect: %+v %v", res, err)
	}
	got, _ := st.GetMentalModel(ctx, ns, "tool-pitfalls")
	if !strings.Contains(got.Content, "- playwright (2×") || strings.Contains(got.Content, "dates") || got.Pending != 0 || got.MemoryID != res[0].MemoryID {
		t.Fatalf("model = %+v", got)
	}

	// The text is a belief memory, derived from the experiences, found by recall like any memory.
	db, _ := st.db(ctx)
	var network, memType, ref string
	_ = db.QueryRow(`SELECT network, memory_type, source_ref FROM memories WHERE id = $1::uuid`, got.MemoryID).Scan(&network, &memType, &ref)
	_ = db.QueryRow(`SELECT metadata->>'origin_ref' FROM memories WHERE id = $1::uuid`, got.MemoryID).Scan(&ref)
	if network != "belief" || memType != "procedural" || ref != "mental_model:tool-pitfalls" {
		t.Errorf("model memory = %s/%s/%s", network, memType, ref)
	}
	if n := f.count(`SELECT count(*) FROM memory_derivations WHERE derived_id = $1 AND derived_kind = 'memory'`, got.MemoryID); n != 2 {
		t.Errorf("derived from %d experiences, want 2", n)
	}
	if _, ok := f.recallIDs(ns, got.Content, false)[got.MemoryID]; !ok {
		t.Fatal("recall did not return the mental model")
	}

	// Nothing new: nothing rewritten.
	res, _ = st.Reflect(ctx, ns, "tool-pitfalls", "tester")
	if res[0].Changed || res[0].Reason != "unchanged" || res[0].Version != 1 {
		t.Fatalf("second reflect: %+v", res)
	}

	// A new experience in scope: a new version that supersedes the old memory.
	f.experience(ns, ExpToolFailure, "curl", "tls error", "")
	res, _ = st.Reflect(ctx, ns, "", "tester") // all models
	if len(res) != 1 || !res[0].Changed || res[0].Version != 2 || res[0].SourceCount != 3 || res[0].MemoryID == got.MemoryID {
		t.Fatalf("third reflect: %+v", res)
	}
	if n := f.count(`SELECT count(*) FROM memories WHERE id = $1::uuid AND invalid_at IS NOT NULL`, got.MemoryID); n != 1 {
		t.Error("the old text was not retired")
	}
	// The model's text is whatever live chunks the note has now; the model points at the first.
	var live bool
	_ = db.QueryRow(`SELECT invalid_at IS NULL FROM memories WHERE id = $1::uuid`, res[0].MemoryID).Scan(&live)
	if !live {
		t.Error("the model points at a retired memory")
	}
	if n := f.count(`SELECT count(*) FROM memory_derivations WHERE derived_id = $1 AND derived_kind = 'memory'`, res[0].MemoryID); n != 3 {
		t.Errorf("refreshed model derived from %d experiences, want 3", n)
	}
	if _, ok := f.recallIDs(ns, "playwright curl tool failures", false)[res[0].MemoryID]; !ok {
		t.Error("recall did not return the refreshed model")
	}

	// Re-defining keeps the text and the version.
	m, err = st.DefineMentalModel(ctx, MentalModelInput{Namespace: ns, Name: "tool-pitfalls", Question: "Changed?", Kinds: []string{ExpToolFailure}})
	if err != nil || m.Version != 2 || m.Question != "Changed?" || m.Content == "" {
		t.Fatalf("redefine: %+v %v", m, err)
	}

	// Delete: the model is gone and its memory retired; the experiences stay.
	if err := st.DeleteMentalModel(ctx, ns, "tool-pitfalls"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetMentalModel(ctx, ns, "tool-pitfalls"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM memories WHERE namespace = $1 AND metadata->>'origin_ref' = 'mental_model:tool-pitfalls' AND invalid_at IS NULL`, ns); n != 0 {
		t.Error("the model's memory is still live")
	}
	if list, _ := st.ListExperiences(ctx, ExperienceFilter{Namespace: ns}); len(list) != 4 {
		t.Errorf("experiences left = %d, want 4", len(list))
	}
	if err := st.DeleteMentalModel(ctx, ns, "tool-pitfalls"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

type fakeReflector struct {
	text string
	err  error
	got  *ReflectRequest
}

func (r *fakeReflector) Name() string { return "fake-llm" }
func (r *fakeReflector) Reflect(_ context.Context, req ReflectRequest) (string, error) {
	r.got = &req
	return r.text, r.err
}

func TestReflectorSeamAndFallback(t *testing.T) {
	f := newFix(t)
	ns, ctx := f.ns("refl"), context.Background()
	st := f.svc.Store
	if _, err := st.DefineMentalModel(ctx, MentalModelInput{Namespace: ns, Name: "m"}); err != nil {
		t.Fatal(err)
	}
	f.experience(ns, ExpUserFeedback, "tone", "too long", "be brief")

	rf := &fakeReflector{err: errors.New("provider down")}
	RegisterReflector(st.k, rf)
	res, err := st.Reflect(ctx, ns, "m", "tester")
	if err != nil || !res[0].Changed || res[0].Engine != "extractive" || rf.got == nil || len(rf.got.Experiences) != 1 {
		t.Fatalf("a failing reflector must fall back to the extractive text: %+v %v", res, err)
	}
	f.experience(ns, ExpUserFeedback, "tone", "still too long", "be brief")
	rf.err, rf.text = nil, "Be brief. Always."
	res, _ = st.Reflect(ctx, ns, "m", "tester")
	got, _ := st.GetMentalModel(ctx, ns, "m")
	if !res[0].Changed || res[0].Engine != "fake-llm" || got.Content != "Be brief. Always." {
		t.Fatalf("reflector text: %+v %q", res, got.Content)
	}
	if !strings.Contains(rf.got.Previous, "# Mental model: m") {
		t.Errorf("the reflector was not given the previous text: %q", rf.got.Previous)
	}
}

func TestLearningRESTAccess(t *testing.T) {
	f := newFix(t)
	ns := f.ns("rest")
	body := map[string]any{"namespace": ns, "kind": "tool_failure", "subject": "curl", "summary": "tls error", "lesson": "use --cacert"}

	if rec := f.do(req{method: "POST", path: "/api/brain/experiences", body: body}); rec.Code != 401 && rec.Code != 403 {
		t.Fatalf("anonymous write: %d %s", rec.Code, rec.Body)
	}
	// The first signed-in write creates (claims) the brain; after that it belongs to its owner.
	rec := f.do(req{method: "POST", path: "/api/brain/experiences", body: body, user: "u-admin"})
	if rec.Code != 200 || decodeMap(t, rec)["kind"] != "tool_failure" {
		t.Fatalf("record: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/experiences", body: body, user: "u-carol"}); rec.Code != 403 {
		t.Fatalf("a caller without access wrote an experience: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/experiences", user: "u-admin", body: map[string]any{"namespace": ns, "kind": "fact", "subject": "x", "summary": "y"}}); rec.Code != 400 {
		t.Fatalf("bad kind: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "GET", path: "/api/brain/experiences?namespace=" + ns, user: "u-carol"}); rec.Code != 403 {
		t.Fatalf("a caller without access listed experiences: %d", rec.Code)
	}
	rec = f.do(req{method: "GET", path: "/api/brain/experiences?namespace=" + ns + "&kind=tool_failure&subject=CURL", user: "u-admin"})
	var list struct{ Experiences []Experience }
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Experiences) != 1 || list.Experiences[0].Lesson != "use --cacert" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	def := map[string]any{"namespace": ns, "name": "pitfalls", "question": "q", "kinds": []string{"tool_failure"}}
	if rec := f.do(req{method: "POST", path: "/api/brain/mental-models", body: def, user: "u-carol"}); rec.Code != 403 {
		t.Fatalf("define without access: %d", rec.Code)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/mental-models", body: def, user: "u-admin"}); rec.Code != 200 {
		t.Fatalf("define: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/mental-models/reflect", body: map[string]any{"namespace": ns}, user: "u-carol"}); rec.Code != 403 {
		t.Fatalf("reflect without access: %d", rec.Code)
	}
	rec = f.do(req{method: "POST", path: "/api/brain/mental-models/reflect", body: map[string]any{"namespace": ns, "name": "pitfalls"}, user: "u-admin"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"changed":true`) {
		t.Fatalf("reflect: %d %s", rec.Code, rec.Body)
	}
	rec = f.do(req{method: "GET", path: "/api/brain/mental-models?namespace=" + ns + "&name=pitfalls", user: "u-admin"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "use --cacert") {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(req{method: "GET", path: "/api/brain/mental-models?namespace=" + ns + "&name=nope", user: "u-admin"}); rec.Code != 404 {
		t.Fatalf("missing model: %d", rec.Code)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/mental-models/delete", body: map[string]any{"namespace": ns, "name": "pitfalls"}, user: "u-carol"}); rec.Code != 403 {
		t.Fatalf("delete without access: %d", rec.Code)
	}
	if rec := f.do(req{method: "POST", path: "/api/brain/mental-models/delete", body: map[string]any{"namespace": ns, "name": "pitfalls"}, user: "u-admin"}); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
}
