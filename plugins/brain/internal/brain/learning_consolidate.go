package brain

// The pure half of the learning layer: what an experience is, how experiences are
// grouped, and how a mental model's text is written from them. Nothing here touches
// the database, so it is tested without one (learning_consolidate_test.go).
//
// Credit: the idea of typed experiences that are consolidated into standing,
// evidence-backed "mental models" that the agent can read instead of rediscovering
// them every session comes from Hindsight (https://github.com/hindsightai/hindsight,
// MIT, © Hindsight AI / Vectorize). This is an independent implementation on
// Zekra's own tables and write pipeline; no Hindsight code is used. See
// docs/learning.md.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Experience kinds. An experience is something that HAPPENED to the agent and has a
// lesson in it (Hindsight's "experiences" memory type), as opposed to a fact about
// the world.
const (
	ExpToolFailure    = "tool_failure"    // a tool call failed or returned something unusable
	ExpUserCorrection = "user_correction" // the user corrected the agent
	ExpTaskFailure    = "task_failure"    // a task did not reach its goal
	ExpTaskSuccess    = "task_success"    // an approach that worked
	ExpUserFeedback   = "user_feedback"   // praise, preference or complaint that is not a correction
)

// ExperienceKinds lists the accepted kinds, in the order a mental model shows them.
var ExperienceKinds = []string{ExpUserCorrection, ExpToolFailure, ExpTaskFailure, ExpUserFeedback, ExpTaskSuccess}

var expKindSet = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range ExperienceKinds {
		m[k] = true
	}
	return m
}()

// validExperienceKind reports whether k is one of ExperienceKinds.
func validExperienceKind(k string) bool { return expKindSet[k] }

// expSection is the heading a kind is grouped under in a mental model.
var expSection = map[string]string{
	ExpUserCorrection: "Corrections to apply",
	ExpToolFailure:    "Tools that fail, and what to do instead",
	ExpTaskFailure:    "Approaches that did not work",
	ExpUserFeedback:   "Preferences and feedback",
	ExpTaskSuccess:    "What works",
}

// expImportance is the salience a kind starts with (a correction by the user is the
// strongest signal there is; a success the weakest).
var expImportance = map[string]float64{
	ExpUserCorrection: 0.85,
	ExpToolFailure:    0.65,
	ExpTaskFailure:    0.65,
	ExpUserFeedback:   0.6,
	ExpTaskSuccess:    0.45,
}

// Limits. A mental model is a page an agent boots with, not an archive.
const (
	maxExperiencesPerReflect = 500
	maxModelBullets          = 40
	maxModelLessons          = 3
	maxModelSources          = 100
	maxFieldRunes            = 2000
	maxSubjectRunes          = 120
	recencyHalfLifeDays      = 30.0
)

// Experience is one stored experience as read back from the memories table.
type Experience struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Subject  string         `json:"subject"`
	Summary  string         `json:"summary"`
	Lesson   string         `json:"lesson,omitempty"`
	Outcome  string         `json:"outcome,omitempty"`
	Agent    string         `json:"agent,omitempty"`
	Session  string         `json:"session,omitempty"`
	Evidence map[string]any `json:"evidence,omitempty"`
	At       time.Time      `json:"at"`
}

var spaceRun = regexp.MustCompile(`\s+`)

// learnText trims, collapses whitespace and cuts at max runes.
func learnText(s string, max int) string {
	s = strings.TrimSpace(spaceRun.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max])) + "…"
	}
	return s
}

// subjectKey is how two experiences are recognised as being about the same thing:
// the subject, lower-cased and with runs of whitespace collapsed.
func subjectKey(s string) string {
	return strings.ToLower(spaceRun.ReplaceAllString(strings.TrimSpace(s), " "))
}

// experienceContent is the text that is stored (embedded, searched, shown) for an experience.
func experienceContent(kind, subject, summary, lesson, outcome string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s: %s", kind, subject, summary)
	if outcome != "" {
		fmt.Fprintf(&b, " Outcome: %s.", strings.TrimRight(outcome, "."))
	}
	if lesson != "" {
		fmt.Fprintf(&b, " Lesson: %s", lesson)
	}
	return b.String()
}

// modelGroup is the experiences of one kind about one subject.
type modelGroup struct {
	Kind    string
	Subject string // the spelling of the most recent experience
	Count   int
	First   time.Time
	Last    time.Time
	Lessons []string // the distinct lessons, most recent first
	Latest  string   // the summary of the most recent experience
	Weight  float64
}

