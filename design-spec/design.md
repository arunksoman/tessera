# Tessera: Architecture and Design

Status: in implementation since November 2026. Progress is in [task.md](task.md), measurements are in [spike-results.md](spike-results.md), and open contract questions for document and key-value databases are in [contract-review.md](contract-review.md).
The plugin contract is [tile/tile.go](../tile/tile.go). It holds only what is built so far, so facets this document describes that are not yet in the code arrive as they are implemented.

## Decisions at a glance

| Question | Decision |
|---|---|
| Plugin mechanism | Hybrid. First-party tiles compile in. Third-party tiles run out of process, speaking newline-delimited JSON over standard input and output, and install with `tess plugin install`. No gRPC. |
| Frontend | Svelte 5 with SvelteKit in static SPA mode. HTMX is rejected for this product. |
| Editor | CodeMirror 6 |
| Grid | Custom DOM-virtualized grid. No canvas, because of accessibility. |
| Web transport | Plain HTTP pages plus SSE. No WebSocket, no extra dependency, and it fits Wails. |
| Autocomplete | Hand-written tolerant lexer and clause tracker. Neither Vitess nor `pg_query` is used. |
| Build | `CGO_ENABLED=0` for `tess`. Only the desktop app accepts cgo. |
| Local state | TOML for config and profiles, SQLite (`modernc.org/sqlite`) for history, saved queries, cache, and audit. |
| SQLite databases | A built-in tile on the same `modernc.org/sqlite`, so it costs no dependency and no cgo. Local files only; remote libSQL (Turso) would be HTTP on `net/http`. |
| Secrets | A random master key in the OS keychain, encrypting secret blobs with AES-256-GCM. Argon2id passphrase as fallback. |
| Cloud auth | A configurable token helper command. No cloud SDKs. |

## Requirements that conflict or are unrealistic

These are the places where the brief cannot be met as written, with the proposed resolution.

1. **"Every connection mode" in v1 is not achievable.** `go-sql-driver/mysql` documents no GSSAPI or Kerberos support. Windows SSPI and PostgreSQL OAuth need extra work. Section 6 marks each mode v1 or later.
2. **"Never load full results" conflicts with a scrollable 1M-row grid.** A forward-only stream has no random access. Resolution: table browsing uses keyset queries, console results are bounded in memory (`engine.Budget`: 50,000 rows per statement, 64 MiB per run, 256 MiB across tabs), and a full result is exported by running it again. A bounded spool on disk (section 9) is deferred until random access to larger results is needed.
3. **The spool conflicts with "protect data at rest".** Query results would sit in temp files. Resolution: encrypt each spool with an in-memory key that dies with the result, cap its size, and delete it on close.
4. **Backpressure conflicts with server health.** A paused reader holds a PostgreSQL snapshot open, which blocks vacuum cleanup. MySQL drops a client that stops reading for `net_write_timeout` (60 seconds by default). So the engine must not simply stop reading. At the cap it cancels a read outside a transaction. It never cancels a write or a statement in an open transaction, because that rolls back MariaDB's `RETURNING` writes and aborts PostgreSQL transactions; it drains those to their end and discards the rows. Either way it reports "truncated at N rows", and a user's cancel always stops the server.
5. **"Read-only connections" is a guardrail, not a security boundary.** A client cannot fully prove a statement is safe: `SELECT my_writing_function()`, `EXPLAIN ANALYZE DELETE`, and MySQL's executable comments `/*!50000 DROP TABLE x */` all defeat naive checks. Resolution: use server-enforced read-only transactions where available, classify statements on a default-deny basis, and tell admins that the only hard guarantee is a read-only database role.
6. **"Per-user, per-connection permissions" cannot extend to tables.** Tessera cannot reliably parse arbitrary text in every language, so permissions stop at the connection level: `viewer` (browse only, no console), `reader`, `editor`, `admin`. Finer control belongs to database roles, and each Tessera role can map to different database credentials.
7. **"Transactional apply" is not possible everywhere.** MySQL DDL commits implicitly. Redis `MULTI` has no rollback. Elasticsearch has no transactions. Resolution: each plan declares its `Atomicity`, and the preview shows it before the user applies.
8. **"No breaking changes for future plugins" cannot be promised before those plugins exist.** Resolution: the contract stays `v0` until the ClickHouse, MongoDB, and Elasticsearch plugins have shipped on it, and a small Redis tile is built during the MVP to find SQL-centric mistakes early.
9. **Identical shortcuts across web and TUI are impossible.** Browsers reserve `Ctrl+T` and `Ctrl+W`. Many terminals cannot distinguish `Ctrl+Enter`. Resolution: one shared action map with documented fallbacks (section 12).
10. **Visual designers will not reach the TUI.** The TUI gets the same operations through forms and previews. The feature parity is in operations, not in presentation.
11. **"Responsive" stops at tablet width.** A data grid and an editor have no useful phone layout. A phone gets a usable read-only view at most.
12. **Native SQL dumps are a trap.** Re-implementing `pg_dump` correctly is a project in itself. Resolution: Tessera exports data natively (CSV, JSON, `INSERT`, `COPY`), and for full backups it calls the user's own `pg_dump` or `mysqldump`.
13. **Scope.** Phase 1 as written is several person-years. Section 13 cuts the MVP hard so that a usable product ships early.

## 1. Architecture overview

Principles:

- The engine is a Go library. Front-ends call it in process, and only `tess serve` adds HTTP on top.
- Plugins know databases. The engine knows sessions, safety, audit, and streaming. Front-ends know presentation.
- Plugins never receive UI code paths. They describe trees, forms, and results as data, so a new tile works in all front-ends with no front-end change.

```mermaid
flowchart TB
  subgraph FE["Front-ends (presentation only)"]
    TUI["tess tui<br/>Bubble Tea"]
    CLI["tess profile, connect, history<br/>management CLI"]
    WEB["Browser SPA<br/>Svelte + CodeMirror"]
    DESK["Tessera Desktop<br/>Wails v3 (future)"]
  end

  API["tess serve<br/>HTTP API + SSE + auth + CSRF + CSP"]
  WEB --> API
  DESK --> API

  subgraph ENG["Engine (Go library)"]
    CM["Connection manager<br/>profiles, pools, sessions"]
    EX["Executor<br/>cancel, timeouts"]
    SP["Result spool<br/>encrypted, bounded"]
    SAFE["Safety gate<br/>classify, confirm, env tags"]
    PLAN["Change planner<br/>plan, preview, apply"]
    META["Metadata cache<br/>autocomplete"]
    AUD["History + audit"]
    IO["Import / export"]
  end

  TUI --> ENG
  CLI --> ENG
  API --> ENG

  subgraph PLAT["Platform services"]
    SEC["Secrets<br/>OS keychain + AES-GCM"]
    NET["Dialer<br/>SSH chains, dial policy"]
    STORE["Store<br/>TOML + SQLite"]
  end
  ENG --> PLAT

  subgraph TILES["Tile contract"]
    PG["postgres"]
    MY["mysql / mariadb"]
    FUT["redis, mongodb,<br/>elasticsearch"]
    HOST["Out-of-process host<br/>JSON over stdio"]
  end
  ENG --> TILES
  HOST --> EXT["Third-party tile<br/>separate process"]

  PG --> PGDB[(PostgreSQL)]
  MY --> MYDB[(MySQL)]
  FUT --> NOSQL[(NoSQL stores)]
  NET -.->|Dial| PG
  NET -.->|Dial| MY
  NET -.->|Dial| FUT
```

Query data flow:

```mermaid
sequenceDiagram
  participant U as UI
  participant E as Engine
  participant S as Spool
  participant T as Tile
  participant D as Database
  U->>E: run(request)
  E->>E: classify, check role and env, confirm if risky
  E->>T: Session.Execute(ctx, request)
  T->>D: send statement
  loop until done, row cap, or cancel
    D-->>T: rows over the socket
    T-->>E: Frame(Batch of canonical bytes)
    E->>S: append encrypted chunk
    E-->>U: progress event (rows so far)
  end
  U->>E: page(from, to) for visible rows
  E->>S: read chunks
  S-->>U: binary page
  U->>E: cancel
  E->>T: ctx cancelled, tile sends server-side cancel
```

## 2. Core domain model and capability model

Full definitions are in [tile/tile.go](../tile/tile.go). The concepts:

