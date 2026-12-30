package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

// testAPI bootstraps a disposable database, mounts the API under /api/web
// and the SPA under /app, and returns the server plus helpers. Other workers
// share the test database, so each run drops and recreates the schema.
func testAPI(t *testing.T) (*httptest.Server, *store.Store, *store.Identity) {
	t.Helper()
	dbURL := os.Getenv("CB_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.DB.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	adminTok, err := st.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.Authenticate(ctx, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	api := New(st, nil)
	mux := http.NewServeMux()
	mux.Handle("/api/web/", http.StripPrefix("/api/web", api.Handler()))
	mux.Handle("/app/", http.StripPrefix("/app", api.SPA()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, st, admin
}

// client is a cookie-carrying test client for one web session.
type client struct {
	t    *testing.T
	ts   *httptest.Server
	jar  map[string]string
	csrf string
}

func newClient(t *testing.T, ts *httptest.Server, st *store.Store, name string) *client {
	t.Helper()
	ctx := context.Background()
	var pid int64
	if err := st.DB.QueryRow(ctx, `SELECT id FROM principals WHERE tenant_id=(SELECT id FROM tenants WHERE slug='acme') AND name=$1`, name).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	cookie, csrf, err := st.CreateWebSession(ctx, adminTenant(t, st), pid, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, ts: ts, jar: map[string]string{store.CookieName: cookie}, csrf: csrf}
}

func adminTenant(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var tid int64
	if err := st.DB.QueryRow(context.Background(), `SELECT id FROM tenants WHERE slug='acme'`).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	return tid
}

func (c *client) do(method, path string, body any) (*http.Response, string) {
	c.t.Helper()
	var r *http.Request
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		r, _ = http.NewRequest(method, c.ts.URL+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r, _ = http.NewRequest(method, c.ts.URL+path, nil)
	}
	for k, v := range c.jar {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	if method != http.MethodGet {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.ts.Client().Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	buf := new(strings.Builder)
	if _, err := io.Copy(buf, resp.Body); err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp, buf.String()
}

// doCSRF issues a POST with an explicit CSRF header value ("" means the
// header is sent empty).
func (c *client) doCSRF(csrf, method, path string, body any) (*http.Response, string) {
	c.t.Helper()
	var r *http.Request
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		r, _ = http.NewRequest(method, c.ts.URL+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r, _ = http.NewRequest(method, c.ts.URL+path, nil)
	}
	for k, v := range c.jar {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	r.Header.Set("X-CSRF-Token", csrf)
	resp, err := c.ts.Client().Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	buf := new(strings.Builder)
	if _, err := io.Copy(buf, resp.Body); err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp, buf.String()
}

func (c *client) getJSON(path string, out any) int {
	c.t.Helper()
	resp, body := c.do(http.MethodGet, path, nil)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		c.t.Fatalf("get %s: %v (body %q)", path, err, body)
	}
	return resp.StatusCode
}

func decode(t *testing.T, body string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

func mustWrite(t *testing.T, st *store.Store, id *store.Identity, path, content string, rev int) {
	t.Helper()
	res, err := st.Write(context.Background(), id, store.WriteInput{Path: path, Content: content, ExpectedRev: &rev})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "written" {
		t.Fatalf("write %s: %+v", path, res)
	}
}

// TestWebAPIEndToEnd walks the full contract: me, pages, page (with rev),
// history, search, graph, write, proposals and decide, checking shapes and
// permission levels.
func TestWebAPIEndToEnd(t *testing.T) {
	ts, st, admin := testAPI(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Fixtures: admin writes company docs; alice can write, bob can propose;
	// company/hr is sealed and alice-only; bob has a personal vault.
	must(st.CreatePrincipal(ctx, admin, "user", "alice", false))
	must(st.CreatePrincipal(ctx, admin, "user", "bob", false))
	must(st.SetGrant(ctx, admin, "alice", "company/", acl.Write))
	must(st.SetGrant(ctx, admin, "bob", "company/", acl.Propose))
	must(st.SetFolder(ctx, admin, "company/hr/", true, "HR only"))
	must(st.SetGrant(ctx, admin, "alice", "company/hr/", acl.Write))

	mustWrite(t, st, admin, "company/handbook.md", "# Handbook\nVacation is 25 days. See [[onboarding]] and [hr](hr/salaries.md).", 0)
	mustWrite(t, st, admin, "company/onboarding.md", "# Onboarding\nDay one #tags", 0)
	mustWrite(t, st, admin, "company/hr/salaries.md", "# Salaries\nconfidential pineapple", 0)

	alice := newClient(t, ts, st, "alice")
	bob := newClient(t, ts, st, "bob")

	// --- /me ---
	var me map[string]any
	if code := alice.getJSON("/api/web/me", &me); code != http.StatusOK {
		t.Fatalf("me: %d", code)
	}
	if me["name"] != "alice" || me["admin"] != false || me["csrf"] == "" {
		t.Fatalf("me: %+v", me)
	}
	alice.csrf = me["csrf"].(string)

	// No session: 401 everywhere.
	noSession := &client{t: t, ts: ts, jar: map[string]string{}}
	resp, _ := noSession.do(http.MethodGet, "/api/web/me", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no session me: %d", resp.StatusCode)
	}

	// --- CSRF: every POST needs the header ---
	resp, body := alice.doCSRF("", http.MethodPost, "/api/web/page", map[string]any{"path": "company/x.md", "content": "x", "expected_rev": 0})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("csrf-less post: %d %s", resp.StatusCode, body)
	}
	r2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/web/page", strings.NewReader(`{"path":"company/x.md","content":"x","expected_rev":0}`))
	r2.Header.Set("Content-Type", "application/json")
	r2.AddCookie(&http.Cookie{Name: store.CookieName, Value: alice.jar[store.CookieName]})
	r2.Header.Set("X-CSRF-Token", "wrong")
	resp2, err := ts.Client().Do(r2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong csrf: %d", resp2.StatusCode)
	}

	// --- /pages: readable pages only, with levels ---
	var pagesResp struct {
		Pages []struct {
			Path  string `json:"path"`
			Can   string `json:"can"`
			Title string `json:"title"`
			Rev   int    `json:"rev"`
		} `json:"pages"`
	}
	if code := alice.getJSON("/api/web/pages", &pagesResp); code != http.StatusOK {
		t.Fatalf("pages: %d", code)
	}
	seen := map[string]string{}
	for _, p := range pagesResp.Pages {
		seen[p.Path] = p.Can
	}
	if seen["company/handbook.md"] != "write" || seen["company/hr/salaries.md"] != "write" {
		t.Fatalf("alice pages: %v", seen)
	}
	var bobPages struct {
		Pages []struct {
			Path string `json:"path"`
			Can  string `json:"can"`
		} `json:"pages"`
	}
	if code := bob.getJSON("/api/web/pages", &bobPages); code != http.StatusOK {
		t.Fatalf("bob pages: %d", code)
	}
	bobSeen := map[string]string{}
	for _, p := range bobPages.Pages {
		bobSeen[p.Path] = p.Can
	}
	// The sealed HR page must not appear for bob at all.
	if _, ok := bobSeen["company/hr/salaries.md"]; ok {
		t.Fatalf("bob sees sealed hr page: %v", bobSeen)
	}
	if bobSeen["company/handbook.md"] != "propose" {
		t.Fatalf("bob level: %v", bobSeen)
	}

	// --- /page: current, by rev, hidden page 404 for bob ---
	var page struct {
		store.Doc
		Can string `json:"can"`
	}
	if code := alice.getJSON("/api/web/page?path=company/handbook.md", &page); code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}
	if page.Can != "write" || page.Rev != 1 || page.Title != "Handbook" {
		t.Fatalf("page shape: %+v", page)
	}
	if code := alice.getJSON("/api/web/page?path=company/hr/salaries.md", &page); code != http.StatusOK {
		t.Fatalf("alice hr page: %d", code)
	}
	resp, _ = bob.do(http.MethodGet, "/api/web/page?path=company/hr/salaries.md", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob hr page: %d (must not distinguish missing from unreadable)", resp.StatusCode)
	}
	resp, _ = bob.do(http.MethodGet, "/api/web/page?path=company/nope.md", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob missing page: %d", resp.StatusCode)
	}

	// --- /history ---
	var hist struct {
		Revisions []store.HistoryEntry `json:"revisions"`
	}
	if code := alice.getJSON("/api/web/history?path=company/handbook.md", &hist); code != http.StatusOK {
		t.Fatalf("history: %d", code)
	}
	if len(hist.Revisions) != 1 || hist.Revisions[0].Rev != 1 {
		t.Fatalf("history shape: %+v", hist)
	}
	resp, _ = bob.do(http.MethodGet, "/api/web/history?path=company/hr/salaries.md", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob history hr: %d", resp.StatusCode)
	}

	// --- /search: hidden page invisible to bob ---
	var search struct {
		Hits []store.Hit `json:"hits"`
	}
	if code := bob.getJSON("/api/web/search?q=pineapple", &search); code != http.StatusOK {
		t.Fatalf("search: %d", code)
	}
	if len(search.Hits) != 0 {
		t.Fatalf("bob found sealed page in search: %+v", search.Hits)
	}
	if code := alice.getJSON("/api/web/search?q=pineapple", &search); code != http.StatusOK {
		t.Fatalf("search alice: %d", code)
	}
	if len(search.Hits) != 1 || search.Hits[0].Path != "company/hr/salaries.md" {
		t.Fatalf("alice search: %+v", search.Hits)
	}

	// --- /graph: nodes readable only, links resolved, hidden targets omitted ---
	var graph struct {
		Nodes []struct {
			Path  string   `json:"path"`
			Title string   `json:"title"`
			Tags  []string `json:"tags"`
		} `json:"nodes"`
		Links []struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"links"`
	}
	if code := alice.getJSON("/api/web/graph", &graph); code != http.StatusOK {
		t.Fatalf("graph: %d", code)
	}
	alicePaths := map[string]bool{}
	for _, n := range graph.Nodes {
		alicePaths[n.Path] = true
	}
	if !alicePaths["company/hr/salaries.md"] || !alicePaths["company/onboarding.md"] {
		t.Fatalf("alice graph nodes: %v", alicePaths)
	}
	found := map[string]bool{}
	for _, l := range graph.Links {
		found[l.Source+"->"+l.Target] = true
	}
	if !found["company/handbook.md->company/onboarding.md"] {
		t.Fatalf("wiki link missing: %+v", graph.Links)
	}
	if !found["company/handbook.md->company/hr/salaries.md"] {
		t.Fatalf("relative md link missing: %+v", graph.Links)
	}
	// Tags come from content.
	for _, n := range graph.Nodes {
		if n.Path == "company/onboarding.md" && len(n.Tags) != 1 {
			t.Fatalf("tags: %+v", n.Tags)
		}
	}
	var bobGraph struct {
		Nodes []struct {
			Path string `json:"path"`
		} `json:"nodes"`
		Links []struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"links"`
	}
	if code := bob.getJSON("/api/web/graph", &bobGraph); code != http.StatusOK {
		t.Fatalf("bob graph: %d", code)
	}
	bobPaths := map[string]bool{}
	for _, n := range bobGraph.Nodes {
		bobPaths[n.Path] = true
	}
	if bobPaths["company/hr/salaries.md"] {
		t.Fatalf("bob graph sees sealed node: %v", bobPaths)
	}
	for _, l := range bobGraph.Links {
		if l.Target == "company/hr/salaries.md" {
			t.Fatalf("bob graph links to sealed page: %+v", bobGraph.Links)
		}
	}

	// --- POST /page: alice writes directly ---
	resp, body = alice.do(http.MethodPost, "/api/web/page", map[string]any{
		"path": "company/new.md", "content": "# New\nHello", "expected_rev": 0, "reason": "kickoff",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("write: %d %s", resp.StatusCode, body)
	}
	var wr store.WriteResult
	decode(t, body, &wr)
	if wr.Status != "written" || wr.Rev != 1 {
		t.Fatalf("write result: %+v", wr)
	}

	// Rev conflict: 409 with current_rev.
	resp, body = alice.do(http.MethodPost, "/api/web/page", map[string]any{
		"path": "company/new.md", "content": "# New v2", "expected_rev": 1,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second write: %d", resp.StatusCode)
	}
	resp, body = alice.do(http.MethodPost, "/api/web/page", map[string]any{
		"path": "company/new.md", "content": "# New v3", "expected_rev": 1,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale write: %d %s", resp.StatusCode, body)
	}
	var conflict map[string]any
	decode(t, body, &conflict)
	if conflict["current_rev"] != float64(2) {
		t.Fatalf("conflict body: %+v", conflict)
	}

	// Restore = POST /page with old content and the current expected_rev.
	resp, body = alice.do(http.MethodPost, "/api/web/page", map[string]any{
		"path": "company/new.md", "content": "# New\nHello", "expected_rev": 2, "reason": "restore",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore: %d %s", resp.StatusCode, body)
	}
	decode(t, body, &wr)
	if wr.Status != "written" || wr.Rev != 3 {
		t.Fatalf("restore result: %+v", wr)
	}

	// --- bob proposes; alice decides ---
	resp, body = bob.do(http.MethodPost, "/api/web/page", map[string]any{
		"path": "company/handbook.md", "content": "# Handbook\nVacation is 30 days.", "expected_rev": 1, "reason": "policy",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob propose: %d %s", resp.StatusCode, body)
	}
	decode(t, body, &wr)
	if wr.Status != "proposed" || wr.ProposalID == 0 {
		t.Fatalf("propose result: %+v", wr)
	}
	pid := wr.ProposalID

	// Bob cannot decide his own proposal (propose level).
	resp, body = bob.do(http.MethodPost, "/api/web/proposals/decide", map[string]any{"id": pid, "accept": true})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob decide: %d %s", resp.StatusCode, body)
	}

	var props struct {
		Proposals []store.Proposal `json:"proposals"`
	}
	if code := alice.getJSON("/api/web/proposals", &props); code != http.StatusOK {
		t.Fatalf("proposals: %d", code)
	}
	if len(props.Proposals) != 1 || props.Proposals[0].Content == "" || !props.Proposals[0].CanDecide {
		t.Fatalf("proposal list: %+v", props.Proposals)
	}

	resp, body = alice.do(http.MethodPost, "/api/web/proposals/decide", map[string]any{"id": pid, "accept": true, "note": "ok"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("decide: %d %s", resp.StatusCode, body)
	}
	decode(t, body, &wr)
	if wr.Status != "accepted" || wr.Rev != 2 {
		t.Fatalf("decide result: %+v", wr)
	}

	// The proposal is decided now: not in the open list anymore.
	if code := alice.getJSON("/api/web/proposals", &props); code != http.StatusOK {
		t.Fatalf("proposals after: %d", code)
	}
	if len(props.Proposals) != 0 {
		t.Fatalf("open proposals after decide: %+v", props.Proposals)
	}

	// --- SPA served at /app/ ---
	// The SPA is a build output; a clone that has not built web/ has none.
	if _, err := distFS.Open("dist/index.html"); err != nil {
		t.Log("SPA not built; skipping /app/ checks")
		return
	}
	resp, body = alice.do(http.MethodGet, "/app/", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "<html") {
		t.Fatalf("spa: %d %q", resp.StatusCode, body)
	}

	// Unknown route falls back to the SPA shell.
	resp, body = alice.do(http.MethodGet, "/app/some/client/route", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "<html") {
		t.Fatalf("spa fallback: %d %q", resp.StatusCode, body)
	}
}

// TestWebAPIHiddenPageEverywhere proves through every endpoint that a user
// without a grant cannot see a sealed page: pages, page, history, search,
// graph and proposals all hide it without distinguishing missing from
// unreadable.
func TestWebAPIHiddenPageEverywhere(t *testing.T) {
	ts, st, admin := testAPI(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.CreatePrincipal(ctx, admin, "user", "eve", false))
	must(st.SetGrant(ctx, admin, "eve", "company/", acl.Read))
	must(st.SetFolder(ctx, admin, "company/secret/", true, "secret"))

	mustWrite(t, st, admin, "company/secret/plan.md", "# Plan\nLink to [[open]] and [handbook](../handbook.md).", 0)
	mustWrite(t, st, admin, "company/open.md", "# Open\nSee [[secret/plan]] and [hidden](secret/plan.md).", 0)
	mustWrite(t, st, admin, "company/handbook.md", "# Handbook\nPublic", 0)

	eve := newClient(t, ts, st, "eve")

	// pages
	var pagesResp struct {
		Pages []struct {
			Path string `json:"path"`
		} `json:"pages"`
	}
	eve.getJSON("/api/web/pages", &pagesResp)
	for _, p := range pagesResp.Pages {
		if p.Path == "company/secret/plan.md" {
			t.Fatalf("eve pages sees secret: %+v", pagesResp.Pages)
		}
	}

	// page: 404, same as missing
	resp, _ := eve.do(http.MethodGet, "/api/web/page?path=company/secret/plan.md", nil)
	missing := resp.StatusCode
	resp, _ = eve.do(http.MethodGet, "/api/web/page?path=company/does-not-exist.md", nil)
	if resp.StatusCode != missing || missing != http.StatusNotFound {
		t.Fatalf("page hidden vs missing: %d vs %d", missing, resp.StatusCode)
	}

	// history: 404
	resp, _ = eve.do(http.MethodGet, "/api/web/history?path=company/secret/plan.md", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("history hidden: %d", resp.StatusCode)
	}

	// search: the secret keyword finds nothing
	var search struct {
		Hits []store.Hit `json:"hits"`
	}
	eve.getJSON("/api/web/search?q=plan", &search)
	for _, h := range search.Hits {
		if h.Path == "company/secret/plan.md" {
			t.Fatalf("search sees secret: %+v", search.Hits)
		}
	}

	// activity: eve sees reads and writes of readable pages only
	var act struct {
		Events []store.Activity `json:"events"`
		Cursor int64            `json:"cursor"`
	}
	settle := func() {
		if _, err := st.DB.Exec(context.Background(), `UPDATE audit SET at = now() - interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	eve.getJSON("/api/web/activity", &act)
	if len(act.Events) != 0 {
		t.Fatalf("first call returns only a cursor: %+v", act)
	}
	from := act.Cursor
	mustWrite(t, st, admin, "company/secret/plan.md", "# Plan\nv2 [[open]] [handbook](../handbook.md)", 1)
	mustWrite(t, st, admin, "company/other.md", "# Other", 0)
	eve.getJSON(fmt.Sprintf("/api/web/activity?after=%d", from), &act)
	visible := func() bool {
		return len(act.Events) == 1 && act.Events[0].Kind == "write" && act.Events[0].Path == "company/other.md"
	}
	if !visible() || act.Cursor != from {
		t.Fatalf("activity (young rows keep the cursor back): %+v", act)
	}
	// a burst of hidden writes must not push the visible one out
	if _, err := st.DB.Exec(context.Background(), `INSERT INTO audit (tenant_id, action, path)
		SELECT tenant_id, 'write', 'company/secret/plan.md' FROM audit, generate_series(1, 250)
		WHERE audit.id = (SELECT max(id) FROM audit)`); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, st, admin, "company/late.md", "# Late", 0) // beyond the first batch
	settle()
	eve.getJSON(fmt.Sprintf("/api/web/activity?after=%d", from), &act)
	if !visible() || act.Cursor <= from {
		t.Fatalf("activity (full batch): %+v", act)
	}
	eve.getJSON(fmt.Sprintf("/api/web/activity?after=%d", act.Cursor), &act)
	if len(act.Events) != 1 || act.Events[0].Path != "company/late.md" {
		t.Fatalf("activity (next batch): %+v", act)
	}

	// graph: node absent and no link points at it
	var graph struct {
		Nodes []struct {
			Path string `json:"path"`
		} `json:"nodes"`
		Links []struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"links"`
	}
	eve.getJSON("/api/web/graph", &graph)
	nodeSet := map[string]bool{}
	for _, n := range graph.Nodes {
		nodeSet[n.Path] = true
	}
	if nodeSet["company/secret/plan.md"] {
		t.Fatalf("graph node secret: %v", nodeSet)
	}
	for _, l := range graph.Links {
		if l.Target == "company/secret/plan.md" || !nodeSet[l.Target] {
			t.Fatalf("graph link to unreadable/missing target: %+v", l)
		}
	}

	// proposals: the row exists in the database but eve may not see or decide
	// it: she has only read on company/ and no grant inside the sealed secret
	// folder. The list must not contain it; deciding is denied, not a 404 leak.
	var pid int64
	if err := st.DB.QueryRow(ctx, `INSERT INTO proposals (tenant_id, path, base_rev, content, reason, proposer_id)
		VALUES ($1, 'company/secret/edit.md', 0, '# Edit', 'x', $2) RETURNING id`,
		admin.TenantID, admin.PrincipalID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var props struct {
		Proposals []store.Proposal `json:"proposals"`
	}
	eve.getJSON("/api/web/proposals", &props)
	for _, p := range props.Proposals {
		if p.Path == "company/secret/edit.md" {
			t.Fatalf("eve sees secret proposal: %+v", props.Proposals)
		}
	}
	// Deciding it is denied (403), not a 404 leak.
	resp, _ = eve.do(http.MethodPost, "/api/web/proposals/decide", map[string]any{"id": pid, "accept": true})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("eve decide secret: %d", resp.StatusCode)
	}
}

// TestWebAPILogout verifies POST /auth/logout clears the session through the
// oidc manager path mounted in main; here only the store-level contract:
// DeleteWebSession makes the cookie invalid.
func TestWebAPISessionExpiry(t *testing.T) {
	ts, st, admin := testAPI(t)
	ctx := context.Background()
	if err := st.CreatePrincipal(ctx, admin, "user", "zed", false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGrant(ctx, admin, "zed", "company/", acl.Read); err != nil {
		t.Fatal(err)
	}
	zed := newClient(t, ts, st, "zed")
	var me map[string]any
	if code := zed.getJSON("/api/web/me", &me); code != http.StatusOK || me["name"] != "zed" {
		t.Fatalf("zed me: %d", code)
	}
	if err := st.DeleteWebSession(ctx, zed.jar[store.CookieName]); err != nil {
		t.Fatal(err)
	}
	resp, _ := zed.do(http.MethodGet, "/api/web/me", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
}

var _ = errors.Is
var _ = acl.None

func TestLinksInMarksBareNames(t *testing.T) {
	got := linksIn("a/b.md", "[[name]] [[x/name]] [t](name.md)")
	want := []pageLink{{"a/name.md", true}, {"a/x/name.md", false}, {"a/name.md", false}}
	if !slices.Equal(got, want) {
		t.Fatalf("linksIn = %v, want %v", got, want)
	}
}
