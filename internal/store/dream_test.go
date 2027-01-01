package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/acl"
)

// fakeChat promotes notes that mention "process" into company/ops/.
type fakeChat struct {
	mu    sync.Mutex
	seen  []string
	calls int
}

func (f *fakeChat) Complete(_ context.Context, system, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.seen = append(f.seen, user)
	if !strings.Contains(system, "We build rockets") || !strings.Contains(system, "company/ops/ (Runbooks)") {
		return "", errors.New("system prompt lacks company description or folders")
	}
	if strings.Contains(user, "process") {
		return "Sure:\n```json\n{\"promote\": true, \"folder\": \"company/ops\", \"draft\": \"# Release checklist\\n\\nTag, build and run smoke tests.\"}\n```", nil
	}
	return `{"promote": false, "folder": "", "reason": "personal"}`, nil
}

const (
	p1 = "The launch checklist covers fuel, weather and range safety; every item needs a named owner before the countdown starts."
	p2 = "Range safety signs off last. If any reading is outside limits the launch director scrubs and the team reconvenes the next morning."
	p3 = "Telemetry is archived for ninety days in the shared bucket so that engineers can compare flights and spot slow drifts in sensors."
	p4 = "Only the vehicle team edits this page; everyone else proposes changes through the brain so the history stays clean and reviewable."
)

