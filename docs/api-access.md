# API access: endpoints and bearer tokens

How to reach a company-brain server and how to add the tokens that authenticate
calls. This covers the OSS server (`company-brain serve`) and the Vera deployment.

## Endpoints

| Path | Auth | Purpose |
|---|---|---|
| `POST /mcp` | `Authorization: Bearer ***` | The MCP endpoint. All brain tools (`search`, `read`, `write`, `admin_*`, …) are called here over the Model Context Protocol (streamable HTTP). |
| `GET /healthz` | none | Liveness/readiness. Returns `ok` when the server and database are up. |
| `GET /app/` | session cookie | The employee web UI (SPA). See [Setup](setup.md#web-ui). |
| `/api/web/…` | session cookie | The JSON contract behind the web UI; see [web-api.md](web-api.md). Agent bearer tokens are not accepted here. |
| `GET /admin/` | session cookie | Admin web UI (overview, users, folders, tokens, proposals, settings, audit). |
| `GET /admin/login` | none | Admin UI login (paste a bearer token, or OIDC if configured). |
| `GET /auth/callback` | flow cookie | OIDC redirect callback (Entra ID / Google / Pocket ID), when OIDC is configured. |
| `GET /.well-known/oauth-protected-resource` | none | OAuth 2.0 protected-resource metadata, so MCP clients can discover the issuer. |

`/mcp` is the only programmatic endpoint; everything else is operational or human
UI. Unauthenticated `/mcp` returns `401`; `/admin/` without a session redirects
(`303`) to `/admin/login`.

## Bearer tokens

A token is an opaque string of the form `cb_…` (base64url, ~43 chars). It carries
a tenant, a principal (user), an admin flag, and a `max_level` cap. Every `/mcp`
call must send it:

```
Authorization: Bearer ***
```

### Adding a token

1. **Admin web UI** — sign in at `/admin/login`, open **Tokens**, create a token
   for a user with a label and a `max_level` (`read`, `propose`, or `write`).
   This is the everyday way; tokens are listed, capped, and revocable there.
2. **MCP admin tool** (any admin token):
   `admin_create_token user=<name> label=<label> max_level=<read|propose|write>`
   Returns the new `cb_…` token **once** — it is not retrievable afterwards.
3. **Bootstrap** — `company-brain bootstrap -tenant … -admin …` prints the first
   admin token once, at company creation.

Tokens default to 90 days (`token_default_days` setting). `max_level` caps what
the token can do even for an admin: a `read` token stays read-only. Access to
each folder is still decided by grants (see the README "How access is decided");
the token cap only lowers it.

### Where Vera's tokens live

Vera's credentials are in Bitwarden Secrets Manager, project **agents**
(`vault.bitwarden.eu`):

| bws key | What it is |
|---|---|
| `COMPANY_BRAIN_VERA_ADMIN_TOKEN` | The admin `cb_…` token (use as `Authorization: Bearer *** on `/mcp`. |
| `COMPANY_BRAIN_VERA_DATABASE_URL` | Postgres connection string for the Vera brain. |
| `COMPANY_BRAIN_VERA_DB_PASSWORD` | The `POSTGRES_PASSWORD` alone. |
| `COMPANY_BRAIN_VERA_BACKUP_KEY` | age **private** identity — only needed to *restore*; nightly backup encrypts to the public recipient. |

## Vera deployment access

- Server on Freyr, bound to loopback and the tailnet:
  - `http://127.0.0.1:18080/mcp` (from the Freyr host)
  - `http://100.123.59.91:18080/mcp` (from anywhere on the tailnet)
- Admin UI: `http://100.123.59.91:18080/admin/` (sign in with the admin token).
- Health: `http://100.123.59.91:18080/healthz`.

## Is token management in AFFiNE?

No. The **AFFiNE connector** (`admin_sync connector=affine`, or
`company-brain sync -connector affine`) is a *document source*: it pulls AFFiNE
docs into the brain on a schedule. It does not manage tokens. Bearer tokens are
managed in the **Admin UI** (`/admin/tokens`) or via `admin_create_token`, and
stored in bws for the deployments. AFFiNE and company-brain are separate concerns.