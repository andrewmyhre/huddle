#!/usr/bin/env bash
# IMM-2224: probe the real bundled Claude CLI for StructuredOutput under
# tools: [] (the unattended harness), against a fake Anthropic API on
# loopback. Read README.md first. NEVER point this at a real API.
#
# Usage: run.sh <scratch-dir> <case>
#   case: setup | version | attended | unattended | unattended-nocall
#
# setup builds a copy of harnesses/claude in <scratch-dir>/harness (its own
# pnpm install from the lockfile, then tsc). Every other case runs under
# env -i with a constructed environment and strace -f, and a watcher kills
# the run at the first connect() that is not loopback (or is to port 53).
set -euo pipefail

SCRATCH=${1:?usage: run.sh <scratch-dir> <case>}
CASE=${2:?usage: run.sh <scratch-dir> <case>}
HERE=$(cd "$(dirname "$0")" && pwd)
HARNESS_SRC=$(cd "$HERE/../.." && pwd)
COPY="$SCRATCH/harness"
NODE_BIN=$(dirname "$(command -v node)")
FAKE_KEY=sk-ant-fake-probe-key

case "$SCRATCH" in
  "$HARNESS_SRC"*) echo "run.sh: the scratch dir must be outside the repo" >&2; exit 2 ;;
esac

if [ "$CASE" = setup ]; then
  "$NODE_BIN/node" -e 'const [a]=process.versions.node.split(".").map(Number); if (a<22) { console.error("run.sh: node >= 22 needed, got "+process.versions.node); process.exit(1) }'
  mkdir -p "$COPY"
  # A copy, never the repo tree: its node_modules is a real install.
  (cd "$HARNESS_SRC" && tar --exclude=node_modules --exclude=dist -cf - .) | (cd "$COPY" && tar xf -)
  (cd "$COPY" && pnpm install --frozen-lockfile && ./node_modules/.bin/tsc)
  echo "run.sh: harness built in $COPY"
  exit 0
fi

[ -f "$COPY/dist/runner.js" ] || { echo "run.sh: run '$0 $SCRATCH setup' first" >&2; exit 2; }
command -v strace >/dev/null || { echo "run.sh: strace is required (the loopback guard)" >&2; exit 2; }

case "$CASE" in
  version) MODE=call; UNATTENDED=- ;;
  attended) MODE=call; UNATTENDED=0 ;;
  unattended) MODE=call; UNATTENDED=1 ;;
  unattended-nocall) MODE=nocall; UNATTENDED=1 ;;
  *) echo "run.sh: unknown case $CASE" >&2; exit 2 ;;
esac

RUN="$SCRATCH/runs/$CASE-$(date +%Y%m%dT%H%M%S)"
mkdir -p "$RUN/home" "$RUN/config" "$RUN/work"
PORT=$((20000 + RANDOM % 20000))

"$NODE_BIN/node" "$HERE/fake-api.mjs" "$PORT" "$RUN/requests.jsonl" "$MODE" > "$RUN/fake-api.out" 2>&1 &
FAKE_PID=$!
trap 'kill "$FAKE_PID" 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do grep -q listening "$RUN/fake-api.out" 2>/dev/null && break; sleep 0.1; done
grep -q listening "$RUN/fake-api.out" || { echo "run.sh: fake API did not start" >&2; cat "$RUN/fake-api.out" >&2; exit 1; }

# The whole environment the probe and the CLI see. Nothing is copied from
# the caller's environment but node's directory on PATH.
ENVV=(
  "PATH=$NODE_BIN:/usr/bin:/bin"
  "HOME=$RUN/home"
  "CLAUDE_CONFIG_DIR=$RUN/config"
  "NODE_ENV=production"
  "ANTHROPIC_BASE_URL=http://127.0.0.1:$PORT"
  "ANTHROPIC_API_KEY=$FAKE_KEY"
  "DISABLE_TELEMETRY=1"
  "DISABLE_ERROR_REPORTING=1"
  "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"
  "DISABLE_AUTOUPDATER=1"
  # Defence in depth: any HTTP client that honours a proxy sends every
  # non-loopback request to the discard port, where it fails, and the guard
  # below treats a connect() to port 9 as a violation too.
  "HTTPS_PROXY=http://127.0.0.1:9"
  "HTTP_PROXY=http://127.0.0.1:9"
  "NO_PROXY=127.0.0.1"
)
printf '%s\n' "${ENVV[@]}" | sed "s/$FAKE_KEY/[fake key]/" > "$RUN/env.txt"

