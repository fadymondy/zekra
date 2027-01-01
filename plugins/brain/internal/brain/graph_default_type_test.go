package brain

import (
	"context"
	"net/http"
	"testing"
)

func (f *fix) entityTypeRegistered(ns, name string) bool {
	return f.count(`SELECT count(*) FROM entity_types WHERE namespace=$1 AND name=$2`, ns, name) == 1
}

// entity_create with the documented minimum (namespace + name) on a brain whose ontology has never
// registered the default type: it must work, and register that type, instead of rejecting its own default.
func TestCreateEntityDefaultTypeOnANewBrain(t *testing.T) {
	f := newFix(t)
	ns := f.ns("dflt")
	ctx := context.Background()
	if f.entityTypeRegistered(ns, defaultLinkType) {
		t.Fatal("precondition: the default type must not be registered yet")
	}
	e, err := f.svc.Store.CreateEntity(ctx, ns, "Synthetic entity", "", "", false)
	if err != nil {
		t.Fatalf("default type rejected: %v", err)
	}
	if e.Type != defaultLinkType {
		t.Fatalf("type = %q, want %q", e.Type, defaultLinkType)
	}
	if !f.entityTypeRegistered(ns, defaultLinkType) {
		t.Fatal("the default type was used but not registered")
	}
	// the same name a second time is still a conflict, not a type error
	if _, err := f.svc.Store.CreateEntity(ctx, ns, "Synthetic entity", "", "", false); err == nil {
		t.Fatal("duplicate name accepted")
	}
}

// Naming the default type is the same as omitting it; any other unknown type still needs create_type.
func TestCreateEntityExplicitDefaultTypeAndUnknownTypes(t *testing.T) {
	f := newFix(t)
	ns := f.ns("dflt2")
	ctx := context.Background()
	if _, err := f.svc.Store.CreateEntity(ctx, ns, "Named default", defaultLinkType, "", false); err != nil {
		t.Fatalf("explicit %q rejected: %v", defaultLinkType, err)
	}
	if _, err := f.svc.Store.CreateEntity(ctx, ns, "Unknown type", "unknown_fixture_type", "", false); err == nil {
		t.Fatal("an unknown type was accepted without create_type")
	}
	if f.entityTypeRegistered(ns, "unknown_fixture_type") {
		t.Fatal("a rejected call registered the type")
	}
	if _, err := f.svc.Store.CreateEntity(ctx, ns, "Unknown type", "unknown_fixture_type", "", true); err != nil {
		t.Fatalf("create_type:true rejected: %v", err)
	}
	if !f.entityTypeRegistered(ns, "unknown_fixture_type") {
		t.Fatal("create_type:true did not register the type")
	}
}

// entity_update moving an entity to the default type on a brain that never registered it.
func TestUpdateEntityToTheDefaultType(t *testing.T) {
	f := newFix(t)
	ns := f.ns("dflt3")
	ctx := context.Background()
	e, err := f.svc.Store.CreateEntity(ctx, ns, "Mover", "custom_kind", "", true)
	if err != nil {
		t.Fatal(err)
	}
	typ := defaultLinkType
	got, _, err := f.svc.Store.UpdateEntity(ctx, e.ID, EntityPatch{Type: &typ}, NoteAuthor{})
	if err != nil || got.Type != defaultLinkType {
		t.Fatalf("update to the default type: %v %+v", err, got)
	}
	other := "another_unknown_kind"
	if _, _, err := f.svc.Store.UpdateEntity(ctx, e.ID, EntityPatch{Type: &other}, NoteAuthor{}); err == nil {
		t.Fatal("update to an unknown type accepted without create_type")
	}
}

// The REST call an MCP entity_create makes: namespace + name only.
func TestEntityCreateOverHTTPWithMinimumArguments(t *testing.T) {
	f := newFix(t)
	ns := f.ns("dflt4")
	f.exec(`INSERT INTO brain_members (namespace, user_id, role) VALUES ($1,'u-alice','owner')`, ns)
	rec := f.do(req{method: "POST", path: "/api/brain/entities", user: "u-alice", body: map[string]any{"namespace": ns, "name": "Minimum"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := decodeMap(t, rec)["entity_type"]; got != defaultLinkType && decodeMap(t, rec)["type"] != defaultLinkType {
		t.Fatalf("type not the default: %v", decodeMap(t, rec))
	}
	rec = f.do(req{method: "POST", path: "/api/brain/entities", user: "u-alice", body: map[string]any{"namespace": ns, "name": "Odd", "entity_type": "not_registered"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown type over HTTP: status %d: %s", rec.Code, rec.Body)
	}
}
