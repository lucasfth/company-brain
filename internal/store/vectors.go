package store

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Embedder turns texts into vectors of a fixed dimension.
type Embedder interface {
	// Embed embeds documents (query=false) or search queries (query=true).
	Embed(ctx context.Context, texts []string, query bool) ([][]float32, error)
}

// Chunking: documents are embedded in overlapping windows so long documents
// stay findable by any section. Only the current revision is embedded.
const (
	chunkRunes   = 1200
	chunkOverlap = 200
	maxChunks    = 64
)

// EnableVectors turns on hybrid search with embedder e producing dim-wide
// vectors. It is idempotent and needs the pgvector extension.
func (s *Store) EnableVectors(ctx context.Context, e Embedder, dim int) error {
	if dim <= 0 || dim > 4000 {
		return fmt.Errorf("embedding dimension %d out of range (1..4000)", dim)
	}
	d := strconv.Itoa(dim)
	_, err := s.DB.Exec(ctx, `
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TABLE IF NOT EXISTS chunks (
    doc_id     bigint  NOT NULL REFERENCES documents(id),
    rev        integer NOT NULL,
    idx        integer NOT NULL,
    tenant_id  bigint  NOT NULL,
    dims       integer NOT NULL,
    start_rune integer NOT NULL,
    len_runes  integer NOT NULL,
    embedding  vector  NOT NULL,
    PRIMARY KEY (doc_id, idx)
);
CREATE INDEX IF NOT EXISTS chunks_hnsw_`+d+` ON chunks
    USING hnsw ((embedding::vector(`+d+`)) vector_cosine_ops) WHERE dims = `+d+`;`)
	if err != nil {
		return fmt.Errorf("enable vectors (is pgvector installed?): %w", err)
	}
	s.embedder, s.dim = e, dim
	return nil
}

// VectorsEnabled reports whether hybrid search is on.
func (s *Store) VectorsEnabled() bool { return s.embedder != nil }

// chunk splits text into overlapping rune windows, returning [start, len) pairs.
func chunk(text string) [][2]int {
	n := utf8.RuneCountInString(text)
	if n <= chunkRunes {
		return [][2]int{{0, n}}
	}
	var out [][2]int
	for start := 0; start < n && len(out) < maxChunks; start += chunkRunes - chunkOverlap {
		l := min(chunkRunes, n-start)
		out = append(out, [2]int{start, l})
		if start+l >= n {
			break
		}
	}
	return out
}

func runeSlice(s string, start, l int) string {
	r := []rune(s)
	if start > len(r) {
		return ""
	}
	return string(r[start:min(start+l, len(r))])
}

func vecLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// EmbedPending embeds up to batch documents whose current revision has no
// vectors yet. It returns how many documents it embedded.
func (s *Store) EmbedPending(ctx context.Context, batch int) (int, error) {
	if s.embedder == nil {
		return 0, nil
	}
	rows, err := s.DB.Query(ctx, `
SELECT d.id, d.tenant_id, d.current_rev, d.path, d.title, v.content
FROM documents d JOIN versions v ON v.doc_id = d.id AND v.rev = d.current_rev
WHERE d.purged_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.doc_id = d.id AND c.rev = d.current_rev AND c.dims = $2)
ORDER BY d.updated_at DESC LIMIT $1`, batch, s.dim)
	if err != nil {
		return 0, err
	}
	type doc struct {
		id, tenant           int64
		rev                  int
		path, title, content string
	}
	docs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (doc, error) {
		var d doc
		return d, r.Scan(&d.id, &d.tenant, &d.rev, &d.path, &d.title, &d.content)
	})
	if err != nil || len(docs) == 0 {
		return 0, err
	}
	var texts []string
	var spans [][][2]int
	for _, d := range docs {
		sp := chunk(d.content)
		spans = append(spans, sp)
		for _, c := range sp {
			// Path and title give every chunk its context.
			texts = append(texts, d.path+"\n"+d.title+"\n"+runeSlice(d.content, c[0], c[1]))
		}
	}
	vecs, err := s.embedder.Embed(ctx, texts, false)
	if err != nil {
		return 0, err
	}
	if len(vecs) != len(texts) {
		return 0, fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(texts))
	}
	k := 0
	for i, d := range docs {
		err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			// Skip if the document moved on or was purged meanwhile.
			var rev int
			var purged bool
			if err := tx.QueryRow(ctx, `SELECT current_rev, purged_at IS NOT NULL FROM documents WHERE id=$1 FOR UPDATE`, d.id).Scan(&rev, &purged); err != nil {
				return err
			}
			if rev != d.rev || purged {
				return nil
			}
			if _, err := tx.Exec(ctx, `DELETE FROM chunks WHERE doc_id=$1`, d.id); err != nil {
				return err
			}
			for j, c := range spans[i] {
				v := vecs[k+j]
				if len(v) != s.dim {
					return fmt.Errorf("embedder returned %d dims, want %d", len(v), s.dim)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO chunks (doc_id, rev, idx, tenant_id, dims, start_rune, len_runes, embedding)
					VALUES ($1,$2,$3,$4,$5,$6,$7,$8::vector)`, d.id, d.rev, j, d.tenant, s.dim, c[0], c[1], vecLiteral(v)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return i, err
		}
		k += len(spans[i])
	}
	return len(docs), nil
}

type vecHit struct {
	docID      int64
	start, len int
}

// vectorSearch returns the nearest readable documents, best first, each with
// its best-matching chunk.
func (s *Store) vectorSearch(ctx context.Context, id *Identity, query, folder string, includeArchived bool, k int) ([]vecHit, error) {
	vecs, err := s.embedder.Embed(ctx, []string{query}, true)
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 || len(vecs[0]) != s.dim {
		return nil, fmt.Errorf("embedder returned a malformed query vector")
	}
	vis, vargs := visibleClause(id.Policy.ScopeFor(acl.Read), 5)
	archived := "d.archived_at IS NULL AND "
	if includeArchived {
		archived = ""
	}
	d := strconv.Itoa(s.dim)
	qv := vecLiteral(vecs[0])
	filter := `d.tenant_id = $1 AND d.purged_at IS NULL AND ` + archived + `starts_with(d.path, $3) AND ` + vis
	// Plan A: approximate nearest neighbours on chunks alone (always uses
	// HNSW), then apply permissions to that candidate set. Widen the set if
	// too few survive. Plan B, for users who can read only a small part of
	// the corpus: an exact scan of what they can read, which is then cheap.
	ann := func(cand int) string {
		return `WITH nn AS MATERIALIZED (
	SELECT doc_id, rev, start_rune, len_runes, embedding::vector(` + d + `) <=> $2::vector(` + d + `) AS dist
	FROM chunks WHERE dims = ` + d + ` AND tenant_id = $1
	ORDER BY embedding::vector(` + d + `) <=> $2::vector(` + d + `)
	LIMIT ` + strconv.Itoa(cand) + `)
	SELECT nn.doc_id, nn.start_rune, nn.len_runes, nn.dist
	FROM nn JOIN documents d ON d.id = nn.doc_id AND nn.rev = d.current_rev
	WHERE ` + filter + `
	ORDER BY nn.dist LIMIT $4`
	}
	exact := `SELECT c.doc_id, c.start_rune, c.len_runes, c.embedding::vector(` + d + `) <=> $2::vector(` + d + `) AS dist
	FROM chunks c JOIN documents d ON d.id = c.doc_id AND c.rev = d.current_rev
	WHERE c.dims = ` + d + ` AND ` + filter + `
	ORDER BY dist LIMIT $4`
	args := append([]any{id.TenantID, qv, folder, k * 4}, vargs...)
	var out []vecHit
	run := func(tx pgx.Tx, q string) (rowsSeen int, err error) {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		type r struct {
			h    vecHit
			dist float64
		}
		var rs []r
		for rows.Next() {
			var x r
			if err := rows.Scan(&x.h.docID, &x.h.start, &x.h.len, &x.dist); err != nil {
				return 0, err
			}
			rs = append(rs, x)
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		// relaxed_order can be slightly out of order; sort exactly.
		sort.SliceStable(rs, func(a, b int) bool { return rs[a].dist < rs[b].dist })
		out = out[:0]
		seen := map[int64]bool{}
		for _, x := range rs {
			if !seen[x.h.docID] && len(out) < k {
				seen[x.h.docID] = true
				out = append(out, x.h)
			}
		}
		return len(rs), nil
	}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = relaxed_order; SET LOCAL hnsw.ef_search = 200; SET LOCAL hnsw.max_scan_tuples = 50000`); err != nil {
			return err
		}
		for _, cand := range []int{max(k*20, 500), max(k*200, 5000)} {
			n, err := run(tx, ann(cand))
			if err != nil {
				return err
			}
			if n >= k*4 || len(out) >= k {
				return nil
			}
		}
		_, err := run(tx, exact)
		return err
	})
	return out, err
}
