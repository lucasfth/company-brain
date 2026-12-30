package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// searchCandidates bounds how many matching documents are ranked per query.
// Queries matching more than this (very common words) rank a sample, which
// keeps p95 latency flat at 500K+ documents. Hybrid vector search will
// supply the semantic recall for such queries.
const searchCandidates = 2000

// Doc is one document version as returned to callers.
type Doc struct {
	Path       string     `json:"path"`
	Vault      string     `json:"vault"`
	Title      string     `json:"title"`
	Rev        int        `json:"rev"`
	CurrentRev int        `json:"current_rev"`
	SHA256     string     `json:"sha256"`
	ValidFrom  time.Time  `json:"valid_from"`
	ValidTo    *time.Time `json:"valid_to,omitempty"`
	Archived   bool       `json:"archived"`
	Content    string     `json:"content"`
}

// WriteResult tells the caller whether the edit landed or became a proposal.
type WriteResult struct {
	Status     string `json:"status"` // "written" or "proposed"
	Path       string `json:"path"`
	Rev        int    `json:"rev,omitempty"`
	ProposalID int64  `json:"proposal_id,omitempty"`
}

// WriteInput describes an edit. ExpectedRev nil skips the check; 0 means the
// document must not exist yet.
type WriteInput struct {
	Path        string
	Content     string
	ExpectedRev *int
	Reason      string
}

