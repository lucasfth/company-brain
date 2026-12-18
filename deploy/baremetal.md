# Bare-metal deployment

Run company-brain on a single Linux host: one binary, PostgreSQL, and systemd.
All configuration comes from environment variables in `/etc/company-brain/env`.

## 1. Install the binary

Build on the host (or copy a matching build over):

```sh
go build -trimpath -o /usr/local/bin/company-brain ./cmd/company-brain
```

## 2. Create the user and directories

The service runs as a dedicated, unprivileged system user:

```sh
useradd --system --no-create-home --shell /usr/sbin/nologin companybrain
install -d -o companybrain -g companybrain /var/lib/company-brain
```

`/var/lib/company-brain` is the only writable path the service gets
(uploads, dream reports, backups).

## 3. Configure the environment

Create `/etc/company-brain/env`, `chmod 0600`, and `chown root:companybrain`.
Systemd reads it directly — plain `KEY=VALUE` lines, no `export`, no quoting.
This is every variable the binary reads today — checked against
`cmd/company-brain/main.go` and all of `internal/`. There are no OIDC, S3
backup, or admin-token variables: other deployment docs (e.g. the Helm chart)
emit `OIDC_*`/`BACKUP_S3_*` keys the binary never reads, so this list is the
complete set:

```sh
# Required: PostgreSQL connection string
DATABASE_URL=postgres://companybrain:SECRET@localhost/companybrain

# Chat/LLM endpoint (OpenAI-compatible). Leave LLM_URL empty to disable
# LLM-backed features (Dreamer promotion, etc.).
LLM_URL=
LLM_MODEL=
LLM_API_KEY=
# Optional "Name: value" auth header, for providers that need one
# (e.g. "api-key: SECRET") instead of a Bearer token.
LLM_HEADER=

# Second LLM tried when the first fails (or is unset). Same variable
# names with the LLM_FALLBACK_ prefix.
LLM_FALLBACK_URL=
LLM_FALLBACK_MODEL=
LLM_FALLBACK_API_KEY=
LLM_FALLBACK_HEADER=

# Embeddings endpoint. If EMBED_URL is unset, semantic search stays off.
EMBED_URL=
EMBED_MODEL=
# Vector size the database column expects, e.g. 1536.
EMBED_DIM=
# Optional: ask the provider to pad/truncate to this many dimensions.
EMBED_SEND_DIMENSIONS=
EMBED_API_KEY=
# Optional "Name: value" auth header for the embeddings provider.
EMBED_HEADER=
# Optional prefixes prepended to text before embedding (match your
# provider's expected input format).
EMBED_QUERY_PREFIX=
EMBED_DOC_PREFIX=
```

## 4. Install the systemd unit

```sh
install -m 0644 deploy/systemd/company-brain.service /etc/systemd/system/company-brain.service
systemctl daemon-reload
systemctl enable --now company-brain
```

The unit runs as `companybrain`, restarts on failure after 5s, and restricts
the process: `ProtectSystem=strict`, `ProtectHome=true`, no capabilities,
`@system-service` syscall filter, and only `/var/lib/company-brain` writable.

## 5. Health check

The server listens on `:8080` by default (override with
`/usr/local/bin/company-brain serve -addr :9090` via an
`ExecStart=` drop-in if you need another port) and answers:

```sh
curl -fsS http://localhost:8080/healthz
# ok
```

`/healthz` pings the database, so a non-200 means the server or PostgreSQL
is down — check `journalctl -u company-brain` first.

## 6. Backups

The binary does not back up your data. Use cron and `pg_dump`:

```sh
# /etc/cron.daily/company-brain-backup
#!/bin/sh
set -eu
set -a; . /etc/company-brain/env; set +a
install -d -m 0700 /var/lib/company-brain/backups
pg_dump --format=custom --file="/var/lib/company-brain/backups/company-brain-$(date +%F).dump" "$DATABASE_URL"
find /var/lib/company-brain/backups -name 'company-brain-*.dump' -mtime +14 -delete
```

Test a restore before you trust it:

```sh
pg_restore --clean --if_exists --dbname=company-brain-test /var/lib/company-brain/backups/company-brain-YYYY-MM-DD.dump
```