| Concept | Meaning | Why it is not SQL-shaped |
|---|---|---|
| `Tile` | Plugin entry: manifest, connection form, `Open` | The form is data, so connection UI needs no per-database code |
| `Conn` | A logical connection (usually a pool) | Works for a pool, an HTTP client, or a cluster client |
| `Session` | Where statements run; can be pinned to one connection | Holds transactions, temp tables, and `SET` state, and also Redis `SELECT` |
| `ObjectRef`, `Node` | A path of `(Kind, Name)` segments with plugin-defined kinds, always paginated | No fixed database, schema, table hierarchy |
| `Request` | Language ID plus opaque text and bound args | The engine never parses it |
| `ResultStream`, `Frame`, `Shape` | Pull-based frames in a declared shape | Rendered natively, no flattening of documents into rows |
| `Value` | A kind plus canonical bytes | Lossless: `int64`, `numeric`, and `Decimal128` never pass through a float |
| `ChangeSet`, `Plan` | Intended edits, then the exact steps | Section 4 |
| `ActionSpec` | A named operation with a form, a risk level, and an optional designer hint | One mechanism for DDL, users, grants, TTL, and index admin |
| `Language` | Split, classify, complete, diagnose, redact | Works for SQL, Redis commands, and JSON DSLs |

The contract in brief:

```go
type Conn interface {
	Capabilities() Capabilities // evaluated for the connected server version
	Ping(ctx context.Context) error
	Close() error
	Session(ctx context.Context, opt SessionOptions) (Session, error)
	Tree() ObjectTree
	Language(id string) Language
}

// Pull-based: not calling Next is the backpressure.
type ResultStream interface {
	Next(ctx context.Context) (Frame, error)
	Close() error
}

// Canonical bytes, so the common path needs no decode and no re-encode.
type Value struct {
	Kind      ValueKind
	Raw       []byte
	Truncated bool   // Raw is a preview
	FullSize  int64
	Handle    string // fetches the whole value on demand
}
```

Optional features are separate facets (`Browser`, `Editor`, `Actions`, `Explainer`, `Insight`, `BulkIO`), discovered by type assertion and advertised in `Capabilities`. New features become new facets, so existing plugins keep working. `KeyDescriber` is a facet of the `ObjectTree` rather than the `Conn`: it reports an object's primary key and its foreign keys, each naming its target as a tree ref, so a front-end can mark key columns and jump to a referenced record without knowing SQL. Document and key-value tiles leave it out.

Two more facets cover table administration ahead of the general `Actions` mechanism. `Designer`, on the `ObjectTree`, describes an object's structure (fields with type, nullability, default, and comment; indexes; relations with their `ON UPDATE` and `ON DELETE` actions; triggers), plans typed `StructureChange` values (rename, truncate, drop, and adding, changing, or dropping a field, index, relation, or trigger) into a `Plan` without side effects, and returns a script that recreates the object. `Loader`, on the `Conn`, plans bulk inserts with bound values and renders records as a script for export. Both cross the plugin protocol behind the `tree_design` and `loader` facet flags. Structure steps set `ExpectRows` to -1, since some stores report rows copied by an `ALTER` and others report none.

Transactions and schema changes are reported by each tile's `Language` through `Classification.Tx` and `Classification.Schema`. The engine never matches verbs, so the same console tracks SQL `BEGIN`/`COMMIT` and Redis `MULTI`/`EXEC`. An analytical database leaves out the `tx.*` capabilities, and front-ends then show no transaction state. Statement text cannot tell that a deadlock, a failed `COMMIT`, or `INSERT OR ROLLBACK` ended a transaction, so a session that knows reports its real state through the optional `TxReporter` facet, which the console asks after every statement, and the classification is only the fallback. PostgreSQL has `TxStatus`. MySQL has the status flags, which the driver keeps in an unexported field that the tile reads by reflection, after a ping if the last statement failed. SQLite is asked with a `BEGIN`, which it refuses inside a transaction. DuckDB has `txid_current()`. Manual commit passes the opening statement as `RunOptions.Begin`, and the console runs it only when no transaction is open, because the browser cannot know after a cancel and a second `BEGIN` commits on MySQL.

Browsing pages by key (`After`), by count (`Offset`), or by a server cursor (`Layout.Paging = PagingCursor`, as `SCAN` does). Documents arrive as `ShapeDocument` with each document as one `KindJSON` value, and key-value records as `ShapeKeyValue`, so every front-end can still show them as a table.

**Capabilities** are namespaced strings (`tx.ddl`, `data.ttl`, `admin.users`). They are evaluated after connecting, because they depend on server version and topology. Each carries a note, so the UI can say why something is unavailable ("needs a replica set") instead of hiding it. Unknown capabilities are ignored, which keeps old hosts and new plugins compatible.

### Mapping to the five reference databases

| Concept | PostgreSQL | MySQL | MongoDB | Redis | Elasticsearch |
|---|---|---|---|---|---|
| Data model | relational | relational | document | key-value | search |
| Tree | database, schema, table/view/function, column/index | schema, table/view/routine, column/index | database, collection, index | db index, key namespace (from `:` prefix), key | cluster, index or alias, mapping/shards |
| Tree paging | `LIMIT` on catalog | `LIMIT` on `information_schema` | `listCollections` cursor | `SCAN` cursor with `MATCH` | `_cat/indices` with pattern |
| Language | `sql-pg` | `sql-mysql` | `mongo-shell` subset, pipeline JSON | `redis` commands | `es-dsl`, `es-sql` |
| Result shape | Tabular | Tabular | Document | KeyValue, Tabular for lists, Scalar | Document, Tree for aggregations |
| `Value.Raw` | PG text format | MySQL text protocol | Extended JSON | RESP bytes | JSON |
| Browse | keyset `WHERE (pk) > (?)` | keyset | `find` with `_id` range | `SCAN`, then type-specific read | `search_after` with PIT |
| Filter AST compiles to | bound SQL | bound SQL | typed BSON query | key pattern, type, TTL filter | `bool` query JSON |
| Identity | primary or unique key | primary or unique key | `_id` | key plus member/field | `_index` plus `_id` |
| Concurrency guard | old values in `WHERE` | old values in `WHERE`, with `clientFoundRows=true` | old values in the filter | `WATCH` | `if_seq_no`, `if_primary_term` |
| Atomicity | transaction (DDL too, with exceptions like `CREATE INDEX CONCURRENTLY`) | transaction for DML; DDL per item | transaction on replica set or sharded, otherwise per item | exec-batch, no rollback | per item (`_bulk`) |
| Cancel | `CancelRequest` | `KILL QUERY` on a second connection | `killOp` / context | closes the connection for blocking ops | `DELETE _tasks/{id}` or closes the request |
| Read-only enforcement | `READ ONLY` transaction | `START TRANSACTION READ ONLY` | client side only | ACL user, otherwise client side | API key privileges, otherwise client side |
| Explain | `EXPLAIN (FORMAT JSON)`, Tree | `EXPLAIN FORMAT=JSON`, Tree | `explain()`, Tree | not supported (`SLOWLOG` as a panel) | `_explain`, `profile`, Tree |
| Distinct `Actions` | DDL, roles, grants, `VACUUM` | DDL, users, grants, `OPTIMIZE` | index, validator, users | `EXPIRE`, `RENAME`, `FLUSHDB`, ACL | create index, mapping, alias, reindex |
| Risky verbs | `DROP`, `TRUNCATE`, unbounded writes | same, plus `/*! */` | `drop`, `deleteMany({})`, `$out`, `$merge` | `FLUSHALL`, `FLUSHDB`, `DEL` on patterns | `DELETE /index`, `_delete_by_query` |
| Key caps | all `tx.*`, `explain.*`, `admin.*` | no `tx.ddl` | `tx.multi` conditional | `data.ttl`, `data.pubsub`; no `struct.*` | `query.fulltext`, `query.aggregate`; no `tx.*` |

The hardest fit is Redis, because a key's edit form depends on its type. `Change.Op` is open-ended (`lpush`, `expire`) and `Designer` hints select a per-type editor. This is why a small Redis tile is part of the MVP.

## 3. Plugin system

| Option | Overhead | Isolation | Verdict |
|---|---|---|---|
| Compile-time registration | None | None | **Use for all first-party tiles.** |
| Out of process, JSON over stdio (`tile/plugin`) | Encoding and a pipe per call; base64 for byte values | Crash isolation, separate address space, not a sandbox | **Use for third-party tiles. Built.** |
| Out of process over gRPC (`hashicorp/go-plugin`) | Copy and framing per batch | Same as above | **Rejected.** It brings the largest dependency tree in the project into a binary that must stay small and audited, and the `tile` package could no longer be standard-library only. |
| WASM (`wazero` 1.12) | Moderate, and all I/O proxied | Real sandbox | **Reject for drivers.** WASI preview 1 cannot open outbound sockets, so no existing Go driver would work without a host-proxied socket layer. Reconsider for sandboxed helpers such as formatters. |
| Go `plugin` package | None | None | **Reject.** No Windows support, requires an exact toolchain and dependency match, and plugins cannot be unloaded. |

**Registration:** first-party tiles use an explicit list in `cmd/tess`, not `init()` side effects, so the set of compiled-in code is visible in one place. Installed plugins are added after them, and a plugin can never take a built-in tile's ID.

### Protocol

[tile/plugin](../tile/plugin) holds both ends and imports only the standard library. A plugin author writes an ordinary tile and calls `plugin.Serve(t)` from `main`. The host wraps the process in the same `tile.Tile` interface, so the engine, safety gate, history, and audit cannot tell the two kinds apart.

