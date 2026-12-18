-- 0004_ui.sql: web admin UI sessions.

CREATE TABLE IF NOT EXISTS web_sessions (
  id_hash bytea PRIMARY KEY,              -- sha256 of the random cookie value
  tenant_id bigint NOT NULL,
  principal_id bigint NOT NULL REFERENCES principals(id),
  source text NOT NULL,                   -- 'token' (ui login) or 'oidc'
  csrf text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS web_sessions_expires ON web_sessions(expires_at);
