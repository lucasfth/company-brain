package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ConnectorLastSync records when a connector last completed a sync for a
// tenant, so scheduled runs know when they are due again.
func (s *Store) ConnectorLastSync(ctx context.Context, tenant int64, name string) (time.Time, bool, error) {
	var t time.Time
	err := s.DB.QueryRow(ctx, `SELECT synced_at FROM connector_last_sync WHERE tenant_id=$1 AND connector=$2`, tenant, name).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

// SetConnectorLastSync stores the sync time for a connector.
func (s *Store) SetConnectorLastSync(ctx context.Context, tenant int64, name string, at time.Time) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO connector_last_sync (tenant_id, connector, synced_at) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id, connector) DO UPDATE SET synced_at=EXCLUDED.synced_at`, tenant, name, at)
	return err
}

// ClaimConnectorSync atomically marks a tenant's connector as synced now
// and reports whether the caller won the claim: false means another run
// started within the window and this one should stand down. Scheduled
// loops use it so concurrent replicas never sync the same tenant twice.
func (s *Store) ClaimConnectorSync(ctx context.Context, tenant int64, name string, window time.Duration, now time.Time) (bool, error) {
	var claimed bool
	err := s.DB.QueryRow(ctx, `INSERT INTO connector_last_sync (tenant_id, connector, synced_at)
		SELECT $1, $2, $3
		WHERE NOT EXISTS (SELECT 1 FROM connector_last_sync
			WHERE tenant_id=$1 AND connector=$2 AND synced_at > $4)
		ON CONFLICT (tenant_id, connector) DO UPDATE SET synced_at=EXCLUDED.synced_at
		WHERE connector_last_sync.synced_at <= $4
		RETURNING true`, tenant, name, now, now.Add(-window)).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return claimed, err
}

// ConnectorDue lists tenants whose named connector is due for a scheduled
// sync: connector_<name>_hours > 0 and no sync within that many hours. It
// only reports; running the sync is the caller's job.
func (s *Store) ConnectorDue(ctx context.Context, name string, now time.Time) ([]int64, error) {
	key := "connector_" + name + "_hours"
	rows, err := s.DB.Query(ctx, `SELECT tenant_id FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	var due []int64
	for _, t := range tenants {
		hrs := s.settingVal(ctx, t, key, 0)
		if hrs == 0 {
			continue
		}
		last, ok, err := s.ConnectorLastSync(ctx, t, name)
		if err != nil {
			return nil, err
		}
		if !ok || now.Sub(last) >= time.Duration(hrs)*time.Hour {
			due = append(due, t)
		}
	}
	return due, nil
}

// Sync records a completed connector sync for a tenant: it stores the
// timestamp (so scheduled runs know when they are due again) and logs the
// run in the same audit log as everything else.
func (s *Store) RecordConnectorSync(ctx context.Context, id *Identity, name string, at time.Time, detail map[string]any) error {
	if err := s.SetConnectorLastSync(ctx, id.TenantID, name, at); err != nil {
		return err
	}
	s.Audit(ctx, id, "connector_sync", "", detail)
	return nil
}
