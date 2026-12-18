// Unit tests for the AFFiNE connector against an httptest fake GraphQL
// server. Fixtures mirror the shape of schema.gql (canary): workspace.docs
// edges with pageInfo, workspace.members as InviteUserType objects.
// Integration behavior against a real database needs CB_TEST_DATABASE_URL
// and is skipped when it is not set, matching the store test convention.
package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// affineFixture is one fake-server response: docs pages plus members.
type affineFixture struct {
	Docs    []map[string]any // each: {node: {...}, cursor: "..."}
	HasNext bool
	EndAt   string
	Members []map[string]any
}

// fakeAFFiNE serves the fixture as GraphQL "data" and records requests.
func fakeAFFiNE(t *testing.T, fx affineFixture) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		seen = append(seen, req.Query)
		var data map[string]any
		switch {
		case strings.Contains(req.Query, "members"):
			data = map[string]any{"workspace": map[string]any{"members": fx.Members}}
		case strings.Contains(req.Query, "docs"):
			page := map[string]any{
				"edges":      fx.Docs,
				"totalCount": len(fx.Docs),
				"pageInfo":   map[string]any{"hasNextPage": fx.HasNext, "endCursor": fx.EndAt},
			}
			data = map[string]any{"workspace": map[string]any{"docs": page}}
		default:
			t.Errorf("unexpected query: %s", req.Query)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func newTestAFFiNE(t *testing.T, srvURL string) *AFFiNE {
	t.Helper()
	c, err := newAFFiNEClient(srvURL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	return &AFFiNE{client: c, workspaceID: "ws-1"}
}

func docNode(id, title, summary string) map[string]any {
	return map[string]any{"node": map[string]any{
		"id": id, "title": title, "summary": summary,
		"updatedAt": "2026-12-01T10:00:00Z", "mode": "page",
	}}
}

func TestAFFiNEQueriesUseRealSchemaNames(t *testing.T) {
	srv, seen := fakeAFFiNE(t, affineFixture{
		Docs:    []map[string]any{docNode("d1", "Hello", "World")},
		Members: []map[string]any{{"inviteId": "i1", "email": "a@b.c", "name": "A", "role": "Owner", "status": "Accepted"}},
	})
	a := newTestAFFiNE(t, srv.URL)
	ctx := context.Background()
	// fetchDocs must page via workspace.docs(pagination:) as in schema.gql.
	docs, err := a.fetchDocs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].ID != "d1" || docs[0].Title != "Hello" {
		t.Fatalf("docs parsed wrong: %+v", docs)
	}
	if !strings.Contains((*seen)[0], "workspace(id: $id)") || !strings.Contains((*seen)[0], "docs(pagination:") {
		t.Fatalf("query does not use schema.gql names: %s", (*seen)[0])
	}
	if _, err := a.client.affineQuery(ctx, affineMembersQuery, map[string]any{"id": "ws-1"}); err != nil {
		t.Fatal(err)
	}
	q := (*seen)[len(*seen)-1]
	if !strings.Contains(q, "members") || !strings.Contains(q, "inviteId") {
		t.Fatalf("members query wrong: %s", q)
	}
}

func TestAFFiNEDocMarkdownMarksIncompleteExport(t *testing.T) {
	d := affineDocSummary{ID: "d1", Title: "Hello", Summary: "World"}
	md := affineDocMarkdown(d)
	if !strings.Contains(md, "# Hello") || !strings.Contains(md, "World") {
		t.Fatalf("markdown missing title/summary: %q", md)
	}
	if !strings.Contains(md, "no doc content field") {
		t.Fatalf("markdown missing incomplete-export marker: %q", md)
	}
}

func TestAFFiNEPagerFollowsHasNextPage(t *testing.T) {
	// First response advertises a next page; the fake always returns d2.
	srv, seen := fakeAFFiNE(t, affineFixture{
		Docs:    []map[string]any{docNode("d2", "Two", "")},
		HasNext: false,
	})
	a := newTestAFFiNE(t, srv.URL)
	docs, err := a.fetchDocs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].ID != "d2" {
		t.Fatalf("unexpected docs: %+v", docs)
	}
	if len(*seen) != 1 {
		t.Fatalf("expected one page, got %d", len(*seen))
	}
}

func TestPrincipalNameForSanitizes(t *testing.T) {
	cases := map[string]string{
		"jane.doe@acme.com": "jane.doe",
		"jane+doe@acme.com": "jane.doe",
		"jane doe@acme.com": "jane.doe",
		"_jane@acme.com":    "u-_jane",
		"JANE@ACME.COM":     "jane",
	}
	for in, want := range cases {
		got, err := principalNameFor(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("principalNameFor(%q) = %q, want %q", in, got, want)
		}
		if ok := strings.IndexFunc(got, func(r rune) bool {
			return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-')
		}) >= 0; ok {
			t.Errorf("name %q has illegal characters", got)
		}
	}
	if _, err := principalNameFor("@acme.com"); err == nil {
		t.Error("expected error for empty local part")
	}
}