- One JSON object per line. A request is `{"id","method","params"}`, a response `{"id","result"}` or `{"id","error"}`, and `{"cancel":id}` cancels a request. Either side may call the other, and ids are per sender, so a plugin can call back for secrets while the host waits on it. Tile types travel in their `encoding/json` form. Because it is plain JSON, a plugin can be written in any language.
- Methods mirror the Go interfaces (`tile.open`, `conn.session`, `session.execute`, `stream.next`, `lang.classify`, and so on), with conns, sessions, and streams named by handles. Optional facets cannot be found by type assertion across a process, so the plugin reports them at handshake, open, and session time, and the host returns values whose type assertions match.
- `tile.APIVersion` and a protocol revision are checked at handshake. A mismatch is refused with a clear message.
- The JSON names come from explicit tags on the `tile` types, pinned by `TestWireNames`, so renaming a Go field never changes the protocol.
- Streams stay pull-based: one `stream.next` call per frame, so not calling it is still the backpressure. The host checks frame order and that each batch holds rows times fields cells, so a faulty plugin cannot confuse the engine.
- Cancel crosses the boundary. A cancelled host context sends `cancel`, the plugin cancels that call's context, and the host waits a short grace period so the server-side cancel finishes. A stream's context lives until the stream is closed, not just for the `session.execute` call.
- Messages are capped at 64 MiB. Error and warning text from a plugin is stripped of control characters before it can reach a terminal.
- When a plugin cannot answer, the host fails safe: `Classify` reports destructive, `Redact` hides the whole statement, `Split` returns one statement, and `ExplainRequest` returns an empty request, never the statement itself.
- Not carried yet: `Env.Dial` (a plugin dials for itself, as in-process tiles do today) and the `Completer` language facet.

`tiletest.OutOfProcess` re-runs a test binary as a plugin, so the whole conformance suite runs across the boundary. The PostgreSQL and MySQL tiles run it both ways.

### Install

`tess plugin install NAME` finds a source in this order: `--from`, `[plugins.sources]` in `config.toml`, then each URL in `[plugins] indexes`. A source is one of:

| Source | Meaning |
|---|---|
| `github:OWNER/REPO` or `github:OWNER/REPO@TAG` | `tessera-plugin.json` in the latest or tagged GitHub release. No GitHub API calls. |
| `https://…/tessera-plugin.json` | A descriptor anywhere on https |
| A local path, or `file:PATH` | A descriptor on disk, or a bare binary for development |

An index is JSON, `{"plugins": {"redis": "github:acme/tessera-redis"}}`, over https. It is not signed and need not be: trust rests on the descriptor's signature and the name it signs. An index may not point at a local path.

A **descriptor** names the plugin, version, and tile API version, and maps each `GOOS/GOARCH` to a binary URL and SHA-256. Relative URLs resolve against the descriptor. Its detached Ed25519 signature is the same URL with `.sig` appended, over the exact descriptor bytes with a domain-separation prefix. `tess plugin keygen` and `tess plugin sign` produce both, so publishers need no other tool.

```json
{
  "name": "redis", "version": "0.3.0", "api_version": 0,
  "description": "Redis and Valkey", "homepage": "https://github.com/acme/tessera-redis",
  "artifacts": {
    "linux/amd64":   {"url": "tess-redis-linux-amd64", "sha256": "…"},
    "windows/amd64": {"url": "tess-redis-windows-amd64.exe", "sha256": "…"}
  }
}
```

Installing:

1. Check the name: lowercase, at most 32 characters, not a built-in tile, not already installed unless `--force`.
2. Fetch the descriptor (1 MiB cap) and signature. Only https; a redirect to anything else is refused, and so are URLs with credentials.
3. Verify the signature against `[plugins.trusted_keys]`. A signature that matches no trusted key is refused even with `--allow-unsigned`, because it means tampering or the wrong key. A missing signature needs `--allow-unsigned`. A `--sha256` pin can be added either way.
4. Check the descriptor's name matches the name asked for, its API version matches, its `min_tess` and `max_tess` include this tess, and a build exists for this platform.
5. Show the name, version, source, binary URL, hash, and signer, say that the plugin is not sandboxed, and ask. Without a terminal, `--yes` is required.
6. Download into a staging directory under the plugin directory (512 MiB cap), hashing as it goes, and refuse a mismatch.
7. Start it once to read its manifest, and refuse it if its tile ID differs from its name, its own `min_tess` and `max_tess` exclude this tess, or its `stability` is not `alpha`, `beta`, or `stable`.
8. Write `plugin.json` with the pinned hash and manifest, then rename the staging directory into place.

Installed plugins live in `<config dir>/plugins/NAME/`, inside the `0700` config directory.

### Trust model

A separate process is not a sandbox: a plugin runs with the user's OS privileges. Therefore:

- Plugins install only by explicit user action, after showing publisher, source, and hash.
- A plugin is pinned by SHA-256 at install. Its binary is hashed again before every launch, and a mismatch stops it running. `tess plugin verify` checks on demand. A file swapped between the check and the exec is out of scope: whoever can write the config directory already controls tess.
- Signed plugins are verified with Ed25519 against keys the user trusted with `tess plugin trust`, plus the project's own key, built into tess, unless the user saved another under its name. Unsigned plugins need `--allow-unsigned` and get a warning.
- Installing by name alone looks in `[plugins.sources]`, then configured indexes, then the official index on the docs site, which the DuckDB release workflow rebuilds. An index only names a source; trust still rests on the descriptor's signature.
- A plugin process gets an allowlisted environment (`PATH`, home and temp directories, locale, proxy and CA settings). Variables such as `TESSERA_MASTER_KEY_FILE` and cloud credentials stay with tess.
- A plugin receives only the secrets of connections opened through it, through a host callback scoped to that connection, and only until it closes.
- Plugin processes start on first use, not at every `tess` start, and stop when tess exits.
- Network traffic goes through `Env.Dial` by convention only. Without an OS sandbox this cannot be forced.
- `tess serve` refuses plugins unless `allow_in_server = true` is set under `[plugins]` in the config file. `tess plugin install --serve`, a yes to the question after an interactive install, and `tess plugin serve on|off` set it, so a deployment installs a list of plugins with one command each.
- Replacing an installed release with an older one, or with one whose version cannot be compared, needs `--allow-downgrade`, so a compromised source cannot roll a plugin back to a vulnerable release. Removing a plugin forgets its version, so a remove and reinstall is not checked.
- Landlock and seccomp on Linux, and AppContainer on Windows, are possible later hardening. They are not assumed here.

**Versioning:**

- A plugin states the tess versions it works with as `min_tess` and `max_tess`, both optional and inclusive, in its descriptor and again in its manifest. tess checks them at install, skips an installed plugin whose recorded bounds exclude it, and checks the binary's own bounds at every start. A development build counts as newer than every release. A maximum blocks later releases that would have worked, so publishers should prefer a minimum alone.
- A plugin states how settled it is as `stability` in its manifest: `alpha`, `beta`, or `stable`, or nothing. The text comes from untrusted code and is shown in every front-end, so tess accepts only those words. `tess plugin list`, the TUI connection form, and the web app's connection picker and form show it beside the plugin's version; built-in tiles show neither.

- Within a major version, only additions: new facets, capabilities, methods, and optional fields.
- Tiles declare features through capabilities and facets, not through version checks.
- A breaking change means `tile/v2` and a host that serves both for at least one year.
- `v0` makes no promises. `v1` is declared after the ClickHouse, MongoDB, and Elasticsearch plugins ship. It does not wait for a Redis tile.

## 4. CRUD and admin design

### One pipeline for every change

```mermaid
flowchart LR
  A["UI edits"] --> B["ChangeSet<br/>(client-held, pending)"]
  F["Action form"] --> P
  B --> P["Tile.Plan<br/>no side effects"]
  P --> R["Preview<br/>steps, atomicity, warnings"]
  R --> G["Safety gate<br/>role, env tag, confirm"]
  G --> X["Apply on pinned session"]
  X --> O{"Outcome"}
  O -->|ok| C["Commit + audit"]
  O -->|"conflict or row mismatch"| D["Rollback where atomic,<br/>show per-change result"]
```

Rules:

