-- The encrypted backup: one row per run so the nightly loop runs once per
-- day per tenant and can skip a commit when nothing changed. Mirrors
-- dream_runs. Postgres stays the source of truth; this only tracks runs.
CREATE TABLE backup_runs (
    id           bigserial PRIMARY KEY,
    tenant_id    bigint NOT NULL REFERENCES tenants(id),
    day          date NOT NULL,
    tree_hash    text NOT NULL DEFAULT '',   -- deterministic hash of the export
    doc_count    integer NOT NULL DEFAULT 0,
    commit_hash  text NOT NULL DEFAULT '',   -- git commit this run produced
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    error        text NOT NULL DEFAULT ''
);
CREATE INDEX backup_runs_day ON backup_runs (tenant_id, day);