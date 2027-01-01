package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

const activityBatch = 200

// Activity is one recent read or write of a page. It names no actor.
type Activity struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Path string `json:"path"`
}

// RecentActivity returns reads and writes logged after the audit id after,
// limited to pages id may read, and the cursor for the next call. A negative
// after returns only the cursor. Polling it is not itself audited.
//
// Audit ids can commit out of order, so the cursor stays behind rows younger
// than five seconds: those are returned again and callers drop repeats by id.
func (s *Store) RecentActivity(ctx context.Context, id *Identity, after int64) ([]Activity, int64, error) {
	var cursor int64
	if err := s.DB.QueryRow(ctx, `SELECT COALESCE((SELECT id FROM audit
		WHERE tenant_id=$1 AND at < now() - interval '5 seconds' ORDER BY id DESC LIMIT 1), 0)`, id.TenantID).Scan(&cursor); err != nil {
		return nil, 0, err
	}
	out := []Activity{}
	if after < 0 {
		return out, cursor, nil
	}
	rows, err := s.DB.Query(ctx, `SELECT id, CASE action WHEN 'read' THEN 'read' ELSE 'write' END, path FROM audit
		WHERE tenant_id=$1 AND id>$2 AND action IN ('read','write','proposal_accepted','promotion_accepted') AND path<>''
		ORDER BY id LIMIT $3`, id.TenantID, after, activityBatch)
	if err != nil {
		return nil, 0, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Activity])
	if err != nil {
		return nil, 0, err
	}
	// A full batch leaves rows unread: do not move past the last one scanned.
	if len(all) == activityBatch {
		cursor = min(cursor, all[len(all)-1].ID)
	}
	for _, e := range all { // oldest first
		if id.Policy.LevelFor(e.Path) >= acl.Read {
			out = append(out, e)
		}
	}
	return out, max(cursor, after), nil
}
