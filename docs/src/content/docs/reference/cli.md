---
title: CLI reference
description: Every tess command and flag.
sidebar:
  order: 1
---

Flags may come before or after positional arguments. `tess help` prints a summary. Exit codes: `0` success, `1` error, `2` usage error, `3` refused by a safety check. `Ctrl+C` or `SIGTERM` at a password prompt turns echo back on and exits `130` or `143`.

## tess profile add

```
tess profile add NAME --tile TILE [flags]
```

Saves a new connection profile. Names use letters, digits, `_`, `.`, and `-`. A name that another profile has is refused unless `--replace` is given.

| Flag | Meaning |
|---|---|
| `--tile TILE` | `postgres`, `mysql`, `sqlite`, or an installed plugin. Required. |
| `--host H` | Host name or address (PostgreSQL also accepts a socket directory) |
| `--port N` | Port |
| `--socket PATH` | Unix socket (MySQL and MariaDB) |
| `--user U` | User |
| `--database D` | Database |
| `--set KEY=VALUE` | Any other field of the tile's connection form. Repeatable. |
| `--tls MODE` | `sslmode` on PostgreSQL, `tlsmode` on MySQL |
| `--env production` | Tag as production: every write needs typed confirmation |
| `--read-only` | Refuse writes, and ask the server to enforce read-only |
| `--no-history` | Keep no statement history; writes are still audited |
| `--password-stdin` | Read the password from standard input (without echo on a terminal) and store it encrypted |
| `--replace` | Replace a profile of the same name. Its stored secrets are dropped, so they never reach the new host. |

Weak settings, such as TLS that does not verify, print warnings.

## tess profile list

Prints one line per profile: name, tile, host, and `[production]` or `[read-only]` tags.

## tess profile rm NAME

Deletes the profile and every secret stored for it, even when the plugin it was for is not installed.

## tess connect NAME

Connects, pings, and prints how long it took. Times out after 15 seconds.

## tess query

```
tess query -c NAME [-f table|csv|json] [--yes] [--raw] [--timeout 30s] [SQL]
```

Runs SQL given as an argument, or read from standard input when none is given. A script runs statement by statement in one session, after the whole script passes the safety gate.

| Flag | Meaning |
|---|---|
| `-c NAME` | Profile. Required. |
| `-f FORMAT` | `table` (default), `csv`, or `json` |
| `--yes` | Answer yes to every confirmation, printing each one to standard error |
| `--raw` | In CSV, keep cells starting with `=`, `+`, `-`, or `@` as they are instead of neutralizing them |
| `--timeout DURATION` | Cancel on the server after this long, such as `30s` or `5m` |

`Ctrl+C` cancels the running statement on the server. Rows go to standard output; `N rows affected` and prompts go to standard error. Without a terminal, or when SQL comes from standard input, statements that need confirmation are refused (exit 3) unless `--yes` is given.

## tess history

```
tess history -c NAME [-n 20]
tess history clear [-c NAME]
```

Prints the newest statements for a profile: time, `ok` or `error`, duration in milliseconds, and the redacted statement. `clear` deletes one profile's history, or all of it without `-c`.

## tess audit

```
tess audit verify
tess audit clear [--yes]
```

`verify` checks the hash chain of the audit log and prints how many entries it holds, or fails if an entry was changed or removed. If the log was cleared, it also prints who cleared it, when, and how many entries went.

`clear` deletes every audit entry and starts a new chain whose first entry records the clearing. It asks first; without a terminal it needs `--yes`.

## tess tui

```
tess tui [NAME]
```

Opens the terminal UI, on a profile or on the connection picker. Needs a terminal. See [The terminal UI](/guides/tui/).

## tess serve

```
tess serve [--addr HOST:PORT] [--tls-cert FILE --tls-key FILE] [--behind-proxy] [--allow-host NAME]... [--file-dir DIR] [--no-browser]
```

| Flag | Meaning |
|---|---|
| `--addr HOST:PORT` | Listen address. Default `127.0.0.1:0`, a free port on loopback that is not blocked by browsers. |
| `--tls-cert FILE`, `--tls-key FILE` | Serve HTTPS with this PEM certificate and key |
| `--behind-proxy` | A TLS-terminating proxy sits in front, so plain HTTP on a non-loopback address is allowed |
| `--allow-host NAME` | Also accept `NAME` in the `Host` header. Repeatable. |
| `--file-dir DIR` | Let connections open files, such as SQLite databases, only in `DIR` |
| `--no-browser` | Print the sign-in link without opening a browser |

A non-loopback address needs TLS or `--behind-proxy`. See [Run tess serve on a server](/guides/deploy/).

`Ctrl+C` or `SIGTERM` stops it, cancelling running statements on the server, and it exits `0`. If a request has still not ended 5 seconds later, it exits `1` without waiting for it.

## tess plugin

| Command | Meaning |
|---|---|
| `tess plugin install NAME [--from SOURCE]` | Install a plugin. Without `--from`, looks the name up in `config.toml`, then in the official index. |
| `  --sha256 HEX` | Also require the binary to have this hash |
| `  --allow-unsigned` | Allow a descriptor or binary with no signature |
| `  --force` | Replace an installed plugin |
| `  --allow-downgrade` | With `--force`, allow an older or incomparable version |
| `  --yes` | Do not ask; required without a terminal |
| `  --serve` | Also let `tess serve` load plugins, like `tess plugin serve on` |
| `tess plugin list` | Installed plugins: name, version, stability, signer, source |
| `tess plugin remove NAME` | Uninstall |
| `tess plugin verify [NAME]` | Check installed binaries against their pinned hashes |
| `tess plugin serve [on\|off]` | Let `tess serve` load plugins, stop it, or show the setting |
| `tess plugin trust PUBLISHER KEY` | Trust a publisher's Ed25519 public key; the official key is trusted already |
| `tess plugin untrust PUBLISHER` | Stop trusting it |
| `tess plugin keys` | List trusted publishers |
| `tess plugin keygen --out FILE` | Create a signing key; prints the public key |
| `tess plugin sign --key FILE DESCRIPTOR` | Write `DESCRIPTOR.sig` |

See [Installing plugins](/guides/plugins/) and [Publishing a plugin](/plugins/publishing/).

## tess version

Prints `tess VERSION`. Development builds print the commit too.
