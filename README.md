# Tessera

An open-source database client with a plugin for each database. A tessera is a single tile in a mosaic: each plugin is a tile, and together they form one picture of your data.

**Documentation: https://arunksoman.github.io/tessera/**

**Status: early development.** The `tess` command-line client, terminal UI, and web app work with PostgreSQL, MySQL, MariaDB, and SQLite, and DuckDB through a plugin. See [the task list](design-spec/task.md) and [the design](design-spec/design.md).

## Install

Download an archive for your platform from [Releases](https://github.com/arunksoman/tessera/releases). To verify it:

```sh
sha256sum --check --ignore-missing sha256sums.txt
gh attestation verify tess_0.2.0_linux_amd64.tar.gz --repo arunksoman/tessera
```

## Build

Requires Go 1.26.

```sh
CGO_ENABLED=0 go build -o tess ./cmd/tess
```

## Use

```sh
# The password is read from standard input and encrypted. It never goes in a flag or the config file.
printf '%s\n' "$DB_PASSWORD" | tess profile add app --tile postgres --host db.example.com \
  --user app --database app --password-stdin

tess                # with no arguments: pick a command, and get asked for what it needs
tess connect app
tess tui app        # run SQL, browse, edit, and export in the terminal
tess serve          # or in the browser
tess history -c app
```

SQL runs in the TUI and the web app. `tess query` was removed in v0.6.4; for scripts and pipelines, use the database's own client, such as `psql`, `mysql`, or `sqlite3`.

A SQLite profile names a file. tess opens only an existing file unless you add `--set create=true`:

```sh
tess profile add notes --tile sqlite --set path=./notes.db
```

New remote profiles verify the server's TLS identity unless you choose a weaker mode with `--tls`, which prints a warning.

### Terminal UI

```sh
tess tui          # pick a connection, or create one in a form
tess tui app      # open a saved profile
```

Three panes: an object tree, a SQL editor, and a result grid. Browse a table from the tree, sort and filter on the server, and edit cells. Edits stay pending until you preview them with `Ctrl+S`, then apply them in one transaction. If someone else changed a record since you read it, nothing is applied and you see a conflict.

| Keys | Action |
|---|---|
| `F5` or `Ctrl+Enter` | Run the statement at the cursor (`F6` runs the whole script) |
| `Esc` | Cancel a running query on the server |
| `Tab` | Complete at the cursor |
| `F7`, `F8` | Explain as text, as JSON |
| `Alt+1`, `Alt+2`, `Alt+3`, `Shift+Tab` | Focus the tree, editor, grid, next pane |
| `Alt+T`, `Alt+W`, `Alt+]`, `Alt+[` | New, close, next, previous tab |
| `Alt+C` | Switch connection |
| `Ctrl+R` | Statement history |
| `Ctrl+K`, `F1` | Command palette, help |
| `F9` | Theme: system, light, dark (remembered) |
| `Ctrl+Q` | Quit |

In the grid: `Enter` edits, `v` shows a whole value, `s` sorts, `f` filters, `c` clears filters, and `u` undoes an edit. `NO_COLOR` is respected. `Ctrl+Enter` needs a terminal that can report it, so `F5` always works.

Results in the grid stop at 50,000 rows each or 64 MiB per run. A read is then cancelled and the grid says it was truncated. A statement that changes data, or runs inside an open transaction, runs to its end with its remaining rows discarded, unless you cancel it. `Alt+E` exports a result or a whole table to a file, streaming every row.

### Web server

```sh
tess serve                               # 127.0.0.1 on a free port
tess serve --addr 127.0.0.1:8080
```

`tess serve` opens your default browser on a link with a one-time token, and prints the link too; `--no-browser` only prints it. Opening it signs that browser in, and the link stops working, so restart `tess serve` for a new one.

The web app works like the TUI. It opens on your saved and recently used connections; open one, or add one by picking its database type. Give a connection a colour in its form, such as red for the one you must not break; the colour marks its card, its sidebar entry, and its tabs, and fills the footer while one of its tabs is open. Colours are reminders only. Environment tags, which drive production confirmations, are set with `tess profile add --env` or in the TUI, and the web app keeps them when you edit a connection. Expand the tree, click a table to browse it with sort, filters, and paging, double-click a cell to edit it, then preview the exact SQL and apply it. A SQL tab runs scripts with `Ctrl+Enter` and streams the results; `Esc` or Cancel stops the statement on the server. The same safety rules apply: destructive statements ask first, and production connections ask you to type their name. Alt+T opens a SQL tab, Alt+W closes one.

The web app is embedded into `tess` at build time. Build it before `go build`, which needs Node.js:

```sh
make            # builds the web app, then tess; `make help` lists the other targets
```

Without make, run `scripts/build-web.sh`, then `CGO_ENABLED=0 go build -o tess ./cmd/tess`.

A `tess` built without it serves a page that says so.

It listens on loopback by default. Any other address needs TLS (`--tls-cert` and `--tls-key`) or `--behind-proxy` for a TLS-terminating proxy, and the names browsers use must be passed with `--allow-host`. Requests with any other `Host` are refused, which blocks DNS rebinding.

#### Container image

`ghcr.io/arunksoman/tessera` runs `tess serve` on a distroless base as a non-root user, for amd64 and arm64. `:edge` follows `main`, and release tags publish their version and `:latest`. Each image is scanned with Trivy before it is published, and carries an SBOM and a build provenance attestation (`gh attestation verify oci://ghcr.io/arunksoman/tessera:latest -R arunksoman/tessera`).

Inside a container `tess serve` listens on `0.0.0.0:8080`, so it still needs TLS or `--behind-proxy`, and an `--allow-host`. With no OS keychain, it needs `TESSERA_PASSPHRASE` or `TESSERA_MASTER_KEY_FILE`. Profiles and secrets live in the `/data` volume:

```sh
docker volume create tess-data
printf '%s\n' "$DB_PASSWORD" | docker run --rm -i -v tess-data:/data -e TESSERA_PASSPHRASE \
  ghcr.io/arunksoman/tessera profile add app --tile postgres --host db.example.com --user app --database app --password-stdin
docker run -d --read-only --cap-drop ALL --security-opt no-new-privileges -p 127.0.0.1:8443:8443 \
  -v tess-data:/data -v "$PWD/tls:/tls:ro" -e TESSERA_PASSPHRASE \
  ghcr.io/arunksoman/tessera serve --addr 0.0.0.0:8443 --no-browser --tls-cert /tls/cert.pem --tls-key /tls/key.pem --allow-host localhost
docker logs <container>    # prints the one-time sign-in link
```

The sign-in link is in the container log, so treat the log as a secret until the link is used. There are no user accounts yet: whoever opens the link first gets the session.

Build it locally with `docker buildx build -t tess .`.

### Safety

`DROP`, `TRUNCATE`, and `DELETE` or `UPDATE` without `WHERE` need confirmation. Connections created with `--env production` also confirm every write. A script is checked before its first statement runs. MySQL scripts may use `DELIMITER` lines, as in the `mysql` client, for procedure and trigger bodies.

`--read-only` refuses writes in the client and asks the server to enforce read-only as well. This is a guardrail: a session can undo it, and a client cannot prove a statement is harmless. For a hard guarantee, connect with a read-only database role.

Exit codes: `0` success, `1` error, `2` usage error, `3` declined at a confirmation.

### Plugins

PostgreSQL, MySQL, MariaDB, and SQLite are built in. Other databases come as plugins: separate programs that tess starts on demand and talks to over standard input and output.

```sh
tess plugin trust acme "PUBLIC-KEY"                       # once, for each publisher you trust
tess plugin install redis --from github:acme/tessera-redis  # or --from https://.../tessera-plugin.json
tess profile add cache --tile redis --host 127.0.0.1 --set db=0
tess plugin list
tess plugin verify
tess plugin remove redis
```

DuckDB is an official plugin from this repository, released separately from tess because its driver needs cgo. DuckDB is linked into the plugin, so nothing else needs installing. See [plugins/duckdb](plugins/duckdb/README.md).

```sh
tess plugin install duckdb --serve       # --serve also lets tess serve load plugins
tess profile add warehouse --tile duckdb --set path=warehouse.duckdb
tess profile add scratch --tile duckdb    # no path: an in-memory database
```

Official plugins install by name with no setup: tess trusts the project's signing key and reads its index at `https://arunksoman.github.io/tessera/plugins/index.json`. For other plugins, map names to sources in `config.toml`:

```toml
[plugins]
indexes = ["https://example.com/tessera-plugins/index.json"]   # {"plugins": {"redis": "github:acme/tessera-redis"}}

[plugins.sources]
elasticsearch = "github:acme/tessera-elasticsearch@v0.2.0"

[plugins.trusted_keys]
acme = "PUBLIC-KEY"
```

A plugin runs with your permissions and is not sandboxed. tess shows the publisher, source, and SHA-256 and asks before installing, refuses plugins that no trusted key signed unless you pass `--allow-unsigned`, downloads only over https, pins the binary's hash and checks it again before every start, refuses to replace a plugin with an older release unless you pass `--allow-downgrade`, and hands a plugin only the secrets of its own connections. `tess serve` loads no plugins until you run `tess plugin serve on` or install with `--serve`.

To write a plugin, implement the [`tile`](tile/tile.go) interfaces and call `plugin.Serve` from [`tile/plugin`](tile/plugin/wire.go) in `main`; run [`tiletest`](tile/tiletest/tiletest.go) against it with `tiletest.OutOfProcess`. Publish a `tessera-plugin.json` descriptor in a release, then sign it:

```sh
tess plugin keygen --out acme.key     # prints the public key users trust
tess plugin sign --key acme.key tessera-plugin.json
```

Set `min_tess` in the descriptor and `MinTess` in the manifest to the oldest tess your plugin works with; tess refuses it on older releases. Set `Stability` in the manifest to `alpha`, `beta`, or `stable`; tess shows it beside your plugin's version and refuses any other value. The descriptor format and protocol are in [design.md section 3](design-spec/design.md#3-plugin-system).

### Secrets

The master key lives in the OS keychain. On hosts without one, set `TESSERA_MASTER_KEY_FILE` to a 32-byte key file, or `TESSERA_PASSPHRASE` to a passphrase. Config and state live in the platform config directory, or in `TESSERA_CONFIG_DIR` if set.

## Develop

Tests follow the design's rule that every tile passes one conformance suite, [tile/tiletest](tile/tiletest/tiletest.go).

```sh
go test ./...                                # unit tests, no services needed

docker compose up -d --wait                  # PostgreSQL 18, MySQL 8.4, MariaDB 11.4
go test -tags integration ./internal/...     # against those databases

docker compose --profile matrix up -d --wait --build    # adds the oldest supported versions
TESSERA_TEST_MATRIX=1 go test -tags integration ./internal/tiles/...
```

The databases are also available to `tess` itself, on localhost only. The passwords are throwaway development values.

| Service | Image | Port | User / password / database |
|---|---|---|---|
| `postgres` | `postgres:18-alpine` | 55418 | `tessera` / `tessera_dev` / `tessera_test` and `sakila` |
| `mysql` | `mysql:8.4` | 53384 | same |
| `mariadb` | built from `alpine:3.22` (11.4) | 53114 | same |
| `postgres-oldest` | `postgres:14-alpine` | 55414 | same |
| `mysql-oldest` | `mysql:8.0` | 53380 | same |
| `mariadb-oldest` | built from `alpine:3.20` (10.11) | 53111 | same |

Alpine is used wherever it exists. Oracle publishes no Alpine MySQL image, and Alpine's own `mysql` package is really MariaDB, so real MySQL uses the official image.

Each server holds two databases. `tessera_test` is a tiny fixture that the tests depend on, so leave its rows alone. `sakila` is the [Sakila sample database](https://dev.mysql.com/doc/sakila/en/), a DVD rental store with 1,000 films, 16,044 rentals, views, triggers, and enums, for trying `tess` on something realistic. Its scripts, sources, and licenses are in [test/fixtures/sakila](test/fixtures/sakila).

Init scripts run only when a data directory is empty, so after a fixture changes, recreate the databases:

```sh
docker compose down -v && docker compose up -d --wait
```

```sh
printf 'tessera_dev\n' | tess profile add sakila-pg --tile postgres --host 127.0.0.1 --port 55418 \
  --user tessera --database sakila --tls disable --password-stdin
printf 'tessera_dev\n' | tess profile add sakila-mysql --tile mysql --host 127.0.0.1 --port 53384 \
  --user tessera --database sakila --tls DISABLED --password-stdin
```

SQLite needs no container. Its tests load Sakila into a temporary file; to keep a copy, build one with the `sqlite3` client. Sakila inserts staff and stores, which refer to each other, so foreign keys are checked at commit.

```sh
sqlite3 sakila.db < test/fixtures/sakila/sqlite/sqlite-sakila-schema.sql
(echo "BEGIN; PRAGMA defer_foreign_keys = ON;"; cat test/fixtures/sakila/sqlite/sqlite-sakila-insert-data.sql; printf '\nCOMMIT;\n') |
  sqlite3 sakila.db
tess profile add sakila-sqlite --tile sqlite --set path=sakila.db --no-history
```

## Release

Push an annotated version tag on a commit in `main`. The tag message becomes the release notes.

```sh
git tag -a v0.2.0 -m "Release notes here"
git push origin v0.2.0
```

The [release workflow](.github/workflows/release.yml) runs CI, checks the build is reproducible, then publishes archives, checksums, an SBOM, and signed provenance. Web and desktop apps are not built yet: when `tess serve` exists, the web app ships inside the same binary.

## License

[MIT](LICENSE)
