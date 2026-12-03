# Probe: what a dispatched child starts with (IMM-2883)

How big is the request a child sends before it has done anything, under the
default launch and under the `coder` profile (`src/profile.ts`)? The probe
builds the harness's own `Runner` from env the way `main.ts` does, runs one
prompt through the real bundled CLI, and records the request the CLI builds
against a fake API on loopback. No model is called. The numbers and the table
are in `docs/harness-contract.md`, under "Launch profiles (IMM-2883)".

## Never point this at a real API

The same guards as `../set-mcp-servers/README.md`, reused as is: `run.sh` runs
the bundled CLI only under `env -i` with a constructed environment (fresh
`HOME`, fake key `sk-ant-fake-probe-key`, `ANTHROPIC_BASE_URL` on 127.0.0.1,
dead proxy on port 9), `probe.mjs` refuses to start otherwise, and `strace -f`
plus a watcher kills the run at the first non-loopback `connect()` (exit 3).
`guard.txt` in each run lists the `connect()` destinations. The fake API is
`../set-mcp-servers/fake-api.mjs`. Do not remove any of it.

## Running it

```sh
P=harnesses/claude/probes/context-size
S=/path/to/scratch/imm-2883   # outside the repo
$P/run.sh $S setup     # copies harnesses/claude, pnpm install --frozen-lockfile, tsc
$P/run.sh $S default   # a child with no profile
$P/run.sh $S coder     # a child under HUDDLE_PROFILE=coder
```

`guard.txt` ends with one line per request: `system_chars`, the tool count
and `tool_chars`, and the tool names. The request's own `messages` hold more
than the user's prompt (an environment block and, for the default launch, the
SDK's bundled skills list), so the measured prefix is: the `system` blocks'
text, plus the text of every message except the 10-character prompt, plus the
JSON of `tools`. Needs Node 20 or later (`vitest` is not involved).

Tokens are estimated from characters at 3.5 per token (4.0 as the optimistic
bound). That is not a Qwen tokenizer count and is **unverified**; compare
the two launches by their ratio.

`recorded-requests.jsonl` holds the system, messages and tools of the two requests the table in `docs/harness-contract.md` was counted from (default and coder, SDK 0.3.322); `node summarize.mjs recorded-requests.jsonl` re-derives the character counts without running anything.
