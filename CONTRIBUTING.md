# Contributing to Tessera

Thanks for helping. Tessera is a database client, so a bug can cost someone their data. That shapes the rules below.

The full guide, including docs and screenshots, is at https://arunksoman.github.io/tessera/project/contributing/. [CLAUDE.md](CLAUDE.md) lists every command and the invariants that are easy to break.

## Before you start

- **Open an issue first** for anything bigger than a small fix, so we can agree on the approach before you write it. Check the [roadmap](https://github.com/arunksoman/tessera/issues/85) and [task.md](design-spec/task.md).
- **Security problems go to a private advisory**, never a public issue. See [SECURITY.md](SECURITY.md).
- **Scope:** PostgreSQL, MySQL, MariaDB, and SQLite in the CLI, TUI, and web app, plus official plugins in `plugins/`. Wails, Redis, and multi-user support are out for now.

## Setup

You need Go 1.26, Node.js 22 for the web app and docs, and Docker for the database tests.

```sh
make                          # web app, then tess
go test ./...                 # unit tests, no services needed
docker compose up -d --wait   # PostgreSQL 18, MySQL 8.4, MariaDB 11.4
go test -tags integration ./internal/tiles/... ./internal/cli/... ./internal/tui/...
```

## Rules for changes

- **Test first.** Write the failing test, then the fix. Behaviour every tile must have belongs in the conformance suite in `tile/tiletest`, not in one tile's tests.
- **Tick `design-spec/task.md`** when an item is fully done. Split a partly done item so each box stays true.
- **`tess` builds with `CGO_ENABLED=0`.** Only plugins in `plugins/` may use cgo.
- **New dependencies need a reason** in section 11 of [design.md](design-spec/design.md). `scripts/check-deps.sh` checks it. Prefer the standard library.
- **Front-end work needs light and dark themes**, following the system by default, with a remembered manual choice. Never add inline styles or `{@html}`.
- **Changes to `internal/lang/sqlish`** are safety-relevant: add test cases and run the fuzzer.
- **User-visible changes update the docs** in `docs/` in the same pull request.
- **Do not lower the Go `toolchain`** in `go.mod`.

## Before you open a pull request

```sh
gofmt -l .                                  # prints nothing
go vet ./... && go vet -tags integration ./...
go test ./...
scripts/check-deps.sh
cd web && npm run lint && npm run budget    # if you touched web/
```

CI also runs the integration tests, TLS and auth modes, benchmarks against `main`, browser and accessibility checks, and `govulncheck`.

## Pull requests

- Branch from `main` and name it after the issue, such as `fix/105-postgres-bytea`.
- Write titles as [Conventional Commits](https://www.conventionalcommits.org): `fix: COMMIT of a failed PostgreSQL transaction is an error`. Say what is now true, not what you did.
- Keep one change per pull request, and reference its issue (`Fixes #105`).
- `main` is protected: changes land only through pull requests, every required CI check must pass, review conversations must be resolved, and history stays linear (squash merge).

## License

By contributing, you agree that your work is licensed under the [MIT License](LICENSE).
