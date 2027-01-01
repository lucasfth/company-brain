package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
)

func reviewSession(t *testing.T, s *Store, id *Identity) *Identity {
	t.Helper()
	ctx := context.Background()
	cookie, _, err := s.CreateWebSession(ctx, id.TenantID, id.PrincipalID, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := s.WebSessionIdentity(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestPromotionReviewBoundary(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	key, err := s.Bootstrap(ctx, "fixture", "Fixture", "root", time.Hour)
	must(err)
	admin := auth(t, s, key)
	makeUser := func(name string) (*Identity, *Identity) {
		t.Helper()
		must(s.CreatePrincipal(ctx, admin, "user", name, false))
		key, _, err := s.CreateToken(ctx, admin, name, "test", acl.Write, time.Hour)
		must(err)
		token := auth(t, s, key)
		return token, reviewSession(t, s, token)
	}
	_, owner := makeUser("owner")
	writerToken, writer := makeUser("writer")
	must(s.SetGrant(ctx, admin, "writer", "company/ops/", acl.Write))
	writer = reviewSession(t, s, writerToken)
	_, other := makeUser("other")
	sys, err := s.dreamer(ctx, admin.TenantID)
	must(err)
	const draft = "# Shared checklist\n\nRedeploy the last known good build."
	const secret = "SYNTHETIC_PRIVATE_ORIGINAL_ONLY"
	const prefix = "personal/owner/"
	queue := func(label string) (string, string, int64) {
		t.Helper()
		src, dst := prefix+label+".md", "company/ops/shared-"+label+".md"
		_, err = s.Write(ctx, owner, WriteInput{Path: src, Content: secret})
		must(err)
		var sourceID, pid int64
		must(s.DB.QueryRow(ctx, `SELECT id FROM documents WHERE tenant_id=$1 AND path=$2`, admin.TenantID, src).Scan(&sourceID))
		must(s.queuePromotion(ctx, sys, sourceID, 1, src, dst, draft))
		must(s.DB.QueryRow(ctx, `SELECT id FROM promotion_reviews WHERE source_id=$1`, sourceID).Scan(&pid))
		return src, dst, pid
	}
	src, dst, pid := queue("happy")
	_, err = s.Read(ctx, writer, ReadInput{Path: src})
	check(err, ErrDenied)
	for _, who := range []*Identity{writer, other, reviewSession(t, s, admin)} {
		list, err := s.Proposals(ctx, who, true)
		must(err)
		if len(list) != 0 {
			t.Fatalf("private draft exposed: %+v", list)
		}
		_, err = s.ProposalWithCurrent(ctx, who, pid)
		check(err, ErrNotFound)
		_, err = s.Decide(ctx, who, pid, true, "")
		check(err, ErrNotFound)
		_, err = s.ReleasePromotion(ctx, who, pid)
		check(err, ErrNotFound)
	}
	v, err := s.ProposalWithCurrent(ctx, owner, pid)
	must(err)
	if !v.Proposal.CanRelease || v.Proposal.Content != draft || v.Proposal.Path != dst || v.Proposal.SourcePath != src || v.Proposal.CanDecide {
		t.Fatalf("owner projection: %+v", v)
	}
	_, err = s.Decide(ctx, owner, pid, true, "")
	check(err, ErrDenied)
	_, err = s.ReleasePromotion(ctx, owner, pid)
	must(err)
	_, err = s.Read(ctx, writer, ReadInput{Path: dst})
	check(err, ErrNotFound)
	_, err = s.Decide(ctx, writerToken, pid, true, "")
	check(err, ErrNotFound)
	v, err = s.ProposalWithCurrent(ctx, writer, pid)
	must(err)
	b, err := json.Marshal(v)
	must(err)
	if !v.Proposal.CanDecide || v.Proposal.CanRelease || v.Proposal.Content != draft || v.Found || v.Current != "" || strings.Contains(string(b), secret) || strings.Contains(string(b), src) {
		t.Fatalf("bad reviewer projection: %s", b)
	}
	// The old request policy does not survive a revoked destination grant.
	must(s.SetGrant(ctx, admin, "writer", "company/ops/", acl.Read))
	_, err = s.Decide(ctx, writer, pid, true, "")
	check(err, ErrNotFound)
	must(s.SetGrant(ctx, admin, "writer", "company/ops/", acl.Write))
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := s.Decide(ctx, writer, pid, true, ""); done <- err }()
	}
	e1, e2 := <-done, <-done
	lost := func(err error) bool { return errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) }
	if !((e1 == nil && lost(e2)) || (e2 == nil && lost(e1))) {
		t.Fatalf("simultaneous approval: %v / %v", e1, e2)
	}
	doc, err := s.Read(ctx, writer, ReadInput{Path: dst})
	must(err)
	if doc.Content != draft || doc.Rev != 1 {
		t.Fatalf("published unexpected doc: %+v", doc)
	}

	for _, when := range []string{"before-release", "before-publish"} {
		t.Run(when, func(t *testing.T) {
			src, dst, id := queue(when)
			if when == "before-publish" {
				_, err := s.ReleasePromotion(ctx, owner, id)
				must(err)
			}
			_, err := s.Write(ctx, owner, WriteInput{Path: src, Content: secret + " changed"})
			must(err)
			if when == "before-release" {
				_, err = s.ReleasePromotion(ctx, owner, id)
			} else {
				_, err = s.Decide(ctx, writer, id, true, "")
			}
			check(err, ErrConflict)
			_, err = s.Read(ctx, writer, ReadInput{Path: dst})
			check(err, ErrNotFound)
		})
	}
	_, dst, pid = queue("destination-exists")
	_, err = s.ReleasePromotion(ctx, owner, pid)
	must(err)
	_, err = s.Write(ctx, writer, WriteInput{Path: dst, Content: "Someone else's document"})
	must(err)
	_, err = s.Decide(ctx, writer, pid, true, "")
	check(err, ErrConflict)
	doc, err = s.Read(ctx, writer, ReadInput{Path: dst})
	must(err)
	if doc.Content != "Someone else's document" || doc.Rev != 1 {
		t.Fatalf("overwrote destination: %+v", doc)
	}

	events, _, err := s.RecentActivity(ctx, writer, 0)
	must(err)
	publishedPath := "company/ops/shared-happy.md"
	writes := 0
	for _, event := range events {
		if event.Path == publishedPath && event.Kind == "write" {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("publication write events = %d", writes)
	}

	// Both ends can be purged without leaving draft content behind.
	_, err = s.Purge(ctx, admin, publishedPath, "test purge")
	must(err)
	var content string
	must(s.DB.QueryRow(ctx, `SELECT draft FROM promotion_reviews WHERE destination=$1`, publishedPath).Scan(&content))
	if content != "" {
		t.Fatal("destination purge retained draft")
	}
	purgeSource, unpublished, purgeID := queue("source-purge")
	_, err = s.ReleasePromotion(ctx, owner, purgeID)
	must(err)
	_, err = s.Purge(ctx, admin, purgeSource, "test purge")
	must(err)
	var state string
	must(s.DB.QueryRow(ctx, `SELECT draft,state FROM promotion_reviews WHERE id=$1`, purgeID).Scan(&content, &state))
	if content != "" || state != "withdrawn" {
		t.Fatalf("purge did not erase and close the draft: state=%s", state)
	}
	_, err = s.Decide(ctx, writer, purgeID, true, "")
	check(err, ErrNotFound)
	_, err = s.Read(ctx, writer, ReadInput{Path: unpublished})
	check(err, ErrNotFound)

	var legacy int64
	must(s.DB.QueryRow(ctx, `INSERT INTO proposals (tenant_id,path,base_rev,content,reason,proposer_id) VALUES ($1,'company/ops/legacy.md',0,$2,'dreamer: promoted from personal/owner/legacy.md',$3) RETURNING id`, admin.TenantID, secret, sys.PrincipalID).Scan(&legacy))
	_, err = s.ProposalWithCurrent(ctx, writer, legacy)
	check(err, ErrNotFound)
	_, err = s.Decide(ctx, writer, legacy, true, "")
	check(err, ErrNotFound)
	_, err = s.Write(ctx, owner, WriteInput{Path: "personal/owner/legacy.md", Content: secret})
	must(err)
	_, err = s.Purge(ctx, admin, "personal/owner/legacy.md", "test purge")
	must(err)
	must(s.DB.QueryRow(ctx, `SELECT content FROM proposals WHERE id=$1`, legacy).Scan(&content))
	if content != "" {
		t.Fatal("source purge retained legacy raw proposal")
	}
}

func TestValidPromotionDraft(t *testing.T) {
	const src = "personal/owner/private.md"
	for _, text := range []string{"", "  ", " ORIGINAL   TEXT\n", src + " links back to the original", "<!-- dreamer: private -->"} {
		if validPromotionDraft(src, "original text", text) {
			t.Errorf("allowed unusable draft %q", text)
		}
	}
	if !validPromotionDraft(src, "original text", "# Shared procedure\n\nRun the smoke test.") {
		t.Fatal("rejected a standalone draft")
	}
}