// Write stores a new version (implicit supersede) when the caller has write
// access, or files a proposal when the caller only has propose access.
func (s *Store) Write(ctx context.Context, id *Identity, in WriteInput) (*WriteResult, error) {
	path, err := acl.CleanDocPath(in.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	switch lvl := id.Policy.LevelFor(path); {
	case lvl >= acl.Write:
		var res *WriteResult
		err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			rev, err := writeVersion(ctx, tx, id, path, in.Content, in.ExpectedRev, in.Reason, 0)
			res = &WriteResult{Status: "written", Path: path, Rev: rev}
			return err
		})
		if err != nil {
			return nil, err
		}
		s.Audit(ctx, id, "write", path, map[string]any{"rev": res.Rev, "sha256": sha(in.Content)})
		return res, nil
	case lvl == acl.Propose:
		base := 0
		if in.ExpectedRev != nil {
			base = *in.ExpectedRev
		} else {
			_ = s.DB.QueryRow(ctx, `SELECT current_rev FROM documents WHERE tenant_id=$1 AND path=$2 AND purged_at IS NULL`,
				id.TenantID, path).Scan(&base)
		}
		var pid int64
		// token_id references tokens(id); a web session has no token, so 0
		// must become SQL NULL rather than a dangling foreign key.
		var tokenID any
		if id.TokenID != 0 {
			tokenID = id.TokenID
		}
		err := s.DB.QueryRow(ctx, `INSERT INTO proposals (tenant_id, path, base_rev, content, reason, proposer_id, token_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
			id.TenantID, path, base, in.Content, in.Reason, id.PrincipalID, tokenID).Scan(&pid)
		if err != nil {
			return nil, err
		}
		s.Audit(ctx, id, "propose", path, map[string]any{"proposal_id": pid, "base_rev": base})
		return &WriteResult{Status: "proposed", Path: path, ProposalID: pid}, nil
	default:
		s.Audit(ctx, id, "denied_write", path, nil)
		return nil, ErrDenied
	}
}

// writeVersion appends a version inside tx and returns the new revision.
func writeVersion(ctx context.Context, tx pgx.Tx, id *Identity, path, content string, expected *int, reason string, approvedBy int64) (int, error) {
	var docID int64
	var cur int
	var purged *time.Time
	err := tx.QueryRow(ctx, `SELECT id, current_rev, purged_at FROM documents
		WHERE tenant_id=$1 AND path=$2 FOR UPDATE`, id.TenantID, path).Scan(&docID, &cur, &purged)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	live := cur
	if purged != nil {
		live = 0 // a purged path behaves like a new document
	}
	if expected != nil && *expected != live {
		return 0, fmt.Errorf("%w: expected rev %d, current rev is %d", ErrConflict, *expected, live)
	}
	title := TitleOf(path, content)
	now := time.Now()
	rev := cur + 1
	var approver any
	if approvedBy != 0 {
		approver = approvedBy
	}
	if !exists {
		rev = 1
		err = tx.QueryRow(ctx, `INSERT INTO documents (tenant_id, path, acl_root, current_rev, title, search, created_at, updated_at, last_accessed_at)
			VALUES ($1, $2, cb_acl_root($1, $2), 1, $3, cb_search_vector($2, $3, $4), $5, $5, $5) RETURNING id`,
			id.TenantID, path, title, content, now).Scan(&docID)
		if err != nil {
			return 0, err
		}
	} else {
		if _, err := tx.Exec(ctx, `UPDATE versions SET valid_to=$2 WHERE doc_id=$1 AND valid_to IS NULL`, docID, now); err != nil {
			return 0, err
		}
		_, err = tx.Exec(ctx, `UPDATE documents SET current_rev=$2, title=$3, search=cb_search_vector(path, $3, $4),
			updated_at=$5, last_accessed_at=$5, archived_at=NULL, purged_at=NULL WHERE id=$1`,
			docID, rev, title, content, now)
		if err != nil {
			return 0, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO versions (doc_id, rev, content, content_sha256, author_id, token_id, approved_by, reason, valid_from)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		docID, rev, content, sha(content), id.PrincipalID, nullID(id.TokenID), approver, reason, now)
	return rev, err
}

// ReadInput selects a version: Rev > 0 wins, else AsOf, else current.
type ReadInput struct {
	Path string
	Rev  int
	AsOf *time.Time
}

// Read returns one version. Reading an archived document restores it.
func (s *Store) Read(ctx context.Context, id *Identity, in ReadInput) (*Doc, error) {
	path, err := acl.CleanDocPath(in.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if id.Policy.LevelFor(path) < acl.Read {
		s.Audit(ctx, id, "denied_read", path, nil)
		return nil, ErrDenied
	}
	q := `SELECT d.id, d.path, d.title, d.current_rev, d.archived_at IS NOT NULL,
	             v.rev, v.content, v.content_sha256, v.valid_from, v.valid_to
	      FROM documents d JOIN versions v ON v.doc_id = d.id
	      WHERE d.tenant_id=$1 AND d.path=$2 AND d.purged_at IS NULL AND `
	args := []any{id.TenantID, path}
	switch {
	case in.Rev > 0:
		q += `v.rev=$3`
		args = append(args, in.Rev)
	case in.AsOf != nil:
		q += `v.valid_from <= $3 AND (v.valid_to IS NULL OR v.valid_to > $3)`
		args = append(args, *in.AsOf)
	default:
		q += `v.rev = d.current_rev`
	}
	var d Doc
	var docID int64
	err = s.DB.QueryRow(ctx, q, args...).Scan(&docID, &d.Path, &d.Title, &d.CurrentRev, &d.Archived,
		&d.Rev, &d.Content, &d.SHA256, &d.ValidFrom, &d.ValidTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.Vault = id.Vault(d.Path)
	_, _ = s.DB.Exec(ctx, `UPDATE documents SET last_accessed_at=now(), archived_at=NULL WHERE id=$1`, docID)
	d.Archived = false
	s.Audit(ctx, id, "read", path, map[string]any{"rev": d.Rev})
	return &d, nil
}

// HistoryEntry is one revision without content.
type HistoryEntry struct {
	Rev        int        `json:"rev"`
	SHA256     string     `json:"sha256"`
	Author     string     `json:"author"`
	ApprovedBy string     `json:"approved_by,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	ValidFrom  time.Time  `json:"valid_from"`
	ValidTo    *time.Time `json:"valid_to,omitempty"`
}

// History lists revisions, newest first. Same read check as Read.
func (s *Store) History(ctx context.Context, id *Identity, rawPath string) ([]HistoryEntry, error) {
	path, err := acl.CleanDocPath(rawPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if id.Policy.LevelFor(path) < acl.Read {
		s.Audit(ctx, id, "denied_history", path, nil)
		return nil, ErrDenied
	}
	rows, err := s.DB.Query(ctx, `
		SELECT v.rev, v.content_sha256, coalesce(a.name, ''), coalesce(ap.name, ''), v.reason, v.valid_from, v.valid_to
		FROM documents d JOIN versions v ON v.doc_id = d.id
		LEFT JOIN principals a ON a.id = v.author_id
		LEFT JOIN principals ap ON ap.id = v.approved_by
		WHERE d.tenant_id=$1 AND d.path=$2 AND d.purged_at IS NULL
		ORDER BY v.rev DESC`, id.TenantID, path)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (HistoryEntry, error) {
		var h HistoryEntry
		err := r.Scan(&h.Rev, &h.SHA256, &h.Author, &h.ApprovedBy, &h.Reason, &h.ValidFrom, &h.ValidTo)
		return h, err
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	s.Audit(ctx, id, "history", path, nil)
	return out, nil
}

// Hit is one search or list result.
type Hit struct {
	Path      string    `json:"path"`
	Vault     string    `json:"vault"`
	Title     string    `json:"title"`
	Rev       int       `json:"rev"`
	UpdatedAt time.Time `json:"updated_at"`
	Archived  bool      `json:"archived"`
	Score     float32   `json:"score,omitempty"`
	Snippet   string    `json:"snippet,omitempty"`
}

// SearchInput selects documents. Mode is "" or "hybrid" (keyword + semantic
// when an embedder is configured), "keyword", or "semantic".
type SearchInput struct {
	Query           string
	Folder          string
	Limit           int
	IncludeArchived bool
	Mode            string
}

// rrfK is the reciprocal-rank-fusion constant from Cormack et al. (2009).
const rrfK = 60

// Search ranks documents the caller may read. Hybrid mode fuses keyword and
// vector rankings with reciprocal rank fusion; if the embedder fails it
// degrades to keyword search rather than erroring.
func (s *Store) Search(ctx context.Context, id *Identity, in SearchInput) ([]Hit, error) {
	folder, err := acl.CleanFolderPath(in.Folder)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if in.Limit <= 0 || in.Limit > 50 {
		in.Limit = 10
	}
	switch in.Mode {
	case "", "hybrid", "keyword", "semantic":
	default:
		return nil, fmt.Errorf("%w: mode must be hybrid, keyword or semantic", ErrInvalid)
	}
	useVec := s.embedder != nil && in.Mode != "keyword"
	useKw := in.Mode != "semantic" || s.embedder == nil
	detail := map[string]any{"query": in.Query}
	pool := in.Limit
	if useVec && useKw {
		pool = max(in.Limit*3, 30)
	}

	var kw []Hit
	var kwIDs []int64
	if useKw {
		kw, kwIDs, err = s.keywordSearch(ctx, id, in.Query, folder, in.IncludeArchived, pool)
		if err != nil {
			return nil, err
		}
	}
	var vec []vecHit
	if useVec {
		vec, err = s.vectorSearch(ctx, id, in.Query, folder, in.IncludeArchived, pool)
		if err != nil {
			if !useKw { // semantic-only has nothing to fall back to
				return nil, fmt.Errorf("semantic search unavailable: %w", err)
			}
			detail["vector_error"] = err.Error()
			vec = nil
		}
	}
	mode := "keyword"
	if useVec && detail["vector_error"] == nil {
		mode = map[bool]string{true: "hybrid", false: "semantic"}[useKw]
	}
	detail["mode"] = mode

	if len(vec) == 0 {
		if len(kw) > in.Limit {
			kw = kw[:in.Limit]
		}
		detail["hits"] = len(kw)
		s.Audit(ctx, id, "search", folder, detail)
		return kw, nil
	}

	// Reciprocal rank fusion.
	score := map[int64]float64{}
	byID := map[int64]Hit{}
	var order []int64
	add := func(docID int64, rank int) {
		if _, ok := score[docID]; !ok {
			order = append(order, docID)
		}
		score[docID] += 1 / float64(rrfK+rank+1)
	}
	for i, docID := range kwIDs {
		add(docID, i)
		byID[docID] = kw[i]
	}
	spans := map[int64]vecHit{}
	for i, v := range vec {
		add(v.docID, i)
		spans[v.docID] = v
	}
	sort.SliceStable(order, func(a, b int) bool { return score[order[a]] > score[order[b]] })
	if len(order) > in.Limit {
		order = order[:in.Limit]
	}
	// Fetch documents found only by vector search, with their best chunk as snippet.
	var missing []int64
	for _, d := range order {
		if _, ok := byID[d]; !ok {
			missing = append(missing, d)
		}
	}
	if len(missing) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT d.id, d.path, d.title, d.current_rev, d.updated_at, d.archived_at IS NOT NULL, v.content
			FROM documents d JOIN versions v ON v.doc_id = d.id AND v.rev = d.current_rev
			WHERE d.id = ANY($1) AND d.tenant_id = $2`, missing, id.TenantID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h Hit
			var docID int64
			var content string
			if err := rows.Scan(&docID, &h.Path, &h.Title, &h.Rev, &h.UpdatedAt, &h.Archived, &content); err != nil {
				rows.Close()
				return nil, err
			}
			h.Vault = id.Vault(h.Path)
			sp := spans[docID]
			h.Snippet = snippet(runeSlice(content, sp.start, sp.len), 240)
			byID[docID] = h
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	hits := make([]Hit, 0, len(order))
	for _, d := range order {
		h, ok := byID[d]
		if !ok {
			continue // vanished between queries
		}
		h.Score = float32(score[d])
		hits = append(hits, h)
	}
	detail["hits"] = len(hits)
	s.Audit(ctx, id, "search", folder, detail)
	return hits, nil
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// keywordSearch is ranked full-text search; it returns hits and their doc ids.
func (s *Store) keywordSearch(ctx context.Context, id *Identity, query, folder string, includeArchived bool, limit int) ([]Hit, []int64, error) {
	vis, vargs := visibleClause(id.Policy.ScopeFor(acl.Read), 5)
	archived := "d.archived_at IS NULL AND "
	if includeArchived {
		archived = ""
	}
	// Ranking is the expensive part, so very common terms rank only a
	// bounded candidate set (searchCandidates). Rare terms are exact.
	q := `WITH q AS (SELECT websearch_to_tsquery('simple', $2) AS tsq),
	cand AS (
		SELECT d.id, d.path, d.title, d.current_rev, d.updated_at, d.archived_at IS NOT NULL AS archived, d.search
		FROM documents d, q
		WHERE d.tenant_id=$1 AND d.purged_at IS NULL AND ` + archived + `
		      d.search @@ q.tsq AND starts_with(d.path, $3) AND ` + vis + `
		LIMIT ` + strconv.Itoa(searchCandidates) + `),
	hits AS (
		SELECT c.id, c.path, c.title, c.current_rev, c.updated_at, c.archived,
		       ts_rank(c.search, q.tsq) AS score
		FROM cand c, q
		ORDER BY score DESC, c.updated_at DESC
		LIMIT $4)
	SELECT h.id, h.path, h.title, h.current_rev, h.updated_at, h.archived, h.score,
	       ts_headline('simple', v.content, q.tsq, 'MaxFragments=2, MaxWords=25, MinWords=8')
	FROM hits h JOIN versions v ON v.doc_id = h.id AND v.rev = h.current_rev, q
	ORDER BY h.score DESC, h.updated_at DESC`
	rows, err := s.DB.Query(ctx, q, append([]any{id.TenantID, query, folder, limit}, vargs...)...)
	if err != nil {
		return nil, nil, err
	}
	var ids []int64
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Hit, error) {
		var h Hit
		var docID int64
		err := r.Scan(&docID, &h.Path, &h.Title, &h.Rev, &h.UpdatedAt, &h.Archived, &h.Score, &h.Snippet)
		h.Vault = id.Vault(h.Path)
		ids = append(ids, docID)
		return h, err
	})
	return hits, ids, err
}

// List returns documents under a folder, newest first.
func (s *Store) List(ctx context.Context, id *Identity, rawFolder string, limit int, includeArchived bool) ([]Hit, error) {
	folder, err := acl.CleanFolderPath(rawFolder)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	vis, vargs := visibleClause(id.Policy.ScopeFor(acl.Read), 4)
	archived := " AND d.archived_at IS NULL"
	if includeArchived {
		archived = ""
	}
	q := `SELECT d.path, d.title, d.current_rev, d.updated_at, d.archived_at IS NOT NULL
	      FROM documents d
	      WHERE d.tenant_id=$1 AND d.purged_at IS NULL AND starts_with(d.path, $2)` + archived + ` AND ` + vis + `
	      ORDER BY d.updated_at DESC LIMIT $3`
	rows, err := s.DB.Query(ctx, q, append([]any{id.TenantID, folder, limit}, vargs...)...)
	if err != nil {
		return nil, err
	}
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Hit, error) {
		var h Hit
		err := r.Scan(&h.Path, &h.Title, &h.Rev, &h.UpdatedAt, &h.Archived)
		h.Vault = id.Vault(h.Path)
		return h, err
	})
	if err != nil {
		return nil, err
	}
	s.Audit(ctx, id, "list", folder, map[string]any{"count": len(hits)})
	return hits, nil
}
