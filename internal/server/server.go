// Package server wires the togo kernel with both interfaces (Huma REST/OpenAPI
// and gqlgen GraphQL) and returns a ready App. It lives in its own package so
// both cmd/api (serve) and feature tests can boot the exact same stack.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"strings"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	brainplugin "github.com/togo-framework/brain"
	"github.com/togo-framework/togo"

	"github.com/fadymondy/zekra/internal/account"
	accountschema "github.com/fadymondy/zekra/internal/account/schema"
	"github.com/fadymondy/zekra/internal/app"
	circlexoschema "github.com/fadymondy/zekra/internal/circlexo"
	graphgen "github.com/fadymondy/zekra/internal/graph/gen"
	"github.com/fadymondy/zekra/internal/graph/resolvers"
	_ "github.com/fadymondy/zekra/internal/plugins" // blank-imports installed plugins (togo install)
	"github.com/fadymondy/zekra/internal/rest"
	"github.com/fadymondy/zekra/internal/schemacheck"
)

// Boot builds the kernel + app and mounts REST, GraphQL, health, and SSE on the
// kernel router. It does not start listening — the caller calls Kernel.Serve.
func Boot() *app.App {
	k := togo.New()
	a := app.New(context.Background(), k)

	api := humachi.New(k.Router, huma.DefaultConfig("Zekra API", "0.1.0"))
	rest.RegisterRoutes(api, a)

	// Accounts around the togo auth plugin: email verification, password reset,
	// sign-in codes, 2FA, Google/Apple/GitHub, the account area, deletion, data
	// export, and the admin API (internal/account). No-op without Postgres.
	// Registered first so it is outermost: the account and auth-plugin CORS answer every OPTIONS
	// themselves, which would leave the public MCP/OAuth preflights bare (MH-459).
	k.UseMiddleware(brainplugin.PublicPreflight)
	acct := account.Mount(context.Background(), k, api, a.SQLDB)

	// The CircleXO hub (docs/circlexo.md): sign in with the hub, orgs as brains, plan limits, hub
	// MCP tokens. Off unless CIRCLEXO_ISSUER is set.
	installCircleXO(k, a, acct)

	gql := handler.NewDefaultServer(graphgen.NewExecutableSchema(graphgen.Config{
		Resolvers: &resolvers.Resolver{App: a},
	}))
	k.Router.Handle(k.Config.GraphQLPath, gql)
	k.Router.Handle("/graphql/play", playground.Handler("Zekra GraphQL", k.Config.GraphQLPath))

	schema = newSchemaChecker(a)
	brainplugin.ErrorLog(k)
	brainplugin.ErrorLogAllow(SchemaIdentifiers())
	k.Router.Get("/api/health", func(w http.ResponseWriter, r *http.Request) {
		healthHandler(k.Log, schemaOrNil())(w, r)
	})

	// Resource registry for the admin dashboard — auto-discovers tables from the
	// manifest so generated resources appear in the dashboard without config.
	k.Router.Get("/api/_meta/resources", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resourcesJSON())
	})

	if k.Realtime != nil { // realtime feature enabled
		k.Router.Get("/events", k.Realtime.Handler())
	}
	return a
}

