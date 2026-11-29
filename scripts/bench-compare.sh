#!/bin/sh
# Compares benchmarks between a base commit and the working tree, and fails on a regression over
# 10%. Usage: scripts/bench-compare.sh [BASE]   (default origin/main)
#
# The two sides run in turns on the same machine, so a slow spell hits both. benchstat reports a
# change only when it is significant, and a regression must show on a second, independent
# measurement too, because a shared runner can drift for longer than one run.
set -eu
cd "$(dirname "$0")/.."

base=${1:-origin/main}
rounds=${ROUNDS:-10}
limit=${LIMIT:-10}
benchstat=golang.org/x/perf/cmd/benchstat@v0.0.0-20261117185222-4febdb082b2c

tmp=$(mktemp -d)
trap 'git worktree remove --force "$tmp/base" >/dev/null 2>&1 || true; rm -rf "$tmp"' EXIT
git worktree add -q --detach "$tmp/base" "$base"

build() { # DIR OUT: one test binary per package that has benchmarks
	mkdir -p "$2"
	(cd "$1" && git grep -l '^func Benchmark' -- '*_test.go' ':!plugins' | xargs -r -n1 dirname | sort -u) | while read -r pkg; do
		(cd "$1" && go test -c -o "$2/$(echo "$pkg" | tr / _).test" "./$pkg")
	done
}
run() { # BINARIES OUT
	for bin in "$1"/*.test; do
		"$bin" -test.run '^$' -test.bench . -test.benchmem -test.benchtime "${BENCHTIME:-200ms}" >>"$2" || return 2
	done
}
measure() {
	: >"$tmp/base.txt"
	: >"$tmp/head.txt"
	i=0
	while [ $i -lt "$rounds" ]; do
		run "$tmp/bin/base" "$tmp/base.txt" || return 2
		run "$tmp/bin/head" "$tmp/head.txt" || return 2
		i=$((i + 1))
	done
	(cd "$tmp" && go run "$benchstat" base.txt head.txt) || return 2
	(cd "$tmp" && go run "$benchstat" -format csv base.txt head.txt 2>/dev/null) >"$tmp/result.csv" || return 2
	awk -v limit="$limit" -f scripts/bench-regressions.awk "$tmp/result.csv"
}

build "$tmp/base" "$tmp/bin/base"
build "$PWD" "$tmp/bin/head"
ls "$tmp"/bin/head/*.test >/dev/null # fail if no benchmark was found
if ! ls "$tmp"/bin/base/*.test >/dev/null 2>&1; then
	echo "the base has no benchmarks, so there is nothing to compare"
	exit 0
fi
# attempt OUT: 0 with no regression, 1 with one. Anything else is a broken run and fails.
attempt() {
	status=0
	measure >"$1" || status=$?
	cat "$1"
	if [ "$status" -gt 1 ]; then
		echo "the benchmarks did not run"
		tail -n 20 "$tmp/head.txt"
		exit 2
	fi
	return "$status"
}
if attempt "$tmp/first"; then
	echo "no regression over $limit%"
	exit 0
fi
echo "measuring again, to rule out noise"
if attempt "$tmp/second"; then
	echo "not confirmed: no regression over $limit%"
	exit 0
fi
grep '^REGRESSION' "$tmp/first" | cut -f2,3 | sort >"$tmp/a"
grep '^REGRESSION' "$tmp/second" | cut -f2,3 | sort >"$tmp/b"
confirmed=$(comm -12 "$tmp/a" "$tmp/b")
if [ -n "$confirmed" ]; then
	echo "slower or larger than $base by over $limit%, twice:"
	echo "$confirmed"
	exit 1
fi
echo "no regression was measured twice"
