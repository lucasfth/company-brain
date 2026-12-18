package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

// setBackupEnv points the backup config at a fresh age identity and returns
// the identity file path (for decrypting in assertions).
func setBackupEnv(t *testing.T) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	idFile := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(idFile, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKUP_NAME_KEY", "test-name-key")
	t.Setenv("BACKUP_AGE_RECIPIENTS", id.Recipient().String())
	return idFile
}

func TestBackupTenant(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	adminTok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, adminTok)
	write := func(path, content string, rev int) {
		in := WriteInput{Path: path, Content: content}
		if rev > 0 {
			in.ExpectedRev = intp(rev)
		}
		if _, err := s.Write(ctx, admin, in); err != nil {
			t.Fatal(err)
		}
	}
	write("company/a.md", "# A\nfirst", 0)
	write("company/b.md", "# B\nfirst", 0)
	write("company/b.md", "# B\nsecond", 1) // edit -> two revisions of b

	setBackupEnv(t)
	dir := t.TempDir()
	reps, err := s.BackupAll(ctx, dir, "acme", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 {
		t.Fatalf("reports: %d", len(reps))
	}
	rep := reps[0]
	if rep.Tenant != "acme" {
		t.Fatalf("tenant: %q", rep.Tenant)
	}
	if rep.Docs != 2 {
		t.Fatalf("docs: %d", rep.Docs)
	}
	if rep.Revisions != 3 { // a:1 + b:2
		t.Fatalf("revisions: %d", rep.Revisions)
	}
	if rep.Skipped {
		t.Fatal("first run should not skip")
	}

	// 2 document blobs + history + manifest (the .git dir is not a blob).
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	blobs := 0
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		blobs++
		if len(e.Name()) != 64 {
			t.Fatalf("blob name leaks path or is malformed: %s", e.Name())
		}
	}
	if blobs != 4 {
		t.Fatalf("expected 4 blobs, got %d", blobs)
	}

	// Exactly one backup.export audit row, and no document content in it.
	var action string
	var detailRaw []byte
	err = s.DB.QueryRow(ctx, `SELECT action, detail::text FROM audit WHERE action='backup.export'`).Scan(&action, &detailRaw)
	if err != nil {
		t.Fatalf("audit row: %v", err)
	}
	var exportCount int
	s.DB.QueryRow(ctx, `SELECT count(*) FROM audit WHERE action='backup.export'`).Scan(&exportCount)
	if exportCount != 1 {
		t.Fatalf("expected exactly one backup.export audit row, got %d", exportCount)
	}
	for _, secret := range []string{"first", "second", "# A", "# B"} {
		if strings.Contains(string(detailRaw), secret) {
			t.Fatalf("audit detail leaked content %q: %s", secret, detailRaw)
		}
	}

	// backup_runs recorded with the same tree hash.
	var recorded string
	err = s.DB.QueryRow(ctx, `SELECT tree_hash FROM backup_runs WHERE tenant_id=(SELECT id FROM tenants WHERE slug='acme') ORDER BY id DESC LIMIT 1`).Scan(&recorded)
	if err != nil {
		t.Fatalf("backup_runs: %v", err)
	}
	if recorded != rep.TreeHash {
		t.Fatalf("backup_runs tree_hash %q != report %q", recorded, rep.TreeHash)
	}
}

func TestBackupSkipUnchanged(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	adminTok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, adminTok)
	if _, err := s.Write(ctx, admin, WriteInput{Path: "company/a.md", Content: "# A\nfirst"}); err != nil {
		t.Fatal(err)
	}
	setBackupEnv(t)
	dir := t.TempDir()

	reps, err := s.BackupAll(ctx, dir, "acme", false)
	if err != nil {
		t.Fatal(err)
	}
	if reps[0].Skipped {
		t.Fatal("first run should not skip")
	}

	// Same data, skip enabled -> skipped, nothing rewritten.
	before := dirSnapshot(t, dir)
	reps, err = s.BackupAll(ctx, dir, "acme", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reps[0].Skipped {
		t.Fatal("unchanged data should skip")
	}
	if after := dirSnapshot(t, dir); after != before {
		t.Fatal("skipped run rewrote the directory")
	}

	// Changed data -> not skipped.
	if _, err := s.Write(ctx, admin, WriteInput{Path: "company/a.md", Content: "# A\nchanged", ExpectedRev: intp(1)}); err != nil {
		t.Fatal(err)
	}
	reps, err = s.BackupAll(ctx, dir, "acme", true)
	if err != nil {
		t.Fatal(err)
	}
	if reps[0].Skipped {
		t.Fatal("changed data should not skip")
	}
}

func dirSnapshot(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		out += e.Name() + ":" + info.ModTime().String() + ";"
	}
	return out
}

type docState struct {
	content string
	revs    int
}

// tenantDocs returns each document's current content and total revision count.
func tenantDocs(t *testing.T, s *Store, slug string) map[string]docState {
	t.Helper()
	ctx := context.Background()
	var tid int64
	if err := s.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1`, slug).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	rows, err := s.DB.Query(ctx, `
		SELECT d.path, v.content, (SELECT count(*) FROM versions x WHERE x.doc_id=d.id)
		FROM documents d JOIN versions v ON v.doc_id=d.id AND v.rev=d.current_rev
		WHERE d.tenant_id=$1`, tid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]docState{}
	for rows.Next() {
		var path, content string
		var revs int
		if err := rows.Scan(&path, &content, &revs); err != nil {
			t.Fatal(err)
		}
		out[path] = docState{content: content, revs: revs}
	}
	return out
}

func TestRestoreRoundTrip(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acmeTok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	acme := auth(t, s, acmeTok)
	w := func(p, c string, rev int) {
		in := WriteInput{Path: p, Content: c}
		if rev > 0 {
			in.ExpectedRev = intp(rev)
		}
		if _, err := s.Write(ctx, acme, in); err != nil {
			t.Fatal(err)
		}
	}
	w("company/a.md", "# A\nfirst", 0)
	w("company/b.md", "# B\nfirst", 0)
	w("company/b.md", "# B\nsecond\nwith more detail", 1)

	idFile := setBackupEnv(t)
	dir := t.TempDir()
	if _, err := s.BackupAll(ctx, dir, "acme", false); err != nil {
		t.Fatal(err)
	}
	// An empty target tenant.
	if _, err := s.Bootstrap(ctx, "beta", "Beta", "root", time.Hour); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Restore(ctx, "beta", dir, idFile, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Docs != 2 || rep.Revisions != 3 {
		t.Fatalf("restore report: %+v", rep)
	}
	acmeState, betaState := tenantDocs(t, s, "acme"), tenantDocs(t, s, "beta")
	if !reflect.DeepEqual(acmeState, betaState) {
		t.Fatalf("round trip mismatch:\n acme=%v\n beta=%v", acmeState, betaState)
	}
}

func TestRestoreRejectsNonEmpty(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, tok)
	if _, err := s.Write(ctx, admin, WriteInput{Path: "company/a.md", Content: "# A\nfirst"}); err != nil {
		t.Fatal(err)
	}
	idFile := setBackupEnv(t)
	dir := t.TempDir()
	if _, err := s.BackupAll(ctx, dir, "acme", false); err != nil {
		t.Fatal(err)
	}
	// Restoring into the non-empty source tenant must be refused.
	if _, err := s.Restore(ctx, "acme", dir, idFile, "", false); err == nil {
		t.Fatal("expected an error restoring into a non-empty tenant")
	} else if !strings.Contains(err.Error(), "empty tenant") {
		t.Fatalf("unexpected error: %v", err)
	}
}
