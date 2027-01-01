package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Admin actions. Each requires id.Admin and a write-capable token.

func requireAdmin(id *Identity) error {
	if !id.Admin || id.Policy.Cap < acl.Write {
		return ErrDenied
	}
	return nil
}

// RequireAdmin exports the same check for callers outside this package,
// such as the admin_sync MCP tool.
func RequireAdmin(id *Identity) error {
	return requireAdmin(id)
}

// Bootstrap creates a tenant with one admin and returns a fresh admin token.
// It is meant for the CLI, never exposed over MCP.
func (s *Store) Bootstrap(ctx context.Context, slug, name, admin string, ttl time.Duration) (string, error) {
	tok := NewToken()
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var tid, pid int64
		if err := tx.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1,$2) RETURNING id`, slug, name).Scan(&tid); err != nil {
			return err
		}
		for _, f := range []string{"company/", "personal/"} {
			if _, err := tx.Exec(ctx, `INSERT INTO folders (tenant_id, path, sealed) VALUES ($1,$2,true)`, tid, f); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO principals (tenant_id, kind, name, is_admin) VALUES ($1,'user',$2,true) RETURNING id`,
			tid, admin).Scan(&pid); err != nil {
			return err
		}
		if err := createPersonalVault(ctx, tx, tid, pid, admin); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tokens (principal_id, label, token_sha256, max_level, expires_at) VALUES ($1,'bootstrap',$2,3,$3)`,
			pid, HashToken(tok), time.Now().Add(ttl))
		return err
	})
	return tok, err
}

func createPersonalVault(ctx context.Context, tx pgx.Tx, tid, pid int64, name string) error {
	vault := "personal/" + name + "/"
	if _, err := tx.Exec(ctx, `INSERT INTO folders (tenant_id, path, sealed) VALUES ($1,$2,true) ON CONFLICT DO NOTHING`, tid, vault); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO grants (subject_id, prefix, level) VALUES ($1,$2,3) ON CONFLICT (subject_id, prefix) DO UPDATE SET level=3`, pid, vault)
	return err
}

// CreatePrincipal adds a user (with its sealed personal vault) or a group.
func (s *Store) CreatePrincipal(ctx context.Context, id *Identity, kind, name string, admin bool) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	if kind != "user" && kind != "group" {
		return fmt.Errorf("%w: kind must be user or group", ErrInvalid)
	}
	if name == dreamerName {
		return fmt.Errorf("%w: %s is reserved for the Dreamer", ErrInvalid, name)
	}
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var pid int64
		if err := tx.QueryRow(ctx, `INSERT INTO principals (tenant_id, kind, name, is_admin) VALUES ($1,$2,$3,$4) RETURNING id`,
			id.TenantID, kind, name, admin && kind == "user").Scan(&pid); err != nil {
			return err
		}
		if kind == "user" {
			if err := createPersonalVault(ctx, tx, id.TenantID, pid, name); err != nil {
				return err
			}
			return resyncACLRoots(ctx, tx, id.TenantID)
		}
		return nil
	})
	if err == nil {
		s.Audit(ctx, id, "admin_create_principal", "", map[string]any{"kind": kind, "name": name, "admin": admin})
	}
	return err
}