// resourcesJSON returns the resource list from togo.resources.yaml as
// {"resources":[{"name","table","fields":[{"name","type","nullable"}]}]} for the
// admin dashboard — fields let the admin build create/edit forms from the resource
// definition (so forms work on an empty table, not just by inferring from rows).
func resourcesJSON() []byte {
	data, err := os.ReadFile("togo.resources.yaml")
	if err != nil {
		return []byte(`{"resources":[]}`)
	}
	type field struct {
		Name     string   `json:"name"`
		Type     string   `json:"type"`
		Nullable bool     `json:"nullable"`
		Enum     []string `json:"enum,omitempty"`     // select options, if the field declares `enum:`
		Relation string   `json:"relation,omitempty"` // related table for a belongs-to, if `relation:`/`rel:`
	}
	type res struct {
		Name   string  `json:"name"`
		Table  string  `json:"table"`
		Fields []field `json:"fields"`
	}
	var out []res
	var cur res
	have := false
	resourceIndent := -1
	flush := func() {
		if have {
			out = append(out, cur)
		}
	}
	// Indentation distinguishes a resource item (`  - name:`) from a field item
	// (`      - name:`); fields carry go-type + nullability for the form.
	for _, ln := range strings.Split(string(data), "\n") {
		indent := len(ln) - len(strings.TrimLeft(ln, " "))
		t := strings.TrimSpace(ln)
		switch {
		case t == "" || strings.HasPrefix(t, "#"):
			// skip
		case strings.HasPrefix(t, "- name:"):
			// The first list item sets the resource-level indent; items at that
			// indent are resources, deeper ones are fields. yaml.v3's absolute
			// indentation varies, so don't hard-code a threshold (the old `<= 3`
			// mis-parsed fields → empty create forms).
			if resourceIndent < 0 {
				resourceIndent = indent
			}
			name := strings.TrimSpace(strings.TrimPrefix(t, "- name:"))
			if indent <= resourceIndent {
				flush()
				cur = res{Name: name}
				have = true
			} else if have {
				cur.Fields = append(cur.Fields, field{Name: name, Type: "string"})
			}
		case strings.HasPrefix(t, "table:") && have:
			cur.Table = strings.TrimSpace(strings.TrimPrefix(t, "table:"))
		case strings.HasPrefix(t, "go:") && len(cur.Fields) > 0:
			cur.Fields[len(cur.Fields)-1].Type = strings.TrimSpace(strings.TrimPrefix(t, "go:"))
		case strings.HasPrefix(t, "null:") && len(cur.Fields) > 0:
			cur.Fields[len(cur.Fields)-1].Nullable = strings.TrimSpace(strings.TrimPrefix(t, "null:")) == "true"
		case (strings.HasPrefix(t, "enum:")) && len(cur.Fields) > 0:
			// `enum: [draft, published]` or `enum: draft,published` → select options.
			raw := strings.TrimSpace(strings.TrimPrefix(t, "enum:"))
			raw = strings.Trim(raw, "[]")
			var vals []string
			for _, v := range strings.Split(raw, ",") {
				if v = strings.TrimSpace(strings.Trim(v, `"'`)); v != "" {
					vals = append(vals, v)
				}
			}
			cur.Fields[len(cur.Fields)-1].Enum = vals
		case (strings.HasPrefix(t, "relation:") || strings.HasPrefix(t, "rel:")) && len(cur.Fields) > 0:
			v := strings.TrimPrefix(strings.TrimPrefix(t, "relation:"), "rel:")
			cur.Fields[len(cur.Fields)-1].Relation = strings.TrimSpace(v)
		}
	}
	flush()
	b, _ := json.Marshal(map[string]any{"resources": out})
	return b
}

// togoVersion reports the togo framework version this app is built against, read
// from the build's module graph (a real codebase variable, not hard-coded).
func togoVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "github.com/togo-framework/togo" {
				return d.Version
			}
		}
	}
	return "dev"
}

// OpenAPI returns the generated OpenAPI 3.1 document (used by `togo generate`).
func OpenAPI() ([]byte, error) {
	router := chi.NewMux()
	api := humachi.New(router, huma.DefaultConfig("Zekra API", "0.1.0"))
	rest.RegisterRoutes(api, nil)
	account.RegisterOpenAPI(api)
	return api.OpenAPI().YAML()
}

// schema is the running server's schema-vs-binary check (nil when there is no Postgres or the check is off).
var schema *schemacheck.Checker

// SchemaSources are the embedded schema files this binary ships (brain, account, CircleXO).
func SchemaSources() []schemacheck.Source {
	return []schemacheck.Source{
		{Name: "brain", SQL: brainplugin.SchemaSQL()},
		{Name: "account", SQL: accountschema.SQL()},
		{Name: "circlexo", SQL: circlexoschema.SQL()},
	}
}

// SchemaIdentifiers lists the table and column names the embedded schema files create: the only
// names the 5xx log is allowed to print (a name from anywhere else could be user data).
func SchemaIdentifiers() []string {
	var out []string
	for _, t := range schemacheck.Expected(SchemaSources()...) {
		out = append(out, t.Name)
		out = append(out, t.Columns...)
	}
	return out
}

