// Command company-brain runs the MCP server and its admin commands.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/connector"
	"github.com/lucasfth/company-brain/internal/embed"
	"github.com/lucasfth/company-brain/internal/llm"
	"github.com/lucasfth/company-brain/internal/oidc"
	"github.com/lucasfth/company-brain/internal/server"
	"github.com/lucasfth/company-brain/internal/store"
	"github.com/lucasfth/company-brain/internal/ui"
	"github.com/lucasfth/company-brain/internal/webapi"
)

const usage = `company-brain — self-hosted MCP knowledge server

Usage:
  company-brain serve      [-addr :8080]          run the MCP server (path /mcp)
  company-brain serve -stdio                      run the MCP server over stdin/stdout (catalogs like Glama)
  company-brain migrate                           apply database migrations
  company-brain bootstrap  -tenant acme -name "Acme" -admin alice
                                                  create a company and print an admin token
  company-brain embed                             embed every document still missing vectors, then exit
  company-brain maintain                          archive idle documents, prune the audit log
  company-brain dream                             run the Dreamer for every company now, print the reports
  company-brain backup  -dir <dir> [-tenant slug] [-skip-unchanged]
                                                  export and age-encrypt every company into <dir>
  company-brain restore -tenant slug -from <dir> -identity <age-key> [-at ref] [-dry-run]
                                                  recreate an empty company from an encrypted backup
  company-brain import  -tenant acme -src <dir|git URL> -prefix company/docs
                                                  walk a source, sync changed *.md into the brain
  company-brain affine   -tenant acme [-prefix company/affine]
                                                  sync a self-hosted AFFiNE workspace (AFFINE_URL,
                                                  AFFINE_TOKEN, AFFINE_WORKSPACE_ID required)

Environment:
  DATABASE_URL   PostgreSQL connection string (required)
  EMBED_URL, EMBED_MODEL, EMBED_DIM, ...          semantic search (see README)
  LLM_URL, LLM_MODEL, LLM_API_KEY, LLM_HEADER     Dreamer promotion (see README)
  LLM_FALLBACK_URL, LLM_FALLBACK_MODEL, ...       tried when the first LLM fails
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1], os.Args[2:], logger); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func openStore(ctx context.Context) (*store.Store, error) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return nil, fmt.Errorf("DATABASE_URL is not set")
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if u := os.Getenv("EMBED_URL"); u != "" {
		dim, _ := strconv.Atoi(os.Getenv("EMBED_DIM"))
		send, _ := strconv.Atoi(os.Getenv("EMBED_SEND_DIMENSIONS"))
		c := &embed.Client{
			URL: u, Model: os.Getenv("EMBED_MODEL"), APIKey: os.Getenv("EMBED_API_KEY"),
			Header: os.Getenv("EMBED_HEADER"), Dimensions: send,
			QueryPrefix: os.Getenv("EMBED_QUERY_PREFIX"), DocPrefix: os.Getenv("EMBED_DOC_PREFIX"),
		}
		if c.Model == "" || dim == 0 {
			st.Close()
			return nil, fmt.Errorf("EMBED_URL needs EMBED_MODEL and EMBED_DIM")
		}
		if err := st.EnableVectors(ctx, c, dim); err != nil {
			st.Close()
			return nil, err
		}
	}
	if c := chatFromEnv("LLM_"); c != nil {
		chain := llm.Fallback{c}
		if f := chatFromEnv("LLM_FALLBACK_"); f != nil {
			chain = append(chain, f)
		}
		st.SetChat(chain)
	}
	return st, nil
}

// openStoreServe opens the store for the serve command. Unlike openStore it
// tolerates PostgreSQL being unreachable at boot: the pool is created lazily
// and connectivity, migrations and vector setup are retried in the background
// until the database is available. The server therefore starts listening (and
// can answer health and MCP-handshake checks) before PostgreSQL is up, which
// is what container platforms such as Glama require of a build test. An
// invalid configuration - no DATABASE_URL, a malformed URL, or EMBED_URL
// without EMBED_MODEL/EMBED_DIM - is still fatal.
func openStoreServe(ctx context.Context, logger *slog.Logger) (*store.Store, error) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return nil, fmt.Errorf("DATABASE_URL is not set")
	}
	st, err := store.OpenLazy(ctx, url)
	if err != nil {
		return nil, err
	}
	if c := chatFromEnv("LLM_"); c != nil {
		chain := llm.Fallback{c}
		if f := chatFromEnv("LLM_FALLBACK_"); f != nil {
			chain = append(chain, f)
		}
		st.SetChat(chain)
	}
	var (
		embedder *embed.Client
		dim      int
	)
	if u := os.Getenv("EMBED_URL"); u != "" {
		dim, _ = strconv.Atoi(os.Getenv("EMBED_DIM"))
		send, _ := strconv.Atoi(os.Getenv("EMBED_SEND_DIMENSIONS"))
		embedder = &embed.Client{
			URL: u, Model: os.Getenv("EMBED_MODEL"), APIKey: os.Getenv("EMBED_API_KEY"),
			Header: os.Getenv("EMBED_HEADER"), Dimensions: send,
			QueryPrefix: os.Getenv("EMBED_QUERY_PREFIX"), DocPrefix: os.Getenv("EMBED_DOC_PREFIX"),
		}
		if embedder.Model == "" || dim == 0 {
			st.Close()
			return nil, fmt.Errorf("EMBED_URL needs EMBED_MODEL and EMBED_DIM")
		}
	}
	ready := func() error {
		if err := st.DB.Ping(ctx); err != nil {
			return err
		}
		if err := st.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		if embedder != nil {
			if err := st.EnableVectors(ctx, embedder, dim); err != nil {
				return err
			}
		}
		return nil
	}
	if err := ready(); err != nil {
		logger.Warn("database not ready at boot; retrying in background", "err", err)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				if err := ready(); err != nil {
					logger.Warn("database not ready", "err", err)
					continue
				}
				logger.Info("database ready")
				return
			}
		}()
	}
	return st, nil
}

// chatFromEnv builds an LLM client from PREFIX_URL, PREFIX_MODEL,
// PREFIX_API_KEY and PREFIX_HEADER, or returns nil when PREFIX_URL is unset.
func chatFromEnv(prefix string) *llm.Client {
	u := os.Getenv(prefix + "URL")
	if u == "" {
		return nil
	}
	return &llm.Client{URL: u, Model: os.Getenv(prefix + "MODEL"), APIKey: os.Getenv(prefix + "API_KEY"), Header: os.Getenv(prefix + "HEADER")}
}

func run(ctx context.Context, cmd string, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	switch cmd {
	case "serve":
		addr := fs.String("addr", ":8080", "listen address")
		stdio := fs.Bool("stdio", false, "serve MCP over stdin/stdout instead of HTTP (for container catalogs such as Glama that wrap a stdio server)")
		fs.Parse(args)
		st, err := openStoreServe(ctx, logger)
		if err != nil {
			return err
		}
		defer st.Close()
		if *stdio {
			return server.RunStdio(ctx, st, logger)
		}
		cfg, err := oidc.Load()
		if err != nil {
			return err
		}
		authMgr := &oidc.Manager{Cfg: cfg, St: st, Log: logger}
		mcpHandler, err := server.Handler(st, logger, cfg.Issuer, cfg.Audience, cfg.PublicURL)
		if err != nil {
			return err
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", mcpHandler)
		mux.Handle("/.well-known/oauth-protected-resource", mcpHandler)
		mux.HandleFunc("GET /auth/login", authMgr.Login)
		mux.HandleFunc("GET /auth/callback", authMgr.Callback)
		mux.HandleFunc("POST /auth/logout", authMgr.Logout)
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			if err := st.DB.Ping(r.Context()); err != nil {
				http.Error(w, "db down", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok")
		})
		adminUI, err := ui.New(st, logger)
		if err != nil {
			return fmt.Errorf("ui: %w", err)
		}
		mux.Handle("/admin/", http.StripPrefix("/admin", adminUI.Handler()))
		web := webapi.New(st, logger)
		mux.Handle("/api/web/", http.StripPrefix("/api/web", web.Handler()))
		mux.Handle("/app/", http.StripPrefix("/app", web.SPA()))
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go maintainLoop(ctx, st, logger)
		go dreamLoop(ctx, st, logger)
		go backupLoop(ctx, st, logger)
		go connectorLoop(ctx, st, logger)
		if st.VectorsEnabled() {
			go embedLoop(ctx, st, logger)
		}
		go func() {
			<-ctx.Done()
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			srv.Shutdown(sctx)
		}()
		logger.Info("listening", "addr", *addr, "version", server.Version)
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			return err
		}
		return nil
	case "migrate":
		st, err := openStore(ctx)
		if err == nil {
			st.Close()
			fmt.Println("migrations applied")
		}
		return err
	case "bootstrap":
		tenant := fs.String("tenant", "", "company slug, e.g. acme")
		name := fs.String("name", "", "company display name")
		admin := fs.String("admin", "", "first admin user name")
		days := fs.Int("days", 90, "token lifetime in days")
		fs.Parse(args)
		if *tenant == "" || *admin == "" {
			return fmt.Errorf("bootstrap needs -tenant and -admin")
		}
		if *name == "" {
			*name = *tenant
		}
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		tok, err := st.Bootstrap(ctx, *tenant, *name, *admin, time.Duration(*days)*24*time.Hour)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "created %s with admin %s; the token below is shown once\n", *tenant, *admin)
		fmt.Println(tok)
		return nil
	case "embed":
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		if !st.VectorsEnabled() {
			return fmt.Errorf("set EMBED_URL, EMBED_MODEL and EMBED_DIM first")
		}
		total := 0
		for {
			n, err := st.EmbedPending(ctx, 64)
			if err != nil {
				return err
			}
			if n == 0 {
				fmt.Printf("embedded %d documents\n", total)
				return nil
			}
			total += n
		}
	case "dream":
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		reps, err := st.DreamDue(ctx, time.Now(), true)
		if reps != nil {
			_ = json.NewEncoder(os.Stdout).Encode(reps)
		}
		return err
	case "maintain":
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		rep, err := st.Maintain(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(rep)
	case "backup":
		dir := fs.String("dir", os.Getenv("BACKUP_GIT_DIR"), "directory to write encrypted backups to")
		slug := fs.String("tenant", "", "only this company slug (default: every company)")
		skip := fs.Bool("skip-unchanged", false, "skip a company whose data is unchanged today")
		fs.Parse(args)
		if *dir == "" {
			return fmt.Errorf("backup needs -dir or BACKUP_GIT_DIR")
		}
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		reps, err := st.BackupAll(ctx, *dir, *slug, *skip)
		for _, r := range reps {
			_ = json.NewEncoder(os.Stdout).Encode(r)
		}
		return err
	case "restore":
		from := fs.String("from", os.Getenv("BACKUP_GIT_DIR"), "backup directory to restore from")
		identity := fs.String("identity", os.Getenv("BACKUP_IDENTITY"), "age identity file")
		at := fs.String("at", "", "commit hash or ref to roll back to (default: latest)")
		slug := fs.String("tenant", "", "company slug to restore into")
		dry := fs.Bool("dry-run", false, "report what would be restored without writing")
		fs.Parse(args)
		if *slug == "" {
			return fmt.Errorf("restore needs -tenant")
		}
		if *from == "" || *identity == "" {
			return fmt.Errorf("restore needs -from and -identity")
		}
		st, err := openStore(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		rep, err := st.Restore(ctx, *slug, *from, *identity, *at, *dry)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(rep)
	case "import":
		return runImport(ctx, args)
	case "sync":
		return runSync(ctx, args)
	case "affine":
		return runAffine(ctx, args)
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// embedLoop keeps vectors in step with documents: it drains the backlog in
// batches, then polls. Embedding failures back off instead of spinning.
func embedLoop(ctx context.Context, st *store.Store, logger *slog.Logger) {
	wait := 5 * time.Second
	for {
		n, err := st.EmbedPending(ctx, 32)
		switch {
		case err != nil:
			logger.Error("embedding", "err", err)
			wait = min(wait*2, 5*time.Minute)
		case n > 0:
			wait = 0
		default:
			wait = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// maintainLoop runs maintenance hourly so a single binary needs no cron.
func maintainLoop(ctx context.Context, st *store.Store, logger *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if rep, err := st.Maintain(ctx); err != nil {
			logger.Error("maintenance", "err", err)
		} else {
			logger.Info("maintenance", "report", rep)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dreamLoop checks every ten minutes whether a company's nightly Dreamer run
// is due (setting dream_hour, UTC, default 02). Replicas coordinate through
// a database lock, so every server can run this loop.
func dreamLoop(ctx context.Context, st *store.Store, logger *slog.Logger) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		reps, err := st.DreamDue(ctx, time.Now(), false)
		for _, r := range reps {
			logger.Info("dream", "tenant", r.Tenant, "merged", len(r.Merged), "split", len(r.Split),
				"promoted", len(r.Promoted), "proposed", len(r.Proposed), "report", r.ReportPath)
		}
		if err != nil {
			logger.Error("dream", "err", err)
		}
	}
}

// backupLoop checks every ten minutes whether a company's nightly encrypted
// backup is due (setting backup_enabled, backup_hour, UTC). Replicas
// coordinate through backup_runs, so every server can run this loop.
// BACKUP_GIT_DIR is where the encrypted, git-versioned backup lives; when it
// is unset BackupDue skips every tenant.
func backupLoop(ctx context.Context, st *store.Store, logger *slog.Logger) {
	dir := os.Getenv("BACKUP_GIT_DIR")
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		reps, err := st.BackupDue(ctx, time.Now(), false, dir)
		for _, r := range reps {
			logger.Info("backup", "tenant", r.Tenant, "docs", r.Docs, "commit", r.CommitHash, "skipped", r.Skipped)
		}
		if err != nil {
			logger.Error("backup", "err", err)
		}
	}
}

// connectorLoop runs scheduled connector syncs. Every ten minutes it asks
// the store which tenants are due (setting connector_<name>_hours > 0 and
// no sync within that window) and syncs them. Replicas each poll; the
// sync itself is idempotent, so duplicate work is harmless.
func connectorLoop(ctx context.Context, st *store.Store, logger *slog.Logger) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		tenants, err := st.ConnectorDue(ctx, "affine", time.Now())
		if err != nil {
			logger.Error("connector due check", "err", err)
			continue
		}
		for _, tenant := range tenants {
			if err := scheduledAffineSync(ctx, st, tenant, logger); err != nil {
				logger.Error("connector sync", "tenant", tenant, "err", err)
			}
		}
	}
}

// scheduledAffineSync runs one AFFiNE sync for a tenant on the schedule.
// It claims the slot first: concurrent replicas that see the same tenant
// due stand down instead of writing the same documents twice.
func scheduledAffineSync(ctx context.Context, st *store.Store, tenant int64, logger *slog.Logger) error {
	key := "connector_affine_hours"
	var hrs int
	if err := st.DB.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM settings WHERE tenant_id=$1 AND key=$2`,
		tenant, key).Scan(&hrs); err != nil {
		hrs = 0
	}
	if hrs <= 0 {
		return nil
	}
	claimed, err := st.ClaimConnectorSync(ctx, tenant, "affine", time.Duration(hrs)*time.Hour, time.Now().UTC())
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	// Release the claim on failure: otherwise a transient error suppresses
	// retries for the whole configured window.
	defer func() {
		if err != nil {
			_ = st.SetConnectorLastSync(ctx, tenant, "affine", time.Time{})
		}
	}()
	c, err := connector.New("affine")
	if err != nil {
		return err
	}
	prefix, err := acl.CleanFolderPath(c.DefaultPrefix())
	if err != nil {
		return fmt.Errorf("connector prefix: %w", err)
	}
	out, err := c.Sync(ctx, st, tenant, prefix)
	if err != nil {
		return err
	}
	if err := st.RecordConnectorSync(ctx, &store.Identity{TenantID: tenant, Name: "connector/" + c.Name()},
		c.Name(), time.Now().UTC(), map[string]any{"created": len(out.Created), "updated": len(out.Updated),
			"unchanged": len(out.Unchanged), "removed_at_source": len(out.Removed), "skipped": len(out.Skipped)}); err != nil {
		return err
	}
	logger.Info("connector sync", "connector", c.Name(), "tenant", tenant,
		"created", len(out.Created), "updated", len(out.Updated), "unchanged", len(out.Unchanged))
	return nil
}
