package brain

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func exp(id, kind, subject, summary, lesson string, ago time.Duration) Experience {
	return Experience{ID: id, Kind: kind, Subject: subject, Summary: summary, Lesson: lesson, At: t0.Add(-ago)}
}

func TestExperienceKinds(t *testing.T) {
	for _, k := range ExperienceKinds {
		if !validExperienceKind(k) || expSection[k] == "" || expImportance[k] <= 0 || expImportance[k] > 1 {
			t.Errorf("kind %q is not fully described", k)
		}
	}
	if validExperienceKind("") || validExperienceKind("TOOL_FAILURE") || validExperienceKind("fact") {
		t.Error("an unknown kind was accepted")
	}
	if expImportance[ExpUserCorrection] <= expImportance[ExpTaskSuccess] {
		t.Error("a correction must weigh more than a success")
	}
}

func TestGroupExperiencesCountsAndWeighsRecency(t *testing.T) {
	day := 24 * time.Hour
	exps := []Experience{
		exp("a", ExpToolFailure, "Playwright", "timeout on click", "wait for the selector first", 1*day),
		exp("b", ExpToolFailure, "playwright ", "timeout again", "wait for the selector first", 3*day),
		exp("c", ExpToolFailure, "curl", "tls error", "", 200*day),
		exp("d", ExpUserCorrection, "playwright", "user said use the other port", "ask which port", 2*day),
	}
	gs := groupExperiences(exps, t0)
	if len(gs) != 3 {
		t.Fatalf("(kind, subject) groups = %d, want 3: %+v", len(gs), gs)
	}
	by := map[string]modelGroup{}
	for _, g := range gs {
		by[g.Kind+"/"+subjectKey(g.Subject)] = g
	}
	pw := by[ExpToolFailure+"/playwright"]
	if pw.Count != 2 || len(pw.Lessons) != 1 || pw.Subject != "Playwright" {
		t.Fatalf("playwright group = %+v (subject spelling of the NEWEST experience, one distinct lesson)", pw)
	}
	if !(pw.Weight > 1.5 && pw.Weight < 2) {
		t.Errorf("two recent experiences weigh %.3f, want just under 2", pw.Weight)
	}
	if curl := by[ExpToolFailure+"/curl"]; curl.Weight >= 0.05 {
		t.Errorf("an experience 200 days old weighs %.3f, want ~0", curl.Weight)
	}
	if !pw.Last.Equal(t0.Add(-day)) || !pw.First.Equal(t0.Add(-3*day)) {
		t.Errorf("first/last = %v / %v", pw.First, pw.Last)
	}
}

func TestExtractiveReflectIsDeterministicAndSectioned(t *testing.T) {
	day := 24 * time.Hour
	exps := []Experience{
		exp("1", ExpToolFailure, "playwright", "timeout on click", "wait for the selector first", 1*day),
		exp("2", ExpToolFailure, "playwright", "timeout again", "wait for the selector first", 2*day),
		exp("3", ExpToolFailure, "curl", "tls error behind the proxy", "", 40*day),
		exp("4", ExpUserCorrection, "dates", "wrote 12/17 for a UK reader", "use 17 Dec 2026", 3*day),
		exp("5", ExpTaskSuccess, "migrations", "applied in one transaction", "keep doing it", 4*day),
	}
	a, n := extractiveReflect("pitfalls", "What goes wrong?", exps, t0)
	b, _ := extractiveReflect("pitfalls", "What goes wrong?", append([]Experience(nil), exps[3:]...), t0)
	again, _ := extractiveReflect("pitfalls", "What goes wrong?", exps, t0)
	if a != again {
		t.Fatal("the same experiences and the same time must give the same text")
	}
	if a == b {
		t.Fatal("different experiences must give a different text")
	}
	if n != 4 {
		t.Errorf("bullets = %d, want 4", n)
	}
	for _, want := range []string{
		"# Mental model: pitfalls", "Question: What goes wrong?", "Built from 5 experience(s)",
		"## Corrections to apply", "- dates (1×, last 2026-12-14): use 17 Dec 2026",
		"- playwright (2×, last 2026-12-16): wait for the selector first",
		"- curl (1×, last 2026-11-07)", // no lesson: the latest summary stands in
		"tls error behind the proxy",
		"## What works",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("text lacks %q:\n%s", want, a)
		}
	}
	if strings.Index(a, "## Corrections to apply") > strings.Index(a, "## Tools that fail") ||
		strings.Index(a, "## Tools that fail") > strings.Index(a, "## What works") {
		t.Errorf("sections are out of order:\n%s", a)
	}
	if strings.Contains(a, "## Approaches that did not work") {
		t.Error("an empty section must not be written")
	}
	// A recurring failure outranks a one-off of the same age.
	if strings.Index(a, "- playwright") > strings.Index(a, "- curl") {
		t.Errorf("the recurring failure must come first:\n%s", a)
	}
	if modelHash(a) == modelHash(b) || modelHash(a) != modelHash(again) {
		t.Error("modelHash does not track the text")
	}
}

