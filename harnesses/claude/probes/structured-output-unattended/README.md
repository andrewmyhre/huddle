# Probe: StructuredOutput under `tools: []` (IMM-2224)

Does the real bundled Claude CLI still offer, and honour, the SDK's
`StructuredOutput` reply tool when a query starts with no tools, as the
unattended harness (IMM-2217) starts every query?

**Result, 2026-11-15, Agent SDK 0.3.322, CLI `2.1.322 (Claude Code)`: yes.**
The main model request offered exactly one tool, `StructuredOutput`, with
the probe's schema as its `input_schema`. The scripted call ran with no
permission denial, the SDK's result was `success` with
`structured_output` `{"answer":"kumquat"}`, and the harness's
`TurnCompleted` carried the same value. See *What was measured* below.

## Never point this at a real API

The probe runs the real CLI binary. It is safe only because everything it
can reach is a fake on loopback:

- the probe and the CLI run under `env -i` with an environment `run.sh`
  builds from nothing: `PATH` (node's directory, `/usr/bin`, `/bin`), a
  fresh `HOME` and `CLAUDE_CONFIG_DIR` under the scratch dir,
  `ANTHROPIC_BASE_URL=http://127.0.0.1:<port>` (the fake),
  `ANTHROPIC_API_KEY=sk-ant-fake-probe-key`, `DISABLE_TELEMETRY`,
  `DISABLE_ERROR_REPORTING`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`,
  `DISABLE_AUTOUPDATER`, and `HTTPS_PROXY`/`HTTP_PROXY` set to the discard
  port `127.0.0.1:9`. No token, key or setting is copied from the caller;
- `probe.mjs` refuses to start unless `ANTHROPIC_BASE_URL` is
  `http://127.0.0.1:<port>` and the key is the fake one;
- the run is traced with `strace -f -e trace=connect,execve`, and a watcher
  kills it at the first `connect()` to an address other than `127.0.0.1` or
  `::1`, or to port 53 (a DNS lookup) or 9 (the dead proxy). A violation
  exits 3 with the offending lines. A network namespace (`unshare -rn`)
  would be stronger, but user namespaces are not permitted on the host it
  was written on, so the trace is the guard.

Do not remove any of these to "make it work", do not run `probe.mjs`
directly, and never set `ANTHROPIC_BASE_URL` to anything but the fake. It
is not part of CI or the test suite: nothing here is a `*.test.*` file,
and `tsconfig.json` builds only `src/`.

## Running it

Node 22 or later, `pnpm` and `strace` are needed. The scratch dir must be
outside the repo: `setup` copies `harnesses/claude` there and runs a real
`pnpm install --frozen-lockfile` and `tsc` in the copy, so the repo's own
tree is never installed into.

```sh
P=harnesses/claude/probes/structured-output-unattended
S=/path/to/scratch/imm-2224   # any dir outside the repo
$P/run.sh $S setup
$P/run.sh $S version             # the CLI's --version, under the same guards
$P/run.sh $S attended            # control: the normal tool set
$P/run.sh $S unattended          # the probe: tools: [] and the rest
$P/run.sh $S unattended-nocall   # control: the model never calls the tool
```

After editing a probe file, run `setup` again (it re-copies). Each run
writes `$S/runs/<case>-<time>/`: `requests.jsonl` (every request the fake
received, with the key's length but not its value), `record.json` (the
options the `Runner` passed to `query()`, every `SDKMessage`, every
`AgentEvent`), `strace.log`, `env.txt` and `guard.txt` (the summary that is
also printed).

## How it works

- `fake-api.mjs` serves the Messages API on `127.0.0.1` (SSE when the
  request streams). The probe's own turn, marked `IMM2224-PROBE`, gets a
  `tool_use` of the tool whose name matches `/structured/i` in the
  request's `tools`, with input `{"answer":"kumquat"}` (mode `call`), or a
  plain text reply (mode `nocall`). A follow-up carrying a `tool_result`
  gets an `end_turn` text, and anything else a short text.
- `probe.mjs` drives the harness's own compiled `Runner` with the options
  `main.ts` builds (`runnerOptions` in `wiring.ts`, the env less
  `HUDDLE_HUB_TOKEN` and `CLAUDE_CODE_OAUTH_TOKEN`) and the SDK's real
  `query()`, through a pass-through `queryFn` that records what goes in and
  out. It sends one prompt with the schema
  `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`.

## What was measured (2026-11-15)

| case | tools offered on the main request | SDK result | `TurnCompleted` |
|---|---|---|---|
| `unattended` | `StructuredOutput` only | `success`, `structured_output` `{"answer":"kumquat"}` | success, same value |
| `attended` | 13: `Agent`, `Bash`, `Edit`, `ListAgents`, `Read`, `ReportFindings`, `ScheduleWakeup`, `Skill`, `StructuredOutput`, `ToolSearch`, `Workflow`, `DeferredToolPlaceholder`, `Write` | `success`, same value | success, same value |
| `unattended-nocall` | `StructuredOutput` only, on both requests | `success`, no `structured_output` | failed: "ended a structured turn without a structured reply" |

- The guard saw one `connect()` per run, to the fake's port on `127.0.0.1`,
  and none in the `version` run.
- In the `unattended-nocall` case the CLI sent a second request whose last
  user turn was `[structured-output-enforce] You MUST call the
  StructuredOutput tool to complete this request. Call this tool now.`,
  then gave up, which is what `NO_STRUCTURED_OUTPUT_REASON` in `mapper.ts`
  already expects.
- The CLI's `system/init` under `tools: []` still lists bundled skills and
  sub-agent types, but neither reaches the model: the request has no
  `Skill` or `Agent` tool and names none of them.
- The `Runner` starts an unstructured query first and swaps to a
  structured one for the prompt, as usual; both carried `tools: []`.
