-- company-brain schema v3: federated identity (OIDC) and web sessions.
--
-- principal_identities links an external identity (issuer + subject, never
-- email alone) to an internal principal. web_sessions maps a browser cookie,
-- stored only as its SHA-256 hash, to a principal. Types match 0001:
-- tenants.id and principals.id are bigserial; tenant_id is bigint everywhere.
--
-- CREATE TABLE IF NOT EXISTS on purpose: the ui lane creates an identical
-- web_sessions table as 0004; the merge keeps one copy.

CREATE TABLE IF NOT EXISTS principal_identities (
    tenant_id    bigint NOT NULL REFERENCES tenants(id),
    principal_id bigint NOT NULL REFERENCES principals(id),
    issuer       text NOT NULL,
    subject      text NOT NULL,
    email        text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (issuer, subject)
);
CREATE INDEX IF NOT EXISTS principal_identities_principal
    ON principal_identities (principal_id);
CREATE INDEX IF NOT EXISTS principal_identities_tenant
    ON principal_identities (tenant_id);

CREATE TABLE IF NOT EXISTS web_sessions (
    id_hash      bytea PRIMARY KEY,  -- sha256 of the random cookie value
    tenant_id    bigint NOT NULL,
    principal_id bigint NOT NULL REFERENCES principals(id),
    source       text NOT NULL,
    csrf         text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS web_sessions_expires
    ON web_sessions (expires_at);