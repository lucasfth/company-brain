// Web sessions: cookie-backed browser logins, stored only as the SHA-256 of
// the random cookie value. Mirrors internal/acl identity model but keyed by
// the cb_session cookie instead of a bearer token.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// ErrInvalidSession is returned when a cookie does not resolve to a live session.
var ErrInvalidSession = errors.New("invalid session")

// CookieName is the browser cookie carrying the session value.
const CookieName = "cb_session"

// SessionCookie is an alias for CookieName; SessionTTL is the lifetime of a
// token-login web session (the admin UI mints these).
const (
	SessionCookie = CookieName
	SessionTTL    = 12 * time.Hour
)

// WebSession is a resolved, trusted browser session: a principal plus the CSRF
// token and the source that minted it.
type WebSession struct {
	TenantID    int64
	PrincipalID int64
	Name        string
	Admin       bool
	Source      string
	CSRF        string
	Expires     time.Time
}

// randomToken returns a URL-safe random string of n bytes of entropy.
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hashToken hashes a cookie value for storage. Only the hash is ever persisted.
func hashToken(v string) []byte {
	h := sha256.Sum256([]byte(v))
	return h[:]
}

// CreateWebSession mints a fresh session for the principal and returns the raw
// cookie value (to be set on the cb_session cookie) and the CSRF token. The
// cookie value itself is never stored; only its SHA-256 is.
func (s *Store) CreateWebSession(ctx context.Context, tenantID, principalID int64, source string, ttl time.Duration) (cookie, csrf string, err error) {
	value, err := randomToken()
	if err != nil {
		return "", "", err
	}
	csrf, err = randomToken()
	if err != nil {
		return "", "", err
	}
	_, err = s.DB.Exec(ctx, `
		INSERT INTO web_sessions (id_hash, tenant_id, principal_id, source, csrf, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + $6::interval)`,
		hashToken(value), tenantID, principalID, source, csrf, ttl.String())
	if err != nil {
		return "", "", err
	}
	return value, csrf, nil
}

// WebSession resolves a raw cookie value to its session. Returns ErrInvalidSession
// when the value is unknown or expired.
func (s *Store) WebSession(ctx context.Context, cookie string) (*WebSession, error) {
	if cookie == "" {
		return nil, ErrInvalidSession
	}
	ws := &WebSession{}
	var expires time.Time
	var disabledAt *time.Time
	err := s.DB.QueryRow(ctx, `
		SELECT ws.tenant_id, ws.principal_id, ws.source, ws.csrf, ws.expires_at,
		       p.name, p.is_admin, p.disabled_at
		FROM web_sessions ws
		JOIN principals p ON p.id = ws.principal_id
		WHERE ws.id_hash = $1`, hashToken(cookie)).
		Scan(&ws.TenantID, &ws.PrincipalID, &ws.Source, &ws.CSRF, &expires, &ws.Name, &ws.Admin, &disabledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidSession
	}
	if err != nil {
		return nil, err
	}
	if disabledAt != nil {
		return nil, ErrInvalidSession
	}
	if time.Now().After(expires) {
		return nil, ErrInvalidSession
	}
	ws.Expires = expires
	return ws, nil
}

// DeleteWebSession revokes a session by cookie value (idempotent).
func (s *Store) DeleteWebSession(ctx context.Context, cookie string) error {
	if cookie == "" {
		return nil
	}
	_, err := s.DB.Exec(ctx, `DELETE FROM web_sessions WHERE id_hash = $1`, hashToken(cookie))
	return err
}

// PruneExpiredSessions removes expired web sessions and returns how many were
// deleted. Used by the maintenance pass.
func (s *Store) PruneExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.DB.Exec(ctx, `DELETE FROM web_sessions WHERE expires_at < now()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// LoginWebSession is the only way a cb_ token becomes a web session: it
// authenticates the token, requires an admin with at least write capability,
// then mints a session. Used by the admin UI login.
func (s *Store) LoginWebSession(ctx context.Context, token string) (id *Identity, cookie, csrf string, err error) {
	id, err = s.Authenticate(ctx, token)
	if err != nil {
		return nil, "", "", err
	}
	if !id.Admin || id.Policy.Cap < acl.Write {
		return nil, "", "", ErrDenied
	}
	cookie, csrf, err = s.CreateWebSession(ctx, id.TenantID, id.PrincipalID, "token", SessionTTL)
	if err != nil {
		return nil, "", "", err
	}
	return id, cookie, csrf, nil
}

// WebSessionIdentity resolves a session cookie to the principal's Identity
// (with its write policy loaded) and the session's CSRF token. It is the
// admin-UI counterpart of WebSession, which returns the raw session record.
func (s *Store) WebSessionIdentity(ctx context.Context, cookie string) (*Identity, string, error) {
	if cookie == "" {
		return nil, "", ErrDenied
	}
	id := &Identity{}
	var csrf string
	err := s.DB.QueryRow(ctx, `
		SELECT s.csrf, p.id, p.tenant_id, p.name, p.is_admin
		FROM web_sessions s
		JOIN principals p ON p.id = s.principal_id
		WHERE s.id_hash = $1 AND s.expires_at > now()
		  AND p.disabled_at IS NULL AND NOT p.is_system AND p.tenant_id = s.tenant_id`,
		HashToken(cookie)).Scan(&csrf, &id.PrincipalID, &id.TenantID, &id.Name, &id.Admin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrDenied
	}
	if err != nil {
		return nil, "", err
	}
	if err := s.loadPolicy(ctx, id, acl.Write); err != nil {
		return nil, "", err
	}
	return id, csrf, nil
}