if [ "$CASE" = version ]; then
  CLI=$(find -L "$COPY/node_modules/.pnpm" -path '*claude-agent-sdk-linux-x64/claude' -type f | head -n 1)
  CMD=("$CLI" --version)
else
  CMD=("$NODE_BIN/node" "$COPY/probes/structured-output-unattended/probe.mjs" "$RUN/record.json" "$UNATTENDED")
fi

(cd "$RUN/work" && exec env -i "${ENVV[@]}" strace -f -qq -e trace=connect,execve -o "$RUN/strace.log" "${CMD[@]}") > "$RUN/stdout.txt" 2> "$RUN/stderr.txt" &
PID=$!

# The loopback guard: any connect() to an AF_INET/AF_INET6 address that is
# not 127.0.0.1 or ::1, or to port 53 (a DNS lookup of some other host) or
# port 9 (the dead proxy, so a request that wanted a real host), kills the
# run.
bad() {
  grep -E 'connect\(' "$RUN/strace.log" 2>/dev/null | grep -E 'AF_INET' \
    | grep -vE 'inet_addr\("127\.0\.0\.1"\)|inet_pton\(AF_INET6, "::1"' ; \
  grep -E 'connect\(.*sin6?_port=htons\((53|9)\)' "$RUN/strace.log" 2>/dev/null
}
VIOLATION=0
for _ in $(seq 1 1800); do
  if [ -n "$(bad || true)" ]; then
    VIOLATION=1
    pkill -KILL -P "$PID" 2>/dev/null || true
    kill -KILL "$PID" 2>/dev/null || true
    break
  fi
  kill -0 "$PID" 2>/dev/null || break
  sleep 0.1
done
if kill -0 "$PID" 2>/dev/null; then kill -KILL "$PID" 2>/dev/null || true; echo "run.sh: timed out" >&2; fi
wait "$PID" && RC=0 || RC=$?
[ -n "$(bad || true)" ] && VIOLATION=1
if [ "$VIOLATION" = 1 ]; then
  # strace runs under the killed process; reap any traced child left.
  pkill -KILL -f "$RUN/" 2>/dev/null || true
  echo "run.sh: STOPPED: a non-loopback connect() was attempted:" >&2
  bad >&2 || true
  exit 3
fi

{
  echo "case=$CASE rc=$RC run=$RUN"
  echo "connect() calls: $(grep -c 'connect(' "$RUN/strace.log" || true)"
  echo "connect() destinations:"
  grep -oE 'sa_family=AF_[A-Z0-9]+[^}]*' "$RUN/strace.log" | sort | uniq -c || true
  echo "execve of the CLI:"
  grep -E 'execve\(".*claude"' "$RUN/strace.log" | grep -oE 'execve\("[^"]*"' | sort | uniq -c || true
  echo "requests to the fake API: $(cat "$RUN/requests.jsonl" 2>/dev/null | wc -l)"
  if [ -f "$RUN/requests.jsonl" ]; then "$NODE_BIN/node" -e '
    for (const l of require("fs").readFileSync(process.argv[1], "utf8").split("\n").filter(Boolean)) {
      const d = JSON.parse(l);
      const tools = (d.body.tools || []).map((t) => t.name);
      console.log(`  ${d.kind} ${d.method} ${d.path} tools=${JSON.stringify(tools)}`);
    }' "$RUN/requests.jsonl"; fi
  if [ "$CASE" = version ]; then echo "CLI version:"; else echo "probe summary:"; fi
  cat "$RUN/stdout.txt"
} | tee "$RUN/guard.txt"
exit "$RC"
