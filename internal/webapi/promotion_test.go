package webapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

const sharedDraftText = "# Rollback\n\nRedeploy the previous build."

type draftModel struct{}

func (draftModel) Complete(context.Context, string, string) (string, error) {
	return fmt.Sprintf(`{"promote":true,"folder":"company/ops","draft":%q}`, sharedDraftText), nil
}

func TestSharedDraftWebFlow(t *testing.T) {
	ts, s, admin := testAPI(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreatePrincipal(ctx, admin, "user", "owner", false))
	must(s.CreatePrincipal(ctx, admin, "user", "writer", false))
	must(s.SetFolder(ctx, admin, "company/ops/", false, "operations"))
	must(s.SetGrant(ctx, admin, "writer", "company/ops/", acl.Write))
	owner := newClient(t, ts, s, "owner")
	writer := newClient(t, ts, s, "writer")
	const api = "/api/web"
	const source = "personal/owner/private.md"
	const private = "PRIVATE_ORIGINAL_SENTINEL"
	resp, b := owner.do(http.MethodPost, api+"/page", map[string]any{"path": source, "content": "# Private\n\n" + private})
	if resp.StatusCode != 200 {
		t.Fatalf("fixture source: %d %s", resp.StatusCode, b)
	}
	_, err := s.DB.Exec(ctx, `UPDATE documents SET updated_at=now()-interval '2 hours' WHERE tenant_id=$1 AND path=$2`, admin.TenantID, source)
	must(err)
	s.SetChat(draftModel{})
	report, err := s.DreamNow(ctx, admin)
	must(err)
	if len(report.Proposed) != 1 {
		t.Fatalf("no draft queued: %+v", report)
	}
	type queue struct{ Proposals []store.Proposal }
	visible := func(c *client) []store.Proposal {
		t.Helper()
		var q queue
		if code := c.getJSON(api+"/proposals", &q); code != 200 {
			t.Fatalf("list: %d", code)
		}
		return q.Proposals
	}
	hidden := func(c *client, path string) {
		t.Helper()
		resp, _ := c.do(http.MethodGet, api+"/page?path="+url.QueryEscape(path), nil)
		if resp.StatusCode != 404 {
			t.Fatalf("page visible: %d", resp.StatusCode)
		}
	}
	hidden(writer, source)
	if len(visible(writer)) != 0 {
		t.Fatal("writer saw the draft before release")
	}
	ownerQueue := visible(owner)
	if len(ownerQueue) != 1 || !ownerQueue[0].CanRelease || ownerQueue[0].Content != sharedDraftText {
		t.Fatalf("owner view: %+v", ownerQueue)
	}
	p := ownerQueue[0]
	decide := func(c *client, action string, want int) {
		t.Helper()
		resp, body := c.do(http.MethodPost, api+"/proposals/decide", map[string]any{"id": p.ID, action: true})
		if resp.StatusCode != want {
			t.Fatalf("%s: %d want %d (%s)", action, resp.StatusCode, want, body)
		}
	}
	decide(writer, "accept", 404)
	resp, _ = owner.doCSRF("", http.MethodPost, api+"/proposals/decide", map[string]any{"id": p.ID, "release": true})
	if resp.StatusCode != 403 {
		t.Fatalf("release without CSRF: %d", resp.StatusCode)
	}
	decide(owner, "release", 200)
	hidden(writer, p.Path)
	hidden(writer, source)
	resp, b = writer.do(http.MethodGet, api+"/proposals", nil)
	if resp.StatusCode != 200 || strings.Contains(b, private) || strings.Contains(b, source) {
		t.Fatalf("writer projection: %d %s", resp.StatusCode, b)
	}
	writerQueue := visible(writer)
	if len(writerQueue) != 1 || !writerQueue[0].CanDecide || writerQueue[0].CanRelease || writerQueue[0].Content != sharedDraftText || writerQueue[0].Path != p.Path {
		t.Fatalf("writer view: %+v", writerQueue)
	}
	decide(writer, "accept", 200)
	var published store.Doc
	if code := writer.getJSON(api+"/page?path="+url.QueryEscape(p.Path), &published); code != 200 || published.Content != sharedDraftText {
		t.Fatalf("published: %d %+v", code, published)
	}
	hidden(writer, source)
}
