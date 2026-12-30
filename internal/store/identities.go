package store

// OIDC identity linking: principal_identities maps an external (issuer,
// subject) pair to an internal principal. Email is recorded but never used as
// a link key: an IdP can re-issue or re-point an address, while the subject
// is stable per issuer.
//
// Multi-IdP note: the same human signing in through two issuers gets two
// principals by design; linking across issuers is out of scope.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// OIDCIdentity is a resolved internal identity for an external login.
type OIDCIdentity struct {
	TenantID    int64
	PrincipalID int64
	Name        string
	Admin       bool
}

// externalIdentity is what the IdP token told us about the user.
type ExternalIdentity struct {
	Issuer  string
	Subject string
	Email   string
	Name    string
	Groups  []string
}

// TenantID resolves the tenant an OIDC user lands in. An empty slug means a
// single-tenant deployment, where the only tenant (lowest id) wins.
func (s *Store) TenantID(ctx context.Context, slug string) (int64, error) {
	if slug == "" {
		var id int64
		err := s.DB.QueryRow(ctx, `SELECT id FROM tenants ORDER BY id LIMIT 1`).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrNotFound
		}
		return id, err
	}
	var id int64
	err := s.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1`, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// SessionTTL returns the configured web session lifetime. The session_hours
// setting is optional; the default is 12 hours.
func (s *Store) SessionTTL(ctx context.Context, tenantID int64) time.Duration {
	return time.Duration(s.settingVal(ctx, tenantID, "session_hours", 12)) * time.Hour
}

// EnsureOIDCIdentity links an external identity to an internal principal,
// creating the principal on first use. It never links by email: the link key
// is (issuer, subject). On a name collision the deterministic fallback
// "oidc-<hash>" wins, so two IdPs can never merge into one principal.
func (s *Store) EnsureOIDCIdentity(ctx context.Context, tenantID int64, ext ExternalIdentity, adminGroup string) (OIDCIdentity, error) {
	var id OIDCIdentity
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var pid int64
		err := tx.QueryRow(ctx, `
			SELECT principal_id FROM principal_identities
			WHERE issuer=$1 AND subject=$2`, ext.Issuer, ext.Subject).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			name := identityName(ext)
			err = tx.QueryRow(ctx, `
				INSERT INTO principals (tenant_id, kind, name)
				VALUES ($1,'user',$2)
				ON CONFLICT (tenant_id, name) DO NOTHING
				RETURNING id`, tenantID, name).Scan(&pid)
			if errors.Is(err, pgx.ErrNoRows) {
				// name already taken in this tenant: deterministic fallback.
				sum := sha256.Sum256([]byte(ext.Issuer + "\x00" + ext.Subject))
				name = "oidc-" + hex.EncodeToString(sum[:])[:12]
				err = tx.QueryRow(ctx, `
					INSERT INTO principals (tenant_id, kind, name)
					VALUES ($1,'user',$2)
					ON CONFLICT (tenant_id, name) DO NOTHING
					RETURNING id`, tenantID, name).Scan(&pid)
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO principal_identities (tenant_id, principal_id, issuer, subject, email)
				VALUES ($1,$2,$3,$4,$5)`, tenantID, pid, ext.Issuer, ext.Subject, ext.Email); err != nil {
				return err
			}
			if err := createPersonalVault(ctx, tx, tenantID, pid, name); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if _, err := tx.Exec(ctx, `
			UPDATE principal_identities SET email=$3
			WHERE issuer=$1 AND subject=$2`, ext.Issuer, ext.Subject, ext.Email); err != nil {
			return err
		}
		// Admin promotion only: never demote on login. Demotion is an admin
		// action through the existing tooling.
		if adminGroup != "" && hasGroup(ext.Groups, adminGroup) {
			if _, err := tx.Exec(ctx, `UPDATE principals SET is_admin=true WHERE id=$1`, pid); err != nil {
				return err
			}
		}
		var admin bool
		if err := tx.QueryRow(ctx, `SELECT is_admin FROM principals WHERE id=$1`, pid).Scan(&admin); err != nil {
			return err
		}
		id = OIDCIdentity{TenantID: tenantID, PrincipalID: pid, Admin: admin}
		return tx.QueryRow(ctx, `SELECT name FROM principals WHERE id=$1`, pid).Scan(&id.Name)
	})
	return id, err
}

// IdentityRow is one linked external identity, as shown to an admin.
type IdentityRow struct {
	PrincipalID int64
	Principal   string
	Issuer      string
	Subject     string
	Email       string
	LinkedAt    time.Time
}