func (s *Store) principalID(ctx context.Context, tenant int64, name string) (int64, error) {
	var pid int64
	err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name=$2`, tenant, name).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: no principal %q", ErrNotFound, name)
	}
	return pid, err
}

// AddMember puts a user in a group.
func (s *Store) AddMember(ctx context.Context, id *Identity, group, member string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	gid, err := s.principalID(ctx, id.TenantID, group)
	if err != nil {
		return err
	}
	mid, err := s.principalID(ctx, id.TenantID, member)
	if err != nil {
		return err
	}
	if _, err := s.DB.Exec(ctx, `INSERT INTO memberships (group_id, member_id) SELECT $1, $2
		WHERE EXISTS (SELECT 1 FROM principals WHERE id=$1 AND kind='group') ON CONFLICT DO NOTHING`, gid, mid); err != nil {
		return err
	}
	s.Audit(ctx, id, "admin_add_member", "", map[string]any{"group": group, "member": member})
	return nil
}

// SetGrant sets (or with level none, removes) a subject's level on a folder.
func (s *Store) SetGrant(ctx context.Context, id *Identity, subject, folder string, level acl.Level) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	prefix, err := acl.CleanFolderPath(folder)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	sid, err := s.principalID(ctx, id.TenantID, subject)
	if err != nil {
		return err
	}
	if level == acl.None {
		_, err = s.DB.Exec(ctx, `DELETE FROM grants WHERE subject_id=$1 AND prefix=$2`, sid, prefix)
	} else {
		_, err = s.DB.Exec(ctx, `INSERT INTO grants (subject_id, prefix, level) VALUES ($1,$2,$3)
			ON CONFLICT (subject_id, prefix) DO UPDATE SET level=EXCLUDED.level`, sid, prefix, int16(level))
	}
	if err == nil {
		s.Audit(ctx, id, "admin_grant", prefix, map[string]any{"subject": subject, "level": level.String()})
	}
	return err
}

// SetFolder creates or updates a folder; sealed folders stop inheritance.
func (s *Store) SetFolder(ctx context.Context, id *Identity, folder string, sealed bool, description string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	path, err := acl.CleanFolderPath(folder)
	if err != nil || path == "" {
		return fmt.Errorf("%w: bad folder %q", ErrInvalid, folder)
	}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO folders (tenant_id, path, sealed, description) VALUES ($1,$2,$3,$4)
			ON CONFLICT (tenant_id, path) DO UPDATE SET sealed=EXCLUDED.sealed, description=EXCLUDED.description`,
			id.TenantID, path, sealed, description); err != nil {
			return err
		}
		return resyncACLRoots(ctx, tx, id.TenantID)
	})
	if err == nil {
		s.Audit(ctx, id, "admin_folder", path, map[string]any{"sealed": sealed})
	}
	return err
}

func resyncACLRoots(ctx context.Context, tx pgx.Tx, tenant int64) error {
	_, err := tx.Exec(ctx, `UPDATE documents SET acl_root = cb_acl_root(tenant_id, path)
		WHERE tenant_id=$1 AND acl_root IS DISTINCT FROM cb_acl_root(tenant_id, path)`, tenant)
	return err
}

// CreateToken issues a token for a user. maxLevel caps it; ttl 0 uses the
// tenant default (90 days unless token_default_days is set).
func (s *Store) CreateToken(ctx context.Context, id *Identity, user, label string, maxLevel acl.Level, ttl time.Duration) (string, time.Time, error) {
	if err := requireAdmin(id); err != nil {
		return "", time.Time{}, err
	}
	if maxLevel < acl.Read {
		return "", time.Time{}, fmt.Errorf("%w: max level must be read, propose or write", ErrInvalid)
	}
	pid, err := s.principalID(ctx, id.TenantID, user)
	if err != nil {
		return "", time.Time{}, err
	}
	if user == dreamerName {
		return "", time.Time{}, fmt.Errorf("%w: %s is a system account and cannot have tokens", ErrInvalid, user)
	}
	if ttl <= 0 {
		days := s.settingInt(ctx, id.TenantID, "token_default_days", 90)
		ttl = time.Duration(days) * 24 * time.Hour
	}
	tok := NewToken()
	exp := time.Now().Add(ttl)
	_, err = s.DB.Exec(ctx, `INSERT INTO tokens (principal_id, label, token_sha256, max_level, expires_at)
		SELECT $1,$2,$3,$4,$5 WHERE EXISTS (SELECT 1 FROM principals WHERE id=$1 AND kind='user')`,
		pid, label, HashToken(tok), int16(maxLevel), exp)
	if err != nil {
		return "", time.Time{}, err
	}
	s.Audit(ctx, id, "admin_create_token", "", map[string]any{"user": user, "label": label, "max_level": maxLevel.String()})
	return tok, exp, nil
}

