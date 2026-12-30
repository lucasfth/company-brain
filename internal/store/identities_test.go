package store

import (
	"context"
	"errors"
	"testing"

	"github.com/lucasfth/company-brain/internal/acl"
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

func TestLinkOIDCIdentityAdminLinks(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "link-manual")

	// An admin identity for the actor.
	var adminID int64
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO principals (tenant_id, kind, name, is_admin)
		VALUES ($1,'user','admin',true) RETURNING id`, tid).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	// An existing user, created the way the admin UI creates one.
	if err := s.CreatePrincipal(ctx, &Identity{TenantID: tid, PrincipalID: adminID, Admin: true, Policy: acl.Policy{Admin: true, Cap: acl.Write}}, "user", "alice", false); err != nil {
		t.Fatal(err)
	}
	var aliceID int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name='alice'`, tid).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	admin := &Identity{TenantID: tid, PrincipalID: adminID, Admin: true, Policy: acl.Policy{Admin: true, Cap: acl.Write}}

	// Linking an existing user by (issuer, subject) attaches the identity.
	if err := s.LinkOIDCIdentity(ctx, admin, aliceID, "https://idp.example", "user-9", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	// A later login with that identity resolves to alice, not a new principal.
	id, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "user-9", Email: "alice@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if id.PrincipalID != aliceID || id.Name != "alice" {
		t.Fatalf("linked login resolved to %+v, want alice (%d)", id, aliceID)
	}
	// The listing shows the link.
	rows, err := s.ExternalIdentities(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, row := range rows {
		if row.Issuer == "https://idp.example" && row.Subject == "user-9" && row.Principal == "alice" {
			found = true
		}
	}
	if !found {
		t.Fatalf("link not listed: %+v", rows)
	}
	// An audit row was written.
	var n int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM audit WHERE tenant_id=$1 AND action='admin_link_identity'`, tid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
}

func TestLinkOIDCIdentityRefusals(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := newLinkTenant(t, s, "link-refuse")

	var adminID int64
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO principals (tenant_id, kind, name, is_admin)
		VALUES ($1,'user','admin',true) RETURNING id`, tid).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	admin := &Identity{TenantID: tid, PrincipalID: adminID, Admin: true, Policy: acl.Policy{Admin: true, Cap: acl.Write}}

	// A non-admin may not link.
	if err := s.LinkOIDCIdentity(ctx, &Identity{TenantID: tid}, 1, "https://idp.example", "s", ""); !errors.Is(err, ErrDenied) {
		t.Fatalf("non-admin link: %v", err)
	}
	// A missing issuer or subject is invalid.
	if err := s.LinkOIDCIdentity(ctx, admin, 1, "", "s", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty issuer: %v", err)
	}
	if err := s.LinkOIDCIdentity(ctx, admin, 1, "https://idp.example", "  ", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank subject: %v", err)
	}
	// A group cannot be linked.
	var groupID int64
	if err := s.DB.QueryRow(ctx, `
		INSERT INTO principals (tenant_id, kind, name) VALUES ($1,'group','team') RETURNING id`, tid).Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkOIDCIdentity(ctx, admin, groupID, "https://idp.example", "g1", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("group link: %v", err)
	}
	// A principal from another tenant is not found: the tenant exists but has
	// no principals, so the link target is missing in this tenant.
	newLinkTenant(t, s, "link-other")
	if err := s.LinkOIDCIdentity(ctx, admin, adminID+1000, "https://idp.example", "o1", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other-tenant link: %v", err)
	}
	// The same (issuer, subject) cannot be linked twice: conflict.
	if err := s.CreatePrincipal(ctx, &Identity{TenantID: tid, PrincipalID: adminID, Admin: true, Policy: acl.Policy{Admin: true, Cap: acl.Write}}, "user", "alice", false); err != nil {
		t.Fatal(err)
	}
	var userPID int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=$1 AND name='alice'`, tid).Scan(&userPID); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkOIDCIdentity(ctx, admin, userPID, "https://idp.example", "dup", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkOIDCIdentity(ctx, admin, userPID, "https://idp.example", "dup", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate link: %v", err)
	}
	// Unlink removes it and a later login creates a fresh principal again.
	if err := s.UnlinkOIDCIdentity(ctx, admin, userPID, "https://idp.example", "dup"); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlinkOIDCIdentity(ctx, admin, userPID, "https://idp.example", "dup"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlink twice: %v", err)
	}
	id, err := s.EnsureOIDCIdentity(ctx, tid, ExternalIdentity{
		Issuer: "https://idp.example", Subject: "dup", Email: "dup@example.com",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if id.PrincipalID == userPID {
		t.Fatal("after unlink, login must not resolve to the old principal")
	}
}
