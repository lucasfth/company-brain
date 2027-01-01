<h1 align="center">Company Brain</h1>

<p align="center">
  <a href="https://glama.ai/mcp/servers/lucasfth/company-brain"><img src="https://glama.ai/mcp/servers/lucasfth/company-brain/badges/score.svg" alt="Glama"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
  <a href="https://github.com/lucasfth/company-brain/actions/workflows/ci.yml"><img src="https://github.com/lucasfth/company-brain/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://mcprush.com/to/company-brain-mcp?ref=badge"><img src="https://mcprush.com/badge/company-brain-mcp/score.svg" alt="Company Brain MCP on mcprush"></a>
  <a href="https://getaiatlas.com/projects/lucasfth/company-brain"><img src="https://img.shields.io/badge/AI--Atlas-Project-6759c7" alt="Company Brain on AI-Atlas"></a>
</p>

<p align="center">A self-hosted, MCP-native memory for a whole company.</p>

<p align="center">
  <a href="#overview">Overview</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#skills">Skills</a> ·
  <a href="docs/setup.md">Setup</a> ·
  <a href="https://lucasfth.github.io/company-brain/">Demo</a> ·
  <a href="AGENTS.md">Agents</a>
</p>

<p align="center">
  <a href="https://lucasfth.github.io/company-brain/"><img src="docs/demo.gif" width="900" alt="The web UI's graph view in 2D and 3D, with reads and writes pulsing through folders"></a><br>
  <sub>The web UI with made-up data. <a href="https://lucasfth.github.io/company-brain/">Try the demo</a>.</sub>
</p>

## Overview

Every employee's assistant (Claude, ChatGPT, Cursor, Hermes, anything that speaks MCP) reads and writes the same knowledge base. Folder permissions control what each person sees, and every edit is kept. One static binary plus PostgreSQL. It runs on Docker, Kubernetes, bare metal or Azure.

| | |
|---|---|
| Go | 1.27+ |
| Database | PostgreSQL 15+ (17 recommended), pgvector |
| MCP | `POST /mcp` |
| Health | `GET /healthz` |
| Admin | `/admin/` |

- **One shared vault, one personal vault per person.** `company/…` is shared, `personal/<you>/…` is yours. Admins can read and edit everything.
- **Folder permissions with inheritance.** Grant `read`, `propose` or `write` on a folder, and subfolders inherit it. A sealed folder breaks inheritance.
- **Nothing is overwritten.** A write supersedes the previous revision. You can read a document as it was at any point in time.
- **Proposals instead of edit wars.** Someone with `propose` access who writes a document files a proposal. Anyone with `write` there can accept it.
- **Hybrid, multilingual search.** Keyword and semantic results are fused, so "vacation days" finds a Danish document titled *Ferieregler*.
- **Audited, and purgeable.** Every read, search, write, denial and admin action is logged. An admin can permanently erase a document; a tombstone records that it existed and why.
- **Skills are documents.** Shared at `skills/<name>.md`, personal at `personal/<you>/skills/<name>.md`. The Dreamer never merges, splits or promotes one.

Deploy, tools, search, the Dreamer, connectors, backups and OIDC are in the [setup guide](docs/setup.md). Agents start at [AGENTS.md](AGENTS.md).

Company Brain uses interchangeable models for embeddings and Dreamer judgments. It enforces permissions, retains revisions and manages proposal review independently of the model.

[How search and Dreamer work](docs/architecture.md) walks through permission-aware retrieval and how a personal note becomes a reviewable proposal.

The [Dreamer promotion eval](docs/dreamer-eval.md) measures false proposals, missed proposals and wrong-folder choices in the default proposal-only mode. The [retrieval eval](docs/retrieval-eval.md) compares keyword, vector-only and hybrid search and checks that restricted results stay hidden. Both use synthetic notes and a disposable database.

## Quick start

```sh
git clone https://github.com/lucasfth/company-brain && cd company-brain
export POSTGRES_PASSWORD=$(openssl rand -hex 24)
docker compose up -d --build
docker compose run --rm brain bootstrap -tenant acme -name "Acme ApS" -admin alice
```

Point the client at `http://localhost:8080/mcp` with the token as a bearer header. Use TLS outside localhost. Docker, Helm, bare metal and Azure are in [Deploy](docs/setup.md#deploy).

## Web UI

Employees read and edit the brain in a browser at `http://localhost:8080/app/`, signed in with OIDC (Pocket ID, Entra ID or Google). Browse, search, history, diff, restore, proposals and a 2D/3D link graph, all bound by the same folder permissions as the MCP tools. A static demo with made-up data, no server needed: <https://lucasfth.github.io/company-brain/>. Setup and the API contract are in [Setup](docs/setup.md#web-ui) and [docs/web-api.md](docs/web-api.md).

## Skills

Skills are ordinary documents, not a new tool or a new login. Call `whoami` to learn your own folder. Find a skill with `search` or `list` (`folder`, not a prefix) and `read` it before following or editing it. Edit with `write` and the `expected_rev` you just read. A new skill is `write` with `expected_rev` 0. When someone says save this as a skill, write `skills/<name>.md` if it is shared, or `personal/<you>/skills/<name>.md` if it is yours. Do not put secrets or personal data in `skills/`.

```text
admin_grant  subject=employees folder=skills/ level=write
write        path=skills/release.md expected_rev=0 content="---\ntitle: Release\ndescription: Use when shipping. Check the gate, then tag.\nupdated: 2026-12-27\n---\n\n# Release\n"
```

## Documentation

| Guide | Use it for |
|---|---|
| [Setup](docs/setup.md) | Deploy, tools, permissions, search, the Dreamer, backups, OIDC, the web UI |
| [AGENTS.md](AGENTS.md) | How an agent should use the brain |
| [Contributing](CONTRIBUTING.md) | Local development and pull requests |
| [API access](docs/api-access.md) | HTTP access outside MCP |
| [Web API contract](docs/web-api.md) | The JSON contract behind the browser app |

## License

[Apache-2.0](LICENSE)
