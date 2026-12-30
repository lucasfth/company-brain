package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// GraphPage is a readable page with the content its links and tags come from.
type GraphPage struct {
	Path, Title, Content string
}

// GraphPages returns the current revision of the pages id may read, newest
// first. Unlike Read it does not count as reading them: no last_accessed_at
// update, no un-archiving, and one audit row for the whole call.
func (s *Store) GraphPages(ctx context.Context, id *Identity, limit int) ([]GraphPage, error) {
	vis, vargs := visibleClause(id.Policy.ScopeFor(acl.Read), 3)
	q := `SELECT d.path, d.title, v.content
	      FROM documents d JOIN versions v ON v.doc_id = d.id AND v.rev = d.current_rev
	      WHERE d.tenant_id=$1 AND d.purged_at IS NULL AND d.archived_at IS NULL AND ` + vis + `
	      ORDER BY d.updated_at DESC LIMIT $2`
	rows, err := s.DB.Query(ctx, q, append([]any{id.TenantID, limit}, vargs...)...)
	if err != nil {
		return nil, err
	}
	pages, err := pgx.CollectRows(rows, pgx.RowToStructByPos[GraphPage])
	if err != nil {
		return nil, err
	}
	s.Audit(ctx, id, "graph", "", map[string]any{"count": len(pages)})
	return pages, nil
}