// groupExperiences groups by (kind, subject) and weights each group: every
// experience counts 1, halved for each recencyHalfLifeDays it is older than now,
// so a failure that keeps happening outranks one that happened once long ago.
func groupExperiences(exps []Experience, now time.Time) []modelGroup {
	type key struct{ kind, subj string }
	idx := map[key]*modelGroup{}
	// Newest first, so the first lesson / summary seen is the most recent one.
	sorted := append([]Experience(nil), exps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].At.Equal(sorted[j].At) {
			return sorted[i].At.After(sorted[j].At)
		}
		return sorted[i].ID < sorted[j].ID
	})
	var order []key
	for _, e := range sorted {
		k := key{e.Kind, subjectKey(e.Subject)}
		g, ok := idx[k]
		if !ok {
			g = &modelGroup{Kind: e.Kind, Subject: e.Subject, First: e.At, Last: e.At, Latest: e.Summary}
			idx[k] = g
			order = append(order, k)
		}
		g.Count++
		if e.At.Before(g.First) {
			g.First = e.At
		}
		age := now.Sub(e.At).Hours() / 24
		if age < 0 {
			age = 0
		}
		g.Weight += math.Pow(0.5, age/recencyHalfLifeDays)
		if l := learnText(e.Lesson, maxFieldRunes); l != "" && len(g.Lessons) < maxModelLessons && !containsFold(g.Lessons, l) {
			g.Lessons = append(g.Lessons, l)
		}
	}
	out := make([]modelGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *idx[k])
	}
	return out
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// extractiveReflect writes the text of a mental model from its experiences with no
// language model: one section per kind, one bullet per (kind, subject), the groups
// that recur and are recent first. It is deterministic: the same experiences and the
// same now give the same text, so an unchanged brain never rewrites its models.
// bullets is how many (kind, subject) groups made it into the text.
func extractiveReflect(name, question string, exps []Experience, now time.Time) (text string, bullets int) {
	groups := groupExperiences(exps, now)
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].Weight != groups[j].Weight {
			return groups[i].Weight > groups[j].Weight
		}
		if !groups[i].Last.Equal(groups[j].Last) {
			return groups[i].Last.After(groups[j].Last)
		}
		return subjectKey(groups[i].Subject) < subjectKey(groups[j].Subject)
	})
	if len(groups) > maxModelBullets {
		groups = groups[:maxModelBullets]
	}
	byKind := map[string][]modelGroup{}
	for _, g := range groups {
		byKind[g.Kind] = append(byKind[g.Kind], g)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Mental model: %s\n", name)
	if q := learnText(question, maxFieldRunes); q != "" {
		fmt.Fprintf(&b, "Question: %s\n", q)
	}
	fmt.Fprintf(&b, "Built from %d experience(s). Each line shows how many recorded experiences back it.\n", len(exps))
	for _, kind := range ExperienceKinds {
		gs := byKind[kind]
		if len(gs) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n", expSection[kind])
		for _, g := range gs {
			bullets++
			fmt.Fprintf(&b, "- %s (%d×, last %s)", g.Subject, g.Count, g.Last.UTC().Format("2006-01-02"))
			switch {
			case len(g.Lessons) == 1:
				fmt.Fprintf(&b, ": %s", g.Lessons[0])
			case len(g.Lessons) > 1:
				fmt.Fprintf(&b, ": %s", strings.Join(g.Lessons, " / "))
			default:
				fmt.Fprintf(&b, ": %s", learnText(g.Latest, 300))
			}
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), bullets
}

// modelHash is the fingerprint of a model's text: an unchanged text is not written again.
func modelHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// modelNameRE: a mental model's name is a slug.
var modelNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// modelSourceRef is the identity of the memory that holds a model's text. Retain
// treats a source_ref as the identity of a record, so a refresh supersedes exactly
// that memory (and what was derived from the old one is marked stale), never a
// look-alike.
func modelSourceRef(name string) string { return "mental_model:" + name }

// cleanList trims, drops empties and duplicates, and keeps at most max entries.
func cleanList(in []string, max int) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = learnText(s, maxSubjectRunes)
		k := strings.ToLower(s)
		if s == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
		if len(out) == max {
			break
		}
	}
	return out
}
