-- company-brain schema v1.
-- Paths: documents look like "company/hr/policy.md"; folders end in "/".
-- Every tenant-owned row carries tenant_id. A normal deployment has one
-- tenant; several companies can share a deployment without a schema change.

CREATE TABLE tenants (
    id          bigserial PRIMARY KEY,
    slug        text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name        text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- Per-tenant settings: company_prompt, archive_after_days,
-- audit_retention_days, audit_retention_bytes, token_default_days.
CREATE TABLE settings (
    tenant_id   bigint NOT NULL REFERENCES tenants(id),
    key         text NOT NULL,
    value       jsonb NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, key)
);

CREATE TABLE principals (
    id           bigserial PRIMARY KEY,
    tenant_id    bigint NOT NULL REFERENCES tenants(id),
    kind         text NOT NULL CHECK (kind IN ('user', 'group')),
    name         text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9._-]{0,62}$'),
    is_admin     boolean NOT NULL DEFAULT false,
    external_id  text,  -- id in an external directory such as AFFiNE
    disabled_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);

CREATE TABLE memberships (
    group_id   bigint NOT NULL REFERENCES principals(id),
    member_id  bigint NOT NULL REFERENCES principals(id),
    PRIMARY KEY (group_id, member_id)
);
CREATE INDEX memberships_member ON memberships (member_id);

-- Bearer tokens. Only the SHA-256 of the token is stored. A token belongs to
-- one user (agents get their own labelled token) and never exceeds max_level.
CREATE TABLE tokens (
    id            bigserial PRIMARY KEY,
    principal_id  bigint NOT NULL REFERENCES principals(id),
    label         text NOT NULL,
    token_sha256  bytea NOT NULL UNIQUE,
    max_level     smallint NOT NULL CHECK (max_level BETWEEN 1 AND 3),
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL,
    revoked_at    timestamptz,
    last_used_at  timestamptz
);
CREATE INDEX tokens_principal ON tokens (principal_id);

-- Sealed folders stop grant inheritance from above.
CREATE TABLE folders (
    tenant_id    bigint NOT NULL REFERENCES tenants(id),
    path         text NOT NULL CHECK (path LIKE '%/' AND path NOT LIKE '/%'),
    sealed       boolean NOT NULL DEFAULT false,
    description  text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, path)
);

CREATE TABLE grants (
    subject_id  bigint NOT NULL REFERENCES principals(id),
    prefix      text NOT NULL CHECK (prefix = '' OR prefix LIKE '%/'),
    level       smallint NOT NULL CHECK (level BETWEEN 1 AND 3),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (subject_id, prefix)
);

CREATE FUNCTION cb_acl_root(t bigint, p text) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT coalesce((SELECT path FROM folders
                     WHERE tenant_id = t AND sealed AND starts_with(p, path)
                     ORDER BY length(path) DESC LIMIT 1), '')
$$;

-- 'simple' keeps the index language-neutral (Danish, English, ...).
CREATE FUNCTION cb_search_vector(path text, title text, body text) RETURNS tsvector LANGUAGE sql IMMUTABLE AS $$
    SELECT setweight(to_tsvector('simple', coalesce(title, '')), 'A')
        || setweight(to_tsvector('simple', translate(coalesce(path, ''), '/._-', '    ')), 'B')
        || setweight(to_tsvector('simple', coalesce(body, '')), 'C')
$$;

CREATE TABLE documents (
    id                bigserial PRIMARY KEY,
    tenant_id         bigint NOT NULL REFERENCES tenants(id),
    path              text NOT NULL,
    acl_root          text NOT NULL DEFAULT '',  -- nearest sealed folder, resynced on folder changes
    current_rev       integer NOT NULL,
    title             text NOT NULL DEFAULT '',
    search            tsvector NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    last_accessed_at  timestamptz NOT NULL DEFAULT now(),
    archived_at       timestamptz,
    purged_at         timestamptz,  -- tombstone: every version's content erased
    UNIQUE (tenant_id, path)
);
CREATE INDEX documents_path_prefix ON documents (tenant_id, path text_pattern_ops);
CREATE INDEX documents_search_live ON documents USING gin (search) WHERE archived_at IS NULL AND purged_at IS NULL;
CREATE INDEX documents_search_all ON documents USING gin (search) WHERE purged_at IS NULL;
CREATE INDEX documents_idle ON documents (tenant_id, last_accessed_at) WHERE archived_at IS NULL AND purged_at IS NULL;

-- Every edit is an implicit supersede: a new row, the old one gets valid_to.
CREATE TABLE versions (
    doc_id              bigint NOT NULL REFERENCES documents(id),
    rev                 integer NOT NULL,
    content             text NOT NULL,
    content_sha256      text NOT NULL,
    author_id           bigint REFERENCES principals(id),
    token_id            bigint REFERENCES tokens(id),
    approved_by         bigint REFERENCES principals(id),
    reason              text NOT NULL DEFAULT '',
    valid_from          timestamptz NOT NULL,
    valid_to            timestamptz,
    edited_in_place_at  timestamptz,
    edited_by           bigint REFERENCES principals(id),
    PRIMARY KEY (doc_id, rev)
);
CREATE INDEX versions_as_of ON versions (doc_id, valid_from DESC);

CREATE TABLE proposals (
    id             bigserial PRIMARY KEY,
    tenant_id      bigint NOT NULL REFERENCES tenants(id),
    path           text NOT NULL,
    base_rev       integer NOT NULL,  -- 0 = proposes a new document
    content        text NOT NULL,
    reason         text NOT NULL DEFAULT '',
    proposer_id    bigint NOT NULL REFERENCES principals(id),
    token_id       bigint REFERENCES tokens(id),
    status         text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'accepted', 'rejected', 'withdrawn')),
    decided_by     bigint REFERENCES principals(id),
    decided_at     timestamptz,
    decision_note  text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX proposals_open ON proposals (tenant_id, created_at) WHERE status = 'open';

-- Every call is logged: reads, searches, writes, admin actions. Nothing in
-- the product reads it back; it is kept for investigations and pruned by
-- the tenant's retention settings.
CREATE TABLE audit (
    id            bigserial PRIMARY KEY,
    tenant_id     bigint NOT NULL REFERENCES tenants(id),
    at            timestamptz NOT NULL DEFAULT now(),
    principal_id  bigint REFERENCES principals(id),
    token_id      bigint REFERENCES tokens(id),
    action        text NOT NULL,
    path          text NOT NULL DEFAULT '',
    detail        jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_at ON audit (tenant_id, id);
