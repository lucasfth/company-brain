// Package store is the PostgreSQL storage layer: identities, documents with
// implicit supersede, proposals, admin actions and the audit log.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lucasfth/company-brain/internal/acl"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Errors callers can match with errors.Is.
var (
	ErrDenied   = errors.New("permission denied")
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("revision conflict")
	ErrInvalid  = errors.New("invalid request")
)

// Store wraps a pgx pool. embedder is nil unless hybrid search is enabled.
type Store struct {
	DB       *pgxpool.Pool
	embedder Embedder
	dim      int
	chat     Chat
}

// Open connects and pings.
func Open(ctx context.Context, url string) (*Store, error) {
	st, err := OpenLazy(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := st.DB.Ping(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

// OpenLazy creates the pool without pinging, so it succeeds even while the
// database is unreachable. Connections are established on first use; the
// caller verifies connectivity and runs Migrate when ready. serve uses it so
// the server can start listening before PostgreSQL is up.
func OpenLazy(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{DB: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.DB.Close() }

// Migrate applies embedded migrations in name order, once each.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.DB.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		var done bool
		if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name=$1)`, n).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		body, err := migrations.ReadFile(n)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return fmt.Errorf("%s: %w", n, err)
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, n)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Identity is a verified caller.
type Identity struct {
	TenantID    int64
	PrincipalID int64
	TokenID     int64
	Name        string
	Admin       bool
	Policy      acl.Policy
}

// Vault labels whose space a path lives in, relative to the caller.
func (id *Identity) Vault(path string) string {
	if owner, ok := acl.PersonalOwner(path); ok {
		if owner == id.Name {
			return "own"
		}
		return "personal:" + owner
	}
	return "company"
}

// HashToken returns the stored form of a bearer token.
func HashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

// NewToken returns a fresh random bearer token.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "cb_" + base64.RawURLEncoding.EncodeToString(b)
}

// Authenticate resolves a bearer token into an Identity with its policy.
func (s *Store) Authenticate(ctx context.Context, tok string) (*Identity, error) {
	id := &Identity{}
	var maxLevel int16
	var expires time.Time
	err := s.DB.QueryRow(ctx, `
		SELECT t.id, t.max_level, t.expires_at, p.id, p.tenant_id, p.name, p.is_admin
		FROM tokens t JOIN principals p ON p.id = t.principal_id
		WHERE t.token_sha256 = $1 AND t.revoked_at IS NULL AND p.disabled_at IS NULL AND NOT p.is_system`,
		HashToken(tok)).Scan(&id.TokenID, &maxLevel, &expires, &id.PrincipalID, &id.TenantID, &id.Name, &id.Admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDenied
	}
	if err != nil {
		return nil, err
	}
	if time.Now().After(expires) {
		return nil, ErrDenied
	}
	if err := s.loadPolicy(ctx, id, acl.Level(maxLevel)); err != nil {
		return nil, err
	}
	// Best-effort liveness marker; at most one write per token per minute.
	_, _ = s.DB.Exec(ctx, `UPDATE tokens SET last_used_at = now()
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, id.TokenID)
	return id, nil
}

func (s *Store) loadPolicy(ctx context.Context, id *Identity, cap acl.Level) error {
	return loadPolicy(ctx, s.DB, id, cap)
}

func loadPolicy(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, id *Identity, cap acl.Level) error {
	id.Policy = acl.Policy{Admin: id.Admin, Cap: cap}
	rows, err := db.Query(ctx, `SELECT path FROM folders WHERE tenant_id=$1 AND sealed`, id.TenantID)
	if err != nil {
		return err
	}
	id.Policy.Sealed, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	rows, err = db.Query(ctx, `
		SELECT g.prefix, g.level FROM grants g
		WHERE g.subject_id = $1
		   OR g.subject_id IN (SELECT m.group_id FROM memberships m
		                       JOIN principals gp ON gp.id = m.group_id
		                       WHERE m.member_id = $1 AND gp.disabled_at IS NULL)`, id.PrincipalID)
	if err != nil {
		return err
	}
	id.Policy.Grants, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (acl.Grant, error) {
		var g acl.Grant
		var lvl int16
		err := r.Scan(&g.Prefix, &lvl)
		g.Level = acl.Level(lvl)
		return g, err
	})
	return err
}

// Audit records one call. Never pass document content in detail.
func (s *Store) Audit(ctx context.Context, id *Identity, action, path string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	if _, err := s.DB.Exec(ctx, `INSERT INTO audit (tenant_id, principal_id, token_id, action, path, detail)
		VALUES ($1, $2, $3, $4, $5, $6)`, id.TenantID, nullID(id.PrincipalID), nullID(id.TokenID), action, path, detail); err != nil {
		slog.Error("audit insert failed", "err", err, "action", action, "path", path)
	}
}

// nullID maps 0 to SQL NULL for optional foreign keys.
func nullID(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func sha(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

// TitleOf returns the first Markdown heading, else the file name.
func TitleOf(path, content string) string {
	for _, line := range strings.SplitN(content, "\n", 50) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok {
			return strings.TrimSpace(t)
		}
	}
	name := path[strings.LastIndex(path, "/")+1:]
	return strings.TrimSuffix(name, ".md")
}

// TagsOf extracts #tag tokens from document content, sorted and deduped.
// Fenced code blocks are skipped so example code does not leak pseudo-tags.
func TagsOf(content string) []string {
	seen := map[string]bool{}
	var out []string
	inFence := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, tok := range strings.Fields(strings.ReplaceAll(line, "`", " ")) {
			if len(tok) < 2 || tok[0] != '#' {
				continue
			}
			tag := strings.ToLower(strings.TrimRight(tok, "#,.;:!?)]}"))
			if len(tag) < 2 {
				continue
			}
			ok := true
			for _, r := range tag[1:] {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
					ok = false
					break
				}
			}
			if !ok || seen[tag] {
				continue
			}
			seen[tag] = true
			out = append(out, tag)
		}
	}
	sort.Strings(out)
	return out
}

// visibleClause returns a SQL predicate over alias d and its args, starting
// at placeholder $n, restricting rows to what the scope allows.
func visibleClause(sc acl.Scope, n int) (string, []any) {
	if sc.All {
		return "true", nil
	}
	if len(sc.Prefixes) == 0 {
		return "false", nil
	}
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM unnest($%d::text[], $%d::text[]) AS g(p, r)
		WHERE starts_with(d.path, g.p) AND d.acl_root = g.r)`, n, n+1), []any{sc.Prefixes, sc.Domains}
}
