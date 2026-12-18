-- Connector sync state.
--
-- connector_last_sync records when a connector last synced a tenant, so the
-- scheduled loop knows it is due again. It is written inside the same
-- transaction as the sync writes and never deleted; a failed sync leaves the
-- previous timestamp in place.

CREATE TABLE connector_last_sync (
    tenant_id  bigint NOT NULL REFERENCES tenants(id),
    connector  text NOT NULL,
    synced_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, connector)
);