// LinkOIDCIdentity connects an external (issuer, subject) pair to an existing
// principal. This is the admin action that fixes the "first login always
// creates oidc-<hash>" problem: the user logs in once, an admin links the
// resulting identity to the real account, and every later login resolves to
// that account. Admins only; the link key stays (issuer, subject), so the
// IdP's email claim is never consulted for the decision.
func (s *Store) LinkOIDCIdentity(ctx context.Context, id *Identity, subjectID int64, issuer, subject, email string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if issuer == "" || subject == "" {
		return fmt.Errorf("%w: issuer and subject are required", ErrInvalid)
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// The target must be a real, enabled user of this tenant.
		var kind string
		var disabled *time.Time
		err := tx.QueryRow(ctx, `
			SELECT kind, disabled_at FROM principals
			WHERE id=$1 AND tenant_id=$2`, subjectID, id.TenantID).
			Scan(&kind, &disabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no principal %d in this tenant", ErrNotFound, subjectID)
		}
		if err != nil {
			return err
		}
		if kind != "user" || disabled != nil {
			return fmt.Errorf("%w: principal %d is not an enabled user", ErrInvalid, subjectID)
		}
		// (issuer, subject) is globally unique: refuse to steal an identity
		// that is already linked, even to a principal of another tenant.
		var owner int64
		err = tx.QueryRow(ctx, `
			SELECT principal_id FROM principal_identities
			WHERE issuer=$1 AND subject=$2`, issuer, subject).Scan(&owner)
		if err == nil {
			return fmt.Errorf("%w: %s is already linked to principal %d", ErrConflict, subject, owner)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO principal_identities (tenant_id, principal_id, issuer, subject, email)
			VALUES ($1,$2,$3,$4,$5)`, id.TenantID, subjectID, issuer, subject, email); err != nil {
			return err
		}
		s.Audit(ctx, id, "admin_link_identity", "", map[string]any{
			"principal_id": subjectID, "issuer": issuer, "subject": subject,
		})
		return nil
	})
}

// UnlinkOIDCIdentity removes one external identity link, leaving the
// principal and everything it owns in place. The next login with that
// identity creates a fresh principal, as before linking.
func (s *Store) UnlinkOIDCIdentity(ctx context.Context, id *Identity, principalID int64, issuer, subject string) error {
	if err := requireAdmin(id); err != nil {
		return err
	}
	tag, err := s.DB.Exec(ctx, `
		DELETE FROM principal_identities
		WHERE tenant_id=$1 AND principal_id=$2 AND issuer=$3 AND subject=$4`,
		id.TenantID, principalID, issuer, subject)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: no such identity link", ErrNotFound)
	}
	s.Audit(ctx, id, "admin_unlink_identity", "", map[string]any{
		"principal_id": principalID, "issuer": issuer, "subject": subject,
	})
	return nil
}

// ExternalIdentities lists the linked external identities of every user of
// the tenant, for the admin user-management page.
func (s *Store) ExternalIdentities(ctx context.Context, id *Identity) ([]IdentityRow, error) {
	if err := requireAdmin(id); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `
		SELECT pi.principal_id, p.name, pi.issuer, pi.subject,
		       coalesce(pi.email,''), pi.created_at
		FROM principal_identities pi
		JOIN principals p ON p.id = pi.principal_id
		WHERE pi.tenant_id = $1
		ORDER BY p.name, pi.issuer, pi.subject`, id.TenantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (IdentityRow, error) {
		var row IdentityRow
		err := r.Scan(&row.PrincipalID, &row.Principal, &row.Issuer, &row.Subject, &row.Email, &row.LinkedAt)
		return row, err
	})
}

// identityName picks a principal name from the external identity: the email
// local part when present, else a deterministic "oidc-<hash>" fallback.
// The result always satisfies the principals name regex.
func identityName(ext ExternalIdentity) string {
	local := ext.Email
	if i := strings.IndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(local) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-.")
	if name == "" || !startsAlphaNum(rune(name[0])) {
		sum := sha256.Sum256([]byte(ext.Issuer + "\x00" + ext.Subject))
		name = "oidc-" + hex.EncodeToString(sum[:])[:12]
	}
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

func startsAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

func hasGroup(groups []string, want string) bool {
	for _, g := range groups {
		if g == want {
			return true
		}
	}
	return false
}

// LookupExternalPrincipal maps an external (issuer, subject) pair to an
// internal Identity with a policy loaded via loadPolicy.
func (s *Store) LookupExternalPrincipal(ctx context.Context, ext ExternalIdentity) (*Identity, error) {
	var id Identity
	err := s.DB.QueryRow(ctx, `
		SELECT p.id, p.tenant_id, p.name, p.is_admin
		FROM principal_identities pi JOIN principals p ON p.id = pi.principal_id
		WHERE pi.issuer=$1 AND pi.subject=$2 AND p.disabled_at IS NULL AND NOT p.is_system
		`, ext.Issuer, ext.Subject).Scan(&id.PrincipalID, &id.TenantID, &id.Name, &id.Admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDenied
	}
	if err != nil {
		return nil, err
	}
	if err := s.loadPolicy(ctx, &id, acl.Level(0)); err != nil {
		return nil, err
	}
	return &id, nil
}
