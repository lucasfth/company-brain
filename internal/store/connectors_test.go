package store

import (
	"context"
	"testing"
	"time"
)

// TestConnectorDueSchedule covers the scheduled-sync due check against the
// real migrated schema. Regression: ConnectorDue queried a tenant_id column
// that only exists on tenant-owned tables, not on tenants itself, so the
// every-10-minutes connectorLoop due check failed with SQLSTATE 42703 and
// scheduled AFFiNE syncs never ran.
func TestConnectorDueSchedule(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	adminTok, err := s.Bootstrap(ctx, "acme", "Acme", "root", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin := auth(t, s, adminTok)

	// No schedule configured: nobody is due and the query must succeed.
	due, err := s.ConnectorDue(ctx, "affine", time.Now())
	if err != nil {
		t.Fatalf("ConnectorDue with no setting: %v", err)
	}
	if len(due) != 0 {
		t.Fatalf("expected no due tenants, got %v", due)
	}

	// Schedule the tenant hourly: it must be reported due (never synced).
	if err := s.SetSetting(ctx, admin, "connector_affine_hours", 1); err != nil {
		t.Fatal(err)
	}
	due, err = s.ConnectorDue(ctx, "affine", time.Now())
	if err != nil {
		t.Fatalf("ConnectorDue with setting: %v", err)
	}
	if len(due) != 1 {
		t.Fatalf("expected 1 due tenant, got %v", due)
	}
}