---
title: The command line
description: Manage profiles, check connections, read history, and manage plugins from the shell with tess.
sidebar:
  order: 3
---

The `tess` command line manages what the [terminal UI](/guides/tui/) and the [web app](/guides/web/) use: profiles, history, the audit log, and plugins. SQL runs in those two. Every command is listed in the [CLI reference](/reference/cli/); this page shows how they fit together.

## Guided command line

Run `tess` with no arguments in a terminal and it guides you through a command. Type to filter the choices, for example `pro` for `profile`, then pick with the arrow keys and `Enter`; `Tab` completes. tess then asks for what the command needs, listing the choices it knows: saved connections, database types, TLS modes, installed plugins, and trusted publishers. `Esc` goes back a step, and `Ctrl+C` quits without running anything.

For `profile add`, the questions are the fields of the chosen database's form, so a plugin's fields are asked too. The password is typed without echo and stored encrypted. Other secret fields, such as a plugin's token, are set in the TUI or the web app.

Every step shows the command built so far, and tess prints the whole command before it runs it, with `--password-stdin` in place of the password, so you can script it next time:

```
tess profile add app --tile postgres --host db.example.com --user app --password-stdin --database app
```

Confirmations still apply: `profile rm` asks before it deletes, `profile add` asks before it replaces a saved connection of the same name, and `plugin install` and `audit clear` ask as they do when typed. Without a terminal, with output redirected, or with any arguments, nothing is asked, so scripts work as before.

## Profiles

A profile is a saved connection. Add one with the database's tile and its fields:

```sh
tess profile add app --tile postgres --host db.example.com --user app --database app --password-stdin
tess profile add shop --tile mysql --socket /run/mysqld/mysqld.sock --user shop --database shop --password-stdin
tess profile add notes --tile sqlite --set path=./notes.db
tess profile add warehouse --tile duckdb --set path=warehouse.duckdb      # a plugin
```

- `--host`, `--port`, `--user`, `--database`, and `--socket` set the common fields. `--set KEY=VALUE` sets any other field of the database's form, such as `sslrootcert` or `path`. The fields of each database are on its page under [Databases](/databases/postgresql/).
- `--tls MODE` sets the TLS mode: `sslmode` on PostgreSQL, `tlsmode` on MySQL. New profiles verify the server's certificate and name by default, and tess warns about weaker modes.
- `--password-stdin` reads the password from standard input, without echo on a terminal, and stores it encrypted. Passwords are never accepted as flags, so they cannot leak into shell history or process lists.
- `--env production` tags the profile as production: every write asks for confirmation.
- `--read-only` refuses writes, and asks the server to enforce read-only too.
- `--no-history` keeps no statement history. Writes are still audited.

Running `profile add` with an existing name is refused, so a profile is never replaced by accident. To replace it, add `--replace`; the old profile's stored password is dropped, so give the new one with `--password-stdin`. Profile names use letters, digits, `_`, `.`, and `-`.

```sh
tess profile list         # name, tile, host, and tags
tess profile rm app       # also deletes its stored passwords
tess connect app          # check that it connects, and how long it takes
```

## Running SQL

SQL runs in `tess tui` and `tess serve`, which share the same safety gate, history, and audit:

```sh
tess tui app       # the terminal UI, connected to app
tess serve         # the web app
```

Both export a result or a whole table as CSV, JSON, or JSON Lines, streaming every row to the file: `Alt+E` in the TUI, the export menu in the web app.

`tess query` was removed in v0.6.4. For scripts, migrations, and pipelines, use the database's own client, such as `psql`, `mysql`, `sqlite3`, or `duckdb`. The web app's SQL tab takes scripts of up to about 4 MiB; load larger files with the database's client.

## History and audit

```sh
tess history -c app          # the last 20 statements: time, status, duration, statement
tess history -c app -n 100
tess audit verify            # check the audit log's hash chain
tess history clear -c app    # delete a connection's history
tess audit clear             # delete the audit log; verify then reports the clearing
```

History is redacted: passwords in statements such as `ALTER USER ... PASSWORD '...'`, and connection strings with a password, are removed before anything is stored. See [History and audit](/guides/safety/#history-and-audit).

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Error, such as a connection failure |
| `2` | Usage error: an unknown command or a bad flag |
| `3` | Declined: you answered no at a confirmation, such as `tess audit clear` |
