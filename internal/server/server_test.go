package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearer struct {
	tok  string
	base http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return b.base.RoundTrip(r)
}

func connect(t *testing.T, url, tok string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: bearer{tok, http.DefaultTransport}},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		text := ""
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				text = tc.Text
			}
		}
		return map[string]any{"error": text}, false
	}
	b, _ := json.Marshal(res.StructuredContent)
	var out map[string]any
	json.Unmarshal(b, &out)
	return out, true
}

func TestMCPOverHTTP(t *testing.T) {
	url := os.Getenv("CB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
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
	hs, herr := Handler(st, nil, "", "", "")
	if herr != nil {
		t.Fatal(herr)
	}
	ts := httptest.NewServer(hs)
	defer ts.Close()

	// No token: plain 401, no MCP session.
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}

	admin := connect(t, ts.URL+"/mcp", adminTok)
	tools, err := admin.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) < 10 {
		t.Fatalf("tools: %d", len(tools.Tools))
	}

	for _, c := range []struct {
		name string
		args map[string]any
	}{
		{"admin_create_principal", map[string]any{"kind": "user", "name": "bob"}},
		{"admin_create_principal", map[string]any{"kind": "group", "name": "employees"}},
		{"admin_add_member", map[string]any{"group": "employees", "member": "bob"}},
		{"admin_grant", map[string]any{"subject": "employees", "folder": "company/", "level": "read"}},
		{"write", map[string]any{"path": "company/vision.md", "content": "# Vision\nWe build durable rockets.", "expected_rev": 0}},
	} {
		if out, ok := call(t, admin, c.name, c.args); !ok {
			t.Fatalf("%s: %v", c.name, out)
		}
	}
	out, ok := call(t, admin, "admin_create_token", map[string]any{"user": "bob", "label": "test", "max_level": "write"})
	if !ok {
		t.Fatalf("token: %v", out)
	}
	bob := connect(t, ts.URL+"/mcp", out["token"].(string))

	who, _ := call(t, bob, "whoami", nil)
	if who["name"] != "bob" || who["admin"] != false {
		t.Fatalf("whoami: %v", who)
	}
	hits, ok := call(t, bob, "search", map[string]any{"query": "rockets"})
	if !ok || len(hits["results"].([]any)) != 1 {
		t.Fatalf("search: %v", hits)
	}
	doc, ok := call(t, bob, "read", map[string]any{"path": "company/vision.md"})
	if !ok || doc["title"] != "Vision" || doc["vault"] != "company" {
		t.Fatalf("read: %v", doc)
	}
	// Read-only on company/: writes are refused; personal vault works.
	if out, ok := call(t, bob, "write", map[string]any{"path": "company/vision.md", "content": "x"}); ok || !strings.Contains(out["error"].(string), "permission denied") {
		t.Fatalf("bob wrote company: %v", out)
	}
	if out, ok := call(t, bob, "write", map[string]any{"path": "personal/bob/todo.md", "content": "# Todo"}); !ok || out["status"] != "written" {
		t.Fatalf("bob personal: %v", out)
	}
	if out, ok := call(t, bob, "admin_purge", map[string]any{"path": "company/vision.md", "reason": "x"}); ok {
		t.Fatalf("bob purged: %v", out)
	}
	if out, ok := call(t, bob, "read", map[string]any{"path": "../etc/passwd"}); ok || !strings.Contains(out["error"].(string), "invalid") {
		t.Fatalf("traversal: %v", out)
	}

	// Code mode: same permissions, many calls in one round trip.
	for _, c := range []struct {
		name string
		args map[string]any
	}{
		{"admin_folder", map[string]any{"folder": "company/hr/", "sealed": true}},
		{"write", map[string]any{"path": "company/hr/salaries.md", "content": "# Salaries\nrockets pay well", "expected_rev": 0}},
		{"write", map[string]any{"path": "company/launch.md", "content": "# Launch\nrockets fly in May", "expected_rev": 0}},
	} {
		if out, ok := call(t, admin, c.name, c.args); !ok {
			t.Fatalf("%s: %v", c.name, out)
		}
	}
	code := `
		const hits = await call("search", {query: "rockets", mode: "keyword"});
		const docs = await Promise.all(hits.map(h => call("read", {path: h.path, max_chars: 8})));
		let sealed;
		try { await call("read", {path: "company/hr/salaries.md"}); sealed = "LEAK" } catch (e) { sealed = String(e) }
		console.log(hits.length);
		return {paths: hits.map(h => h.path).sort(), first: docs.map(d => d.content), sealed};`
	out, ok = call(t, bob, "read_code", map[string]any{"code": code})
	if !ok {
		t.Fatalf("read_code: %v", out)
	}
	o := out["output"].(map[string]any)
	if fmt.Sprint(o["paths"]) != "[company/launch.md company/vision.md]" || !strings.Contains(o["sealed"].(string), "permission denied") {
		t.Fatalf("read_code output: %v", out)
	}
	for _, c := range o["first"].([]any) {
		if len([]rune(c.(string))) > 9 {
			t.Fatalf("max_chars ignored: %q", c)
		}
	}
	if fmt.Sprint(out["logs"]) != "[2]" || out["calls"].(float64) != 4 {
		t.Fatalf("logs/calls: %v", out)
	}
	// Admin sees the sealed folder through code mode too.
	out, ok = call(t, admin, "read_code", map[string]any{"code": `return (await call("search", {query: "rockets", mode: "keyword"})).length`})
	if !ok || out["output"].(float64) != 3 {
		t.Fatalf("admin read_code: %v", out)
	}
	// Code mode cannot write, and guest errors come back readable.
	out, ok = call(t, bob, "read_code", map[string]any{"code": `return await call("write", {path: "personal/bob/x.md", content: "x"})`})
	if ok || !strings.Contains(out["error"].(string), "unknown op write") {
		t.Fatalf("read_code write: %v", out)
	}
	out, ok = call(t, bob, "read_code", map[string]any{"code": `while (true) {}`})
	if ok || !strings.Contains(out["error"].(string), "time limit") {
		t.Fatalf("read_code loop: %v", out)
	}
	var runs int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM audit WHERE action = 'read_code'`).Scan(&runs); err != nil || runs != 4 {
		t.Fatalf("audit read_code: %d %v", runs, err)
	}
}

// TestAdminSyncDeniedForNonAdmin verifies admin_sync refuses a non-admin
// token before any connector work: no documents written, no sync recorded.
func TestAdminSyncDeniedForNonAdmin(t *testing.T) {
	url := os.Getenv("CB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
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
	hs, herr := Handler(st, nil, "", "", "")
	if herr != nil {
		t.Fatal(herr)
	}
	ts := httptest.NewServer(hs)
	defer ts.Close()

	admin := connect(t, ts.URL+"/mcp", adminTok)
	out, ok := call(t, admin, "admin_create_token", map[string]any{"user": "root", "label": "nonadmin", "max_level": "write"})
	if !ok {
		t.Fatalf("token: %v", out)
	}
	// A second admin token belongs to the same admin principal; the
	// non-admin check needs a user who is not an admin. Create bob and
	// give him a write token instead.
	if out, ok := call(t, admin, "admin_create_principal", map[string]any{"kind": "user", "name": "bob"}); !ok {
		t.Fatalf("bob: %v", out)
	}
	out, ok = call(t, admin, "admin_create_token", map[string]any{"user": "bob", "label": "bobwrite", "max_level": "write"})
	if !ok {
		t.Fatalf("bob token: %v", out)
	}
	bob := connect(t, ts.URL+"/mcp", out["token"].(string))

	if out, ok := call(t, bob, "admin_sync", map[string]any{"connector": "affine"}); ok || !strings.Contains(out["error"].(string), "permission denied") {
		t.Fatalf("bob ran admin_sync: %v", out)
	}
	var n int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM documents WHERE tenant_id=(SELECT id FROM tenants WHERE slug='acme')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("denied sync wrote %d documents", n)
	}
	var syncs int
	if err := st.DB.QueryRow(ctx, `SELECT count(*) FROM connector_last_sync`).Scan(&syncs); err != nil {
		t.Fatal(err)
	}
	if syncs != 0 {
		t.Fatalf("denied sync recorded %d connector_last_sync rows", syncs)
	}
}
