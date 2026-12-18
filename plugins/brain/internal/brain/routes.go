package brain

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// RegisterRoutes mounts the brain's HTTP surface. `secured` is the plugin's
// authentication gate (ZEKRA_REQUIRE_AUTH: session or token required); every
// handler additionally resolves its caller once (withCaller) and authorizes per
// brain in-handler. Kept here, not in the plugin package, so tests mount the
// exact same table.
func (s *Service) RegisterRoutes(r chi.Router, secured func(http.HandlerFunc) http.HandlerFunc) {
	if secured == nil {
		secured = func(h http.HandlerFunc) http.HandlerFunc { return h }
	}
	sec := func(h http.HandlerFunc) http.HandlerFunc { return secured(s.withCaller(h)) }

	// Health stays fully open (liveness probe).
	r.Get("/api/brain/ping", s.Ping)
	r.Get("/api/brain/events", sec(s.Events)) // realtime SSE, scoped per caller
	r.Get("/api/brain/stats", sec(s.Stats))
	r.Get("/api/brain/activity", sec(s.Activity))
	r.Get("/api/brain/namespaces", sec(s.Namespaces))
	r.Get("/api/brain/graph", sec(s.Graph))
	r.Post("/api/brain/recall", sec(s.Recall))
	r.Post("/api/brain/search", sec(s.Search))
	r.Post("/api/brain/retain", sec(s.Retain))
	r.Get("/api/brain/memory", sec(s.Get))
	// Insight screens (Overview / Memory explorer / Recalls / Agents) — read-only.
	r.Get("/api/brain/overview", sec(s.OverviewHandler))
	r.Get("/api/brain/memories", sec(s.MemoriesHandler))
	r.Get("/api/brain/memories/facets", sec(s.FacetsHandler))
	r.Get("/api/brain/memory/usage", sec(s.MemoryUsageHandler))
	r.Get("/api/brain/recalls", sec(s.RecallsHandler))
	r.Get("/api/brain/agents", sec(s.BrainAgentsHandler))
	r.Post("/api/brain/forget", sec(s.Forget))
	r.Post("/api/brain/dedup", sec(s.Dedup))
	// Graph plane — multi-hop traversal, typed neighbours, shortest path,
	// community detection and ontology discovery, all in Postgres.
	r.Post("/api/brain/graph/traverse", sec(s.TraverseHandler))
	// The spine: one entity's whole neighbourhood, grouped by role, in one call.
	r.Post("/api/brain/graph/spine", sec(s.SpineHandler))
	r.Get("/api/brain/graph/spine", sec(s.SpineHandler))
	r.Post("/api/brain/graph/neighbors", sec(s.NeighborsHandler))
	r.Post("/api/brain/graph/path", sec(s.PathHandler))
	r.Post("/api/brain/graph/communities", sec(s.CommunitiesHandler))
	// The tree view's top level: the brain's spine hubs (MH-306).
	r.Post("/api/brain/graph/roots", sec(s.RootsHandler))
	r.Get("/api/brain/graph/roots", sec(s.RootsHandler))
	r.Get("/api/brain/graph/ontology", sec(s.OntologyHandler))
	r.Post("/api/brain/share", sec(s.Share))
	r.Get("/api/brain/gaps", sec(s.Gaps))
	r.Post("/api/brain/gaps/resolve", sec(s.ResolveGap))
	// Contradictions between memories (conflicts.go): list + resolve.
	r.Get("/api/brain/conflicts", sec(s.ConflictsHandler))
	r.Post("/api/brain/conflicts/resolve", sec(s.ResolveConflictHandler))
	r.Get("/api/brain/provenance", sec(s.ProvenanceHandler))
	// Learning layer (learning.go): typed experiences and the mental models consolidated from them.
	r.Post("/api/brain/experiences", sec(s.RecordExperienceHandler))
	r.Get("/api/brain/experiences", sec(s.ExperiencesHandler))
	r.Post("/api/brain/mental-models", sec(s.DefineMentalModelHandler))
	r.Get("/api/brain/mental-models", sec(s.MentalModelsHandler))
	r.Post("/api/brain/mental-models/reflect", sec(s.ReflectHandler))
	r.Post("/api/brain/mental-models/delete", sec(s.DeleteMentalModelHandler))
	r.Get("/api/brain/brain", sec(s.BrainDetail))
	r.Get("/api/brain/export", sec(s.Export))
	r.Post("/api/brain/import", sec(s.Import))
	r.Post("/api/brain/brain/delete", sec(s.DeleteBrain))
	r.Post("/api/brain/memory/edit", sec(s.EditMemory))
	r.Get("/api/brain/tokens", sec(s.ListTokens))
	r.Post("/api/brain/tokens", sec(s.CreateToken))
	r.Post("/api/brain/tokens/revoke", sec(s.RevokeToken))
	r.Post("/api/brain/grant", sec(s.GrantBrain))
	r.Post("/api/brain/grant/revoke", sec(s.RevokeGrant))
	r.Post("/api/brain/session", sec(s.Session))
	// Live agent: chat with a selected brain.
	r.Post("/api/brain/chat", sec(s.Chat))
	// Per-brain secrets vault (reveal/write also do ACL in-handler).
	r.Get("/api/brain/secrets", sec(s.SecretsList))
	// GitHub note sync (MH-316). Admin-gated: it publishes a brain's contents.
	r.Get("/api/brain/notes/github", sec(s.GitHubSyncHandler))
	r.Put("/api/brain/notes/github", sec(s.SaveGitHubSyncHandler))
	r.Delete("/api/brain/notes/github", sec(s.DeleteGitHubSyncHandler))
	r.Post("/api/brain/notes/github/push", sec(s.PushGitHubSyncHandler))
	r.Post("/api/brain/secrets", sec(s.SecretPut))
	r.Post("/api/brain/secrets/reveal", sec(s.SecretReveal))
	r.Post("/api/brain/secrets/delete", sec(s.SecretDelete))
	// Data sources (connectors). Console CRUD is secured (session/token); the
	// webhook push path is NOT secured — it authenticates by its own X-Webhook-Secret.
	r.Get("/api/brain/datasources", sec(s.Datasources))
	r.Post("/api/brain/datasources", sec(s.CreateDatasource))
	r.Post("/api/brain/datasources/sync", sec(s.SyncDatasource))
	r.Post("/api/brain/datasources/delete", sec(s.DeleteDatasource))
	r.Post("/api/brain/datasources/rotate-secret", sec(s.RotateDatasourceSecret))
	r.Post("/api/brain/ingest/{id}", s.IngestWebhook)

	// Push notifications (MH-373; devices_handlers.go): the signed-in user's
	// devices. Session users only; /api/me/* is also behind RequireSession.
	r.Get("/api/me/device_tokens", sec(s.ListDeviceTokens))
	r.Post("/api/me/device_tokens", sec(s.RegisterDeviceToken))
	r.Post("/api/me/device_tokens/unregister", sec(s.UnregisterDeviceToken))
	r.Post("/api/me/device_tokens/test", sec(s.TestPush))

	// Notification center (MH-360; notifications_handlers.go): the signed-in
	// user's persisted inbox. Same caller rules as the device tokens above;
	// live updates ride GET /api/brain/events as the user-scoped "notification".
	r.Get("/api/me/notifications", sec(s.ListNotifications))
	r.Get("/api/me/notifications/unread", sec(s.UnreadNotificationCount))
	r.Post("/api/me/notifications/read", sec(s.MarkNotificationsRead))
	r.Delete("/api/me/notifications/{id}", sec(s.DeleteNotification))

	// Reporting + moderation of shared content (moderation.go).
	s.mountModeration(r, sec)

	// Presentations (presentations_handlers.go), incl. the public share view.
	s.mountPresentations(r, sec)

	// Brain membership (who may use which brain).
	r.Get("/api/brain/mine", sec(s.MyBrains))
	r.Post("/api/brain/brains", sec(s.CreateBrain))
	r.Get("/api/brain/members", sec(s.ListMembers))
	r.Post("/api/brain/members", sec(s.SetMember))
	r.Post("/api/brain/members/remove", sec(s.RemoveMember))

	// Brain profile (per-brain settings; profile.go).
	r.Get("/api/brain/profile", sec(s.GetProfile))
	r.Patch("/api/brain/profile", sec(s.PatchProfile))
	r.Post("/api/brain/profile/image", sec(s.UploadProfileImage))
	r.Delete("/api/brain/profile/image", sec(s.DeleteProfileImage))
	r.Get("/api/brain/profile/image/{ns}/{kind}", sec(s.ServeProfileImage))

	// Notes.
	// Inline note images (note_images.go): paste-to-upload writes here, and the
	// rendered markdown reads back through the content-addressed serve route.
	r.Post("/api/notes/image", sec(s.UploadNoteImage))
	r.Get("/api/notes/image/{ns}/{name}", sec(s.ServeNoteImage))
	s.mountMedia(r, sec)
	s.mountKnowledge(r, sec)
	go s.auditRetention() // ZEKRA_AUDIT_RETENTION_DAYS; returns at once when unset
	s.mountCamera(r, sec)
	r.Get("/api/notes", sec(s.ListNotes))
	r.Post("/api/notes", sec(s.CreateNote))
	r.Post("/api/notes/adopt", sec(s.AdoptNotes))
	r.Get("/api/notes/tags", sec(s.NoteTags))
	r.Get("/api/notes/{id}", sec(s.GetNote))
	r.Put("/api/notes/{id}", sec(s.UpdateNote))
	r.Delete("/api/notes/{id}", sec(s.DeleteNote))
	r.Get("/api/notes/{id}/versions", sec(s.NoteVersions))
	r.Post("/api/notes/{id}/restore", sec(s.RestoreNote))
	r.Post("/api/notes/{id}/append", sec(s.AppendNote))
	r.Get("/api/notes/{id}/related", sec(s.NoteRelated))
	r.Get("/api/notes/{id}/backlinks", sec(s.NoteBacklinks))

	// Graph editing: entities (nodes), edges, ontology. Notes are nodes too.
	r.Get("/api/brain/entities/search", sec(s.SearchEntitiesHandler))
	r.Post("/api/brain/entities/neighbors", sec(s.EntityNeighborsHandler))
	r.Post("/api/brain/entities/path", sec(s.EntityPathHandler))
	r.Post("/api/brain/entities", sec(s.CreateEntityHandler))
	r.Get("/api/brain/entities/{id}", sec(s.GetEntityHandler))
	r.Patch("/api/brain/entities/{id}", sec(s.UpdateEntityHandler))
	r.Delete("/api/brain/entities/{id}", sec(s.DeleteEntityHandler))
	r.Post("/api/brain/entities/{id}/note", sec(s.EntityNoteHandler))
	r.Post("/api/brain/edges", sec(s.CreateEdgeHandler))
	r.Patch("/api/brain/edges/{id}", sec(s.UpdateEdgeHandler))
	r.Delete("/api/brain/edges/{id}", sec(s.DeleteEdgeHandler))
	r.Get("/api/brain/ontology", sec(s.OntologyV2Handler))
	for _, k := range []struct {
		path string
		kind OntologyKind
	}{{"/api/brain/ontology/entity-types", KindEntityType}, {"/api/brain/ontology/edge-types", KindEdgeType}} {
		h := sec(s.ontologyWrite(k.kind))
		r.Post(k.path, h)
		r.Patch(k.path, h)
		r.Delete(k.path, h)
	}

	// OAuth 2.1 authorization server + the remote MCP endpoint. Their own
	// authentication (client auth, session consent, bearer tokens) applies.
	o := newOAuthServer(s)
	s.oauth = o
	o.mount(r)
	mcp := s.mcpEndpoint(o)
	r.Post("/api/mcp", mcp)
	r.Get("/api/mcp", mcp)
	r.Delete("/api/mcp", mcp)
	r.Options("/api/mcp", mcp)
	r.Get("/api/mcp/tools", s.mcpToolCatalog)
}
