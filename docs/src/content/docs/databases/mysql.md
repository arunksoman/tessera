---
title: MySQL and MariaDB
description: Connect to MySQL 8.0 and newer and MariaDB 10.11 and newer, TLS modes, sockets, and what Tessera supports.
sidebar:
  order: 2
---

The `mysql` tile is built into tess and serves both MySQL and MariaDB. It is tested against MySQL 8.0 and 8.4, and MariaDB 10.11 and 11.4.

```sh
tess profile add shop --tile mysql --host db.example.com --user shop --database shop --password-stdin
```

## Connection fields

| Field | Flag | Default | Meaning |
|---|---|---|---|
| `host` | `--host` | `127.0.0.1` | Host name or address |
| `socket` | `--socket` | | A Unix socket path, used instead of `host` and `port` |
| `port` | `--port` | `3306` | |
| `user` | `--user` | | Required |
| `password` | `--password-stdin` | | Stored encrypted in the vault |
| `database` | `--database` | | Optional: without it, the tree lists every database you can see |
| `tlsmode` | `--tls` | `VERIFY_IDENTITY` | `DISABLED`, `PREFERRED`, `REQUIRED`, `VERIFY_CA`, or `VERIFY_IDENTITY` |
| `tlsca` | `--set` | | CA certificate file |
| `tlscert`, `tlskey` | `--set` | | Client certificate and key |

## TLS

tess defaults to `VERIFY_IDENTITY`: encrypted, with the certificate checked against a trusted CA and the host name. Weaker modes print a warning.

```sh
tess profile add local --tile mysql --host 127.0.0.1 --user root --tls DISABLED --password-stdin
tess profile add sock --tile mysql --socket /run/mysqld/mysqld.sock --user me --password-stdin
```

## Tested connection modes

Each is tested against a real MySQL 8.0 and 8.4 and MariaDB 10.11 and 11.4, including that it is refused when it should be:

- Unix socket, on MariaDB also with `unix_socket` authentication.
- All five TLS modes, with a trusted CA, an untrusted CA, and a certificate for another host.
- Client certificates, with `REQUIRE X509` and `REQUIRE SUBJECT`.
- `caching_sha2_password` and `sha256_password` on MySQL, `ed25519` on MariaDB, and `mysql_native_password`, with and without TLS.

Not tested: `PREFERRED` falling back to a server without TLS, encrypted client keys, MySQL's `auth_socket`, LDAP, Kerberos, and cloud login tokens.

## What works

- **Tree:** databases, then tables, views, and routines with their parameters.
- **Browse and edit,** with the same conflict checks as every tile.
- **Designer:** columns (including `auto_increment` and other attributes, kept when a column is restated), indexes including full-text, foreign keys, and triggers. MySQL commits each DDL statement on its own, so the preview warns that a structure change is not atomic.
- **Cancel:** `KILL QUERY` on a second connection. Closing the client socket is not enough on MySQL: the statement would keep running.
- **Read-only:** sessions set `SET SESSION TRANSACTION READ ONLY`.
- **Sessions** are discarded when they close rather than reset, so `sql_mode`, `FOREIGN_KEY_CHECKS`, `USE`, user variables, temporary tables, and `GET_LOCK` never reach the next session. Each SQL tab and each page of a browsed table connects anew, which takes a few milliseconds on a local server.
- **Transactions:** the transaction badge follows the server's own status, so it knows when a deadlock rolled the transaction back.
- **Scripts:** `DELIMITER` lines work as in the `mysql` client, for procedure and trigger bodies.

Browsing shows `FLOAT` and `DOUBLE` values as the server's text for their exact value, so a `DOUBLE` shows as `1e20` or `0.1`. `FLOAT` is single precision, and the `mysql` client rounds it to six digits, which hides the value it holds: a `FLOAT` set to `0.1` shows as `0.10000000149011612`. Showing the whole value lets an edit check against it and lets pages sorted by that column continue exactly.

### Tables without transactions

MyISAM, Aria, MEMORY, and other engines without transactions cannot roll back. On such a table, edits and imports apply one statement at a time: the edit preview says so, and when a change conflicts or an import fails, the message says which changes or how many records before it stay applied. An import sends up to 500 records per `INSERT`, and when the server refuses one, MySQL keeps the records of that statement before the bad one, so the message says that some of the failing batch may stay too. tess reads the table's engine, through `information_schema.ENGINES`, each time it plans an edit or an import batch, so a table changed with `ALTER TABLE ... ENGINE` is planned for its new engine. A view, or a table whose engine cannot be read, counts as unable to roll back.

## Hardening

The driver is configured field by field, never from a DSN string you supply. `LOAD DATA LOCAL INFILE` is always off, so a malicious server cannot read your files; cleartext and old-style passwords are refused; and multi-statement packets are off, so tess sends one statement at a time.