// Purge erases every version of a document (GDPR, leaked secret). The
// document row stays as a tombstone with its path and revision count.
func (s *Store) Purge(ctx context.Context, id *Identity, rawPath, reason string) (int, error) {
	if err := requireAdmin(id); err != nil {
		return 0, err
	}
	path, err := acl.CleanDocPath(rawPath)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if reason == "" {
		return 0, fmt.Errorf("%w: purge needs a reason", ErrInvalid)
	}
	var n int
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := lockPromotionChanges(ctx, tx, id.TenantID); err != nil {
			return err
		}
		var docID int64
		err := tx.QueryRow(ctx, `UPDATE documents SET purged_at=now(), title='', search=''::tsvector
			WHERE tenant_id=$1 AND path=$2 AND purged_at IS NULL RETURNING id`, id.TenantID, path).Scan(&docID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE versions SET content='', content_sha256='purged', reason='' WHERE doc_id=$1`, docID)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		// Embeddings can leak content too.
		var hasChunks bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('chunks') IS NOT NULL`).Scan(&hasChunks); err != nil {
			return err
		}
		if hasChunks {
			if _, err := tx.Exec(ctx, `DELETE FROM chunks WHERE doc_id=$1`, docID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE promotion_reviews SET draft='', state=CASE WHEN state IN ('private','released') THEN 'withdrawn' ELSE state END
            WHERE tenant_id=$1 AND (source_id=$2 OR destination=$3)`, id.TenantID, docID, path); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE proposals SET content='', reason='', status=CASE WHEN status='open' THEN 'rejected' ELSE status END
            WHERE tenant_id=$1 AND (path=$2 OR (
                (reason='dreamer: promoted from ' || $2 OR starts_with(reason,'dreamer: promoted from ' || $2 || ' ('))
                AND EXISTS (SELECT 1 FROM principals WHERE id=proposer_id AND is_system)
            ))`, id.TenantID, path)
		return err
	})
	if err == nil {
		s.Audit(ctx, id, "admin_purge", path, map[string]any{"versions": n, "reason": reason})
	}
	return n, err
}

func (s *Store) settingInt(ctx context.Context, tenant int64, key string, def int) int {
	if v := s.settingVal(ctx, tenant, key, def); v > 0 {
		return v
	}
	return def
}

// settingVal is settingInt for settings where 0 is meaningful.
func (s *Store) settingVal(ctx context.Context, tenant int64, key string, def int) int {
	var v int
	if err := s.DB.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM settings WHERE tenant_id=$1 AND key=$2`, tenant, key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Store) settingString(ctx context.Context, tenant int64, key string) string {
	var v string
	_ = s.DB.QueryRow(ctx, `SELECT value #>> '{}' FROM settings WHERE tenant_id=$1 AND key=$2`, tenant, key).Scan(&v)
	return v
}

// Integer settings admins may change, with their allowed range.
var settingKeys = map[string][2]int{
	"archive_after_days":     {1, 36500},
	"audit_retention_days":   {1, 36500},
	"audit_retention_bytes":  {0, 1 << 62},
	"token_default_days":     {1, 3650},
	"dream_enabled":          {0, 1},
	"dream_hour":             {0, 23},
	"dream_promote":          {0, 2},
	"connector_affine_hours": {0, 168},
}

// SetSetting stores a per-tenant integer setting.
func (s *Store) SetSetting(ctx context.Context, id *Identity, key string, value int) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	r, ok := settingKeys[key]
	if !ok || value < r[0] || value > r[1] {
		return fmt.Errorf("%w: unknown setting or value outside %v", ErrInvalid, r)
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO settings (tenant_id, key, value) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id, key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, id.TenantID, key, value)
	if err == nil {
		s.Audit(ctx, id, "admin_setting", "", map[string]any{"key": key})
	}
	return err
}