1. **Pending edits are data, not statements.** The grid keeps a `ChangeSet` and marks changed cells. Undo removes a change. Nothing touches the database until apply.
2. **`Plan` has no side effects, and its result is immutable and hashed.** `Apply` takes the plan and the engine verifies the hash, so the text previewed is the text run.
3. **Every update is guarded.** `WHERE pk = ? AND edited_col = ?` (old value). Affected rows must match `ExpectRows`, and a mismatch means a conflict: the whole transaction rolls back and the user sees which row changed. MySQL needs `clientFoundRows=true`, otherwise an update to the same value reports 0 rows and looks like a conflict.
4. **Editability is explicit and explained.** No primary or unique key means read-only, with the reason shown in the UI. No guessing with `LIMIT 1`.
5. **Console results are editable only when the source is proven.** PostgreSQL reports the table and column of each result column, so detection is exact. `go-sql-driver/mysql` does not expose the original table name through `database/sql`, so for MySQL only browse-mode grids are editable in v1, plus simple single-table `SELECT` statements recognized by the lexer and checked against the catalog.
6. **All engine-generated text is parameterized.** Values are bound, and identifiers go through the tile's quoting function. The preview renders bound values as literals for reading only.

### Admin through `Actions`

DDL, users, grants, TTL, index creation, and similar operations are all `ActionSpec`: a form plus a risk level, producing a `Plan`. That gives:

- Web, desktop, and TUI render every admin operation from one form schema.
- Preview, confirmation, and audit come free.
- A new tile gets admin UI without front-end code.

Until `ActionSpec` exists, the `Designer` facet (section 2) serves the relational table designer: the web app edits columns, indexes, relations, and triggers in place, the tile plans the DDL, the preview lists each statement with the gate's risk and says whether the plan is atomic (one PostgreSQL transaction) or per statement (MySQL commits DDL implicitly), and `/apply` runs it through the gate and audit like an edit. Truncate and drop ask the user to type the object's name. Imports go through `Conn.Load`, which gates every batch and runs all batches in one transaction where the tile's plan is atomic. Exports stream from a read-only session straight into a browser download.

The `Designer` hint selects a richer view where a form is not enough: `relational-table` (column list, indexes, constraints), `json-doc`, `redis-hash`. A designer still produces `Action` input and goes through the same pipeline. Unknown hints fall back to the form.

### Generalizing to NoSQL

| Operation | SQL | MongoDB | Redis | Elasticsearch |
|---|---|---|---|---|
| Inline edit | cell patch, `UPDATE` | JSON-path patch, `$set` / `$unset` | per-type: `HSET`, `LSET`, `ZADD` | partial `_update` |
| Whole record | form view | validated JSON editor | per-type editor | validated JSON editor |
| Insert / delete | `INSERT`, `DELETE` | `insertOne`, `deleteOne` | `SET`, `DEL` | `_doc`, `DELETE` |
| TTL | not applicable | TTL index action | `EXPIRE`, `PERSIST` | ILM action |
| Preview | SQL text | `db.c.updateOne(...)` | command list | `POST _bulk` body |
| Guard | old values | old values in filter | `WATCH` | `if_seq_no` |

## 5. Frontend recommendation

**Verdict: Svelte 5 with SvelteKit in static SPA mode (`adapter-static`, `ssr = false`), embedded with `go:embed`.**

| Criterion | SvelteKit | HTMX + templ |
|---|---|---|
| Virtual grid, inline edits, pending state | Native fit | Needs a large custom JS layer anyway |
| Code editor and autocomplete | Natural | Must be JS regardless |
| Latency | Local interactions need no round trip | Each interaction is a server trip, and a remote `tess serve` feels it |
| Wails v3 reuse | Same bundle; Svelte is a listed v3 template | Would need a local server, losing HTMX's simplicity |
| Runtime size | Compiled, small | HTMX is small, but the custom JS outweighs it |
| npm supply chain | Real cost: a Node toolchain at build time | Almost none |
| Single binary | `embed` static output, no Node at runtime | Native |

HTMX is excellent for server-rendered CRUD pages, but Tessera's main screen is an editor plus a virtual grid. Nearly all the difficulty would be in JavaScript that HTMX does not help with. The npm cost is real and is contained by a short dependency list, a lockfile, and `--ignore-scripts`.

SvelteKit's server features are unused. If its routing brings nothing after M0, dropping to plain Svelte and Vite is a small change, since the app is a single workspace.

**Editor: CodeMirror 6.** It is modular, so only what is used ships. It renders only the viewport, so large documents stay fast. Autocomplete, lint, and language support are separate extensions with custom sources, which fits engine-driven completion. Monaco is rejected: it is much larger, leans on web workers and an AMD-era build, has weak mobile support, and is harder to fit under a strict CSP.

**Grid: custom, DOM-virtualized.**

- **Why not a library:** AG Grid has the community/enterprise split this project exists to avoid, and glide-data-grid is canvas and React.
- **Why not canvas:** canvas is faster, but makes WCAG AA very expensive. A DOM window of about 50 rows by 20 columns is about 1,000 recycled cells, which holds frame rate with careful updates. `role="grid"`, `aria-rowcount`, and `aria-rowindex` give real screen reader support.
- **Virtual scrollbar:** 1M rows at 28px is 28M pixels, beyond the maximum element height of some browsers. Firefox stops honouring `position: sticky` near 8.9M pixels, so scroll height is capped at 8M. Above that the scrollbar is scaled, and the grid owns its position and handles wheel input, because one scrollbar pixel covers several rows.
- **Decoding in a Web Worker,** with a small page cache around the viewport.
- **JSON tree:** the same windowing over a flattened list of visible nodes, with subtrees fetched on expand.

The grid is the highest-risk frontend component, so M0 prototypes it first, with a canvas fallback decision if it misses targets.

**Web transport: HTTP plus SSE.**

- `POST /api/exec` starts a query and returns a result ID.
- `GET /api/results/{id}/pages?from=&to=` returns a binary page from the spool. This is random access, which is what a virtual grid needs, and the client controls its own pull rate.
- `GET /api/events` is one SSE stream per browser tab for progress, query state, and later pub/sub messages.

This uses only `net/http`. Page encoding is a small length-prefixed binary format, written by hand in Go and TypeScript and fuzz-tested. Every number that does not fit in a JS double stays a string. HTTP/1.1 limits a browser to about 6 connections per origin, so several browser tabs can exhaust SSE slots. A `BroadcastChannel` leader tab or HTTP/2 over TLS solves this.

**Wails v3 fit.** Wails v3.0.0 was released as stable on 26 October 2026, with Windows, macOS (Intel and Apple Silicon), and Linux on amd64 and arm64. It uses the platform's native WebView. Plan:

- The frontend talks to a `Transport` TypeScript interface, with an HTTP implementation first.
- Desktop reuses the same `http.Handler` through Wails' asset handler, so there is no local port to protect.
- Events may need Wails' own event bus instead of SSE. This is unverified, so M0 runs a short spike.
- Linux uses WebKitGTK 6 by default, and macOS uses WKWebView. Their rendering and performance differ from Chromium, so the grid must be tested on WebKit from the start, not at desktop time.
- Wails needs cgo on macOS and Linux, so the desktop app has its own Go module, and `tess` stays cgo-free.
- v3.0.0 is days old. The release notes advise pinning exact versions. Desktop is the last phase, so this risk shrinks with time.

## 6. Connection-mode matrix

`v1` = v1.0. `v1.x` = shortly after. `later` = on demand. `n/a` = does not exist. Driver facts come from the `go-sql-driver/mysql` README and `pgconn` docs. Items marked † need a spike to confirm.

### SQL databases

| Mode | PostgreSQL (`pgx`) | MySQL / MariaDB (`go-sql-driver`) |
|---|---|---|
| TCP IPv4/IPv6 | v1 | v1 |
| Unix socket | v1 | v1 |
| Windows named pipe | n/a | later (custom dial) |
| TLS modes | v1: `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full` | v1: `DISABLED`, `PREFERRED`, `REQUIRED`, `VERIFY_CA`, `VERIFY_IDENTITY`, mapped onto a registered `tls.Config` |
| Default TLS in Tessera | `verify-full` for new remote profiles (the driver default is `prefer`) | `VERIFY_IDENTITY` for new remote profiles |
| Client certificates | v1, including encrypted keys | v1 |
| Direct TLS (`sslnegotiation=direct`) | v1 | n/a |
| SSH tunnel: password, key, agent, keyboard-interactive, jump chain | v1 | v1 |
| HTTP or SOCKS proxy | later | later |
| Password: SCRAM, MD5 | v1 | n/a |
| Password: `caching_sha2`, `native`, `sha256` | n/a | v1 |
| MariaDB `client_ed25519` | n/a | v1 |
| MariaDB `parsec` | n/a | later: not in the driver as of v1.10.1 |
| Cert auth, peer auth | v1 | v1 for X.509 accounts |
| LDAP, PAM, RADIUS (server-side) | v1: password sent to the server, TLS required | v1: `mysql_clear_password`, refused without TLS |
| Multi-host, `target_session_attrs` | v1 | n/a |
| `.pgpass`, `pg_service.conf` import | v1 CLI only | n/a |
| `~/.my.cnf` import | n/a | v1.x |
| PgBouncer transaction mode | v1 toggle (simple protocol) | n/a |
| AWS RDS IAM, Azure Entra, GCP login | v1 via token helper | v1 via token helper |
| Cloud SQL Auth Proxy | v1 (ordinary TCP or socket) | v1 |
| Kerberos / GSSAPI | v1.x via `RegisterGSSProvider` and `gokrb5` | later: custom `AuthPlugin` † |
| Windows SSPI | later | later |
| GSS encryption (`gssencmode`) | later † | n/a |
| PostgreSQL 18 OAuth | later † | n/a |
| `mysql_old_password` | n/a | never: broken crypto |

