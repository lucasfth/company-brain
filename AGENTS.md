# Agents

company-brain is the company memory you are connected to. It is an MCP server, not a folder of files in this repo. Read a skill before following it. Do not invent a tool that is not listed here.

Setup, deploy and the full tool list: [docs/setup.md](docs/setup.md). The short overview is the [README](README.md).

## First call

Call `whoami`. It returns your name, whether you are an admin, your token cap, and your personal folder (`personal/<name>/`).

## Skills

Skills are ordinary documents. There is no skills tool.

| Kind | Path | Who can see it |
|---|---|---|
| Shared | `skills/<name>.md` | Anyone with a grant on `skills/` |
| Yours | `personal/<you>/skills/<name>.md` | Only you (and admins) |

`<you>` comes from `whoami`. Do not guess it.

Frontmatter is `title`, `description` and `updated`. `description` is one line: `Use when <trigger>. <behavior>.`

- Find a skill with `search` or `list`. `list` takes `folder`, not a prefix. An empty folder lists everything you can see.
- `read` it before following or editing it.
- Edit with `write` and the `expected_rev` you just read.
- A new skill, including when someone says save this as a skill, is `write` with `expected_rev` 0.
- If you cannot write, `write` files a proposal. There is no `update` tool.
- Never put secrets or personal data in `skills/`.
- The Dreamer never merges, splits or promotes a skill.

## Access

No grant means no access, and the server does not confirm that a hidden document exists. Admins can do everything. You always have `write` on your own personal folder. Otherwise the nearest grant on the path applies, and a sealed folder blocks grants from above it. The token cap can only lower that. Pass `expected_rev` on every write so you do not overwrite someone else's change. Nothing is deleted: every write is a new revision.
