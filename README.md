# company-brain

Self-hosted company memory for assistants. One static binary, PostgreSQL, and an MCP endpoint. Permissioned folders, full history, and hybrid multilingual search.

| | |
|---|---|
| License | [Apache-2.0](LICENSE) |
| Go | 1.25+ |
| Database | PostgreSQL 15+ (17 recommended), pgvector |
| MCP | `POST /mcp` |
| Health | `GET /healthz` |
| Admin | `/admin/` |

## What it is

A company brain that any MCP client can use: Claude, Cursor, Codex, or your own agent.

- **Permissioned folders.** Grants are `read`, `propose` or `write`, inherited down the tree until a folder is sealed. A token's cap can only lower access. Documents you cannot read never appear in search.
- **Personal vaults.** Every user has `personal/<name>/`, visible only to them and admins.
- **History, not deletion.** Every write is a new revision. Read the current text, an older revision, or the document as it was at a point in time. A GDPR purge erases every revision and leaves a tombstone.
- **Proposals.** Propose access files a change for someone with write access to accept or reject.
- **Hybrid search.** Keyword search across languages, plus optional semantic search. Permissions apply to both.
- **Code mode.** One short read-only program can search and read many documents, then return only the answer.
- **The Dreamer.** A nightly pass merges duplicates, splits shared text, promotes useful personal notes, and writes a report. It never touches skills.
- **Admin UI.** Users, groups, grants, tokens, proposals, settings and the audit log, in server-rendered pages.

Setup, deploy, tools and operations are in [docs/setup.md](docs/setup.md). Agents start at [AGENTS.md](AGENTS.md).

## Quick start

```sh
git clone https://github.com/lucasfth/company-brain && cd company-brain
export POSTGRES_PASSWORD=$(openssl rand -hex 24)
docker compose up -d --build
docker compose run --rm brain bootstrap -tenant acme -name "Acme ApS" -admin alice
```

Point the client at `http://localhost:8080/mcp` with the token as a bearer header. Use TLS outside localhost. Docker, Helm, bare metal and Azure are in [docs/setup.md](docs/setup.md#deploy).

## Skills

Skills are ordinary documents, not a new tool or a new login. A shared skill is `skills/<name>.md`. A personal skill is `personal/<name>/skills/<name>.md`, and only that person can see it.

Call `whoami` to learn your own folder. Find a skill with `search` or `list` (`folder`, not a prefix) and `read` it before following or editing it. Edit with `write` and the `expected_rev` you just read. A new skill is `write` with `expected_rev` 0. When someone says save this as a skill, write `skills/<name>.md` if it is shared, or `personal/<you>/skills/<name>.md` if it is yours. Do not put secrets or personal data in `skills/`. The Dreamer never merges, splits or promotes a skill.

```text
admin_grant  subject=employees folder=skills/ level=write
write        path=skills/release.md expected_rev=0 content="---\ntitle: Release\ndescription: Use when shipping. Check the gate, then tag.\nupdated: 2026-12-27\n---\n\n# Release\n"
```

## Layout

| Path | What |
|---|---|
| `cmd/company-brain` | Binary |
| `internal/acl` | Permission model |
| `internal/store` | PostgreSQL |
| `internal/server` | MCP tools and admin UI |
| `internal/embed`, `internal/llm` | Embedding and chat clients |
| `internal/codemode` | Sandbox for `read_code` |
| `deploy/` | Compose, Helm, systemd, Azure |

## License

[Apache-2.0](LICENSE)
