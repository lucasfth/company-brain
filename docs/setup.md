# Setup

How to deploy company-brain, point an MCP client at it, and operate it. The short version is the [README](../README.md). Agents start with [AGENTS.md](../AGENTS.md).

## Deploy

company-brain is one static binary plus PostgreSQL, so it runs anywhere. Guides and
templates live in [`deploy/`](../deploy/):

- **Docker / Docker Compose** — build from the [Dockerfile](../Dockerfile) with
  [`compose.yaml`](../compose.yaml); see the [Quick start](#quick-start-docker) below.
- **Kubernetes** — Helm chart in [`deploy/helm/company-brain`](../deploy/helm/company-brain);
  details in the [Helm section](#deploy-on-kubernetes-helm) below.
- **Bare metal** — [guide](../deploy/baremetal.md) and a
  [systemd unit](../deploy/systemd/company-brain.service) running as a dedicated
  unprivileged user.
- **Azure** — [Bicep template](../deploy/azure/main.bicep) for Container Apps plus
  Azure Database for PostgreSQL flexible server; see the
  [guide](../deploy/azure/README.md).

## Quick start (Docker)

```sh
git clone https://github.com/lucasfth/company-brain && cd company-brain
export POSTGRES_PASSWORD=$(openssl rand -hex 24)
docker compose up -d --build

# Create your company and its first admin. The token is printed once.
docker compose run --rm brain bootstrap -tenant acme -name "Acme ApS" -admin alice
```

Point your MCP client at `http://localhost:8080/mcp` and send the token as a bearer header:

```json
{
  "mcpServers": {
    "company-brain": {
      "url": "http://localhost:8080/mcp",
      "headers": { "Authorization": "Bearer cb_…" }
    }
  }
}
```

Use TLS (a reverse proxy or your platform's ingress) for anything outside localhost.

## Deploy on Kubernetes (Helm)

A Helm chart lives in [`deploy/helm/company-brain`](../deploy/helm/company-brain).

```sh
helm install company-brain deploy/helm/company-brain \
  --namespace company-brain --create-namespace \
  --set database.url='postgres://cb:***@pg-east.internal:5432/cb?sslmode=require' \
  --set secret.llm.apiKey=sk-... \
  --set secret.embeddings.apiKey=sk-...
```

PostgreSQL is external by default: the chart does not ship a database. Set either
`database.url` or `database.existingSecret` before installing; `helm install`
prints the chart's NOTES.txt, which is the first place to look if a release
misbehaves. Point `database.url` at any reachable PostgreSQL 15+ with the
pgvector extension — a
[CloudNativePG](https://cloudnative-pg.io/) cluster in your mesh, or a managed
service (RDS, Azure Database for PostgreSQL, Cloud SQL) with pgvector available.
The image `pgvector/pgvector` is what the Docker quick start uses; any pgvector
build works.

Credentials can also come from an existing Secret instead of chart values:

```sh
kubectl -n company-brain create secret generic company-brain-secrets \
  --from-literal=DATABASE_URL='postgres://…' \
  --from-literal=LLM_API_KEY=sk-... \
  --from-literal=EMBED_API_KEY=sk-...
helm install company-brain deploy/helm/company-brain \
  --set database.existingSecret=company-brain-secrets
```

The chart renders a non-root, read-only-rootfs Deployment with all capabilities
dropped, a RuntimeDefault seccomp profile, liveness and readiness probes on
`/healthz`, and optional NetworkPolicy, PodDisruptionBudget and HorizontalPod
Autoscaler. Several replicas are safe: the Dreamer takes a per-company
advisory lock, so each company's nightly run happens on one replica at a
time; other replicas serve requests.

## Setting up a company

Ask your assistant using the admin token, or call the tools directly:

```text
admin_create_principal  kind=group name=employees
admin_create_principal  kind=user  name=bob
admin_add_member        group=employees member=bob
admin_grant             subject=employees folder=company/ level=propose
admin_folder            folder=company/hr/ sealed=true description="HR only"
admin_grant             subject=hr folder=company/hr/ level=write
admin_create_token      user=bob label=claude-desktop max_level=write
```

Bob can now read everything under `company/` except `company/hr/`. His edits there become
proposals. He has full control of `personal/bob/`.

### Skills

Skills are ordinary documents, not a new tool or a new login. A shared skill is
`skills/<name>.md`; grant `read` or `write` on `skills/` the same way as any other folder.
A personal skill is `personal/<name>/skills/<name>.md` and only that person can see it.
Start a skill with frontmatter: `title`, `description` and `updated`. `description` is one
line, `Use when <trigger>. <behavior>.` Call `whoami` to learn your own folder. Find a skill
with `search` or `list` (`folder`, not a prefix) and `read` it before following or editing it.
Edit with `write` and the `expected_rev` you just read. A new skill is `write` with
`expected_rev` 0. When someone says save this as a skill, write `skills/<name>.md` if it is
shared, or `personal/<you>/skills/<name>.md` if it is yours. Do not put secrets or personal data
in `skills/`. The Dreamer never merges, splits or promotes a skill.

```text
admin_grant  subject=employees folder=skills/ level=write
write        path=skills/release.md expected_rev=0 content="---\ntitle: Release\ndescription: Use when shipping. Check the gate, then tag.\nupdated: 2026-12-27\n---\n\n# Release\n"
```

### How access is decided

1. Admins can do everything.
2. You always have `write` on your own `personal/<name>/`.
3. Otherwise, take the most specific grant on the path's folders that applies to you or one
   of your groups. Stop at the nearest **sealed** folder: grants above it do not count.
4. The token's `max_level` caps the result. A `read` token stays read-only, even for an admin.

No grant means no access. Documents you cannot read never appear in search or listings, and
the server doesn't confirm they exist.

## Tools

| Tool | Who | What |
|---|---|---|
| `whoami` | all | Token owner, admin flag, token cap |
| `search` | all | `mode`: `hybrid` (default), `keyword` (`"phrases"`, `OR`, `-exclude`) or `semantic`; filter by folder, `include_archived` |
| `list` | all | Documents in a folder, newest first |
| `read` | all | Current revision, a given `rev`, or `as_of` a timestamp |
| `history` | all | Every revision with author, approver and reason |
| `read_code` | all | Run a short read-only JavaScript program that combines many `search`/`read`/`list`/`history` calls and returns only what is needed (see below) |
| `write` | all | Create or supersede; `expected_rev` prevents lost updates; becomes a proposal with `propose` access |
| `proposals` | all | Open proposals you can decide, plus your own |
| `decide_proposal` | write / author | Accept or reject; authors can withdraw |
| `admin_create_principal` | admin | Create a user or group |
| `admin_add_member` | admin | Add a user to a group |
| `admin_grant` | admin | Set `none`/`read`/`propose`/`write` on a folder |
| `admin_folder` | admin | Create a folder, seal it, describe it |
| `admin_create_token` | admin | Issue a token (default 90 days) |
| `admin_setting` | admin | `archive_after_days`, `audit_retention_days`, `audit_retention_bytes`, `token_default_days`, `dream_enabled`, `dream_hour`, `dream_promote`, `connector_affine_hours` |
| `admin_purge` | admin | Erase all revisions of a document (GDPR), with a tombstone |
| `admin_company_prompt` | admin | Describe the company, so the Dreamer knows what is worth sharing |
| `admin_dream_now` | admin | Run the Dreamer now instead of waiting for the night |
| `admin_sync` | admin | Run a connector now (`connector=affine`) and report what it synced |

### Code mode

`read_code` lets an agent do in one call what would otherwise take a dozen round trips, and
keeps the bulk out of its context window:

```js
const hits = await call("search", {query: "pricing policy", limit: 5});
const docs = await Promise.all(hits.map(h => call("read", {path: h.path, max_chars: 400})));
return docs.map(d => ({path: d.path, rev: d.rev, start: d.content}));
```

The program runs in an embedded JavaScript engine ([goja](https://github.com/dop251/goja),
pure Go) with no network, files, timers or environment. Its only way out is `call()`, which
goes through the same permission checks as the normal tools and is read-only. Each run is
limited to 5 seconds, 50 calls, a 200 kB result and a bounded amount of memory, at most four
run at once, and every run is audited.

## Operating it

```text
company-brain serve [-addr :8080]   # MCP at /mcp, health at /healthz, admin UI at /admin/; runs maintenance hourly
company-brain migrate               # apply schema migrations (serve does this too)
company-brain bootstrap -tenant … -admin …
company-brain maintain              # one maintenance pass: archive idle docs, prune the audit log
company-brain embed                 # embed every document still missing vectors, then exit
company-brain dream                 # run the Dreamer for every company now, print the reports
company-brain import -tenant … -src <dir> -prefix company/notes/   # import markdown files
company-brain sync -connector affine -tenant …  # run an AFFiNE sync now
```

`DATABASE_URL` is the only required setting. Needs PostgreSQL 15+ (17 recommended);
the `pgvector/pgvector` image is used so hybrid search works without a database change.

### Semantic search

Off by default. To turn it on, point the server at any OpenAI-compatible `/embeddings` endpoint:

| Variable | Example | |
|---|---|---|
| `EMBED_URL` | `http://ollama:11434/v1` | Base URL; `/embeddings` is appended |
| `EMBED_MODEL` | `bge-m3` | Model name |
| `EMBED_DIM` | `1024` | Vector size the model returns |
| `EMBED_API_KEY` | | Sent as `Authorization: Bearer *** |
| `EMBED_HEADER` | `api-key: ***` | Any other auth header (Azure OpenAI) |
| `EMBED_SEND_DIMENSIONS` | `1024` | Ask the model to shorten its output (OpenAI `text-embedding-3-*`) |
| `EMBED_QUERY_PREFIX` / `EMBED_DOC_PREFIX` | `query: ` / `passage: ` | For models that expect them (e5) |

For Danish + English, `bge-m3` (local, 1024 dims) or OpenAI `text-embedding-3-small`
(1536) both work well; `paraphrase-multilingual-MiniLM-L12-v2` (384) is a small CPU option.

The server embeds new and changed documents in the background, a few seconds after they
are written. Long documents are split into overlapping chunks. Only the current revision is
embedded, a GDPR purge erases its vectors, and search applies the same permissions to
vectors as to text. If the embedding service is down, `hybrid` falls back to keyword search.
Switching to a model with a different `EMBED_DIM` re-embeds everything; run
`company-brain embed` to do it in one go.

### The Dreamer

Every night (at `dream_hour`, UTC, default 02) each company gets one automatic pass. Merges and
splits create revisions rather than deleting the earlier text. Sharing a personal draft requires
two reviews.

- **Merge.** A note whose every paragraph also appears in a note next to it is superseded by a
  short stub that links to the fuller note.
- **Split.** Two notes that share several long paragraphs get the shared part moved into one new
  `shared-….md` note that both link to.
- **Promote.** Dreamer asks the model for a standalone draft without private context, not a
  copy of the note. In **Proposals → Shared drafts**, the source owner sees the exact draft
  and destination and may release or withdraw it. Only after release can a different user
  with destination write access review and publish that exact draft. Review never grants
  access to the original. The store rejects stale source revisions and existing destinations;
  drafts and destinations are not editable in place. Model sanitization is best effort, so the
  owner should withdraw anything unsuitable. Review is through a signed-in web session, not
  an MCP token. Set `dream_promote=0` to turn promotion off; both `1` (default) and legacy `2`
  require these reviews. Notes are judged once per revision after an hour; skills and notes
  with recognizable credentials are excluded.
- **Report.** A dense daily summary of what changed and why, plus activity counts and open
  proposals, written to `dreams/<date>.md`. That folder is sealed, so only admins see it.

Merges and splits only touch notes in the same folder. Access is granted per folder, so two
notes in one folder are readable by exactly the same people, and moving text between them can
never widen who sees it. Look-alikes in different folders are listed in the report instead.

Changes are made by a built-in `cb-dreamer` account that cannot be given tokens. Every
change is in the audit log and in each document's history. The first pass over 500,000
documents took about 2 minutes on an M-series Mac; after that, only changed notes are compared
(about 4 s with 1% changed). At most 1,000 changes are made per night, and the rest continue
the next night. Running several replicas is safe, because a database lock ensures only one runs.

Promotion needs a chat model at any OpenAI-compatible `/chat/completions` endpoint. Tell it
about your company with `admin_company_prompt`; the folder descriptions you set with
`admin_folder` help it pick a destination.

Put `<!-- dreamer: private -->` anywhere in a note to keep that revision out of
the promotion model and the proposal queue. It is not a folder permission or a
control for other Dreamer operations, and does not retract existing proposals.
Dreamer also skips notes with recognizable verdict overrides and notes over
8,000 Unicode code points rather than judging a prefix. Migration 0007 withdraws pending
legacy raw-copy proposals without deleting their history. To reconsider one, save a new
source revision. Already-published copies are not retracted. Stop old Dreamer instances
before migrating; an old binary still implements the old direct-write behavior. These checks
do not detect all private content or embedded instructions. The owner should check the exact
draft and destination before release. The destination reviewer should check the released draft
before publication.

| Variable | Example | |
|---|---|---|
| `LLM_URL` | `http://ollama:11434/v1` | Base URL; `/chat/completions` is appended |
| `LLM_MODEL` | `qwen3:14b` | Model name |
| `LLM_API_KEY` / `LLM_HEADER` | | Auth, as for embeddings |
| `LLM_FALLBACK_URL`, `LLM_FALLBACK_MODEL`, … | | A second endpoint to use when the first fails |

Without `LLM_URL`, the Dreamer still merges, splits and reports.

### Connectors

Connectors bring documents from another system into the brain. Every sync writes through
the normal write path under a dedicated system account (for AFFiNE, `affine`), so history,
audit and permissions all apply. Nothing is ever deleted: a document removed at the source
is left in place and listed in the sync report.

Run one now from the CLI or with the `admin_sync` tool:

```sh
company-brain sync -connector affine -tenant acme
```

Or import a directory of markdown files once:

```sh
company-brain import -tenant acme -src ./notes -prefix company/notes/
```

Set `connector_affine_hours` (0 = off, up to 168) with `admin_setting` to have the server
run the AFFiNE sync on a schedule; the server checks every ten minutes and syncs each
tenant whose window has passed. Concurrent replicas claim the slot, so only one runs.
Re-running a sync is idempotent: unchanged documents are skipped.

The `AFFINE_*` variables belong to the deployment, not to a tenant: enable the schedule
for exactly one tenant per deployment, the one whose workspace those credentials reach.

| Variable | Example | |
|---|---|---|
| `AFFINE_URL` | `https://affine.example.com` | Base URL of the self-hosted AFFiNE server |
| `AFFINE_TOKEN` | | Bearer access token |
| `AFFINE_WORKSPACE_ID` | | Workspace to sync |
| `AFFINE_PREFIX` | `company/affine/` | Target folder prefix (default shown) |

The AFFiNE GraphQL API exposes no document content field, so synced notes carry the
title and summary only, each marked as an incomplete export. Workspace members are mapped
to users by email; an AFFiNE admin never becomes a Company Brain admin automatically.

**Kubernetes / Azure:** run the image as a stateless Deployment or Container App with any
number of replicas behind your ingress, pointed at managed PostgreSQL. Replicas share
nothing but the database. Tokens are stored only as SHA-256 hashes.

### Backups

Two independent layers, both optional.

**Encrypted application backups.** `company-brain backup -dir <dir>` exports every
company — all documents, every revision, and the full history log — into a directory of
[age](https://github.com/FiloSottile/age)-encrypted files. Each blob is named by
`HMAC(name-key, path)`, so no document path leaks; an encrypted manifest maps blob names
back to paths. The directory is a git repository: every run commits, and with
`BACKUP_GIT_REMOTE` set it pushes, giving versioned, off-site history and rollback. The
nightly loop runs this per company automatically — settings `backup_enabled` (default
off) and `backup_hour` (UTC, default 3) — once a day, skipping unchanged data via a
content hash.

```sh
export BACKUP_NAME_KEY=***         # derives the per-tenant blob-naming key
export BACKUP_AGE_RECIPIENTS=***    # age recipient(s) to encrypt to (comma-separated)
export BACKUP_GIT_DIR=/var/backups/company-brain
export BACKUP_GIT_REMOTE=https://github.com/acme/company-brain-backups.git   # optional
export BACKUP_GIT_TOKEN=***                        # for an HTTPS remote

company-brain backup -dir "$BACKUP_GIT_DIR"                       # run a backup now
company-brain restore -tenant acme -from "$BACKUP_GIT_DIR" \
    -identity key.txt -dry-run                                    # preview a restore
```

**Rollback.** `company-brain restore -tenant <slug> -from <dir> -identity <age-key>`
recreates an **empty** company from a backup — its documents and full revision history —
and refuses a tenant that already holds data. Add `-at <commit>` to check the backup
directory out to an earlier git revision first.

**Database backups.** All history also lives in PostgreSQL, so `pg_dump`, PITR, or your
cloud's snapshots remain the simplest recovery path; the encrypted backups above are for
portable, off-site, git-versioned copies.

### OIDC login

Federated login for the web surface and IdP-issued JWTs for MCP clients sit next to
the existing bearer tokens; `cb_*` tokens keep working unchanged and take precedence.
The feature is off until `OIDC_ISSUER` is set.

| Variable | Meaning |
|---|---|
| `OIDC_ISSUER` | Discovery URL of the identity provider. Turns the feature on. |
| `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | Confidential client credentials. |
| `OIDC_REDIRECT_URL` | Must equal the callback registered at the IdP: `<public URL>/auth/callback`. |
| `OIDC_ALLOWED_DOMAINS` | Comma-separated email domains allowed to log in. |
| `OIDC_NO_EMAIL` | `reject` (default) or `allow`: what to do when the token carries no verified email. Only bites when `OIDC_ALLOWED_DOMAINS` is set; without a domain allow-list a subject-only link is always accepted. |
| `OIDC_ADMIN_GROUP` | IdP group that promotes the user to admin on login. Never demotes. |
| `OIDC_GROUPS_CLAIM` | Claim to read groups from. Default: the first of `groups`, `custom:groups` present in the token. |
| `OIDC_TENANT` | Tenant slug users land in. Empty means the only tenant (single-tenant deployments). |
| `OIDC_AUDIENCE` | Defaults to the client id. |
| `PUBLIC_URL` | Public base URL; when set, `/.well-known/oauth-protected-resource` advertises it. |

Login is `GET /auth/login` (optional `?return=/path`), the IdP redirect lands on
`GET /auth/callback`, and `POST /auth/logout` ends the web session. Flow state
travels in a signed cookie, so any replica sharing the client secret can continue
a flow; no session affinity needed.

**Entra ID:** app registration with a client secret, a web redirect URI of
`<public URL>/auth/callback`, and the default groups claim (`groups`). Set
`OIDC_ISSUER` to `https://login.microsoftonline.com/<tenant>/v2.0`.

**Google:** an OAuth client of type "Web application" with the same redirect URI.
Set `OIDC_ISSUER` to `https://accounts.google.com`. Google does not send a
`groups` claim; use `OIDC_ALLOWED_DOMAINS` instead of group-based admin.

**Pocket ID:** a confidential client with the same redirect URI. Pocket ID sends
groups under `custom:groups` and may omit the email claim entirely; set
`OIDC_GROUPS_CLAIM=custom:groups` and decide on `OIDC_NO_EMAIL` per deployment.
Point `OIDC_ISSUER` at the issuer base URL, e.g. `https://id.example.com`;
go-oidc derives the Discovery document from it by appending
`/.well-known/openid-configuration`, and the issuer claim in tokens must match
the base URL.

MCP clients may also present an IdP-issued access token (RS256, audience = client
id) on `/mcp`; it maps to the principal linked by issuer and subject. The server
answers 401 with a `resource_metadata` hint when `PUBLIC_URL` is set, per the
MCP authorization spec (2025-06-18).

## Performance

500,000 documents on one PostgreSQL 17 instance (Apple M-series laptop, default config),
p95 search latency, permissions enforced:

| Query | p95 |
|---|---|
| rare term (`tag4242`) | 0.8 ms |
| two rare terms | 0.8 ms |
| very common term (in most docs) | 16 ms |
| two common terms | 21 ms |
| phrase | 27 ms |

With semantic search on (500,000 documents with 384-dim vectors, HNSW index), hybrid
search p95 is 11–37 ms for both an admin and a restricted user, excluding the time your
embedding model takes to embed the query (typically 5–30 ms on a local GPU/CPU model).

Terms that match more than 2,000 readable documents are ranked over a bounded candidate set. That keeps latency flat, but such a broad keyword query may miss the single best match; in hybrid mode the semantic side covers that case.

Reproduce it with `CB_BENCH=1 CB_TEST_DATABASE_URL=… go test -run TestSearchLatency -v ./internal/store/` (add `CB_BENCH_VECTORS=1` for hybrid). `-run TestDreamScale` times the Dreamer at the same size.

## Development

```sh
go test ./...                                  # unit tests
CB_TEST_DATABASE_URL=postgres://…/scratch go test -p 1 ./...   # + integration tests (drops the schema!)
```

Layout: `internal/acl` (permission model, pure Go), `internal/store` (PostgreSQL),
`internal/embed` (embedding client), `internal/llm` (chat client for the Dreamer),
`internal/codemode` (sandbox for `read_code`), `internal/server` (MCP tools), `cmd/company-brain`.

## Admin UI

`company-brain serve` also runs a small admin web UI at `/admin/`. It is server-rendered Go
templates with no JavaScript and no extra dependencies; the only login is a bearer token.

### Login

1. Run `company-brain bootstrap` (or `admin_create_token` over MCP) to get an admin token,
   a `cb_…` string printed once.
2. Open `/admin/login` and paste the token. Only admin tokens with write access can open a
   session; the token itself is never stored, only its SHA-256.
3. The session lasts 12 hours. Every form post carries a double-submit CSRF cookie and a
   hidden token; a mismatch is rejected before any change is made. OIDC is not wired up
   yet; the token form is the only login.

Revoking a token kills MCP use immediately but does not end an open UI session: the
session outlives its login token for up to 12 hours, or until logout.

### Pages

- **Users** — create users and groups, add or remove members.
- **Folders** — create folders (optionally sealed), and grant a user or group
  read, propose or write on a folder.
- **Tokens** — issue a token for a user with a level cap and expiry; the raw token is
  shown once. Revoke a token to kill it immediately.
- **Proposals** — open proposals from propose-level users, with a diff against the
  current document. Accept or reject with a note; accepting writes a new version.
- **Settings** — retention, token defaults and Dreamer settings, plus the company
  prompt the Dreamer sees.
- **Audit** — the audit log, filterable by user and action.

Every page change writes an audit row. Read-only users and groups can still use the
MCP tools; the UI is for admins.

## Web UI

Employees read and edit the brain in a browser at `/app/`, a single-page app served
by the same binary. Sign-in is the OIDC session cookie (`GET /auth/login`); without
one the app shows a sign-in screen. The contract it speaks is fixed in
[docs/web-api.md](web-api.md).

What it does:

- **Browse** every page you can read, in a collapsible folder tree.
- **Search** across readable pages, with a folder filter.
- **Read history** per page, view any revision, diff it against the latest, and
  restore an older revision as a new one.
- **Edit** if you have write; **propose** if you only have propose. Someone with
  write accepts or rejects proposals from the page or the Proposals view. A
  revision conflict (409) keeps your text and offers to merge the latest in.
- **Graph** of folders and pages, 2D or 3D (3D needs WebGL2). Click a folder to
  open or close it; orange lines are links between pages.

Permissions are the server's: hidden pages are absent from the sidebar, search
and graph, never greyed out.

### Demo

A static demo with made-up data runs without a server:

```sh
cd web
npm ci
npm run build:demo   # writes web/dist-demo (relative base, in-memory mock)
npx vite preview --outDir dist-demo
```

Open the printed URL. The banner says it is a demo; the "View as" selector
switches between two sample users with different permissions, and a reload
resets everything. The demo build swaps the API module for an in-browser mock
of the contract; the real build (`npm run build`) never includes it.

Public demo: <https://lucasfth.github.io/company-brain/>.

### Building the SPA locally

```sh
cd web
npm ci
npm run build        # writes ../internal/webapi/dist, embedded by the Go binary
```

The output is not committed; `go build` and the Docker image build it (see the
Dockerfile node stage). Go 1.27+ and Node 22+ are needed to build from source.

## Roadmap

- [x] Hybrid search: multilingual embeddings in pgvector + reciprocal rank fusion
- [x] Code mode (`read_code`)
- [x] Dreamer: nightly merge, split, promotion of personal notes and a daily report
- [x] Encrypted, git-versioned nightly backups with rollback (`backup` / `restore`)
- [x] Admin web UI: users, groups, folder grants, tokens, settings
- [x] OAuth 2.1 / OIDC login (Entra ID, Google, Pocket ID) next to bearer tokens
- [x] Connectors: AFFiNE sync and Git/Markdown import
- [x] Deployment: Docker Compose, Helm chart, bare-metal systemd guide, Azure Bicep template

