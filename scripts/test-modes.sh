#!/bin/sh
# Tests every documented connection mode: Unix sockets, TLS modes, client certificates, and
# password plugins. Each test binary runs inside a database image and starts the server itself,
# so it needs only Docker and Go, and leaves nothing behind. VERBOSE=1 names every mode.
set -eu
cd "$(dirname "$0")/.."

docker compose --profile matrix build mariadb mariadb-oldest
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
arch=$(docker version --format '{{.Server.Arch}}')
for tile in postgres mysql; do
	GOOS=linux GOARCH=$arch CGO_ENABLED=0 go test -c -tags modes -o "$out/$tile" "./internal/tiles/$tile"
done
chmod -R a+rx "$out"

src=$out
if command -v cygpath >/dev/null 2>&1; then src=$(cygpath -m "$out"); fi # Git Bash on Windows

# run IMAGE USER TILE
run() {
	echo "== $1"
	MSYS_NO_PATHCONV=1 docker run --rm --user "$2" --entrypoint "/modes/$3" -e HOME=/tmp -e TMPDIR=/tmp -w /tmp \
		-v "$src:/modes:ro" "$1" -test.run 'TestModes$' ${VERBOSE:+-test.v}
}
run postgres:18-alpine postgres postgres
run postgres:14-alpine postgres postgres
run mysql:8.4 mysql mysql
run mysql:8.0 mysql mysql
run tessera/mariadb:11.4-alpine mysql mysql
run tessera/mariadb:10.11-alpine mysql mysql
