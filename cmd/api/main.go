// Command api is the Zekra HTTP entrypoint. It boots the shared togo stack
// (Huma REST + OpenAPI and gqlgen GraphQL on the kernel) and serves it.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	feedback "github.com/fadymondy/zekra/internal/mahaamfeedback"
	"github.com/fadymondy/zekra/internal/schemacheck"
	"github.com/fadymondy/zekra/internal/server"
	_ "github.com/jackc/pgx/v5/stdlib"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ensureAuthSecret guarantees a >=32-byte AUTH_SECRET before Boot(), so the togo
// auth plugin's fail-closed production check can never silently take /api/auth/*
// offline after a bare restart when /deploy/.env forgot to set one. Priority:
// env → persistent file → generate+persist. Env value always wins.
func ensureAuthSecret() {
	if s := os.Getenv("AUTH_SECRET"); len(s) >= 32 {
		return
	}
	candidates := []string{}
	if m := os.Getenv("MEDIA_DIR"); m != "" {
		candidates = append(candidates, m)
	}
	if c := os.Getenv("COLD_STORE_LOCAL_DIR"); c != "" {
		candidates = append(candidates, c)
	}
	candidates = append(candidates,
		"/app/data",
		"/app/web/dist-media",
		"/var/lib/zekra",
		"/tmp",
	)
	var secretFile string
	for _, d := range candidates {
		if err := os.MkdirAll(d, 0700); err == nil {
			secretFile = filepath.Join(d, ".auth_secret")
			break
		}
	}
	// A secret persisted before the product was renamed lives in the old
	// directory. Losing it would sign every user out and change the vault key
	// derived from it, so it is still honoured — read-only; nothing new is
	// written there.
	const legacySecretFile = "/var/lib/cabrain/.auth_secret"
	if secretFile == "/var/lib/zekra/.auth_secret" {
		if _, err := os.Stat(secretFile); os.IsNotExist(err) {
			if _, err := os.Stat(legacySecretFile); err == nil {
				secretFile = legacySecretFile
			}
		}
	}
	if secretFile != "" {
		if b, err := os.ReadFile(secretFile); err == nil {
			v := strings.TrimSpace(string(b))
			if len(v) >= 32 {
				os.Setenv("AUTH_SECRET", v)
				fmt.Printf("→ loaded AUTH_SECRET from %s (env was empty/short)\n", secretFile)
				return
			}
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("cannot generate AUTH_SECRET: " + err.Error())
	}
	v := hex.EncodeToString(buf)
	os.Setenv("AUTH_SECRET", v)
	if secretFile != "" {
		if err := os.WriteFile(secretFile, []byte(v), 0600); err == nil {
			fmt.Printf("→ generated AUTH_SECRET → %s (stable across restarts)\n", secretFile)
			return
		}
	}
	fmt.Println("→ generated ephemeral AUTH_SECRET (no persistent dir writable; sessions reset on restart)")
}

// serveSPA serves the built frontend (web/dist) from the same binary: real files
// are served directly, unknown paths fall back to index.html (client routing).
// Enabled by WEB_DIST; API/GraphQL/docs routes are registered first so they win.
func serveSPA(router interface {
	Handle(pattern string, h http.Handler)
}, dist string) {
	fs := http.FileServer(http.Dir(dist))
	index := filepath.Join(dist, "index.html")
	router.Handle("/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An /api/* (or /graphql) request that reached the SPA catch-all is a
		// genuinely UNREGISTERED backend route — the real API/GraphQL handlers are
		// more specific and win before this. Never answer it with the HTML shell:
		// that returns text/html with 200, and the frontend's fetch(...).json()
		// then dies on `Unexpected token '<', "<!doctype "...`. Return proper 404
		// JSON so callers see a clean error (and the missing route is visible, not
		// silently masked).
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/graphql" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such API route"}}`))
			return
		}
		p := filepath.Join(dist, filepath.Clean(r.URL.Path))
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			// Vite fingerprints these (index-7vWwHpKc.js), so a given URL's bytes never
			// change — cache them hard. index.html is handled below and must NOT get
			// this.
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			fs.ServeHTTP(w, r)
			return
		}
		// A request for a static asset (any path with a non-.html extension —
		// /assets/index-STALE.js, a font, a source map) that doesn't exist must
		// return 404, NOT the HTML shell. Serving index.html here makes the browser
		// try to parse HTML as a JS module: "Expected a JavaScript-or-Wasm module
		// script but the server responded with a MIME type of text/html". Only real
		// client-routes (extensionless / .html) fall back to index.html so deep
		// links still work.
		if ext := filepath.Ext(r.URL.Path); ext != "" && ext != ".html" {
			http.NotFound(w, r)
			return
		}
		// index.html is the ONLY unfingerprinted file, and it is what names the current
		// asset bundle. Served with no Cache-Control (as it was), browsers fall back to
		// heuristic caching off Last-Modified and keep re-using a stale shell — which
		// then loads the PREVIOUS bundle long after a deploy. That is why a shipped UI
		// fix kept appearing not to land: the API was correct, the new bundle was on
		// disk, and the browser never asked for the shell again. Must-revalidate.
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		http.ServeFile(w, r, index)
	}))
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "openapi" {
		b, err := server.OpenAPI()
		if err != nil {
			panic(err)
		}
		os.Stdout.Write(b)
		return
	}

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "schema-check":
			os.Exit(runSchemaCheck())
		case "healthcheck":
			os.Exit(runHealthcheck())
		}
	}

	ensureAuthSecret()
	waitForDatabase()

	a := server.Boot()
	defer a.Kernel.Close()
	k := a.Kernel
	// Schema before binary (DEPLOY.md): say at once, in the log, when the database lacks something this
	// binary's schema files create. ZEKRA_SCHEMA_CHECK=fail also stops the process here.
	if server.CheckSchemaAtBoot(context.Background(), k.Log) {
		k.Log.Error("refusing to start: ZEKRA_SCHEMA_CHECK=fail and the schema is behind")
		k.Close()
		os.Exit(1)
	}
	// Mahaam Feedback: a panic in any handler is filed as an issue in the Zekra project on
	// Mahaam (MAHAAM_URL, MAHAAM_FEEDBACK_KEY, MAHAAM_APP_URL). Off when the key is unset.
	if fb := feedback.New(feedback.Config{}); fb.Enabled() {
		k.UseMiddleware(fb.Recover)
	}
	if dist := os.Getenv("WEB_DIST"); dist != "" {
		serveSPA(k.Router, dist)
		fmt.Printf("→ serving frontend from %s\n", dist)
	}
	fmt.Printf("→ zekra listening on %s  (GraphQL %s · REST %s · docs %s)\n",
		k.Config.Addr, k.Config.GraphQLPath, k.Config.RESTPath, k.Config.DocsPath)
	if err := k.Serve(context.Background()); err != nil {
		panic(err)
	}
}

// waitForDatabase blocks until the database the kernel is about to use accepts
// queries. Solves the boot race on Docker Desktop restart: the auth plugin runs
// ensureSchema() during provider registration, and if pg isn't up yet the provider
// silently fails → /api/auth/* stays 404 for the entire container lifetime.
//
// It checks DATABASE_URL — the DSN togo.yaml hands the kernel — and nothing else.
// It used to prefer ZEKRA_DATABASE_URL, which the env compat layer fills from a
// stack's CABRAIN_DATABASE_URL. On the local stack that alias carried a stale
// password, so the probe failed authentication for its full 90s on every start
// while the app itself connected fine a moment later (MH-325). A readiness probe
// that tests a different connection than the one it guards proves nothing.
func waitForDatabase() {
	dsn := readinessDSN()
	if dsn == "" {
		return
	}
	hostPort := extractHostPort(dsn)
	if hostPort == "" {
		return
	}
	for i := 0; i < 60; i++ {
		conn, err := net.DialTimeout("tcp", hostPort, 2*time.Second)
		if err == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(1 * time.Second)
	}
	db, derr := sql.Open("pgx", dsn)
	if derr != nil {
		fmt.Printf("⚠ sql.Open(%s): %v\n", hostPort, derr)
		return
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var lastErr error
	for i := 0; i < 90; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := db.PingContext(ctx)
		cancel()
		if err == nil {
			if i > 0 {
				fmt.Printf("→ database %s query-ready after %ds\n", hostPort, i)
			}
			return
		}
		// Waiting cannot fix a wrong password or a missing database: say so now
		// instead of stalling the boot for 90 silent seconds.
		if fatalDBError(err) {
			fmt.Printf("⚠ database %s refused the connection (%v) — not waiting; check DATABASE_URL\n", hostPort, err)
			return
		}
		if i == 0 {
			fmt.Printf("… database %s not ready yet (%v); waiting up to 90s\n", hostPort, err)
		}
		lastErr = err
		time.Sleep(1 * time.Second)
	}
	fmt.Printf("⚠ database %s TCP-open but not query-ready after 90s (last error: %v)\n", hostPort, lastErr)
}

// readinessDSN is the connection string the kernel will use.
func readinessDSN() string {
	return strings.TrimSpace(os.Getenv("DATABASE_URL"))
}

// fatalDBError reports errors a retry cannot fix: authentication failures
// (SQLSTATE class 28) and a database that does not exist (3D000).
func fatalDBError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "28") || pgErr.Code == "3D000"
	}
	return false
}

func extractHostPort(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil || u.Host == "" {
			return ""
		}
		host := u.Host
		if !strings.Contains(host, ":") {
			host += ":5432"
		}
		return host
	}
	var host, port string
	for _, kv := range strings.Fields(dsn) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "host":
			host = v
		case "port":
			port = v
		}
	}
	if host == "" {
		return ""
	}
	if port == "" {
		port = "5432"
	}
	return host + ":" + port
}

// runSchemaCheck is `zekra schema-check`: compare DATABASE_URL's database with the schema files this
// binary ships, print what is missing (names only), exit 1 if anything is, 2 if it could not look.
// Run it with the NEW image against the production database before the new binary goes live.
func runSchemaCheck() int {
	dsn := readinessDSN()
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "schema-check: DATABASE_URL is not set")
		return 2
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		// not err itself: a driver error can quote the connection string
		fmt.Fprintln(os.Stderr, "schema-check: cannot open the database connection (check DATABASE_URL)")
		return 2
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := schemacheck.Check(ctx, db, schemacheck.Expected(server.SchemaSources()...))
	if err != nil {
		// a *schemacheck.Error: stage and kind only, no driver text
		fmt.Fprintln(os.Stderr, "schema-check: could not verify:", err)
		return 2
	}
	if !res.Behind() {
		fmt.Printf("schema ok: %d tables checked\n", res.Checked)
		return 0
	}
	fmt.Printf("SCHEMA BEHIND this binary: %d missing (apply the schema first, DEPLOY.md)\n", res.Count())
	for _, l := range res.Lines() {
		fmt.Println("  " + l)
	}
	return 1
}

// runHealthcheck is `zekra healthcheck` (the image has no curl): GET /api/health on the local port.
func runHealthcheck() int {
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + addr + "/api/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: /api/health answered", resp.StatusCode)
		return 1
	}
	return 0
}
