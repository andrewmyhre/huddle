#!/usr/bin/env bash
# IMM-3085, built by deploy/harness-cli.Dockerfile (IMM-3086): package the harness as a self-contained CLI.
#
#   scripts/package-cli.sh <bun|sea|tarball> <outdir>
#
# Run from harnesses/claude after `pnpm install --frozen-lockfile`. Writes
# <outdir>/huddle-harness and <outdir>/claude (the SDK's linux-x64 glibc
# native binary, which the harness finds beside itself, src/cliPath.ts); the
# tarball variant also writes bin/node and lib/main.mjs.
#
# Needs: bun (bundler for all three; compiler for "bun"), node 22 (for "sea" and
# "tarball", whose runtime it is), npx with network for postject ("sea").
# BUN, NODE and POSTJECT_VERSION override the defaults.
set -euo pipefail

variant=${1:?usage: package-cli.sh <bun|sea|tarball> <outdir>}
out=$(mkdir -p "${2:?usage: package-cli.sh <bun|sea|tarball> <outdir>}" && cd "$2" && pwd)
here=$(cd "$(dirname "$0")/.." && pwd)
bun=${BUN:-bun}
node=${NODE:-$(command -v node)}
entry=$here/src/main.ts
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The SDK's glibc native binary. The musl one (about 314MB) is never shipped.
cli=$(ls "$here"/node_modules/.pnpm/@anthropic-ai+claude-agent-sdk-linux-x64@*/node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude | head -n1)
test -x "$cli" || { echo "package-cli: glibc claude binary not found; run pnpm install" >&2; exit 1; }

case $variant in
  bun)
    "$bun" build "$entry" --compile --target=bun-linux-x64 --outfile "$out/huddle-harness"
    ;;
  sea)
    "$bun" build "$entry" --target=node --format=cjs --outfile "$work/bundle.cjs"
    echo '{"main":"bundle.cjs","output":"sea-prep.blob","disableExperimentalSEAWarning":true}' > "$work/sea-config.json"
    (cd "$work" && "$node" --experimental-sea-config sea-config.json)
    cp "$node" "$out/huddle-harness"
    chmod u+w "$out/huddle-harness"
    (cd "$work" && npx --yes "postject@${POSTJECT_VERSION:-1.0.0-alpha.6}" "$out/huddle-harness" NODE_SEA_BLOB sea-prep.blob \
      --sentinel-fuse NODE_SEA_FUSE_fce680ab2cc467b6e072b8b5df1996b2)
    ;;
  tarball)
    mkdir -p "$out/bin" "$out/lib"
    "$bun" build "$entry" --target=node --format=esm --outfile "$out/lib/main.mjs"
    cp "$node" "$out/bin/node"
    # A renamed node does not run a script by itself, so the entry is a launcher.
    cat > "$out/huddle-harness" <<'LAUNCH'
#!/bin/sh
d=$(dirname "$(readlink -f "$0")")
HUDDLE_CLAUDE_CLI="${HUDDLE_CLAUDE_CLI:-$d/claude}" exec "$d/bin/node" "$d/lib/main.mjs" "$@"
LAUNCH
    chmod +x "$out/huddle-harness"
    ;;
  *) echo "package-cli: unknown variant $variant" >&2; exit 2 ;;
esac
cp "$cli" "$out/claude"
"$out/huddle-harness" --version