**Token helper:** a profile can name a command whose output is the password, for example `aws rds generate-db-auth-token ...`, `gcloud sql generate-login-token`, or `az account get-access-token ...`. This covers all three clouds with no SDK. It is arbitrary command execution, so in `tess serve` helpers can only be defined in the admin config file, and never through the web UI.

**Server mode restriction:** connection settings are built field by field, and raw connection strings are not accepted from web users. `pgconn` itself warns that `servicefile` can override host and `sslmode`, and parameters like `sslrootcert` and `passfile` read local files.

### SQLite

A profile names a file, never a connection string. The path is percent-encoded into a `file:` URI, so a `?` or `#` in it cannot add a parameter, and the tile sets its own: `mode=rw` (`rwc` only when the profile asks to create the file, so a typo does not open a new empty database), defensive mode, foreign keys on, a busy timeout, and `trusted_schema` off, so a function with side effects cannot run from a view or trigger stored in the file. Extensions cannot load. A read-only session sets `query_only`, which SQLite enforces on every attached database. A session owns a pooled connection only while it lives and is then discarded, so temporary tables, `ATTACH`, and `PRAGMA` changes never reach the next session. SQLite has no exact decimal type, no comments, and no named foreign keys; foreign keys are named after their position and target. `ALTER TABLE` cannot change a column's type, nullability, or default, or add a key, so the designer refuses those until a table rebuild is planned.

### DuckDB

DuckDB is an official plugin in `plugins/duckdb`, not a built-in tile, because its driver needs cgo. It links DuckDB statically, so the plugin binary is all a user installs. A profile names a file, or leaves the path empty (or `:memory:`) for an in-memory database that lives as long as the connection and is shared by its sessions; a path containing `?` is refused, since the driver reads settings after one. A missing file is an error unless the profile asks to create it. Extensions never install or load on their own, and community extensions are off, so a view in an untrusted file cannot pull in `httpfs` to send data out. Unless the profile allows it, `enable_external_access` is off, so SQL cannot read or write any file or URL but the database itself, and cannot turn that back on. DuckDB opens a file once per process with one set of settings, so two profiles for the same file must agree on that choice. Access mode is set for the whole database, not per connection, so a read-only session instead runs every statement in a read-only transaction, in which DuckDB refuses writes to any database; whether the user's own transaction is still open is asked of DuckDB, not inferred. The driver decodes JSON, so a statement that returns JSON is prepared, and run inside one that casts its JSON to text. DuckDB's block comments do not nest, unlike PostgreSQL's, so it has its own `sqlish` dialect. The tree shows the opened database's schemas, tables, and views. DuckDB has no triggers, so the plugin has no designer yet. Its JSON plans come back in a second column, so it offers text plans only. Statements that are not queries return a `Count` or `Success` column, which the plugin turns into a summary when its classifier agrees the statement is not a read.

**Host-owned dialing:** the engine passes `Env.Dial` to each driver (`pgconn` `DialFunc`, MySQL custom `DialFunc`, and equivalents for the future drivers), so SSH and dial policy live in one place.

### Future NoSQL

| Database | Needed later |
|---|---|
| MongoDB | `mongodb+srv` SRV, replica sets, sharded `mongos`, TLS, X.509, SCRAM-SHA-256, AWS IAM, OIDC, LDAP, Kerberos, direct connection |
| Redis | TCP, Unix, TLS, ACL users, Sentinel, Cluster, Valkey, cloud token auth, DB index selection |
| Elasticsearch / OpenSearch | HTTP(S), basic, API key, bearer, service token, mTLS, Cloud ID, AWS SigV4 for OpenSearch |

**Tunnels with topologies:** replica sets and Redis Cluster advertise node addresses that are only reachable from inside the network. Since `Env.Dial` over SSH resolves on the bastion side, each discovered node dials correctly. SRV lookup happens locally, so it needs a separate resolver path through the tunnel.

## 7. Autocomplete design

**Decision: a hand-written tolerant lexer and clause tracker for SQL, shared across dialects, with no third-party parser.**

| Option | Partial input | cgo | Weight | Verdict |
|---|---|---|---|---|
| `vitess sqlparser` | Fails at first error | No | Large module, MySQL only | Reject |
| `pg_query_go` | Fails at first error | Yes | Embeds the PostgreSQL parser | Reject: breaks `CGO_ENABLED=0` |
| `wasilibs/go-pgquery` | Fails at first error | No (via wazero) | Adds a runtime, and is slower. A Windows build failure was reported in the `sqlc` discussion | Reject for now |
| Tree-sitter | Good | Yes in Go | Grammar per dialect | Reject: cgo |
| Custom tolerant lexer | Designed for it | No | Small | **Choose** |

A user typing `SELECT a. FROM orders a WHERE` always has invalid SQL at the moment completion matters, so full parsers solve the wrong problem. The steps are:

1. **Lexing** with per-dialect rules: PostgreSQL dollar quotes and `E''` strings, MySQL backticks and `DELIMITER`, and MySQL `/*! */` treated as code. The lexer never fails.
2. **Statement split** on `;` outside strings and bodies. The cursor picks the statement. MySQL scripts can change the terminator with a `DELIMITER` line, following the `mysql` client: the line is never sent. It counts only at the start of a line with no statement pending, and the terminator is matched outside strings and comments, including inside a word as in `END$$`. The classifier takes the worse of the raw text and the split text, so a `DELIMITER` line cannot hide a statement.
3. **Clause tracking:** a small state machine with a paren-depth stack finds the clause at the cursor (`SELECT` list, `FROM`, `JOIN ON`, `WHERE`, `GROUP BY`, `INSERT` columns, `SET`, DDL forms).
4. **Scope resolution:** collect tables and aliases in the current and enclosing query blocks, including CTEs and subquery aliases, even when the rest fails to lex properly.
5. **Candidates by context** from the metadata cache, ranked: alias columns first, then tables in the current schema, then functions, then keywords. FK-based `JOIN ... ON` suggestions come from relations.

**Live server data over static lists:** keywords and functions come from the connected server where possible: `pg_get_keywords()` and `pg_proc`, MySQL 8's `information_schema.KEYWORDS`. A small embedded fallback covers older servers.

**Validation without a parser:** on demand, `Language.Diagnose` asks the server to parse the statement without running it. PostgreSQL uses a protocol-level `Parse`, MySQL uses `PREPARE`. The server is always right about its own dialect. This is a user action or a slow debounce, never each keystroke.

**The same lexer powers safety classification and redaction,** so it needs a corpus and fuzz tests. A comment or string mistake here is a safety bug.

**Other languages:**

| Language | Approach |
|---|---|
| MongoDB | Tolerant JSON/JS-literal scanner tracks path and position. Stages and operators come from a static table per server version. Fields come from `$jsonSchema` validators and sampled documents (`$sample`, capped, with type frequency). |
| Redis | Tokenize the command line. Command names and argument grammar come from `COMMAND DOCS`, on the server itself. Keys come from `SCAN` with `MATCH` on the prefix, capped and debounced. Live key lookups can be disabled. |
| Elasticsearch | Tolerant JSON scanner tracks the DSL path. A static DSL grammar drives valid keys. Fields come from `_mapping`, with type-appropriate suggestions (`match` for `text`, `term` for `keyword`). |

**Metadata cache:** per connection, with lazy loading by schema and bounded memory. It is invalidated on DDL run through Tessera, by TTL, and by manual refresh. PostgreSQL could later use an event trigger, but only if an admin installs it. Completion always answers from the cache and refreshes in the background, so it never blocks on the network. A catalog with 100k tables loads only the selected schema's columns.

**Where it runs:** in the engine, so the TUI and web share one implementation. A remote server adds network latency, which is acceptable with debouncing. The browser handles only syntax highlighting, through CodeMirror grammars. Third-party tiles describe highlighting declaratively and ship no JavaScript, so the CSP holds.

## 8. Security design and threat model

### Assets

Database credentials, SSH keys, query results, history and audit data, and the ability to run statements on production systems.

### Threat model

