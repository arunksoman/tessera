# Security policy

Tessera holds database credentials and runs statements against production systems, so security reports get priority.

## Reporting a vulnerability

**Do not open a public issue.** Report privately through [GitHub security advisories](https://github.com/arunksoman/tessera/security/advisories/new).

Please include:

- the affected version (`tess version`) and component: CLI, TUI, `tess serve`, a tile, or a plugin
- steps to reproduce, or a proof of concept
- the impact as you see it

You should get an acknowledgement within 7 days. Once the issue is confirmed, a fix is prepared in a private fork, released, and the advisory is published with credit to you, unless you prefer to stay anonymous. Please keep the details private until then.

## Supported versions

Tessera is in early development. Only the latest release of `tess` (`v*` tags) and of each official plugin (such as `duckdb-v*`) gets security fixes. Upgrade before reporting if you can.

## Scope

In scope, for example:

- secrets reaching logs, history, audit, errors, or other processes
- bypassing the safety gate, confirmations, read-only mode, or edit plans
- cross-site requests, DNS rebinding, XSS, or token leaks in `tess serve`
- SQL injection in generated browse, edit, or structure statements
- TLS falling back to weaker verification than configured
- plugin signature, hash pinning, or install consent being bypassed
- a malicious database server, database file, or exported file attacking the user

Known limits, which are not vulnerabilities by themselves, are listed in the [security model](https://arunksoman.github.io/tessera/project/security/#limits-stated-plainly): classification is a guardrail, plugins are not sandboxed, and `tess serve` has no user accounts yet.

## Verifying releases

Each release ships SHA-256 checksums, a CycloneDX SBOM, and signed SLSA provenance:

```sh
sha256sum --check --ignore-missing sha256sums.txt
gh attestation verify tess_<version>_linux_amd64.tar.gz --repo arunksoman/tessera
```
