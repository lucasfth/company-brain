-- The Dreamer: a nightly, fully automatic pass that merges duplicate notes,
-- splits shared parts out, promotes company knowledge from personal vaults
-- and writes a report. It acts as a system principal that has no tokens.
ALTER TABLE principals ADD COLUMN is_system boolean NOT NULL DEFAULT false;

-- Paragraph fingerprints of each document's current revision. A 64-bit hash
-- per normalised paragraph; content itself is never copied here.
CREATE TABLE dream_docs (
    doc_id      bigint PRIMARY KEY REFERENCES documents(id),
    tenant_id   bigint NOT NULL REFERENCES tenants(id),
    rev         integer NOT NULL,
    sha         text NOT NULL,
    blocks      integer NOT NULL,
    dirty       boolean NOT NULL DEFAULT true,  -- not yet compared with the rest
    indexed_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX dream_docs_dirty ON dream_docs (tenant_id) WHERE dirty;

CREATE TABLE dream_blocks (
    tenant_id  bigint NOT NULL,
    h          bigint NOT NULL,
    doc_id     bigint NOT NULL REFERENCES documents(id),
    len        integer NOT NULL,
    PRIMARY KEY (doc_id, h)
);
CREATE INDEX dream_blocks_h ON dream_blocks (tenant_id, h);

-- One verdict per personal revision, so a note is judged once.
CREATE TABLE dream_judgements (
    doc_id     bigint NOT NULL REFERENCES documents(id),
    rev        integer NOT NULL,
    promote    boolean NOT NULL,
    target     text NOT NULL DEFAULT '',
    judged_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (doc_id, rev)
);

CREATE TABLE dream_runs (
    id           bigserial PRIMARY KEY,
    tenant_id    bigint NOT NULL REFERENCES tenants(id),
    day          date NOT NULL,
    audit_mark   bigint NOT NULL DEFAULT 0,  -- last audit id covered by the report
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    report       jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX dream_runs_day ON dream_runs (tenant_id, day);
