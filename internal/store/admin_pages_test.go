package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
)

// TestProposalViewVisibility verifies that only the proposer or a caller with
// write on the path may view a proposal, and that a read-only non-proposer
// gets ErrDenied.
func TestProposalViewVisibility(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tok, err := s.Bootstrap(ctx, "acme", "Acme", "alice", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.Authenticate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreatePrincipal(ctx, admin, "user", "bob", false); err != nil {
		t.Fatal(err)
	}
	if err := s.CreatePrincipal(ctx, admin, "user", "carol", false); err != nil {
		t.Fatal(err)
	}
	// bob writes company/, carol only reads it, dave proposes. Create dave
	// before granting: SetGrant resolves the subject and fails on a missing
	// principal.
	if err := s.CreatePrincipal(ctx, admin, "user", "dave", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(ctx, admin, "bob", "company/", acl.Write); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(ctx, admin, "carol", "company/", acl.Read); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(ctx, admin, "dave", "company/", acl.Propose); err != nil {
		t.Fatal(err)
	}
	adminTok, _, err := s.CreateToken(ctx, admin, "alice", "test", acl.Write, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := s.Authenticate(ctx, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(ctx, alice, WriteInput{Path: "company/hello.md", Content: "base", Reason: "init"}); err != nil {
		t.Fatal(err)
	}
	daveTok, _, err := s.CreateToken(ctx, admin, "dave", "test", acl.Propose, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dave, err := s.Authenticate(ctx, daveTok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(ctx, dave, WriteInput{Path: "company/hello.md", Content: "proposed", Reason: "suggest"}); err != nil {
		t.Fatal(err)
	}
	carolTok, _, err := s.CreateToken(ctx, admin, "carol", "test", acl.Read, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	carol, err := s.Authenticate(ctx, carolTok)
	if err != nil {
		t.Fatal(err)
	}
	proposals, err := s.Proposals(ctx, admin, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(proposals) == 0 {
		t.Fatal("fixture created no open proposal")
	}
	pid := proposals[0].ID
	if proposals[0].Proposer != "dave" {
		t.Fatalf("expected dave's proposal, got %q", proposals[0].Proposer)
	}
	if _, err := s.ProposalWithCurrent(ctx, carol, pid); !errors.Is(err, ErrDenied) {
		t.Errorf("read-only non-proposer: got %v, want ErrDenied", err)
	}
	if _, err := s.ProposalWithCurrent(ctx, dave, pid); err != nil {
		t.Errorf("proposer view: %v", err)
	}
	if _, err := s.ProposalWithCurrent(ctx, admin, pid); err != nil {
		t.Errorf("write holder view: %v", err)
	}
	// A closed proposal: a read-only non-proposer still gets ErrDenied,
	// not ErrInvalid — visibility precedes the status check.
	if _, err := s.Decide(ctx, admin, pid, true, "done"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := s.ProposalWithCurrent(ctx, carol, pid); !errors.Is(err, ErrDenied) {
		t.Errorf("closed proposal, read-only non-proposer: got %v, want ErrDenied", err)
	}
	// An admin without write on the path must not see another user's
	// proposal content in the list.
	adminNoWriteTok, _, err := s.CreateToken(ctx, alice, "alice", "test", acl.Write, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	adminNoWrite, err := s.Authenticate(ctx, adminNoWriteTok)
	if err != nil {
		t.Fatal(err)
	}
	// The admin token has write on every path by default; build an identity
	// that is admin but lacks write on company/ instead.
	adminNoWrite.Policy = acl.Policy{}
	adminNoWrite.Admin = true
	list, err := s.Proposals(ctx, adminNoWrite, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		for _, pr := range list {
			if pr.Content != "" {
				t.Errorf("admin without write sees content of proposal %d", pr.ID)
			}
		}
	}
	// LevelFor returns Cap for admins and ignores grants, so the write-held
	// variant must be a non-admin identity: create frank, grant him write on
	// company/, and authenticate him with a write-capped token.
	if err := s.CreatePrincipal(ctx, admin, "user", "frank", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant(ctx, admin, "frank", "company/", acl.Write); err != nil {
		t.Fatal(err)
	}
	writeTok, _, err := s.CreateToken(ctx, admin, "frank", "writer", acl.Write, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := s.Authenticate(ctx, writeTok)
	if err != nil {
		t.Fatal(err)
	}
	if writer.Policy.LevelFor("company/hello.md") < acl.Write {
		t.Fatal("fixture: writer lacks write on company/")
	}
	// Proposals lists open rows only, and dave's was closed above; a fresh
	// proposal from dave must be visible to the write-holding non-admin.
	if _, err := s.Write(ctx, dave, WriteInput{Path: "company/again.md", Content: "again", Reason: "second"}); err != nil {
		t.Fatal(err)
	}
	list, err = s.Proposals(ctx, writer, true)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, pr := range list {
		if pr.Path == "company/again.md" && pr.Proposer == "dave" {
			found = true
		}
	}
	if !found {
		t.Fatal("writer should see dave's new proposal")
	}
}