func TestExtractiveReflectCaps(t *testing.T) {
	var exps []Experience
	for i := 0; i < 80; i++ {
		exps = append(exps, exp(string(rune('a'+i%26))+string(rune('a'+i/26)), ExpToolFailure, "tool-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "broke", "lesson", time.Duration(i)*time.Hour))
	}
	text, n := extractiveReflect("big", "", exps, t0)
	if n != maxModelBullets || strings.Count(text, "\n- ") != maxModelBullets {
		t.Errorf("bullets = %d / %d, want %d", n, strings.Count(text, "\n- "), maxModelBullets)
	}
	if strings.Contains(text, "Question:") {
		t.Error("no question, no Question line")
	}
	// Three or more distinct lessons about one subject: at most maxModelLessons are kept.
	var many []Experience
	for i, l := range []string{"l1", "l2", "l3", "l4", "l5"} {
		many = append(many, exp(l, ExpUserFeedback, "tone", "s", l, time.Duration(i)*time.Hour))
	}
	g := groupExperiences(many, t0)
	if len(g) != 1 || len(g[0].Lessons) != maxModelLessons || g[0].Lessons[0] != "l1" {
		t.Errorf("lessons = %+v", g)
	}
}

func TestExperienceContentAndText(t *testing.T) {
	got := experienceContent(ExpToolFailure, "curl", "tls error", "use --cacert", "failed")
	if got != "[tool_failure] curl: tls error Outcome: failed. Lesson: use --cacert" {
		t.Errorf("content = %q", got)
	}
	if got := experienceContent(ExpTaskSuccess, "x", "worked", "", ""); got != "[task_success] x: worked" {
		t.Errorf("content = %q", got)
	}
	if got := learnText("  a \n\t b  ", 10); got != "a b" {
		t.Errorf("learnText = %q", got)
	}
	if got := learnText("abcdefghij", 4); got != "abcd…" {
		t.Errorf("learnText cut = %q", got)
	}
}

func TestModelNamesAndScope(t *testing.T) {
	for _, ok := range []string{"a", "tool-pitfalls", "user_prefs", "a1"} {
		if !modelNameRE.MatchString(ok) {
			t.Errorf("%q should be a valid name", ok)
		}
	}
	for _, bad := range []string{"", "-a", "A", "has space", "a/b", "a.b", strings.Repeat("a", 65)} {
		if modelNameRE.MatchString(bad) {
			t.Errorf("%q should be refused", bad)
		}
	}
	m := &MentalModel{Kinds: []string{ExpToolFailure}, Subjects: []string{"Playwright "}}
	if !m.inScope(ExpToolFailure, "  playwright") || m.inScope(ExpUserCorrection, "playwright") || m.inScope(ExpToolFailure, "curl") {
		t.Error("scope = kind AND subject, case- and space-insensitive")
	}
	if !(&MentalModel{}).inScope(ExpTaskSuccess, "anything") {
		t.Error("an empty scope takes everything")
	}
	if got := cleanList([]string{" a ", "A", "", "b", "c"}, 2); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("cleanList = %v", got)
	}
	if modelSourceRef("x") != "mental_model:x" {
		t.Error("source ref")
	}
}
