package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Integration tests need CB_TEST_DATABASE_URL pointing at an empty,
// disposable database. Each test run drops and recreates the schema.
func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("CB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func auth(t *testing.T, s *Store, tok string) *Identity {
	t.Helper()
	id, err := s.Authenticate(context.Background(), tok)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	return id
}

func intp(v int) *int { return &v }

func TestEndToEnd(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	adminTok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, adminTok)

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreatePrincipal(ctx, admin, "user", "alice", false))
	must(s.CreatePrincipal(ctx, admin, "user", "bob", false))
	must(s.CreatePrincipal(ctx, admin, "group", "employees", false))
	must(s.CreatePrincipal(ctx, admin, "group", "hr", false))
	must(s.AddMember(ctx, admin, "employees", "alice"))
	must(s.AddMember(ctx, admin, "employees", "bob"))
	must(s.AddMember(ctx, admin, "hr", "alice"))
	must(s.SetGrant(ctx, admin, "employees", "company/", acl.Propose))
	must(s.SetFolder(ctx, admin, "company/hr/", true, "HR only"))
	must(s.SetGrant(ctx, admin, "hr", "company/hr/", acl.Write))

	aliceTok, _, err := s.CreateToken(ctx, admin, "alice", "laptop", acl.Write, 0)
	must(err)
	bobTok, _, err := s.CreateToken(ctx, admin, "bob", "agent", acl.Write, 0)
	must(err)
	bobReadTok, _, err := s.CreateToken(ctx, admin, "bob", "reader", acl.Read, 0)
	must(err)
	alice, bob, bobRead := auth(t, s, aliceTok), auth(t, s, bobTok), auth(t, s, bobReadTok)

	// Admin writes a handbook; edits are implicit supersedes.
	r, err := s.Write(ctx, admin, WriteInput{Path: "company/handbook.md", Content: "# Handbook\nVacation is 25 days."})
	must(err)
	if r.Status != "written" || r.Rev != 1 {
		t.Fatalf("write: %+v", r)
	}
	t1 := time.Now()
	time.Sleep(20 * time.Millisecond)
	_, err = s.Write(ctx, admin, WriteInput{Path: "company/handbook.md", Content: "# Handbook\nVacation is 30 days.", ExpectedRev: intp(1)})
	must(err)
	if _, err := s.Write(ctx, admin, WriteInput{Path: "company/handbook.md", Content: "stale", ExpectedRev: intp(1)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write: %v", err)
	}

	// Point-in-time read.
	old, err := s.Read(ctx, bob, ReadInput{Path: "company/handbook.md", AsOf: &t1})
	must(err)
	if old.Rev != 1 || old.Vault != "company" {
		t.Fatalf("as-of read: rev %d vault %s", old.Rev, old.Vault)
	}

	// Bob (propose on company/) files a proposal; alice cannot decide it
	// (propose only), admin accepts it.
	pr, err := s.Write(ctx, bob, WriteInput{Path: "company/handbook.md", Content: "# Handbook\nVacation is 30 days. Fridays off.", Reason: "new policy"})
	must(err)
	if pr.Status != "proposed" {
		t.Fatalf("bob should propose: %+v", pr)
	}
	if _, err := s.Decide(ctx, alice, pr.ProposalID, true, ""); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice decided: %v", err)
	}
	ps, err := s.Proposals(ctx, admin, false)
	must(err)
	if len(ps) != 1 {
		t.Fatalf("admin proposals: %d", len(ps))
	}
	dr, err := s.Decide(ctx, admin, pr.ProposalID, true, "ok")
	must(err)
	if dr.Status != "accepted" || dr.Rev != 3 {
		t.Fatalf("decide: %+v", dr)
	}
	hist, err := s.History(ctx, bob, "company/handbook.md")
	must(err)
	if len(hist) != 3 || hist[0].Author != "bob" || hist[0].ApprovedBy != "root" {
		t.Fatalf("history: %+v", hist)
	}

	// Sealed HR folder: alice (hr) writes, bob cannot read, search or list it.
	_, err = s.Write(ctx, alice, WriteInput{Path: "company/hr/salaries.md", Content: "# Salaries\nconfidential pineapple"})
	must(err)
	if _, err := s.Read(ctx, bob, ReadInput{Path: "company/hr/salaries.md"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("bob read hr: %v", err)
	}
	if hits, _ := s.Search(ctx, bob, SearchInput{Query: "pineapple"}); len(hits) != 0 {
		t.Fatalf("bob found hr doc: %+v", hits)
	}
	if hits, _ := s.Search(ctx, alice, SearchInput{Query: "pineapple"}); len(hits) != 1 {
		t.Fatalf("alice search hr: %+v", hits)
	}
	if hits, _ := s.List(ctx, bob, "company/", 100, false); len(hits) != 1 {
		t.Fatalf("bob list company: %+v", hits)
	}

	// Personal vaults: bob writes his own, alice cannot read it, admin can.
	_, err = s.Write(ctx, bob, WriteInput{Path: "personal/bob/ideas.md", Content: "# Ideas\nmango"})
	must(err)
	if _, err := s.Read(ctx, alice, ReadInput{Path: "personal/bob/ideas.md"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice read bob: %v", err)
	}
	d, err := s.Read(ctx, admin, ReadInput{Path: "personal/bob/ideas.md"})
	must(err)
	if d.Vault != "personal:bob" {
		t.Fatalf("vault label %q", d.Vault)
	}
	if hits, _ := s.Search(ctx, bob, SearchInput{Query: "mango"}); len(hits) != 1 || hits[0].Vault != "own" {
		t.Fatalf("bob own search: %+v", hits)
	}

	// Token cap: bob's read-only token cannot write even his own vault.
	if _, err := s.Write(ctx, bobRead, WriteInput{Path: "personal/bob/x.md", Content: "x"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("read token wrote: %v", err)
	}
	// Non-admins cannot use admin actions.
	if err := s.SetGrant(ctx, alice, "alice", "company/", acl.Write); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice granted herself: %v", err)
	}

	// Archive after idle time, still searchable with include_archived,
	// restored on read.
	_, err = s.DB.Exec(ctx, `UPDATE documents SET last_accessed_at = now() - interval '31 days' WHERE path='company/handbook.md'`)
	must(err)
	rep, err := s.Maintain(ctx)
	must(err)
	if rep[0].Archived != 1 {
		t.Fatalf("maintain: %+v", rep)
	}
	if hits, _ := s.Search(ctx, bob, SearchInput{Query: "vacation"}); len(hits) != 0 {
		t.Fatalf("archived doc in default search: %+v", hits)
	}
	hits, err := s.Search(ctx, bob, SearchInput{Query: "vacation", IncludeArchived: true})
	must(err)
	if len(hits) != 1 || !hits[0].Archived {
		t.Fatalf("archived search: %+v", hits)
	}
	_, err = s.Read(ctx, bob, ReadInput{Path: "company/handbook.md"})
	must(err)
	if hits, _ := s.Search(ctx, bob, SearchInput{Query: "vacation"}); len(hits) != 1 {
		t.Fatalf("read should unarchive: %+v", hits)
	}

	// Purge erases all versions and leaves a tombstone plus audit entry.
	if _, err := s.Purge(ctx, alice, "personal/bob/ideas.md", "gdpr"); !errors.Is(err, ErrDenied) {
		t.Fatalf("alice purged: %v", err)
	}
	n, err := s.Purge(ctx, admin, "personal/bob/ideas.md", "gdpr request 17")
	must(err)
	if n != 1 {
		t.Fatalf("purged %d versions", n)
	}
	var leftover int
	must(s.DB.QueryRow(ctx, `SELECT count(*) FROM versions WHERE content LIKE '%mango%'`).Scan(&leftover))
	if leftover != 0 {
		t.Fatal("purged content still stored")
	}
	if _, err := s.Read(ctx, bob, ReadInput{Path: "personal/bob/ideas.md"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read purged: %v", err)
	}

	// Everything is audited, including denials and admin reads.
	var actions []string
	rows, _ := s.DB.Query(ctx, `SELECT DISTINCT action FROM audit ORDER BY 1`)
	actions, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	for _, want := range []string{"admin_purge", "denied_read", "denied_write", "propose", "proposal_accepted", "read", "search", "write"} {
		found := false
		for _, a := range actions {
			found = found || a == want
		}
		if !found {
			t.Errorf("audit missing %q (have %v)", want, actions)
		}
	}

	// Expired or revoked tokens are rejected.
	_, err = s.DB.Exec(ctx, `UPDATE tokens SET revoked_at=now() WHERE label='reader'`)
	must(err)
	if _, err := s.Authenticate(ctx, bobReadTok); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked token: %v", err)
	}
	if _, err := s.Authenticate(ctx, "cb_nope"); !errors.Is(err, ErrDenied) {
		t.Fatalf("bogus token: %v", err)
	}
}

func TestAuditRetentionBySize(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, tok)
	for i := range 200 {
		s.Audit(ctx, admin, "read", fmt.Sprintf("company/%d.md", i), nil)
	}
	if err := s.SetSetting(ctx, admin, "audit_retention_bytes", 5000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	var n, size int
	if err := s.DB.QueryRow(ctx, `SELECT count(*), coalesce(sum(octet_length(a::text)),0) FROM audit a`).Scan(&n, &size); err != nil {
		t.Fatal(err)
	}
	if size > 5000 || n == 0 || n >= 200 {
		t.Fatalf("after size cap: %d rows, %d bytes", n, size)
	}
}

// TestClaimConnectorSync verifies the atomic claim: the first caller wins,
// a second caller within the window stands down, and after the window the
// claim is available again.
func TestClaimConnectorSync(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour); err != nil {
		t.Fatal(err)
	}
	var tid int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1`, "acme").Scan(&tid); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	window := 24 * time.Hour

	ok, err := s.ClaimConnectorSync(ctx, tid, "affine", window, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("first claim lost")
	}
	ok, err = s.ClaimConnectorSync(ctx, tid, "affine", window, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("second claim within window should stand down")
	}
	ok, err = s.ClaimConnectorSync(ctx, tid, "affine", window, now.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("claim after the window should succeed")
	}
}