func TestDreamer(t *testing.T) {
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
	write := func(id *Identity, path, content string) {
		t.Helper()
		if _, err := s.Write(ctx, id, WriteInput{Path: path, Content: content}); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	read := func(path string) string {
		t.Helper()
		d, err := s.Read(ctx, admin, ReadInput{Path: path})
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return d.Content
	}
	must(s.CreatePrincipal(ctx, admin, "user", "bob", false))
	must(s.CreatePrincipal(ctx, admin, "group", "staff", false))
	must(s.AddMember(ctx, admin, "staff", "bob"))
	must(s.SetGrant(ctx, admin, "staff", "company/", acl.Read))
	must(s.SetFolder(ctx, admin, "company/ops/", false, "Runbooks"))
	must(s.SetFolder(ctx, admin, "company/hr/", true, "HR only"))
	bobTok, _, err := s.CreateToken(ctx, admin, "bob", "t", acl.Write, 0)
	must(err)
	bob := auth(t, s, bobTok)

	// Merge: checklist-short.md is fully contained in checklist.md.
	write(admin, "company/launch/checklist.md", "# Checklist\n\n"+p1+"\n\n"+p2+"\n\n"+p3)
	write(admin, "company/launch/checklist-short.md", "# Short\n\n"+p1+"\n\n"+p2)
	// Split: two pages share p3 and p4 but each has its own part.
	write(admin, "company/vehicle/stage1.md", "# Stage 1\n\nFirst stage uses nine engines and lands on the barge after separation.\n\n"+p3+"\n\n"+p4)
	write(admin, "company/vehicle/stage2.md", "# Stage 2\n\nSecond stage carries one vacuum engine and burns twice to reach orbit.\n\n"+p3+"\n\n"+p4)
	// Cross-folder duplicate: never merged, only reported.
	write(admin, "company/hr/checklist-copy.md", "# Copy\n\n"+p1+"\n\n"+p2)
	// Personal notes: one worth sharing, one private, one with a secret.
	write(bob, "personal/bob/deploy.md", "# Deploy\n\nOur deploy process: tag, build, run smoke tests, then flip traffic.")
	write(bob, "personal/bob/diary.md", "# Diary\n\nTired today.")
	write(admin, "personal/imported/no-owner.md", "# Process\n\nDo not send this orphan note to the model.")
	write(bob, "personal/bob/keys.md", "# Keys\n\nprocess for staging: password = hunter2hunter2")
	write(bob, "personal/bob/skills/deploy.md", "# Deploy skill\n\nOur deploy process: tag, build, run smoke tests, then flip traffic.")
	// Personal notes must settle for an hour before being judged.
	_, err = s.DB.Exec(ctx, `UPDATE documents SET updated_at = now() - interval '2 hours' WHERE starts_with(path, 'personal/')`)
	must(err)

	// No LLM yet: dedupe still runs, promotion is reported as off.
	rep, err := s.DreamNow(ctx, admin)
	must(err)
	if rep.Promotion != "off (no LLM configured)" || len(rep.Merged) != 1 || len(rep.Split) != 1 {
		t.Fatalf("first run: %+v", rep)
	}
	if rep.Merged[0].From[0] != "company/launch/checklist-short.md" || rep.Merged[0].To != "company/launch/checklist.md" {
		t.Fatalf("merge direction: %+v", rep.Merged)
	}
	if len(rep.CrossFolder) != 1 || rep.CrossFolder[0].From[0] == rep.CrossFolder[0].To {
		t.Fatalf("cross folder: %+v", rep.CrossFolder)
	}
	if !strings.Contains(read("company/launch/checklist-short.md"), "Merged into [company/launch/checklist.md]") {
		t.Fatal("merge stub missing")
	}
	// Supersede, never delete: rev 1 still has the original text.
	old, err := s.Read(ctx, admin, ReadInput{Path: "company/launch/checklist-short.md", Rev: 1})
	must(err)
	if !strings.Contains(old.Content, p2) {
		t.Fatal("merged text lost from history")
	}
	core := rep.Split[0].To
	if !strings.HasPrefix(core, "company/vehicle/shared-") {
		t.Fatalf("split path %q", core)
	}
	for _, p := range []string{"company/vehicle/stage1.md", "company/vehicle/stage2.md"} {
		c := read(p)
		if strings.Contains(c, p3) || !strings.Contains(c, "Shared part moved to ["+core+"]") || !strings.Contains(c, "engine") {
			t.Fatalf("split rewrite of %s:\n%s", p, c)
		}
	}
	if c := read(core); !strings.Contains(c, p3) || !strings.Contains(c, p4) {
		t.Fatalf("shared note:\n%s", c)
	}
	// The cross-folder copy is untouched.
	if !strings.Contains(read("company/hr/checklist-copy.md"), p2) {
		t.Fatal("cross-folder copy was modified")
	}
	// Report: admin only; bob (company read) cannot see it.
	if !strings.Contains(read(rep.ReportPath), "Merged 1, split 1") {
		t.Fatalf("report:\n%s", read(rep.ReportPath))
	}
	if _, err := s.Read(ctx, bob, ReadInput{Path: rep.ReportPath}); !errors.Is(err, ErrDenied) {
		t.Fatalf("bob read report: %v", err)
	}

	// Second run with nothing new changes nothing.
	rep, err = s.DreamNow(ctx, admin)
	must(err)
	if len(rep.Merged)+len(rep.Split) != 0 {
		t.Fatalf("not idempotent: %+v", rep)
	}

	// Promotion, default mode: propose for review.
	chat := &fakeChat{}
	s.SetChat(chat)
	must(s.SetCompanyPrompt(ctx, admin, "We build rockets."))
	rep, err = s.DreamNow(ctx, admin)
	must(err)
	if len(rep.Proposed) != 1 || !strings.HasPrefix(rep.Proposed[0].To, "company/ops/shared-") || len(rep.Promoted) != 0 || rep.Skipped["secret_like"] != 1 || rep.Skipped["skill"] != 1 {
		t.Fatalf("promotion run: %+v", rep)
	}
	if rep.OpenProposals != 1 {
		t.Fatalf("pending review count = %d", rep.OpenProposals)
	}
	if chat.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2 (deploy, diary; keys, skills, and unowned notes skipped)", chat.calls)
	}
	for _, u := range chat.seen {
		if strings.Contains(u, "hunter2") {
			t.Fatal("secret sent to the LLM")
		}
	}
	props, err := s.Proposals(ctx, admin, false)
	must(err)
	if len(props) != 0 {
		t.Fatalf("unreleased drafts visible to admin: %+v", props)
	}
	// Judged notes are not sent again.
	rep, err = s.DreamNow(ctx, admin)
	must(err)
	if chat.calls != 2 || len(rep.Proposed) != 0 {
		t.Fatalf("re-judged: calls %d %+v", chat.calls, rep)
	}

	// Existing installs with mode 2 still require both reviews.
	must(s.SetSetting(ctx, admin, "dream_promote", 2))
	write(bob, "personal/bob/deploy.md", "# Deploy\n\nOur deploy process: tag, build, smoke tests, canary, then flip traffic.")
	_, err = s.DB.Exec(ctx, `UPDATE documents SET updated_at = now() - interval '2 hours' WHERE path='personal/bob/deploy.md'`)
	must(err)
	rep, err = s.DreamNow(ctx, admin)
	must(err)
	if len(rep.Promoted) != 0 || len(rep.Proposed) != 1 {
		t.Fatalf("legacy mode bypassed review: %+v", rep)
	}
	if _, err := s.Read(ctx, admin, ReadInput{Path: rep.Proposed[0].To}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("draft published early: %v", err)
	}

	// The system principal cannot get tokens or be impersonated.
	if _, _, err := s.CreateToken(ctx, admin, dreamerName, "x", acl.Write, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("token for dreamer: %v", err)
	}
	if err := s.CreatePrincipal(ctx, admin, "user", dreamerName, false); err == nil {
		t.Fatal("dreamer name not reserved")
	}
	// Only admins can trigger a run.
	if _, err := s.DreamNow(ctx, bob); !errors.Is(err, ErrDenied) {
		t.Fatalf("bob dream: %v", err)
	}
	// Scheduler: dream_hour gates runs, and one run per day.
	reps, err := s.DreamDue(ctx, time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC), false)
	must(err)
	if len(reps) != 0 {
		t.Fatal("ran before dream_hour")
	}
	if _, err := s.DB.Exec(ctx, `UPDATE dream_runs SET day = '2029-12-31'`); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
	reps, err = s.DreamDue(ctx, day, false)
	must(err)
	if len(reps) != 1 {
		t.Fatalf("scheduled runs = %d", len(reps))
	}
	if _, err := s.DB.Exec(ctx, `UPDATE dream_runs SET day = '2030-01-01'`); err != nil {
		t.Fatal(err)
	}
	if reps, _ = s.DreamDue(ctx, day, false); len(reps) != 0 {
		t.Fatal("ran twice on one day")
	}
	// Writes by the Dreamer are attributed to it and audited.
	var n int
	must(s.DB.QueryRow(ctx, `SELECT count(*) FROM audit a JOIN principals p ON p.id=a.principal_id
		WHERE p.name=$1 AND a.action IN ('dream_merge','dream_split','dream_propose','dream_promote')`, dreamerName).Scan(&n))
	if n != 4 {
		t.Fatalf("dreamer audit rows = %d", n)
	}
}