| Threat | Mitigation |
|---|---|
| Disk theft or a stolen backup of the config directory | Secrets in AES-256-GCM. The master key lives in the OS keychain. Files are mode `0600`. |
| Headless host with no keychain | Argon2id passphrase, or a key file named by `TESSERA_MASTER_KEY_FILE`. Tessera states the weaker protection clearly. |
| Secrets in logs, history, or audit | `slog` handler with redaction. Secret fields have a dedicated type that prints `[redacted]`. `Language.Redact` strips `PASSWORD '...'` from statements before they are stored. Bound values are not logged by default. |
| CSRF | `net/http.CrossOriginProtection` (stdlib, Go 1.25+), plus `SameSite=Strict` cookies |
| DNS rebinding on a localhost server | `Host` header allowlist, always on |
| Other local processes or websites reaching localhost | Default to `127.0.0.1` with a random per-launch token, handed to the browser via a one-time URL |
| Stored XSS from database content | Database values are hostile input. Rendered only as text. CSP: `default-src 'none'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'`. No `{@html}` for data, enforced by a lint rule. |
| SQL or command injection in generated statements | Values always bound. Identifiers through tile quoting. Filter builder is a typed AST. Mongo uses typed BSON and rejects `$where` and `$function`. Redis uses argument arrays, never joined strings. ES builds structured JSON and has no `script` in the filter builder. |
| Raw filter expression | Same privilege as the console, so `viewer` cannot use it |
| SSRF: the server becomes a pivot into the internal network | Only admins create connections. Dial policy denies link-local and metadata addresses (`169.254.169.254`) by default, with an optional allowlist. |
| Malicious database server | `LOAD DATA LOCAL` stays disabled (`allowAllFiles=false`). Strict limits on message size. Cell previews are truncated. |
| Malicious SQLite file | Defensive mode, `trusted_schema` off, and no extensions. A file is still parsed by SQLite in process, so a crafted one can only be refused cleanly, not sandboxed. |
| Web user names a SQLite path | A profile opens any file the `tess` user can read, and `ATTACH` or `VACUUM INTO` can write others, both gated as writes. On loopback that is the user's own access. A non-loopback server passes every tile a file limit in `Env.Files`: SQLite's authorizer refuses `ATTACH`, `VACUUM INTO`, and the directory pragmas, and DuckDB refuses `external`. `--file-dir` adds the one folder profiles may name files in, checked after following links. A plugin built before the limit existed ignores it. The connection form's file picker lists folders through `GET /api/files`, which only a loopback server answers. |
| Man in the middle | Verified TLS by default on new remote profiles, with a visible warning for weak modes. SSH host keys are checked against `known_hosts` with trust on first use, never `InsecureIgnoreHostKey`. |
| Credential stuffing | Argon2id password hashes, rate limits per IP and account, optional OIDC, secure session cookies with server-side revocation |
| Accidental production damage | Environment tags, confirmations, type-to-confirm on tagged production, plan preview |
| Insider abuse | Append-only audit table with a hash chain, recording user, connection, statement, and row counts. The chain makes tampering visible, but it is not tamper-proof against someone with file access; forward to syslog for that. |
| Malicious plugin | Section 3. Signed, hash-pinned and re-checked at each launch, installed only on explicit confirmation, given a scrubbed environment and only its own connections' secrets, and off by default in server mode. Not sandboxed, and the docs say so. |
| Token helper abuse | Config file only in server mode |
| Plugin or npm supply chain | See below |
| Spreadsheet formula injection on export | CSV and XLSX exports neutralize cells starting with `=`, `+`, `-`, `@`, on by default |
| Result spool on disk | Encrypted with an in-memory key, deleted on close, and swept at startup |
| History data on disk | Mode `0600`, retention limits, disable per connection. History is redacted but not encrypted, a deliberate choice so it stays searchable. |

### Secret storage note

Store only the 32-byte master key in the keychain, not whole profiles. `zalando/go-keyring` limits secrets to about 2,560 bytes on Windows and about 3,000 on macOS. On Linux it needs D-Bus and a Secret Service provider, so servers and containers need the fallback.

### Web app defaults

`tess serve` binds to `127.0.0.1`. Binding elsewhere requires TLS or an explicit flag acknowledging a TLS-terminating proxy. It also requires an admin account, and it never ships with a default password. Secure, `HttpOnly`, `SameSite=Strict` cookies. Short-lived sessions with idle timeout. A global read-only mode.

### Supply chain

- `CGO_ENABLED=0`, `-trimpath`, pinned Go toolchain, and `-mod=readonly` for reproducible builds, verified by building twice in CI.
- SBOM (CycloneDX) with each release. Signed SLSA provenance through GitHub attestations, which use Sigstore keyless signing, so no separate `cosign` step is needed.
- `govulncheck` on each supported `GOOS`, because its analysis depends on the target platform. `osv-scanner` for npm.
- `npm ci --ignore-scripts`, a committed lockfile, and a dependency allowlist check in CI that fails on any new direct dependency without a justification entry.
- Fuzz tests for the lexer, wire format, and CSV parser.

## 9. Performance strategy

### Result path

| Stage | Design |
|---|---|
| PostgreSQL | `pgconn.ExecParams` with `ResultReader.NextRow` and text format. Raw bytes pass straight through, avoiding per-value decoding. |
| MySQL | `database/sql` with `sql.RawBytes`. |
| Engine | Batches by row count and bytes (about 1,000 rows or 1 MiB). `Value.Raw` aliases driver buffers until the next call, so copying happens only at the spool boundary. |
| Large cells | Front-ends set `Request.Preview`, and values over 64 KiB come as previews; the tile, the plugin side, or the host cuts them, whichever is first. The driver still reads the whole cell. Exports and the CLI never set it. Key and sorted fields stay whole, for paging and guards. The `Fetcher` facet names a value in a browsed record by an opaque handle, made only when asked for, so `Value` stays 32 bytes, which is not trusted when it comes back; fetching replaces the preview in the cell, so editing and its guard work as for any value. A plan holding a preview is refused. The web app shows and edits up to 1 MiB and downloads the rest; the TUI edits up to 256 KiB. Console results have no handles, so the web app offers only a full export of them. |
| Spool (deferred) | Encrypted chunks, one reader per result, in-memory index of chunk offsets. Default cap: 1M rows or 1 GiB, configurable. |
| Browsing tables | Keyset pagination, no spool. Non-indexed sorts warn the user. `Count` uses an estimate first (`pg_class.reltuples`) and offers an exact count on request. |
| Cancel | `context` everywhere. PostgreSQL uses `CancelRequestContextWatcherHandler`, which sends a server cancel with a deadline fallback. MySQL must issue `KILL QUERY` on a second connection, because cancelling the context only closes the socket and the server may keep working. The pool reserves one connection for this; if the server is at `max_connections`, the user is told. |
| Pooling | Small per-connection pools, with idle close. Console tabs pin a connection only while in a transaction or when the session has state. |

### Targets

These are design targets, not measurements. Nothing has been measured yet, and M0 validates or revises them. Reference hardware: a 4-core laptop with 16 GB RAM and an SSD, database on localhost.

| Metric | Target |
|---|---|
| `tess --version` | under 20 ms |
| TUI first frame | under 100 ms |
| `tess serve` ready | under 150 ms |
| Idle memory: TUI / server | under 30 MB / under 50 MB RSS |
| Binary, stripped | under 45 MB |
| Web first interactive, localhost | under 300 ms. Initial JS under 250 KB gzipped, with editor lazy-loaded |
| Engine overhead on time to first row | under 5 ms above the raw driver |
| Throughput | within 10% of the raw driver on the same query (an absolute rate mostly measures the server; the raw driver reached 216k rows/s on cheap values) |
| Memory while streaming 10M rows | under 64 MB above idle, flat |
| Grid scrolling on 1M rows | at least 55 FPS in Chromium, Firefox, and WebKit, with no blank frames over 100 ms |
| Page fetch latency | p95 under 10 ms |
| Autocomplete, engine | p95 under 20 ms with 10k tables in the catalog |
| Keystroke to popup, localhost | under 50 ms |
| Cancel to UI acknowledgement | under 200 ms |
| Out-of-process tile throughput | within 15% of in-process |

### Benchmarking

- **Engine:** `go test -bench` against a null sink and a fake tile, compared with `benchstat` on each PR. CI fails on a regression over 10%.
- **Integration:** `docker compose` matrix under `//go:build integration`, starting with PostgreSQL 14 to 18, MySQL 8.0 and 8.4, and MariaDB 10.11 and 11.x. Seeded datasets of 1M and 10M rows.
- **Memory:** a test asserts `runtime.ReadMemStats` stays flat while streaming, which catches anything that buffers.
- **Frontend:** Playwright with Chrome tracing for FPS, and equivalent runs in Firefox and WebKit. Scripted scroll over 1M rows. Bundle size budget enforced in CI.
- **Startup and size:** measured with `hyperfine` and file size in CI, tracked over time.
- **Dedicated hardware:** CI runners are noisy, so run full benchmarks nightly on a fixed machine and publish results.

## 10. Repository layout

One Go module for everything that ships in `tess`. The desktop app gets a second module so its cgo and Wails dependencies never reach `tess`.

