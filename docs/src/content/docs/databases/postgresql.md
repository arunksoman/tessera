---
title: PostgreSQL
description: Connect to PostgreSQL 14 and newer, TLS modes, sockets, and what Tessera supports.
sidebar:
  order: 1
---

The `postgres` tile is built into tess. It is tested against PostgreSQL 14 and 18.

```sh
tess profile add app --tile postgres --host db.example.com --user app --database app --password-stdin
```

## Connection fields

| Field | Flag | Default | Meaning |
|---|---|---|---|
| `host` | `--host` | `127.0.0.1` | Host name, address, or a Unix socket directory such as `/var/run/postgresql` |
| `port` | `--port` | `5432` | |
| `user` | `--user` | | Required |
| `password` | `--password-stdin` | | Stored encrypted in the vault |
| `database` | `--database` | | Required |
| `sslmode` | `--tls` | `verify-full` | `disable`, `allow`, `prefer`, `require`, `verify-ca`, or `verify-full` |
| `sslrootcert` | `--set` | | CA certificate file, for a private CA |
| `sslcert`, `sslkey` | `--set` | | Client certificate and key, for certificate authentication |

## TLS

tess defaults to `verify-full`: the connection is encrypted, the certificate must chain to a trusted CA, and its name must match the host. The PostgreSQL driver's own default, `prefer`, silently falls back to plaintext, so tess never uses it unless you ask, and warns when you do.

```sh
# a private CA
tess profile add app --tile postgres --host db.internal --user app --database app \
  --set sslrootcert=/etc/ssl/internal-ca.pem --password-stdin

# a local database without TLS
tess profile add dev --tile postgres --host 127.0.0.1 --user postgres --database dev --tls disable --password-stdin
```

## Tested connection modes

Each is tested against a real PostgreSQL 14 and 18, including that it is refused when it should be:

- Unix socket, with peer and SCRAM authentication.
- All six `sslmode` values, with a trusted CA, an untrusted CA, and a certificate for another host. `require` with a CA checks it, as in libpq.
- Client certificates, alone (`cert`) and with a password.
- SCRAM and MD5 passwords.

Not tested: encrypted client keys, LDAP, PAM, RADIUS, GSSAPI, and cloud login tokens.

## What works

- **Tree:** schemas, then tables, views, and functions with their parameter types.
- **Browse and edit:** keyset paging on the primary key; sort and filter on the server; edits in one transaction, matched by key and old values.
- **Designer:** columns, indexes, foreign keys, and triggers. DDL runs inside the transaction, so a failed change leaves nothing behind.
- **Cancel:** a server-side cancel request, so `Esc` or `Ctrl+C` stops the query on the server.
- **Read-only:** sessions set `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY`.
- **Failed transactions** can only roll back. PostgreSQL answers `COMMIT` with a rollback and no error; tess reports it as an error, so it never looks committed.
- **Explain:** `EXPLAIN` as text or JSON in the TUI.
- **Language:** the lexer understands dollar-quoted bodies, nested block comments, and quoted identifiers, so scripts split correctly and a function body between `$$` marks stays one statement.
- **Values:** `numeric`, `bigint`, and the rest stay exact; arrays and JSON come back as text.
- **Binary:** `bytea` values are their bytes, not the `\x…` hex text PostgreSQL sends, so they edit, filter, and export as bytes, under either `bytea_output` setting. An SQL export writes them as `'\x…'` literals. Before v0.6.2, an SQL export of a `bytea` column held the hex text encoded a second time, so loading it stored different bytes; export those tables again.

Connection settings are passed field by field through an allowlist, never as a connection string you supply, and the password is set after parsing, so it cannot appear in a parse error.

## COPY and pg_dump files

`COPY` to or from a file on the server works as the server allows, which needs superuser or the `pg_read_server_files` and `pg_write_server_files` roles. `COPY ... FROM STDIN` and `COPY ... TO STDOUT` stream their data through the client, which tess does not do, so it refuses them with an error and the session goes on working:

- To load a CSV or JSON file into a table, use **Import data…** on the table in the web app, or psql's `\copy`.
- To get rows out, run the query, such as `SELECT * FROM t` instead of `COPY t TO STDOUT`, and export the result.

A plain-format `pg_dump` file holds its rows as `COPY ... FROM stdin` blocks, so load it with `psql -f dump.sql`, not in a SQL tab. `pg_dump --inserts` writes `INSERT` statements instead; recent versions of `pg_dump` also write psql commands such as `\restrict`, which a SQL tab cannot run, so remove those lines before running the file in tess.
