package store

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestDreamScale seeds CB_BENCH_DOCS documents (default 500000) of 3–6
// paragraphs, with a share of duplicates and overlaps, and times a first
// full Dreamer run and an incremental one after 1% of documents change.
// Opt-in: set CB_BENCH=1.
func TestDreamScale(t *testing.T) {
	if os.Getenv("CB_BENCH") == "" {
		t.Skip("set CB_BENCH=1")
	}
	n := 500000
	if v, _ := strconv.Atoi(os.Getenv("CB_BENCH_DOCS")); v > 0 {
		n = v
	}
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour); err != nil {
		t.Fatal(err)
	}
	// Documents 50k and 50k+1 are siblings in one folder that share their
	// first paragraphs (4% of documents): duplicates and overlaps.
	seed := func(from, to int, rev int) {
		start := time.Now()
		_, err := s.DB.Exec(ctx, `
WITH g AS (
  SELECT i, 'company/team' || ((i / 50) % 200) || '/doc' || i || '.md' AS path,
    '# Doc ' || i || E'\n\n' || (SELECT string_agg(
        'Paragraph ' || (CASE WHEN i % 50 < 2 THEN 'p' || (i / 50) || '-' || k ELSE i || '-' || k || '-r' || $3::int END)
        || ' explains the process for customer onboarding, pricing, invoices and support in enough words to count.', E'\n\n')
      FROM generate_series(1, 3 + i % 4) k) AS body
  FROM generate_series($1::int, $2::int) i),
d AS (INSERT INTO documents (tenant_id, path, acl_root, current_rev, title, search, created_at, updated_at, last_accessed_at)
      SELECT 1, g.path, '', $3::int, 'Doc ' || g.i, ''::tsvector, now(), now(), now() FROM g
      ON CONFLICT (tenant_id, path) DO UPDATE SET current_rev = EXCLUDED.current_rev, updated_at = now()
      RETURNING id, path)
INSERT INTO versions (doc_id, rev, content, content_sha256, valid_from)
SELECT d.id, $3::int, g.body, md5(g.body), now() FROM d JOIN g ON d.path = g.path`, from, to, rev)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("seeded %d docs (rev %d) in %s", to-from+1, rev, time.Since(start))
	}
	seed(1, n, 1)
	start := time.Now()
	rep, err := s.Dream(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first run: %s, indexed %d, merged %d, split %d, cross-folder %d, skipped %v",
		time.Since(start), rep.Indexed, len(rep.Merged), len(rep.Split), len(rep.CrossFolder), rep.Skipped)

	seed(1, n/100, 1000)
	start = time.Now()
	rep, err = s.Dream(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("incremental run (1%% changed): %s, indexed %d, merged %d, split %d",
		time.Since(start), rep.Indexed, len(rep.Merged), len(rep.Split))
}