// SchemaChecker returns the check Boot created (nil when off). cmd/api uses it for the boot policy.
func SchemaChecker() *schemacheck.Checker { return schema }

// SchemaCheckMode is ZEKRA_SCHEMA_CHECK: "warn" (default: log it, answer /api/health 503), "fail"
// (also exit at boot; for a platform that only looks at whether the process started) or "off".
func SchemaCheckMode() string {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("ZEKRA_SCHEMA_CHECK"))); v {
	case "fail", "off":
		return v
	default:
		return "warn"
	}
}

// schemaOrNil avoids a typed-nil interface: a nil *Checker must read as "no check".
func schemaOrNil() schemaStatus {
	if schema == nil {
		return nil
	}
	return schema
}

func newSchemaChecker(a *app.App) *schemacheck.Checker {
	if a == nil || a.SQLDB == nil || SchemaCheckMode() == "off" {
		return nil
	}
	if drv := a.Kernel.Config.DBDriver; drv != "pgx" && drv != "postgres" {
		return nil
	}
	return schemacheck.NewChecker(a.SQLDB, SchemaSources()...)
}

// schemaStatus is what healthHandler needs from the schema check (a *schemacheck.Checker).
type schemaStatus interface {
	Status(ctx context.Context) (schemacheck.Result, error)
}

// healthHandler answers /api/health. It is 200 only when the database has been READ and has every
// table and column the binary's schema files create:
//   - schema behind  -> 503 {"status":"schema_behind","gaps":N} (names are in the log and in
//     `zekra schema-check`, not on a public endpoint);
//   - schema not verifiable (the catalog cannot be read, and there is no good result from the last
//     couple of minutes to lean on) -> 503 {"status":"schema_unverified"}. "Could not look" is not
//     "healthy": a platform that swaps traffic on a 2xx must not swap to a binary nobody checked.
//     A database that restarts for a minute does not flap it (the last good result stands in for
//     schemacheck.Checker.MaxStale).
//
// A nil check (no Postgres, or ZEKRA_SCHEMA_CHECK=off) answers plain 200 ok.
func healthHandler(log *slog.Logger, c schemaStatus) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if c == nil {
			_, _ = fmt.Fprintf(w, `{"status":"ok","service":"zekra","togo":%q}`, togoVersion())
			return
		}
		res, err := c.Status(r.Context())
		switch {
		case err != nil:
			if log != nil {
				log.Warn("health: schema could not be verified", "err", err) // a typed error: stage + kind, no driver text
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, `{"status":"schema_unverified","service":"zekra","togo":%q,"schema":"unverified"}`, togoVersion())
		case res.Behind():
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, `{"status":"schema_behind","service":"zekra","togo":%q,"schema":"behind","gaps":%d}`, togoVersion(), res.Count())
		default:
			_, _ = fmt.Fprintf(w, `{"status":"ok","service":"zekra","togo":%q,"schema":"ok"}`, togoVersion())
		}
	}
}

// CheckSchemaAtBoot logs the schema gaps (names only) and reports whether the process should stop:
// true only in "fail" mode. Called by cmd/api after Boot.
func CheckSchemaAtBoot(ctx context.Context, log *slog.Logger) (stop bool) {
	c := schema
	if c == nil {
		return false
	}
	res, err := c.Status(ctx)
	if err != nil {
		// Not "fine": the schema could not be checked. /api/health answers 503 until it can; in fail
		// mode the process does not start on a schema nobody verified.
		log.Error("schema check could not read the catalog: the schema is unverified", "err", err, "mode", SchemaCheckMode())
		return SchemaCheckMode() == "fail"
	}
	if !res.Behind() {
		log.Info("schema check ok", "tables", res.Checked)
		return false
	}
	log.Error("DATABASE SCHEMA IS BEHIND THIS BINARY: apply schema before binary (DEPLOY.md). /api/health answers 503 until it is applied",
		"gaps", res.Count(), "mode", SchemaCheckMode())
	for _, l := range res.Lines() {
		log.Error("schema gap", "detail", l)
	}
	return SchemaCheckMode() == "fail"
}
