package store

import (
	"context"
	"testing"
)

func newLinkTenant(t *testing.T, s *Store, slug string) int64 {
	t.Helper()
	var tid int64
	if err := s.DB.QueryRow(context.Background(), `
		INSERT INTO tenants (slug, name) VALUES ($1, $2) RETURNING id`,
		slug, "Test "+slug).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	return tid
}

func TestEnsureOIDCIdentityCreatesPrincipal(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "link-create")

	id, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "user-1", Email: "alice@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if id.TenantID != tid || id.PrincipalID == 0 || id.Name != "alice" {
		t.Fatalf("unexpected identity: %+v", id)
	}
	// The personal vault folder was created for the new principal.
	var n int
	if err := s.DB.QueryRow(ctx, `
		SELECT count(*) FROM folders WHERE tenant_id=$1 AND path=$2`,
		tid, "personal/alice/").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("expected the personal vault folder")
	}
}

func TestEnsureOIDCIdentityLinksBySubjectNotEmail(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "link-subject")

	// Two different IdPs issuing the same email must not merge.
	a, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "same-email", Email: "shared@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://other.example", Subject: "same-email", Email: "shared@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if a.PrincipalID == b.PrincipalID {
		t.Fatal("different issuers with the same email must not link to one principal")
	}
	// Re-linking with the same issuer+subject updates the stored email.
	if _, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "same-email", Email: "new@example.com",
	}, ""); err != nil {
		t.Fatal(err)
	}
	var email string
	if err := s.DB.QueryRow(ctx, `
		SELECT email FROM principal_identities WHERE issuer=$1 AND subject=$2`,
		"https://idp.example", "same-email").Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email != "new@example.com" {
		t.Fatalf("email not updated: %q", email)
	}
}

func TestEnsureOIDCIdentityAdminGroup(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "link-admin")

	id, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "admin-1", Groups: []string{"admins"},
	}, "admins")
	if err != nil {
		t.Fatal(err)
	}
	if !id.Admin {
		t.Fatal("expected admin promotion via group")
	}
	// A later login without the group must not demote (promotion only).
	id, err = s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "admin-1",
	}, "admins")
	if err != nil {
		t.Fatal(err)
	}
	if !id.Admin {
		t.Fatal("admin must not be demoted on login")
	}
}

func TestAuditRowsAreWritten(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "audit-link")

	id, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "audit-user", Email: "audit@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Audit(ctx, &Identity{TenantID: tid, PrincipalID: id.PrincipalID}, "test.oidc", "/auth/callback", nil)
	var n int
	if err := s.DB.QueryRow(ctx, `
		SELECT count(*) FROM audit WHERE tenant_id=$1 AND action=$2`,
		tid, "test.oidc").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected one audit row, got %d", n)
	}
}
