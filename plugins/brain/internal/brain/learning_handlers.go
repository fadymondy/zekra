package brain

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// REST surface of the learning layer (learning.go). Same gates as the rest of the brain:
// reading needs read access to the brain, anything that writes needs write access.

// POST /api/brain/experiences  { namespace, kind, subject, summary, lesson?, outcome?, evidence?, session?, ref? }
func (s *Service) RecordExperienceHandler(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Namespace  string            `json:"namespace"`
		Kind       string            `json:"kind"`
		Subject    string            `json:"subject"`
		Summary    string            `json:"summary"`
		Lesson     string            `json:"lesson"`
		Outcome    string            `json:"outcome"`
		Evidence   map[string]string `json:"evidence"`
		Session    string            `json:"session"`
		Ref        string            `json:"ref"`
		OccurredAt *time.Time        `json:"occurredAt"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body"))
		return
	}
	if b.Namespace == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	if !s.canWriteOrClaim(r, b.Namespace) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+b.Namespace))
		return
	}
	res, err := s.Store.RecordExperience(r.Context(), ExperienceInput{
		Namespace: b.Namespace, Kind: b.Kind, Subject: b.Subject, Summary: b.Summary, Lesson: b.Lesson,
		Outcome: b.Outcome, Evidence: b.Evidence, Session: b.Session, Ref: b.Ref,
		OwnerAgentID: agentID(r), OccurredAt: b.OccurredAt,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	s.hub.publish("retain", map[string]any{"namespace": b.Namespace, "decision": res.Decision})
	writeJSON(w, http.StatusOK, res)
}

// GET /api/brain/experiences?namespace=&kind=a,b&subject=x,y&since=RFC3339&limit=
func (s *Service) ExperiencesHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns := q.Get("namespace")
	if ns == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	if !s.canRead(r, ns) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no read access to brain "+ns))
		return
	}
	f := ExperienceFilter{Namespace: ns, Kinds: splitCSV(q.Get("kind")), Subjects: splitCSV(q.Get("subject"))}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "since must be RFC 3339"))
			return
		}
		f.Since = &t
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "limit must be a positive integer"))
			return
		}
		f.Limit = n
	}
	list, err := s.Store.ListExperiences(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if list == nil {
		list = []Experience{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"experiences": list})
}

// POST /api/brain/mental-models  { namespace, name, question?, kinds?, subjects? }  — define or re-define
func (s *Service) DefineMentalModelHandler(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Namespace string   `json:"namespace"`
		Name      string   `json:"name"`
		Question  string   `json:"question"`
		Kinds     []string `json:"kinds"`
		Subjects  []string `json:"subjects"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body"))
		return
	}
	if b.Namespace == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	if !s.canWriteOrClaim(r, b.Namespace) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+b.Namespace))
		return
	}
	m, err := s.Store.DefineMentalModel(r.Context(), MentalModelInput{
		Namespace: b.Namespace, Name: b.Name, Question: b.Question, Kinds: b.Kinds, Subjects: b.Subjects, CreatedBy: agentID(r),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// GET /api/brain/mental-models?namespace=&name=   (no name: the list, without texts)
func (s *Service) MentalModelsHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns, name := q.Get("namespace"), q.Get("name")
	if ns == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	if !s.canRead(r, ns) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no read access to brain "+ns))
		return
	}
	if name != "" {
		m, err := s.Store.GetMentalModel(r.Context(), ns, name)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, m)
		return
	}
	list, err := s.Store.ListMentalModels(r.Context(), ns)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": list})
}

// POST /api/brain/mental-models/reflect  { namespace, name? }  — rebuild one model, or all of them
func (s *Service) ReflectHandler(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body"))
		return
	}
	if b.Namespace == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	if !s.canWrite(r, b.Namespace) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+b.Namespace))
		return
	}
	res, err := s.Store.Reflect(r.Context(), b.Namespace, strings.TrimSpace(b.Name), agentID(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, x := range res {
		if x.Changed {
			s.hub.publish("retain", map[string]any{"namespace": b.Namespace, "decision": "update"})
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

// POST /api/brain/mental-models/delete  { namespace, name }
func (s *Service) DeleteMentalModelHandler(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body"))
		return
	}
	if b.Namespace == "" || b.Name == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace and name are required"))
		return
	}
	if !s.canWrite(r, b.Namespace) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+b.Namespace))
		return
	}
	if err := s.Store.DeleteMentalModel(r.Context(), b.Namespace, b.Name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
