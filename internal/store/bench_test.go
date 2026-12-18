package store

import (
	"context"
	"math/rand/v2"
	"os"
	"sort"
	"testing"
	"time"
)

// TestSearchLatency seeds CB_BENCH_DOCS documents (default 500000) and
// reports search latency percentiles. Opt-in: set CB_BENCH=1.
func TestSearchLatency(t *testing.T) {
	if os.Getenv("CB_BENCH") == "" {
		t.Skip("set CB_BENCH=1")
	}
	s := testStore(t)
	ctx := context.Background()
	tok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, tok)
	if err := s.CreatePrincipal(ctx, admin, "user", "bob", false); err != nil {
		t.Fatal(err)
	}
	if err := s.CreatePrincipal(ctx, admin, "group", "employees", false); err != nil {
		t.Fatal(err)
	}
	s.AddMember(ctx, admin, "employees", "bob")
	s.SetGrant(ctx, admin, "employees", "company/", 1)
	s.SetFolder(ctx, admin, "company/hr/", true, "")

	n := 500000
	start := time.Now()
	_, err = s.DB.Exec(ctx, `
WITH words AS (SELECT string_to_array('invoice contract vacation policy rocket pricing customer support onboarding salary budget roadmap kunde faktura ferie aftale pris lager levering medarbejder', ' ') w),
g AS (SELECT i, (SELECT string_agg(w[1 + floor(random() * array_length(w,1))::int], ' ') FROM words, generate_series(1, 40 + i % 3) k)
                || ' tag' || (i % 5000) || ' ref' || (i % 97) AS body,
             CASE WHEN i % 10 = 0 THEN 'company/hr/' WHEN i % 3 = 0 THEN 'personal/bob/' ELSE 'company/team' || (i % 50) || '/' END AS dir
      FROM generate_series(1, $1::int) i),
d AS (INSERT INTO documents (tenant_id, path, acl_root, current_rev, title, search, created_at, updated_at, last_accessed_at)
      SELECT 1, dir || 'doc' || i || '.md', cb_acl_root(1, dir || 'doc' || i || '.md'), 1, 'Doc ' || i,
             cb_search_vector(dir || 'doc' || i || '.md', 'Doc ' || i, body), now(), now(), now() FROM g
      RETURNING id, path)
INSERT INTO versions (doc_id, rev, content, content_sha256, valid_from)
SELECT d.id, 1, g.body, md5(g.body), now() FROM d JOIN g ON d.path = g.dir || 'doc' || g.i || '.md'`, n)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d docs in %s", n, time.Since(start))

	// CB_BENCH_VECTORS=1 adds one random 384-dim vector per document and
	// benchmarks hybrid search (the embedder is a stub, so this measures
	// the database side; add your model's query latency on top).
	vectors := os.Getenv("CB_BENCH_VECTORS") != ""
	if vectors {
		const dim = 384
		if err := s.EnableVectors(ctx, randEmbedder{dim}, dim); err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		if _, err := s.DB.Exec(ctx, `SET maintenance_work_mem = '2GB'; SET max_parallel_maintenance_workers = 7`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(ctx, `DROP INDEX chunks_hnsw_384`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(ctx, `
INSERT INTO chunks (doc_id, rev, idx, tenant_id, dims, start_rune, len_runes, embedding)
SELECT d.id, 1, 0, d.tenant_id, 384, 0, 100,
       (SELECT array_agg(random() - 0.5) FROM generate_series(1, 384) WHERE d.id > 0)::vector
FROM documents d`); err != nil {
			t.Fatal(err)
		}
		t.Logf("inserted vectors in %s", time.Since(start))
		start = time.Now()
		if _, err := s.DB.Exec(ctx, `CREATE INDEX chunks_hnsw_384 ON chunks USING hnsw ((embedding::vector(384)) vector_cosine_ops) WHERE dims = 384`); err != nil {
			t.Fatal(err)
		}
		t.Logf("built HNSW index in %s", time.Since(start))
	}
	s.DB.Exec(ctx, `ANALYZE`)

	bobTok, _, err := s.CreateToken(ctx, admin, "bob", "bench", 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	bob := auth(t, s, bobTok)
	for _, who := range []struct {
		name string
		id   *Identity
	}{{"admin", admin}, {"bob", bob}} {
		for _, q := range []string{"tag4242", "tag17 ref3", "rocket", "faktura levering", `"vacation policy"`, "nonexistentterm"} {
			var d []time.Duration
			for range 30 {
				t0 := time.Now()
				hits, err := s.Search(ctx, who.id, SearchInput{Query: q, Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				if vectors && len(hits) < 10 {
					t.Fatalf("%s %q: only %d hits with vectors on", who.name, q, len(hits))
				}
				d = append(d, time.Since(t0))
			}
			sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
			t.Logf("%-5s %-22q p50=%-8s p95=%s", who.name, q, d[15].Round(time.Millisecond/10), d[28].Round(time.Millisecond/10))
		}
	}
}

type randEmbedder struct{ dim int }

func (r randEmbedder) Embed(_ context.Context, texts []string, _ bool) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		v := make([]float32, r.dim)
		for j := range v {
			v[j] = rand.Float32() - 0.5
		}
		out[i] = v
	}
	return out, nil
}