```text
tessera/
├── go.mod
├── go.work                  # joins root and desktop/
├── cmd/tess/                # main: subcommand dispatch, explicit tile list
├── tile/                    # public plugin contract, stdlib only
│   ├── plugin/              # out-of-process protocol: Serve for plugins, Client for the host
│   └── tiletest/            # conformance suite every tile must pass
├── internal/
│   ├── engine/              # connections, sessions, executor, safety gate
│   ├── spool/               # encrypted result spool
│   ├── plan/                # change-set orchestration, audit hooks
│   ├── meta/                # metadata cache
│   ├── store/               # TOML config, SQLite state, migrations
│   ├── secrets/             # keychain, AES-GCM, Argon2id fallback
│   ├── netx/                # dial policy, SSH chains, known_hosts
│   ├── wire/                # binary page encoding, fuzz tests
│   ├── ioformat/            # CSV, JSON, SQL, XLSX
│   ├── lang/sqlish/         # tolerant lexer, clause tracker
│   ├── plugins/             # install, verify, and launch third-party plugins
│   ├── tiles/
│   │   ├── postgres/
│   │   ├── mysql/
│   │   └── redis/           # MVP validation tile; shipped in Phase 3
│   ├── server/              # HTTP API, auth, CSRF, CSP
│   ├── tui/                 # Bubble Tea app
│   └── cli/                 # non-interactive commands
├── web/                     # SvelteKit app
│   ├── src/lib/{grid,editor,tree,transport,tokens}/
│   ├── build/               # generated; a placeholder index.html is committed so go:embed compiles
│   └── embed.go
├── desktop/                 # Phase 4: own go.mod, Wails v3
├── test/{integration,bench,corpus}/
├── design-spec/
└── .github/workflows/
```

`tiletest` is the key to the abstraction. The same conformance suite (streaming, cancel, tree paging, plan purity, identifier quoting with hostile names) runs on every tile, first-party or third-party.

## 11. Dependencies

### Shipped in `tess`

| Dependency | Why | Alternative rejected |
|---|---|---|
| Go stdlib | `net/http`, `crypto/*`, `database/sql`, `embed`, `log/slog`, `http.CrossOriginProtection` | |
| `golang.org/x/crypto` | SSH client, agent, `known_hosts`, Argon2id. Maintained by the Go team. | |
| `golang.org/x/time/rate` | Login rate limiting. Small, Go team. | Hand-written limiter |
| `github.com/jackc/pgx/v5` | The standard PostgreSQL driver. Exposes `pgconn` for raw streaming, cancel, COPY, and GSS hooks. | `lib/pq`, maintenance mode |
| `github.com/go-sql-driver/mysql` | The standard MySQL driver. TLS, Unix sockets, custom dial, custom auth plugins. | Writing a protocol client |
| `charm.land/bubbletea/v2`, `charm.land/bubbles/v2`, `charm.land/lipgloss/v2` | Required by the brief. Note the v2 module path and API changes (`KeyPressMsg`, no `AdaptiveColor`). | |
| `golang.org/x/term` | Reads passwords without echo, and detects a terminal, in the CLI. Maintained by the Go team. | Per-OS console code |
| `golang.org/x/sys` | `flock` and `LockFileEx`, a lock across processes for `config.toml`, the vault, and the first-use key and salt, so `tess serve` and the CLI never lose each other's changes. Maintained by the Go team, and already required by `x/term` and the SQLite driver. | Lock files made with `O_EXCL`, which a crash leaves behind; calling `kernel32.dll` by hand |
| `modernc.org/sqlite` | Pure-Go SQLite for state and for the SQLite tile, supporting `CGO_ENABLED=0` on all targets. It is the largest binary contributor, so measure it in M0. | `mattn/go-sqlite3` (cgo); `bbolt` (no query or search for history) |
| `github.com/zalando/go-keyring` | OS keychain on all three platforms. Small. | Per-OS code |
| `github.com/BurntSushi/toml` | Human-edited config. No transitive dependencies. | YAML libraries, larger and riskier |
| `github.com/coreos/go-oidc/v3` + `x/oauth2` | OIDC login. Token validation must not be hand-written. Arrives with SSO in v1. | |

### Shipped in plugins from this repository

Official plugins live in `plugins/NAME`, each its own Go module, so their dependencies never reach `tess`. They build against the tessera code in the same commit through a `replace` directive.

| Dependency | Plugin | Why | Alternative rejected |
|---|---|---|---|
| `github.com/arunksoman/tessera` | all | The `tile` contract, the plugin protocol, `sqlish`, and `sqlgen`, from the same commit. A module inside this repository may import its `internal` packages, which keeps one lexer for the safety gate. | A separate repository, which would have to copy the lexer |
| `github.com/duckdb/duckdb-go/v2` | `duckdb` | The official DuckDB driver. It links prebuilt static DuckDB libraries for Linux, macOS, and Windows, so users install nothing else. Needs cgo, which is why DuckDB is a plugin. | A pure-Go DuckDB, which does not exist; shelling out to the `duckdb` CLI, which loses types, streaming, and cancel |

**Deliberately excluded from the brief's suggestions:**

- **`huh`:** `bubbles` inputs were enough to render `Form` as a TUI form, so it was dropped.

- **Glamour:** brings a Markdown and syntax-highlighting tree for showing help text. Plain styled text is enough.
- **Gum:** a shell tool, not a library.
- **`cobra`:** stdlib `flag` with a small dispatcher is enough. Revisit if shell completions become a priority.

### Later, per phase

| Dependency | Phase | Note |
|---|---|---|
| `github.com/jcmturner/gokrb5` | v1.x | Pure-Go Kerberos |
| `github.com/redis/go-redis/v9` | 3 | Sentinel and Cluster support justify it |
| `go.mongodb.org/mongo-driver/v2` | 3 | No realistic alternative |
| Elasticsearch | 3 | **No client library.** It is HTTP and JSON, so `net/http` is enough |
| `github.com/wailsapp/wails/v3` | 4 | Desktop module only |

XLSX export is write-only, around 200 lines on `archive/zip` and `encoding/xml`, so no `excelize`. Import from XLSX is deferred.

### Frontend

| Runtime | Why |
|---|---|
| `svelte` | UI |
| `@codemirror/{state,view,commands,language,autocomplete,lint,search,lang-sql,lang-json}` and `@lezer/*` | Editor |
| `sql-formatter` | Format SQL in the editor, PostgreSQL and MySQL dialects; a correct formatter needs a real tokenizer, so not hand-written. Loaded on first use |

