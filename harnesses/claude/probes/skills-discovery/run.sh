#!/usr/bin/env bash
# IMM-2879: where does the real bundled CLI find a skill with settingSources []?
# Never a real API: env -i, a loopback fake (../structured-output-unattended/fake-api.mjs),
# strace kills the run at any non-loopback connect(). Usage: run.sh <scratch-dir> setup|omitted|all|named|none
# The skill sits in $CLAUDE_CONFIG_DIR/skills/probe-skill (the user-level directory).
set -euo pipefail
SCRATCH=${1:?usage: run.sh <scratch-dir> <case>}; CASE=${2:?}
HERE=$(cd "$(dirname "$0")" && pwd); SRC=$(cd "$HERE/../.." && pwd); COPY="$SCRATCH/harness"
NODE_BIN=${NODE_BIN:-$(dirname "$(command -v node)")}; FAKE_KEY=sk-ant-fake-probe-key
case "$SCRATCH" in "$SRC"*) echo "scratch must be outside the repo" >&2; exit 2;; esac
if [ "$CASE" = setup ]; then
  mkdir -p "$COPY"; (cd "$SRC" && tar --exclude=node_modules --exclude=dist -cf - .) | (cd "$COPY" && tar xf -)
  (cd "$COPY" && PATH="$NODE_BIN:$PATH" pnpm install --frozen-lockfile >/dev/null); exit 0
fi
command -v strace >/dev/null || { echo "strace needed" >&2; exit 2; }
RUN="$SCRATCH/runs/$CASE-$(date +%Y%m%dT%H%M%S)"; mkdir -p "$RUN/home" "$RUN/config/skills/probe-skill" "$RUN/work" "$RUN/plug/skills/probe-skill" "$RUN/plug/.claude-plugin"
printf -- '---\nname: probe-skill\ndescription: PROBE-SKILL-DESCRIPTION use it for nothing\n---\nPROBE-SKILL-BODY\n' > "$RUN/config/skills/probe-skill/SKILL.md"
cp "$RUN/config/skills/probe-skill/SKILL.md" "$RUN/plug/skills/probe-skill/SKILL.md"; echo '{"name":"probeplug","version":"1.0.0"}' > "$RUN/plug/.claude-plugin/plugin.json"
PORT=$((20000 + RANDOM % 20000))
"$NODE_BIN/node" "$HERE/../structured-output-unattended/fake-api.mjs" "$PORT" "$RUN/requests.jsonl" nocall > "$RUN/fake.out" 2>&1 &
FP=$!; trap 'kill $FP 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do grep -q listening "$RUN/fake.out" && break; sleep 0.1; done
ENVV=("PATH=$NODE_BIN:/usr/bin:/bin" "HOME=$RUN/home" "CLAUDE_CONFIG_DIR=$RUN/config" "NODE_ENV=production"
  "ANTHROPIC_BASE_URL=http://127.0.0.1:$PORT" "ANTHROPIC_API_KEY=$FAKE_KEY" "DISABLE_TELEMETRY=1" "DISABLE_ERROR_REPORTING=1"
  "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1" "DISABLE_AUTOUPDATER=1" "HTTPS_PROXY=http://127.0.0.1:9" "HTTP_PROXY=http://127.0.0.1:9" "NO_PROXY=127.0.0.1" "PROBE_PLUGIN=$RUN/plug")
(cd "$RUN/work" && NODE_PATH="$COPY/node_modules" exec env -i "${ENVV[@]}" strace -f -qq -e trace=connect -o "$RUN/strace.log" "$NODE_BIN/node" "$COPY/probes/skills-discovery/probe.mjs" "$RUN/record.json" "$CASE") > "$RUN/stdout.txt" 2> "$RUN/stderr.txt" &
PID=$!
bad() { grep -E 'connect\(' "$RUN/strace.log" 2>/dev/null | grep -E 'AF_INET' | grep -vE 'inet_addr\("127\.0\.0\.1"\)|inet_pton\(AF_INET6, "::1"'; grep -E 'connect\(.*sin6?_port=htons\((53|9)\)' "$RUN/strace.log" 2>/dev/null; }
V=0; for _ in $(seq 1 900); do [ -n "$(bad || true)" ] && { V=1; pkill -KILL -P $PID || true; kill -KILL $PID || true; break; }; kill -0 $PID 2>/dev/null || break; sleep 0.1; done
kill -0 $PID 2>/dev/null && { kill -KILL $PID; echo timed out >&2; }
wait $PID && RC=0 || RC=$?; [ -n "$(bad || true)" ] && V=1
[ "$V" = 1 ] && { echo "STOPPED: non-loopback connect()" >&2; bad >&2; exit 3; }
echo "case=$CASE rc=$RC run=$RUN"; cat "$RUN/stdout.txt"; head -c 600 "$RUN/stderr.txt" >&2 || true
echo "requests with the skill description in the body: $(grep -c PROBE-SKILL-DESCRIPTION "$RUN/requests.jsonl" || true) of $(wc -l < "$RUN/requests.jsonl")"
