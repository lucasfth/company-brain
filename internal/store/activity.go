package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/lucasfth/company-brain/internal/acl"
)

// Activity is one recent read or write of a page. It names no actor.
type Activity struct {
	ID   int64  `json:"-"`
	Kind string `json:"kind"`
	Path string `json:"path"`
}

// RecentActivity returns reads and writes logged after the audit id after,
// limited to pages id may read, and the cursor for the next call. A negative
// after returns only the cursor. Polling it is not itself audited.
func (s *Store) RecentActivity(ctx context.Context, id *Identity, after int64) ([]Activity, int64, error) {
	var cursor int64
	if err := s.DB.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM audit WHERE tenant_id=$1`, id.TenantID).Scan(&cursor); err != nil {
		return nil, 0, err
	}
	out := []Activity{}
	if after < 0 || after >= cursor {
		return out, cursor, nil
	}
	rows, err := s.DB.Query(ctx, `SELECT id, CASE action WHEN 'read' THEN 'read' ELSE 'write' END, path FROM audit
		WHERE tenant_id=$1 AND id>$2 AND id<=$3 AND action IN ('read','write','proposal_accepted') AND path<>''
		ORDER BY id DESC LIMIT 200`, id.TenantID, after, cursor)
	if err != nil {
		return nil, 0, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Activity])
	if err != nil {
		return nil, 0, err
	}
	for i := len(all) - 1; i >= 0; i-- { // oldest first
		if id.Policy.LevelFor(all[i].Path) >= acl.Read {
			out = append(out, all[i])
		}
	}
	return out, cursor, nil
}