// SetCompanyPrompt stores the description of the company the Dreamer uses
// to decide which personal notes are worth sharing.
func (s *Store) SetCompanyPrompt(ctx context.Context, id *Identity, text string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	if len(text) > 8000 {
		return fmt.Errorf("%w: company prompt is limited to 8000 bytes", ErrInvalid)
	}
	b, _ := json.Marshal(text)
	_, err := s.DB.Exec(ctx, `INSERT INTO settings (tenant_id, key, value) VALUES ($1,'company_prompt',$2)
		ON CONFLICT (tenant_id, key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, id.TenantID, b)
	if err == nil {
		s.Audit(ctx, id, "admin_company_prompt", "", map[string]any{"bytes": len(text)})
	}
	return err
}

// MaintenanceReport says what one maintenance pass did.
type MaintenanceReport struct {
	Tenant         string `json:"tenant"`
	Archived       int64  `json:"archived"`
	AuditDeleted   int64  `json:"audit_deleted"`
	SessionsPruned int64  `json:"sessions_pruned"`
}

// Maintain archives idle documents and prunes the audit log for every tenant.
// Settings: archive_after_days (30), audit_retention_days (365),
// audit_retention_bytes (0 = no size cap).
func (s *Store) Maintain(ctx context.Context) ([]MaintenanceReport, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, slug FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type t struct {
		id   int64
		slug string
	}
	tenants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (t, error) {
		var x t
		return x, r.Scan(&x.id, &x.slug)
	})
	if err != nil {
		return nil, err
	}
	// Expired web sessions are pruned here, like idle documents and audit rows.
	if _, err := s.DB.Exec(ctx, `DELETE FROM web_sessions WHERE expires_at < now()`); err != nil {
		return nil, err
	}
	var out []MaintenanceReport

	for _, tn := range tenants {
		rep := MaintenanceReport{Tenant: tn.slug}
		archDays := s.settingInt(ctx, tn.id, "archive_after_days", 30)
		tag, err := s.DB.Exec(ctx, `UPDATE documents SET archived_at=now()
			WHERE tenant_id=$1 AND archived_at IS NULL AND purged_at IS NULL
			  AND last_accessed_at < now() - make_interval(days => $2)`, tn.id, archDays)
		if err != nil {
			return out, err
		}
		rep.Archived = tag.RowsAffected()
		auditDays := s.settingInt(ctx, tn.id, "audit_retention_days", 365)
		tag, err = s.DB.Exec(ctx, `DELETE FROM audit WHERE tenant_id=$1 AND at < now() - make_interval(days => $2)`, tn.id, auditDays)
		if err != nil {
			return out, err
		}
		rep.AuditDeleted = tag.RowsAffected()
		if maxBytes := s.settingInt(ctx, tn.id, "audit_retention_bytes", 0); maxBytes > 0 {
			// Keep the newest rows whose summed size (text form) fits the cap.
			tag, err = s.DB.Exec(ctx, `DELETE FROM audit WHERE tenant_id=$1 AND id < coalesce((
				SELECT min(id) FROM (
					SELECT id, sum(octet_length(a::text)) OVER (ORDER BY id DESC) AS running
					FROM audit a WHERE tenant_id=$1) k
				WHERE running <= $2), 0)`, tn.id, maxBytes)
			if err != nil {
				return out, err
			}
			rep.AuditDeleted += tag.RowsAffected()
		}
		out = append(out, rep)
	}
	// web_sessions is global, not tenant-scoped: one prune pass after the loop.
	// A prune failure must not discard the per-tenant reports.
	if n, perr := s.PruneExpiredSessions(ctx); perr != nil {
		slog.Warn("session prune failed", "err", perr)
	} else {
		out = append(out, MaintenanceReport{Tenant: "*", SessionsPruned: n})
	}
	return out, nil
}

// PrincipalIDByName resolves a principal name in the caller's tenant. It is
// the exported form of principalID for callers outside this package.
func (s *Store) PrincipalIDByName(ctx context.Context, id *Identity, name string) (int64, error) {
	return s.principalID(ctx, id.TenantID, name)
}
