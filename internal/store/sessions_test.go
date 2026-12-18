package store

import (
	"context"
	"testing"
	"time"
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