Build-time only: `@sveltejs/kit`, `@sveltejs/adapter-static`, `@sveltejs/vite-plugin-svelte` (Kit's required peer), `vite`, `typescript`, `svelte-check` (type checks `.svelte` files), `playwright` and `axe-core` (browser and accessibility checks, in their own package in `web/e2e`).

Excluded: Tailwind (design tokens in CSS variables suffice), component libraries, icon libraries (a small inline SVG set), and date libraries (`Intl`).

### Documentation site

`docs/` is built into static pages for GitHub Pages and ships nothing in `tess`.

| Build-time | Why |
|---|---|
| `astro`, `@astrojs/starlight` | Static docs with search, sidebar, and light and dark themes out of the box; Fumadocs' Astro integration was at 0.3 with no docs and needs React |
| `@astrojs/markdown-remark` | Starlight's required peer, and the processor that runs the site's remark plugin for versions and links |
| `sharp` | Astro's image service: screenshots become responsive WebP |
| `astro-mermaid`, `mermaid` | Diagrams written as text, rendered in the reader's theme |
| `@iconify-json/logos` | Database and tool logos for architecture diagrams, a subset bundled so pages fetch no icons at run time |

### Tests only

Standard `testing`, `docker compose`, `benchstat`, `hyperfine`. No assertion framework.

## 12. Branding and design system

### Logo

A 3×3 grid of slightly irregular square tiles with visible grout gaps. The top row and center column are in color and form a **T**. The other tiles are neutral. One tile sits slightly rotated, which gives a handmade mosaic feel and a recognizable mark at large sizes. At 16px the mark simplifies to the T alone with no rotation. In the terminal it renders as block characters.

### Color

Named after mosaic materials. Every foreground below was computed against both background and surface colors and meets 4.5:1 (WCAG AA).

| Token | Light | Dark | Use |
|---|---|---|---|
| Plaster (background) | `#F7F5F0` | `#14161A` | App background, also the "grout" between panes |
| Surface | `#FFFFFF` | `#1C1F25` | Panels, grid |
| Text | `#1C1F24` | `#E7E9EC` | Body |
| Muted | `#5B616B` | `#9BA1AB` | Secondary text |
| Lapis (accent) | `#2F5DA8` | `#7AA5EB` | Focus, primary action, tile option |
| Verdigris | `#0F766E` | `#4FC4B5` | Tile option |
| Ochre | `#8F5606` | `#E0B04A` | Tile option |
| Terracotta | `#A84A24` | `#E88D67` | Tile option |
| Porphyry | `#7B3FA0` | `#BE8FE0` | Tile option |
| Slate | `#52606D` | `#9AA8B5` | Tile option |
| Danger | `#B3261E` | `#F2726A` | Destructive actions, production |
| Warning | `#8A5A00` | `#E5B84B` | Staging, caution |
| Success | `#1B7339` | `#5CC98A` | Applied, connected |

The production banner is white on `#B3261E` (6.5:1). Danger is reserved and is not a tile color, so a tile can never be mistaken for a production warning. Terracotta sits fairly close to Danger, so the environment state always comes with a text label.

### Tiles as identity

Each connection gets a tile: color and glyph, with defaults by plugin and user override. The tile appears in the tree, tab, status bar, and palette, so a user always sees which database a tab belongs to. **Color is never the only signal:** every tile also has a glyph and a label, and each environment tag has text in the TUI.

The web app does not show environment names. Instead each connection can have a colour from a fixed palette (red, orange, yellow, green, cyan, blue, purple, pink), stored by name as `color` in the profile. What a colour means is up to the user. The environment tag still drives the safety rules, so a production connection asks for its name before a write in every front-end, and the confirmation dialog says why.

### Typography and layout

- **UI:** Inter (variable, subsetted, self-hosted). **Code and data:** JetBrains Mono, with tabular numerals for numeric columns. Both are OFL-licensed, and no font CDN is used.
- **Spacing:** 4px base. Density modes with 24, 28, and 32 px grid rows, defaulting to 28.
- **Radius:** small (4px), echoing tile edges. Hairline borders, not shadows. Panes are separated by a thin plaster gap, a subtle mosaic reference with no decoration.
- **Motion:** under 120 ms, and only for orientation. Respects `prefers-reduced-motion`.

Tokens are one JSON source generating CSS variables and a Lip Gloss theme, so web and TUI cannot drift.

Light and dark are both required for all frontend work. The theme follows the system by default, and a manual light, dark, or system choice persists without flashing on load.

### Across surfaces

| Element | Web / desktop | TUI |
|---|---|---|
| Tile | SVG glyph on a colored square | `▚` or a plugin glyph, colored |
| Environment | Connection colour chosen by the user, on tabs, the sidebar, and the footer; no environment text | Full-width colored status line with label |
| Panes | Resizable, plaster gaps | Split panes, rounded borders |
| Color | Theme tokens | Truecolor, degraded to 256 and 16 colors; `NO_COLOR` respected. Lip Gloss v2 drops `AdaptiveColor`, so query the background through Bubble Tea and choose the theme. |

### Shared keyboard map

One action registry drives the palette, menus, and help in all front-ends. A terminal fallback exists where the primary key cannot reach the app. Bubble Tea v2 can use enhanced keyboard protocols where the terminal supports them.

| Action | Web / desktop | TUI |
|---|---|---|
| Command palette | `Ctrl/Cmd+K` | `Ctrl+K` |
| Run statement | `Ctrl/Cmd+Enter` | `Ctrl+Enter`, fallback `F5` |
| Cancel query | `Esc` while running | `Esc` |
| New tab | `Alt+T` (`Cmd+T` on desktop) | `Alt+T` |
| Close tab | `Alt+W` (`Cmd+W` on desktop) | `Alt+W` |
| Next / previous tab | `Alt+]` / `Alt+[` | same |
| Switch connection | `Ctrl/Cmd+Shift+C` | `Alt+C` |
| Apply pending edits | `Ctrl/Cmd+S` | `Ctrl+S` |
| Focus tree / editor / grid | `Alt+1` / `Alt+2` / `Alt+3` | same |

### Accessibility

WCAG AA as a CI gate through axe. Full keyboard operation of the grid (arrow keys, `Enter` to edit, `Esc` to cancel, following the ARIA grid pattern). Visible focus rings. Every empty, error, and loading state is designed: empty says what to do next, an error shows the database's own message and code plus a suggestion, and loading shows row progress and a cancel button rather than a spinner.

## 13. Roadmap

Effort estimates assume one to two experienced full-time engineers and are rough. They need revisiting after M0.

### M0: Spikes (3 to 4 weeks)

Every item can change the design, so these run before anything else.

- Grid prototype: 1M rows at target frame rate on Chromium, Firefox, and WebKitGTK, with screen reader checks.
- Streaming path, PostgreSQL and MySQL to spool to browser, measured against targets. Includes MySQL cancel through `KILL QUERY`.
- Binary size with `modernc.org/sqlite` and the Charm stack.
- Wails v3: reuse the handler, and test streaming and events through the asset handler.
- Strict CSP with CodeMirror and SvelteKit output.
- Verify † items: MySQL original table metadata, `parsec`, `huh/v2`, Windows SSH agent pipe through `os.OpenFile`.

**Exit:** targets confirmed or revised, and this document updated.

### Phase 1, MVP (about 3 to 4 months)

- MySQL and PostgreSQL tiles; TCP, socket, TLS, SSH, password auth, token helper.
- Saved profiles, keychain, multiple connections.
- `tess connect` and profile management, TUI with tree, editor, and grid. (A scriptable `tess query` shipped first and was removed in v0.6.4: SQL runs in the TUI and the web app.)
- `tess serve`, single admin, localhost by default.
- Editor with autocomplete, tabs, history, cancel, explain as text.
- Browse with sort and filter. Editing with preview, apply, and rollback.
- CSV and JSON export. Read-only mode, env tags, confirmations, audit log.
- **Internal Redis tile** (tree, browse, edit, TTL) that is not released, to test the contract.

**Exit:** daily use by the authors on real databases, and a public alpha.

### Phase 2, v1 (about 4 to 6 months)

- Full `Actions`: DDL, table designer, users and grants, routines, triggers.
- Insight panels: processes, kill, variables, sizes.
- FK jump, form view, bulk edit, duplicates, visual filter builder.
- Import with streaming; SQL and XLSX export; `pg_dump` and `mysqldump` helpers.
- Plan tree view, saved queries, command palette, full TUI forms.
- Single administrator on a server, with a Helm chart. Multi-user (accounts, OIDC, roles, rate limits) comes after 1.0.
- Kerberos for PostgreSQL. Signed releases.

**Exit:** v1.0.

### Phase 3, NoSQL (about 4 to 6 months)

- Pulled forward before 1.0, as official plugins: ClickHouse, then MongoDB, then Elasticsearch/OpenSearch. The [roadmap](https://github.com/arunksoman/tessera/issues/85) holds the order. The SQLite tile was pulled forward into Phase 2. Redis comes after 1.0.
- Per-language editors and JSON tree. Per-type Redis editors, with Redis.
- Freeze `tile` at `v1`. The out-of-process host, signing, and install were built early, in Phase 1.

**Exit:** a third-party tile passes `tiletest` out of process within the 15% gate.

### Phase 4, Desktop (about 2 to 3 months)

- Tessera Desktop on Wails v3 with native menus, file dialogs, and auto-update.
- Signing and notarization for all platforms.

### Beyond

Query sharing and charts from Redash, ER diagrams, a Cassandra tile, and data diff. These stay out until after Phase 3, so they cannot bend the core.

## 14. Risks and open questions

### Risks

| Risk | Likelihood | Impact | Mitigation |
|---|---|---|---|
| Admin scope never ends (phpMyAdmin has 20+ years of features) | High | High | `Actions` as data, and a ranked list. Cut by usage data, not by parity. |
| Custom grid misses targets or accessibility | Medium | High | First spike in M0. Fallback: canvas plus a parallel accessible table view. |
| Contract is wrong for NoSQL | Medium | High | `v0` until the ClickHouse, MongoDB, and Elasticsearch plugins have proved it |
| Classifier misses a dangerous statement | Medium | High | Default-deny, corpus and fuzz tests. Documented as a guardrail, not a boundary. |
| Tessera becomes a credential honeypot if `tess serve` is exposed | Medium | Critical | Safe defaults, audit, external review |
| WebKit performance differs from Chromium | Medium | Medium | Test on WebKit from M0 |
| Binary exceeds target | Medium | Low | Measure in M0, and drop `huh` or swap SQLite if needed |
| A pinned dependency goes unmaintained | Low | Medium | Few dependencies, isolated behind tile and store interfaces |
| Name conflict | Medium | Low | "Tessera" is used by other projects, including a Consensys privacy manager and a transparency-log library. No trademark search has been done. Check before publicly announcing. |

### Decisions made

1. **Module path:** `github.com/arunksoman/tessera`.
2. **License:** MIT.
3. **`tess serve`:** a localhost tool first, becoming a team service in the team-server phase of [task.md](task.md).
4. **Oldest supported servers:** PostgreSQL 14+, MySQL 8.0+, MariaDB 10.11+.
5. **Name:** "Tessera" accepted.

### Open questions

1. **Team and timeline.** Is this one person, or a team? It changes how much of Phase 2 is realistic. *Default: 1 to 2 engineers.*
2. **Query sharing.** Redash is in your list, but sharing and charts are not in the Phase 1 scope. *Default: post-v1.*
