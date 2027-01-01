-- Keep private drafts out of the ordinary proposal table and its legacy paths.
-- Old raw proposals cannot be made safe retroactively; retain them, but close them.
UPDATE proposals SET status='withdrawn', decided_at=now(), decision_note='legacy Dreamer promotion retired'
WHERE status='open' AND reason LIKE 'dreamer: promoted from %'
  AND EXISTS (SELECT 1 FROM principals WHERE id=proposer_id AND is_system);

CREATE TABLE promotion_reviews (
    id bigint PRIMARY KEY DEFAULT nextval('proposals_id_seq'),
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    source_id bigint NOT NULL REFERENCES documents(id),
    source_path text NOT NULL,
    source_rev integer NOT NULL,
    owner_id bigint NOT NULL REFERENCES principals(id),
    proposer_id bigint NOT NULL REFERENCES principals(id),
    destination text NOT NULL,
    draft text NOT NULL,
    state text NOT NULL DEFAULT 'private' CHECK (state IN ('private','released','accepted','rejected','withdrawn')),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (state NOT IN ('private','released') OR draft <> ''),
    UNIQUE (source_id, source_rev)
);
CREATE INDEX promotion_reviews_pending ON promotion_reviews (tenant_id, state, created_at)
WHERE state IN ('private','released');
