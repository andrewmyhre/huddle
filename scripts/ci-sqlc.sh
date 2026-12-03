#!/bin/sh
# ci-sqlc.sh runs the pinned sqlc, building it once and keeping the binary on
# the shared ci-cache volume (IMM-2543). `go run ...@v1.31.1` downloaded and
# compiled sqlc and its cgo parser in every sqlc-drift run, 35 to 60 seconds
# of a step whose real work is a second.
#
# The binary lives at $CI_TOOLS_DIR/sqlc-$SQLC_VERSION/sqlc (default
# /ci-cache/tools). The version is in the path, so bumping SQLC_VERSION builds
# a new binary beside the old one and a stale binary is never reused. A build
# goes to a private temp directory on the same volume and is moved into place
# with rename(2), which is atomic: a pipeline that starts while another is
# building either finds the finished binary or builds its own, and two
# builders racing both rename a complete file over the same name.
#
# If the cached binary cannot be made or run, the script falls back to a build
# in a scratch directory, so a broken cache costs time and never the check.
#
# Usage: sh scripts/ci-sqlc.sh generate
set -eu

SQLC_VERSION=${SQLC_VERSION:-v1.31.1}
TOOLS=${CI_TOOLS_DIR:-/ci-cache/tools}
DIR="$TOOLS/sqlc-$SQLC_VERSION"
BIN="$DIR/sqlc"

build() {
  # $1 is the directory the finished binary is put in.
  tmp=$(mktemp -d "$1.build.XXXXXX")
  GOBIN="$tmp" go install "github.com/sqlc-dev/sqlc/cmd/sqlc@$SQLC_VERSION"
  mv -f "$tmp/sqlc" "$1/sqlc"
  rm -rf "$tmp"
}

# A build killed before its rm leaves $DIR.build.* behind; sweep the ones
# older than an hour (a live build never takes that long).
find "$TOOLS" -maxdepth 1 -type d -name 'sqlc-*.build.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true

if [ ! -x "$BIN" ]; then
  echo "ci-sqlc: building sqlc $SQLC_VERSION into $DIR" >&2
  if mkdir -p "$DIR" 2>/dev/null && build "$DIR"; then
    :
  else
    echo "ci-sqlc: could not use $DIR, building in a scratch directory" >&2
    DIR=$(mktemp -d)
    BIN="$DIR/sqlc"
    build "$DIR"
  fi
else
  echo "ci-sqlc: using cached $BIN" >&2
fi

exec "$BIN" "$@"