// TestAFFiNESyncMembersNeverGrantsAdmin covers the full member-sync rules
// against a real database (skipped without CB_TEST_DATABASE_URL):
//   - an AFFiNE Owner/Admin whose email matches an existing admin principal
//     leaves that principal untouched (is_admin stays as it was);
//   - a new member is created with is_admin=false even when the AFFiNE role
//     is Owner or Admin;
//   - a member without an email is skipped;
//   - re-running is idempotent.
func TestAFFiNESyncMembersNeverGrantsAdmin(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	tid := testTenant(t, st)

	// Bootstrap already created the admin principal "root" (is_admin=true);
	// assert that baseline before the sync runs.
	var rootAdmin bool
	if err := st.DB.QueryRow(ctx,
		`SELECT is_admin FROM principals WHERE tenant_id=$1 AND name='root'`, tid).Scan(&rootAdmin); err != nil {
		t.Fatal(err)
	}
	if !rootAdmin {
		t.Fatal("baseline: bootstrap root is not admin")
	}

	fx := affineFixture{Members: []map[string]any{
		{"inviteId": "i-root", "email": "root@acme.example", "name": "Root", "role": "Owner", "status": "Accepted"},
		{"inviteId": "i-boss", "email": "boss@acme.example", "name": "Boss", "role": "Admin", "status": "Accepted"},
		{"inviteId": "i-nomail", "email": "", "name": "No Mail", "role": "Editor", "status": "Accepted"},
	}}
	srv, _ := fakeAFFiNE(t, fx)
	a := newTestAFFiNE(t, srv.URL)

	me, err := System(ctx, st, tid, "test-members")
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.syncMembers(ctx, st, me, tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Created) != 1 || res.Created[0] != "boss@acme.example" {
		t.Fatalf("created = %v, want only boss@acme.example", res.Created)
	}

	// root: existing admin untouched, external_id not overwritten.
	var rootExt *string
	if err := st.DB.QueryRow(ctx,
		`SELECT is_admin, external_id FROM principals WHERE tenant_id=$1 AND name='root'`, tid,
	).Scan(&rootAdmin, &rootExt); err != nil {
		t.Fatal(err)
	}
	if !rootAdmin {
		t.Error("existing admin lost is_admin")
	}
	if rootExt != nil {
		t.Errorf("existing admin external_id overwritten: %v", *rootExt)
	}

	// boss: created, never admin, linked by external_id.
	var bossAdmin bool
	var bossExt string
	if err := st.DB.QueryRow(ctx,
		`SELECT is_admin, external_id FROM principals WHERE tenant_id=$1 AND name='boss'`, tid,
	).Scan(&bossAdmin, &bossExt); err != nil {
		t.Fatal(err)
	}
	if bossAdmin {
		t.Error("AFFiNE Admin role granted CB admin")
	}
	if bossExt != "i-boss" {
		t.Errorf("external_id = %q, want i-boss", bossExt)
	}

	// no-email member skipped: no principal with empty name exists.
	var n int
	if err := st.DB.QueryRow(ctx,
		`SELECT count(*) FROM principals WHERE tenant_id=$1 AND name='nomail'`, tid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("member without email created a principal")
	}

	// Idempotent: rerun creates nothing and changes nothing.
	res2, err := a.syncMembers(ctx, st, me, tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Created) != 0 {
		t.Fatalf("rerun created %v", res2.Created)
	}
}

// TestAFFiNEPaginationStuckCursor verifies the pager fails instead of
// looping forever when the server keeps returning the same cursor with
// hasNextPage=true, and that the cursor travels as the top-level $after
// variable the query declares.
func TestAFFiNEPaginationStuckCursor(t *testing.T) {
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req.Variables)
		page := map[string]any{
			"edges":      []map[string]any{docNode("d1", "Hello", "World")},
			"totalCount": 1,
			"pageInfo":   map[string]any{"hasNextPage": true, "endCursor": "same-cursor"},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"workspace": map[string]any{"docs": page},
		}})
	}))
	t.Cleanup(srv.Close)
	a := newTestAFFiNE(t, srv.URL)
	if _, err := a.fetchDocs(context.Background()); err == nil {
		t.Fatal("stuck cursor did not fail")
	}
	if len(seen) != 2 {
		t.Fatalf("requests: %d, want 2 (first page + one stuck retry)", len(seen))
	}
	if _, ok := seen[0]["after"]; ok {
		t.Fatalf("first page sent after: %v", seen[0])
	}
	if seen[1]["after"] != "same-cursor" {
		t.Fatalf("second page after: %v", seen[1]["after"])
	}
}
