package ui

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
)

// TestTemplatesRender executes every page template with sample data.
func TestTemplatesRender(t *testing.T) {
	// Use the same constructor as production so the registered functions match.
	u, err := New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	tmpl := u.tmpl
	id := &store.Identity{Name: "alice", Admin: true}
	base := pageData{ID: id, CSRF: "csrf123", Title: "Overview"}
	ov := base
	ov.Overview = store.OverviewData{
		Users: 3, Groups: 1, Folders: 4, Docs: 12, OpenProposals: 2,
		LastDreamDay: "2026-12-16", LastDreamPath: "dreams/2026-12-16.md",
		Recent: []store.AuditEvent{{ID: 1, At: time.Now(), Who: "alice", Action: "ui.login", Path: ""}},
	}
	usr := base
	usr.Title = "Users & groups"
	usr.Users = []store.User{{Name: "bob", Kind: "user"}, {Name: "alice", Kind: "user", Admin: true, InGroups: []string{"eng"}}}
	usr.Groups = []store.Group{{Name: "eng", Members: []string{"alice", "bob"}}}
	fld := base
	fld.Title = "Folders"
	fld.Folders = []store.Folder{{Path: "company/", Sealed: true}, {Path: "company/hr/", Description: "HR docs"}}
	fld.Grants = []store.GrantRow{{Prefix: "company/hr/", Subject: "bob", Level: 2}}
	tok := base
	tok.Title = "Tokens"
	tok.Tokens = []store.TokenRow{{ID: 1, User: "bob", Label: "laptop", MaxLevel: "write",
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), Status: "active"}}
	tok.UserNames = []string{"bob", "alice"}
	tok.NewToken = "***"
	prop := base
	prop.Title = "Proposals"
	prop.Proposals = []store.Proposal{
		{ID: 1, Path: "company/hello.md", Proposer: "dave", CreatedAt: time.Now(), Reason: "fix typo", Status: "open", CanDecide: true},
		{ID: 2, Path: "company/other.md", Proposer: "alice", CreatedAt: time.Now(), Status: "open", CanWithdraw: true},
	}
	view := base
	view.Title = "Proposals"
	view.View = &store.ProposalView{Proposal: store.Proposal{ID: 1, Path: "company/hello.md",
		Proposer: "dave", BaseRev: 1, Content: "new"}, Current: "old", Found: true}
	view.DiffRows = []diffRow{{Left: "old", Right: "new", Changed: true}}
	for _, c := range []struct {
		name string
		data pageData
	}{
		{"overview", ov}, {"users", usr}, {"folders", fld},
		{"tokens", tok}, {"proposals", prop}, {"proposal_view", view},
	} {
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, c.name, c.data); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !strings.Contains(buf.String(), "<h1>") {
			t.Errorf("%s: no h1 in output", c.name)
		}
	}
}
