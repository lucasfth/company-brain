# Contributing to company-brain

Thanks for helping build company-brain — a self-hosted, MCP-native memory for a whole
company (one Go binary + PostgreSQL). Docs, examples, bug reports, fixes and features
are all welcome.

## Before you start

- Search existing [issues](https://github.com/lucasfth/company-brain/issues) and
  [Discussions](https://github.com/lucasfth/company-brain/discussions) first.
- Open an issue before any large change so we can agree on scope.
- Newcomer-friendly tasks are labelled **good first issue** and **documentation**.

## Local development

You need Go 1.27+ and Docker. The fastest path is the compose stack — it builds the
binary and runs PostgreSQL plus the server:

```sh
git clone https://github.com/lucasfth/company-brain && cd company-brain
export POSTGRES_PASSWORD=$(openssl rand -hex 24)
docker compose up -d --build
docker compose run --rm brain bootstrap -tenant acme -name "Acme ApS" -admin alice
```

The bootstrap command prints your first admin token once. Point an MCP client at
`http://localhost:8080/mcp` with that token as a bearer header (see the
[Quick start](README.md#quick-start) and the [setup guide](docs/setup.md)).

To run the server directly against a local PostgreSQL instead of compose:

```sh
go run ./cmd/company-brain   # reads DATABASE_URL and friends — see compose.yaml
```

## Tests

```sh
go test ./...
```

Unit tests run standalone; integration tests expect a reachable PostgreSQL via
`DATABASE_URL`. Please add or update tests alongside behaviour changes.

## Style

- `gofmt` / `go vet` clean; keep diffs small and focused.
- Match the surrounding code and the tone of the existing docs.
- Update the README/docs when you change user-facing behaviour.

## Pull requests

- Target `main`; describe the what and why, and link related issues.
- One concern per PR where practical.

## License

By contributing you agree that your contributions are licensed under the
[Apache-2.0](LICENSE) license.