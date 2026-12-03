#!/bin/sh
# ci-go-shard.sh runs one slice of a Go package's tests (IMM-2543). The db and
# server packages each took 110 to 150s in one step, the floor under the
# 150s budget; two steps each run half the tests.
#
# Usage: sh scripts/ci-go-shard.sh <package> <shard> <of> [go test flags...]
#   sh scripts/ci-go-shard.sh ./server 1 2 -timeout 20m -parallel 8
#
# The tests are the names `go test -list` prints for the package (Test,
# Example and Fuzz functions). They are split by cost, not by count: a count
# split put TestEnforcerConcurrentUse (31s) and the other heavy db tests in
# one shard, which then ran 45s of tests against 24s for the other. Each name
# has a weight, its seconds in scripts/ci-go-shard-costs.txt or 0.1 when it is
# not listed. The names are taken heaviest first (equal weights keep the
# order `go test -list` gave), each to the shard with the least weight so far
# (the lowest number on a tie). Every shard computes the same split from the
# same list and file, so the shards are disjoint and together hold every
# name. Each shard runs `go test -run '^(name|name|...)$'`, so a test that
# exists runs in exactly one shard, and one that is added is picked up
# without a change here (only its weight is a guess until the costs file is
# refreshed). Subtests follow their parent test.
#
# It fails, rather than running nothing, when the list is empty or the
# package does not compile.
#
# Environment (for tests of this script):
#   CI_GO_SHARD_COSTS      costs file (default: ci-go-shard-costs.txt beside
#                          this script)
#   CI_GO_SHARD_LIST_FILE  read the names from this file instead of running
#                          `go test -list`
#   CI_GO_SHARD_PRINT=1    print this shard's names, one per line, and stop
set -eu

if [ $# -lt 3 ]; then
  echo "usage: ci-go-shard.sh <package> <shard> <of> [go test flags...]" >&2
  exit 2
fi
pkg=$1
shard=$2
of=$3
shift 3

case "$shard$of" in
  ''|*[!0-9]*) echo "ci-go-shard: shard and of must be numbers" >&2; exit 2 ;;
esac
if [ "$shard" -lt 1 ] || [ "$shard" -gt "$of" ]; then
  echo "ci-go-shard: shard $shard is not in 1..$of" >&2
  exit 2
fi

list=$(mktemp)
trap 'rm -f "$list"' EXIT
if [ -n "${CI_GO_SHARD_LIST_FILE:-}" ]; then
  cp "$CI_GO_SHARD_LIST_FILE" "$list"
else
  go test -list '.*' "$pkg" > "$list"
fi

costs=${CI_GO_SHARD_COSTS:-$(dirname "$0")/ci-go-shard-costs.txt}
[ -f "$costs" ] || costs=/dev/null
key=${pkg#./}

names=$(grep -E '^(Test|Example|Fuzz)' "$list" | awk '{ print $1 }' |
  awk -v key="$key" -v costs="$costs" '
    BEGIN {
      while ((getline line < costs) > 0) {
        n = split(line, f, " ")
        if (n == 3 && f[1] == key) w[f[2]] = f[3] + 0
      }
    }
    { printf "%s %.3f %d\n", $1, ($1 in w) ? w[$1] : 0.1, NR }' |
  LC_ALL=C sort -s -k2,2gr |
  awk -v s="$shard" -v n="$of" '
    {
      best = 1
      for (i = 2; i <= n; i++) if (load[i] + 0 < load[best] + 0) best = i
      load[best] += $2
      if (best == s) print $1
    }')
pattern=$(printf '%s\n' "$names" | awk 'NF { printf "%s%s", sep, $1; sep = "|" }')
if [ "${CI_GO_SHARD_PRINT:-}" = 1 ]; then
  printf '%s\n' "$names" | awk 'NF'
  exit 0
fi
if [ -z "$pattern" ]; then
  echo "ci-go-shard: shard $shard/$of of $pkg holds no tests" >&2
  exit 1
fi
echo "ci-go-shard: $pkg shard $shard/$of" >&2

exec go test "$@" -run "^($pattern)\$" "$pkg"
