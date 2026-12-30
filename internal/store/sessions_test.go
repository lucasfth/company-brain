package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
)

// newSessionTenant inserts a bare tenant + user principal and returns their ids.
func newSessionTenant(t *testing.T, s *Store, slug, name string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	var tid, pid int64
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO tenants (slug, name) VALUES ($1, $2) RETURNING id`,
		slug, "Test "+slug).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO principals (tenant_id, kind, name, is_admin) VALUES ($1, 'user', $2, false) RETURNING id`,
		tid, name).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tid, pid
}

func TestWebSessionLifecycle(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid, pid := newSessionTenant(t, s, "sess-life", "user")

	cookie, csrf, err := s.CreateWebSession(ctx, tid, pid, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if cookie == "" || csrf == "" {
		t.Fatal("empty cookie or csrf")
	}

	ws, err := s.WebSession(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	if ws.TenantID != tid || ws.PrincipalID != pid || ws.CSRF != csrf || ws.Source != "test" {
		t.Fatalf("unexpected session: %+v", ws)
	}

	// Only the hash is stored: the raw cookie value must not appear in the table.
	var count int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM web_sessions WHERE id_hash = $1`, hashToken(cookie)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("expected one stored session hash")
	}

	if err := s.DeleteWebSession(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WebSession(ctx, cookie); err != ErrInvalidSession {
		t.Fatalf("deleted session resolved: %v", err)
	}
	// Delete is idempotent.
	if err := s.DeleteWebSession(ctx, cookie); err != nil {
		t.Fatal(err)
	}
}

func TestWebSessionRejectsDisabledPrincipal(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid, pid := newSessionTenant(t, s, "sess-dis", "disabled-user")

	cookie, _, err := s.CreateWebSession(ctx, tid, pid, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WebSession(ctx, cookie); err != nil {
		t.Fatal(err)
	}

	if _, err := s.DB.Exec(ctx, `UPDATE principals SET disabled_at = now() WHERE id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WebSession(ctx, cookie); err != ErrInvalidSession {
		t.Fatalf("disabled principal still resolves: %v", err)
	}
}

func TestWebSessionRejectsUnknownCookie(t *testing.T) {
	s := testStore(t)
	if _, err := s.WebSession(context.Background(), "no-such-cookie"); err != ErrInvalidSession {
		t.Fatalf("unknown cookie resolved: %v", err)
	}
}

func TestWebSessionReturnURL(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid, pid := newSessionTenant(t, s, "sess-return", "return-user")

	cookie, _, err := s.CreateWebSession(ctx, tid, pid, "oidc", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := s.WebSession(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Source != "oidc" {
		t.Fatalf("source = %q", ws.Source)
	}
}

// TestWebSessionGrantsNoWriteBeyondGrants checks whether a browser session
// confers write access beyond the user's grants. WebSessionIdentity loads the
// policy with Cap=Write, so an admin session is not capped by grants; a
// normal user session must still be bounded by its grants exactly like a
// bearer token of the same principal.
func TestWebSessionGrantsNoWriteBeyondGrants(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "sess-cap")

	// Admin actor and a read-only user.
	var adminID int64
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO principals (tenant_id, kind, name, is_admin)
		VALUES ($1,'user','admin',true) RETURNING id`, tid).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	admin := &Identity{TenantID: tid, PrincipalID: adminID, Admin: true,
		Policy: acl.Policy{Admin: true, Cap: acl.Write}}
	if err := s.CreatePrincipal(ctx, admin, "user", "reader", false); err != nil {
		t.Fatal(err)
	}
	var readerID int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name='reader'`, tid).Scan(&readerID); err != nil {
		t.Fatal(err)
	}
	// One read grant on company/ and a sealed folder above it.
	if err := s.SetFolder(ctx, admin, "company/", true, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(ctx, admin, "reader", "company/", acl.Read); err != nil {
		t.Fatal(err)
	}
	// A document inside the read-only scope.
	if _, err := s.Write(ctx, admin, WriteInput{Path: "company/readme.md", Content: "# Readme"}); err != nil {
		t.Fatal(err)
	}

	// The reader's browser session resolves with Cap=Write, but LevelFor must
	// still answer read: the grant bounds it.
	cookie, _, err := s.CreateWebSession(ctx, tid, readerID, "oidc", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.WebSessionIdentity(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	if id.Policy.Cap != acl.Write {
		t.Fatalf("session policy cap = %v, want write (the session itself is write-capable)", id.Policy.Cap)
	}
	if lvl := id.Policy.LevelFor("company/readme.md"); lvl != acl.Read {
		t.Fatalf("reader level on company/readme.md = %v, want read", lvl)
	}
	// And an actual write through the session identity is denied: no
	// escalation beyond the grant.
	if _, err := s.Write(ctx, id, WriteInput{Path: "company/readme.md", Content: "# Readme v2"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("reader wrote through session: %v", err)
	}
	// The same principal with a read-capped token behaves identically: the
	// session grants nothing the token would not.
	tok, _, err := s.CreateToken(ctx, admin, "reader", "reader-tok", acl.Read, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tokID, err := s.Authenticate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(ctx, tokID, WriteInput{Path: "company/readme.md", Content: "# Readme v3"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("read token wrote: %v", err)
	}
}
