# Probe: `Query.setMcpServers` on a live query (IMM-2772)

Does the Agent SDK's `Query.setMcpServers` add and remove in-process
(`type: 'sdk'`) MCP servers on a running session? Result and findings are in
`docs/sessions.md`, section "Project configuration changes and running
sessions (IMM-2767)", under "IMM-2772 probe result".

## Never point this at a real API

Same guards as `../structured-output-unattended/README.md`, reused as is:
`run.sh` runs the real bundled CLI only under `env -i` with a constructed
environment (fresh `HOME`, fake key `sk-ant-fake-probe-key`,
`ANTHROPIC_BASE_URL=http://127.0.0.1:<port>`, dead proxy on port 9),
`probe.mjs` refuses to start otherwise, and `strace -f` plus a watcher kills
the run at the first non-loopback `connect()` (exit 3). `guard.txt` lists the
`connect()` destinations of each run. Do not remove any of it.

## Running it

```sh
P=harnesses/claude/probes/set-mcp-servers
S=/path/to/scratch/imm-2772   # outside the repo
$P/run.sh $S setup   # copies harnesses/claude, pnpm install --frozen-lockfile
$P/run.sh $S swap    # the probe
# or, as a test (skipped unless the env var is set; CI never sets it):
HUDDLE_PROBE_SETMCP=1 pnpm -C harnesses/claude exec vitest run probes/set-mcp-servers
```

The `*.test.ts` file is deliberate: it is always skipped in CI (the env var is
never set there), and exists so the probe can be re-run as a test on demand.
The vitest path needs Node 22 or later (vitest 5.1.0 calls `Map.groupBy`);
`run.sh` alone works on Node 20.

The probe sends three user messages on one streaming-input query. The fake
API answers `PROBE-T1`/`T2`/`T3` with a `tool_use` of `mcp__alpha__ping`,
`mcp__beta__pong`, `mcp__alpha__ping`, and anything with a `tool_result` with
text. Between T1 and T2 the probe calls `setMcpServers({ beta })`.
