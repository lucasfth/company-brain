// Unit tests for the connector package. Integration behavior (create,
// unchanged rerun, update, removed-at-source) needs CB_TEST_DATABASE_URL
// and is skipped when it is not set, matching the store test convention.
package connector

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	url := os.Getenv("CB_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CB_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, url)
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

func testIdentity(t *testing.T, s *store.Store, tid int64) *store.Identity {
	t.Helper()
	id, err := System(context.Background(), s, tid, "test")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// testTenant bootstraps a throwaway tenant and returns its id.
func testTenant(t *testing.T, s *store.Store) int64 {
	t.Helper()
	if _, err := s.Bootstrap(context.Background(), "acme", "Acme", "root", time.Hour); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.DB.QueryRow(context.Background(), `SELECT id FROM tenants WHERE slug='acme'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestWalkSkipsDotDirsAndNonMarkdown covers the filesystem walk rules:
// only non-hidden *.md files, skipping dot directories entirely.
func TestWalkSkipsDotDirsAndNonMarkdown(t *testing.T) {
	dir := t.TempDir()
	write := func(p, c string) {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("notes/a.md", "# a")
	write("notes/b.txt", "not markdown")
	write(".git/c.md", "# hidden")
	write(".obsidian/d.md", "# also hidden")
	write("sub/notes/d.md", "# nested")
	write("sub/notes/e.md", "# deeper")

	got, err := Walk(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	want := []string{"notes/a.md", "sub/notes/d.md", "sub/notes/e.md"}
	if len(paths) != len(want) {
		t.Fatalf("walk got %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("walk got %v, want %v", paths, want)
		}
	}
	if got[0].SHA256 == "" || len(got[0].Content) == 0 {
		t.Fatalf("walk: file not read: %+v", got[0])
	}
}

func TestSyncCreatesUpdatesAndLeavesRemoved(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tid := testTenant(t, s)
	id := testIdentity(t, s, tid)
	prefix := "company/docs"

	src := t.TempDir()
	write := func(p, c string) {
		full := filepath.Join(src, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("notes/a.md", "# a\n\nalpha\n")
	write("notes/b.md", "# b\n\nbeta\n")

	files, err := Walk(src)
	if err != nil {
		t.Fatal(err)
	}

	// Create: first sync writes both files.
	out, err := Sync(ctx, s, id, tid, prefix, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Created) != 2 || len(out.Updated) != 0 || len(out.Unchanged) != 0 {
		t.Fatalf("first sync: %+v", out)
	}
	d, err := s.Read(ctx, id, store.ReadInput{Path: prefix + "/notes/a.md"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "a" {
		t.Fatalf("title = %q, want %q", d.Title, "a")
	}

	// Unchanged rerun: nothing is written.
	again, err := Walk(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err = Sync(ctx, s, id, tid, prefix, again)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Created) != 0 || len(out.Updated) != 0 || len(out.Unchanged) != 2 {
		t.Fatalf("second sync: %+v", out)
	}

	// Update: rewriting one file changes only that one.
	write("notes/a.md", "# a\n\nalpha two\n")
	files, err = Walk(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err = Sync(ctx, s, id, tid, prefix, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Updated) != 1 || len(out.Created) != 0 || len(out.Unchanged) != 1 {
		t.Fatalf("third sync: %+v", out)
	}

	// Removed at source: the document is left in place and reported.
	if err := os.Remove(filepath.Join(src, "notes", "b.md")); err != nil {
		t.Fatal(err)
	}
	files, err = Walk(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err = Sync(ctx, s, id, tid, prefix, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Removed) != 1 || out.Removed[0] != "company/docs/notes/b.md" {
		t.Fatalf("removed = %v, want [company/docs/notes/b.md]", out.Removed)
	}
	if _, err := s.Read(ctx, id, store.ReadInput{Path: prefix + "/notes/b.md"}); err != nil {
		t.Fatalf("removed-at-source document must stay readable: %v", err)
	}
}
