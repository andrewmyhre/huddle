# Claude harness

The huddle-go [harnesses](../README.md) that runs the Claude Agent SDK. It runs
inside the per-launch container that Huddle starts, maps the SDK's session to
`huddle.harness.v1` contract events, and reports agent state back over the
`HarnessHub` gRPC stream.

## Layout

| Path | What it is |
| --- | --- |
| `src/main.ts` | Entrypoint: wires env, mapper, hub and runner; handles SIGTERM/SIGINT |
| `src/runner.ts` | `Runner`: wraps the SDK's `query()`: prompts in, session out; registers the 19 hooks (PreToolUse allows `ALLOWED_TOOLS` and denies the rest) |
| `src/mapper.ts` | `Mapper`: maps SDK stream messages and hook calls to contract `AgentEvent`s |
| `src/hub.ts` | `HubClient`: the `HarnessHub` Connect stream: auth, prompts in, events and snapshots out |
| `src/env.ts` | `readEnv()` (typed config) and `secretValues()` (log redaction set) |
| `src/finish.ts` | `once()`: runs the shutdown once and makes every exit path wait for its flush |
| `src/login.ts` | The login relay (IMM-2961): runs the bundled CLI's `auth login --claudeai` or `auth logout`, parses the authorize URL, writes the pasted `code#state` to stdin, reads the account from `auth status --json` |
| `src/loginMain.ts` | The login mode (`HUDDLE_HARNESS_MODE=login`): the relay over the hub stream (`LoginUrl`, `LoginCode`, `LoginResult`) instead of an SDK session |
| `src/loginDrift.test.ts` | The drift guard: the pinned CLI must read its credential from `CLAUDE_SECURESTORAGE_CONFIG_DIR` (runs the real binary with an empty env, a dead proxy and a fake credential) |
| `src/testdata/login/` | The real CLI's captured `auth login` and `auth status` output (2.1.322, dead proxy, nothing signed in) and `fake-claude.mjs`, the fake CLI the relay tests run |
| `src/gen/…/harness_pb.ts` | Generated `huddle.harness.v1` types (committed, not built at CI time) |
| `src/*.test.ts` | Vitest coverage: env parsing, mapper replay of captured sessions, runner wiring, the generated types, and the wire fixtures |
| `src/wireFixtures.ts` | The canonical `huddle.harness.v1` messages cross-verified against the Go tests (`harness/hub/wire_test.go`): decodes `harness/hub/testdata/wire/<name>.bin`, asserts byte-identical encoding, writes `ts-<name>.bin` for Go's `TestWireFromTypeScript` |
| `scripts/write-wire.ts` | Standalone writer for the `ts-*.bin` fixtures: `node --experimental-strip-types scripts/write-wire.ts` (builds `dist/` with `pnpm build` if missing) |
| `proto/buf.gen.ts.yaml` | The buf v2 template `gen` runs (lives with the other buf templates) |

## Scripts

| Script | What it does |
| --- | --- |
| `gen` | Regenerates `src/gen` from `proto/` via the local `protoc-gen-es` (needs `go` and the `../tools` module) |
| `build` | Type-checks and emits `dist/` with `tsc` |
| `typecheck` | `tsc --noEmit` |
| `test` | `vitest run` |

## Login mode

A `claude-login` launch (IMM-2961, `docs/subscriptions.md`) sets
`HUDDLE_HARNESS_MODE=login` and `HUDDLE_LOGIN_ACTION` (`login` or `logout`).
The harness then runs no SDK session: it spawns the SDK's bundled CLI with
`auth login --claudeai` and a piped stdin, sends the authorize URL it prints
as a `LoginUrl`, writes the `code#state` that arrives as a `LoginCode` to the
CLI's stdin, and sends one `LoginResult` (with the account's email and
organization from `auth status --json` on success) before it exits. The CLI
writes the credential to `CLAUDE_SECURESTORAGE_CONFIG_DIR`, the
subscription's volume; the harness never reads it. The code is never logged,
and is scrubbed from the reported failure line. The CLI gets the harness's
env less `HUDDLE_HUB_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN` and every `ANTHROPIC_*`
variable.

## Running

```sh
pnpm build && node dist/main.js
```

It reads the environment below, connects to `$HUDDLE_HUB_ADDR`, sends the
`Hello` (launch id, SDK version, hook list), and drives one SDK session in
`$HUDDLE_WORKDIR` with `$HUDDLE_MODEL`. The SDK authenticates with
`ANTHROPIC_API_KEY` (plus `ANTHROPIC_BASE_URL` for a proxy); the harness
withholds `HUDDLE_HUB_TOKEN` and `CLAUDE_CODE_OAUTH_TOKEN` from the SDK
subprocess, and `CLAUDE_CONFIG_DIR` passes through.

A launch with `HUDDLE_PROVIDER=subscription` (IMM-2958) runs on the user's own
Claude login instead: the CLI reads and refreshes it in the volume named by
`CLAUDE_SECURESTORAGE_CONFIG_DIR`, which must be set (`src/subscription.ts`
refuses to start without it). The SDK subprocess then gets no `ANTHROPIC_*`,
`CLAUDE_CODE_USE_*`, `CLAUDE_CODE_SKIP_*_AUTH`, `CLAUDE_CODE_OAUTH_*` or
`AWS_BEARER_TOKEN_BEDROCK` variable, whatever the pod was given. Read, Grep and
Glob are denied that volume (`permissions.deny`; Bash can still read it), and
the account's `oauthAccount` is scrubbed out of the shared `.claude.json` at
start, every 30 seconds and at exit. `settingSources` stays `[]`, so a
project's `.claude/settings.json` (`apiKeyHelper`, `env`) is never loaded.

- **Prompts**: Huddle prompts are pushed into the SDK input stream as user
  messages; the turn each answer completes is named by the prompt's id.
  Each message goes with a fresh `uuid` that the mapper maps 1:1 to the
  prompt id (IMM-2196), and a turn is a prompt's only when a frame names
  that uuid: `user_message_uuid` on the turn's first top-level assistant
  message and on its `result`, or `user_message_uuids` on both (every
  message the turn consumed, folds included). A turn no frame names, such
  as a task notification's, is unprompted (empty prompt id) and never
  charged to a prompt that is waiting; a `result` with no turn open and no
  stamp of a sent prompt opens no turn at all. Measured against the fake
  API on 0.3.322, the CLI stamps exactly as `sdk.d.ts` says: the first
  assistant message and the result of a prompted turn, and nothing on a
  notification turn. An error result carries both fields as well; that is
  read from the bundle's `resultFields()` and is unverified, since no probe
  produced one (IMM-2205).
- **Consumption**: the runner passes `--replay-user-messages`
  (`Options.extraArgs`), so the CLI echoes each message it takes up as one
  `isReplay` user frame with the message's uuid, just before the turn that
  answers it (or between tool rounds, at a fold). Measured across five
  scenarios, that flag adds exactly those echoes and changes no other
  frame. The mapper only marks the prompt *consumed* from an echo: it binds
  nothing and is not mapped as user input or a message. A prompt the CLI
  has not consumed is never failed for want of a stamp, however many turns
  close meanwhile, which is the race where a prompt is pushed just as the
  CLI ends a turn of its own and reads the prompt only after it goes idle.
- **Folds**:
  - *into a turn the CLI started on its own* (a notification turn when the
    prompt arrives) the first assistant message after the fold carries the
    prompt's uuid. The mapper ends the turn so far as a successful
    unprompted turn and opens the prompt's turn there, with no `IDLE`
    between, so the reply from the fold on, structured output included, is
    the prompt's. The `result`'s usage goes to the prompt's turn: the CLI
    reports one turn and cannot split it.
  - *into a prompted turn* no assistant message is stamped, and the
    `result` lists the folded uuid after the turn's own. The folded prompt
    gets a `TurnCompleted` with the same turn id and outcome as the turn it
    joined and no `TurnStarted` of its own. Its echo, which comes at the
    fold, already binds it to that turn, so a query that dies before the
    `result` fails it with the turn it joined. The `result` can take that
    back: when it carries `user_message_uuids` and does not list the
    prompt, the CLI took it off its queue for its next turn rather than
    folding it (`sdk.d.ts`: the list holds every fold), so it returns to
    the unbound prompts and is spared `MISSING_STAMP_REASON` at that one
    result. Without the field (an older CLI) the echo's fold stands.
- **Batches** (read from `sdk.d.ts`, not measured): messages sent close
  together can run as one turn whose `user_message_uuid` is the LAST
  member's, with `user_message_uuids` listing them all in consumption
  order. The mapper opens the turn for the first prompt listed, so the
  members complete in the order they were taken in. `FakeCli({ batch:
  true })` models it.
- **Follow-ups fold** (IMM-2209): every prompt of the running query's
  output format is pushed into the CLI's input at once, mid-turn included,
  as the Claude CLI takes a message typed while it works. The CLI takes it
  in between tool rounds and folds it into the turn running, or, when it
  arrives after the turn's last tool round, runs it as the next turn. Both
  are bound by the stamps above, and modelled by `FakeCli({ fold: true })`
  in `cliStamp.ts`. **Unverified against a live model**: the fold point
  (between tool rounds, never after the final reply) comes from the #109
  probes against the fake API (`R2`, a fold into a prompted turn after the
  R1 race), not from a probe written for this change. Prompts folded into
  one turn share its one reply and, for a structured turn, its one
  `structured_output`.
  - *Prompt taken in*: `PromptConsumed { prompt_id }` (capability
    `prompt_consumed`) goes out once per prompt, at whichever comes first
    of its echo and a stamp naming it (a CLI may stamp before it echoes,
    and one may not echo at all). Huddle uses it to clear the message's
    queued mark. Once `stop()` has begun none is sent: an interrupt leaves
    queued messages to run, so the CLI can still take one in while the
    query winds down, and Huddle keeps that one queued for the next launch.
  - *Everything unfinished fails together*: a query that ends fails the
    open turn, every prompt folded into it and every prompt sent and not yet
    taken in (`failOpenTurn`), each with the reason; `stop()` does the same
    with `SESSION_STOPPED_REASON` and `TurnFailure.STOPPED`, and fails the
    prompts still waiting for another format too. Huddle stores
    `INTERRUPTED` in place of `STOPPED` when it ended the harness itself.
  - *Turn ids* are random UUIDs (`MapperOptions.newTurnId`), unique within
    the session across launches: the `turn-N` counter they replace started
    again at 1 in every resumed process, and folding makes prompts sharing
    a turn id a normal case.
- **Missing stamps** fail loudly rather than falling back to the order
  rule. When a `result` closes after the CLI consumed a prompt and no stamp
  named it, that prompt was answered by a turn that does not say so (a
  zeroed error result, or a CLI that does not stamp): it fails with
  `MISSING_STAMP_REASON` in a turn of its own, `onError` gets
  `MISSING_STAMP_ERROR`, and the runner moves on to the next prompt rather
  than waiting for good. The order rule is the bug this replaced: it hands
  an unprompted turn's reply, or none, to the waiting prompt, and a wrong
  structured value passed as success is worse than a failed message.
- **A CLI that neither stamps nor echoes** (IMM-2205) would leave its
  prompt unbound for good, a silent wedge. So a `result` fails every prompt
  still unconsumed, with `NO_REPLAY_REASON` in a turn of its own, except one
  sent while the closing turn ran (IMM-2209: the CLI may run it after that
  turn, so the next `result` decides it), when all three hold: the session
  has never seen a replay echo; no `task_notification` arrived while main
  had no turn open since the last `result`; and the result made a model
  call or failed (not `num_turns` 0 with no error). `onError` gets
  `NO_REPLAY_ERROR` the first time. When the result is an error its own
  text follows the reason (`NO_REPLAY_SAID`), in the failure and in
  `onError`, so a startup error is not reported only as a CLI that does not
  echo.
  - A notification inside an open turn is ignored: every sub-agent stop
    emits one, a foreground sub-agent's included, and that starts no turn.
    It is a flag, not a count, so notices the CLI batches into one turn are
    cleared by that turn's result, error results included. It is cleared
    too when the query ends (on its own, on a swap or on stop), since a
    notice the next CLI process redelivers comes with its own
    notification.
  - **Residual wedge, unmeasured.** "No turn open" means the mapper has
    seen no first assistant frame yet, so the window includes the API
    latency after a prompt is pushed. On a CLI that neither echoes nor
    stamps, a background task that finishes in that gap sets the flag; if
    the CLI folds the notice into the prompt's turn, that one result is
    excused and the prompt stays unbound, holding the queue as before. The
    obvious mitigation, treating a pushed but unconsumed prompt as not
    idle, is not taken: in the `resume` probe the redelivered notice's
    notification arrived after the prompt was pushed and before the CLI
    took it up, so that rule would fail a prompt a healthy CLI then
    answers.
  - A healthy CLI's first echo disarms the guard for the session. Before
    that, the claim that only a notice turn can close ahead of a sent
    prompt is **verified only by two probes** from PR #109 (`r-notify` and
    `resume`, where the notification came first). Not covered, and able to
    fail a prompt that is then answered on a freshly started process: a
    turn the CLI starts on its own with no `task_notification` frame (an
    `asyncRewake` hook exiting 2, or one of the CLI's other
    `task-notification` enqueue sites such as Monitor, wakeups and the
    inbox, since the frame's only emitter needs a registered task); two
    notices that arrive together and run as two separate turns; and a
    notice that arrives during a notice turn and then gets a turn of its
    own.
- **Failing a prompt that never ran** (a swap wait that ran out, a send
  that could not start) gives it a `TurnStarted` and a failed
  `TurnCompleted` under a turn id of its own, even while an unprompted turn
  is open; that open turn is left as it is and no state change is sent for
  the failed one while it runs.
- **Retries**: an `api_retry` carries no stamp and starts no turn; it is
  sent as `ProviderError` on its own. A provider-error streak
  (the removed harness lab counted one, IMM-2560) resets on `TurnStarted`, `ToolStarted` and
  `Message`, not on `TurnCompleted`, so retries that come before the next
  turn's first assistant message count on top of any streak the previous
  turn ended with. That carries over only when the previous turn ended on
  provider errors with no model output after them (a turn that ended with a
  message or a tool call left the streak at 0), and then the cap
  (`max_provider_errors`, default 5) can stop the next turn after fewer
  retries of its own: as few as one. Before IMM-2196 the retry opened the
  turn, and its `TurnStarted` reset the streak. Left as is here because the
  fix (reset on `TurnCompleted`) belongs in the server, which this change
  does not touch.
- **Query end**: when the session's unstructured query ends on its own, a
  prompt still open fails with `QUERY_ENDED_REASON`, since a crash's zeroed
  result names no message.
- **Tool search off Anthropic (IMM-2788)**: for any provider but `anthropic` the runner sets `ENABLE_TOOL_SEARCH=false` and `CLAUDE_CODE_MAX_RETRIES=2` (unless the pod sets it) and drops `ToolSearch`. An `anthropic_api_key` provider with a custom base URL (a relay that may front llama.cpp) also runs without tool search (IMM-2835): `LabEnv` in `server/labenv.go` sets `HUDDLE_TOOL_SEARCH=off`, which `readEnv` turns into `toolSearchOff` and `usesToolSearch(provider, toolSearchOff)` honours; the default Anthropic API URL and an empty base URL keep it. Trade-off: on local models and relays the project MCP servers' tool lists now go up front. Sessions that already hit the `tool_reference` template error need a new session: their history keeps the block and resuming still fails.
- **Web search off Anthropic (IMM-2902)**: for any provider but `anthropic` the runner adds `WebSearch` to `disallowedTools` (`usesWebSearch` in `src/runner.ts`), because the tool sends Anthropic's server-side `web_search` tool, which an OpenAI-compatible provider cannot serve: on llama-swap it returned no results and the agent reported the web as unreachable. `WebFetch` runs in the pod and stays. Not covered yet: an `anthropic_api_key` relay with a custom base URL (IMM-2835) keeps `WebSearch`.
- **Tools**: `PreToolUse` allows exactly `ALLOWED_TOOLS` in `src/runner.ts`
  (`Read`, `ToolSearch` (Anthropic provider only: any other provider runs with `ENABLE_TOOL_SEARCH=false` and without it, IMM-2788, because its `tool_reference` result breaks llama.cpp chat templates), `Skill`, `ReportFindings`, `mcp__huddle__dispatch_agent`
  (below), `TaskStop`, and `EnterPlanMode` and `ExitPlanMode`) with an explicit `allow`, so nothing
  waits on a permission prompt no one can answer, and the tool finishes
  from its result as usual. Every other tool, including unknown names and
  every `mcp__*` tool, is denied and finishes as `DENIED`, unless
  permission prompts are on (below), when it is held for a person instead.
  Sessions turn them on; without it a call is still denied. The rule is the same inside sub-agents. Hello
  reports the session's list as `Capabilities.allowed_tools`.
- **Launch profile** (IMM-2883): `HUDDLE_PROFILE=coder`, set by the server on
  a child whose `dispatch_agent` call asked for `profile: "coder"`
  (`src/profile.ts`). The child runs with a short system prompt that replaces
  the SDK's default (`Options.systemPrompt` as a string; project instructions
  follow it), `Options.tools` of exactly Read, Edit, Write, Bash, Grep and
  Glob, no MCP server and no `dispatch_agent`, and `skills: []`. It only
  narrows: the no-prompt allowlist is intersected with the six tools (so it is
  Read alone) and permissions are the launch's own. An unknown name stops the
  harness at start. Measured starting context and method:
  `docs/harness-contract.md`; the probe is `probes/context-size`.
- **Per-session allowlist** (IMM-2101): `HUDDLE_HARNESS_ALLOWED_TOOLS`, a
  comma-separated list, narrows `ALLOWED_TOOLS` for one session to its
  intersection with the list (`selectAllowedTools`). It never widens it:
  a name outside `ALLOWED_TOOLS` is ignored and logged to stderr. Unset
  means every default tool; set to the empty string it means none. A
  default tool the session left out is denied with the reason "This
  session does not allow this tool; do not retry it", and is also passed
  to the SDK as `disallowedTools`, so the model is not offered it at all;
  the `PreToolUse` check stays the enforcement. Tools outside
  `ALLOWED_TOOLS` are still offered and denied, as before. A launch may pass
  the env from a session's `allowed_tools`.
- **Temperature** (IMM-2219): a `Prompt.temperature` runs that turn in a
  query whose CLI process has `CLAUDE_CODE_EXTRA_BODY={"temperature":t}`
  in its env (`EXTRA_BODY_ENV`). Agent SDK 0.3.322 has no temperature
  option: `sdk.d.ts` never says `temperature`, and the one hit in
  `sdk.mjs` is the MCP sampling schema. Read statically from the CLI
  binary, the main request sets `temperature` from an internal override
  that no option or setting writes (`ne.temperatureOverride ?? 1`, and only
  for models the CLI believes accept one), then spreads the parsed
  `CLAUDE_CODE_EXTRA_BODY` object (read from the process env on each
  request) after it, so the env's value wins on the turn's main requests,
  root agent and sub-agents alike. That is the guarantee, and it is
  narrower than "every model call": other calls the CLI makes build their
  own bodies. The auto-mode classifier's calls pass the extra body too
  (`extraBodyParams`), and whether others, such as a session title, do was
  not established. Two more limits, both read from the bundle:
  - **hipaa mode drops it silently.** The function that parses
    `CLAUDE_CODE_EXTRA_BODY` returns nothing when the CLI runs in its hipaa
    mode (`TL()`, which is `hs("hipaa")`), logging only at debug level
    ("experimental betas are disabled by your organization's policy"), so
    the turn runs at the provider's default with no error. Huddle does not
    set that mode.
  - **Claude models take none.** The CLI's own `acceptsTemperature` table
    (`bT`, up to `claude-opus-4-8`) says only `claude-3-*` and the models
    before `claude-opus-4-7` take one, and it drops temperature whenever
    thinking is on, which these models do not let you turn off. So the
    server refuses a temperature on `anthropic_api_key` (docs/sessions.md,
    *Temperature*); this path is for Ollama and OpenAI-compatible models.
  The runner keeps any `CLAUDE_CODE_EXTRA_BODY` the pod already sets and
  adds the temperature to it (`extraBodyWithTemperature`); a value that is
  not a JSON object is replaced. `CLAUDE_CODE_AUTO_MODE_TEMPERATURE` only feeds the
  auto-mode classifier's own calls. The env is fixed when the query
  starts, so the runner keeps one query per (output format, temperature)
  pair: a prompt with another temperature, or none after one, waits for a
  quiet query and swaps it, resumed on the same session, exactly as a
  change of output format does. A prompt without one gets the env as it
  was, so the provider's default applies. Each change costs one more CLI
  start before the turn (and another to change back), not measured; keep
  one temperature for a run of prompts. A prompt with another temperature
  is never folded into an open turn, as one of the same format is
  (IMM-2209): it is held until the turn is over. `Hello` reports
  `capabilities.temperature`. All of this was read in the bundle, not
  measured against a live CLI.
- **Sub-agents run in pods of their own** (IMM-2655, part of IMM-2650,
  `docs/design/subagent-pods.md`). The SDK's in-process `Agent` and `Task`
  tools are gone, with their companions `ListAgents` and `SendMessage`
  (`SDK_SUBAGENT_TOOLS`; `TaskStop` stays, since it also stops background
  Bash shells): they are not in `ALLOWED_TOOLS`, and
  every query lists them in `Options.disallowedTools`, so the model is not
  offered them and the hook denies them anyway. A sub-agent they started
  would share this pod's one memory limit. In their place each query gets an
  in-process MCP server `huddle` (`src/dispatch.ts`, `createSdkMcpServer`)
  with one tool, `dispatch_agent(prompt, agent_type?, description?, image?, model?, provider?, profile?, background?)`,
  so the model calls `mcp__huddle__dispatch_agent`. The tool description says
  that a child's `/repos` is private to its pod (IMM-3099): a child that
  changed code there pushes its branch to `origin` before it ends and reports
  the branch and head, and the parent runs `git fetch`. IMM-3110: `dispatch_agent`, `list_agents` and `read_agent` are registered with `annotations: { readOnlyHint: true }`, because the CLI runs a turn's tool calls together only for a concurrency-safe tool, which for an MCP tool is that hint, so without it three dispatches in one turn ran one at a time; `stop_agent` is registered with `annotations: { destructiveHint: true }` instead. A call sends
  `FromHarness.dispatch_requested` (request id, the CLI's tool use id from
  the call's `_meta["claudecode/toolUseId"]`, else the id the `PreToolUse`
  hook saw for that call, matched by prompt, so the child's
  `parent_tool_call_id` matches the tool card; the prompt, the label, the
  image) on the hub stream, and stays pending until the
  `ToHarness.dispatch_result` with the same request id arrives
  (`DispatchBroker`, matched by id, so calls overlap freely). The server runs
  the child in its own pod, enforces fan-out, depth and the per-project cap,
  and yields the parent's provider slot meanwhile. An error result (the child
  failed, was killed for memory, was stopped, or the launch was refused) is
  an error tool result, so the parent carries on. The tool is offered only
  when the session may run it: an unattended session gets no `mcpServers` and
  no allowlist, and a session whose `HUDDLE_HARNESS_ALLOWED_TOOLS` leaves it
  out does not either. A call ends exactly once: by its result, by the CLI
  aborting it (which sends `FromHarness.dispatch_cancel` so the server stops
  the child, IMM-2659), by the turn being interrupted by a person's new message (`InterruptTurn.
  detach_children`, a send now), which sends `FromHarness.dispatch_detach`
  instead and ends the call with an ok result saying the child continues in
  the background (IMM-3096: a person's new message must not kill the child's
  work). The entry stays, detaching, until the server answers the detach
  (`dispatch_result.detached`); a hub reconnect resends it
  (`DispatchBroker.resendDetaches`), and a result that arrives meanwhile is
  not dropped, the server delivers it as a message. A Cancel turn (no
  `detach_children`) and a session that is itself a sub-agent (`canDetach`
  false: it ends with its turn) cancel the calls and stop the children as
  before. Or by `failAll` when the run itself ends (a stop, the query
  ending, process exit). A hub stream ending and reconnecting fails nothing:
  the server's wait survives a reconnect and answers on the current stream
  (`Session.RespondDispatch`), so the result arrives on the new one. A request
  is not queued for a later stream: with no live stream the call fails at
  once. (A request written to a stream that dies before the server read it is
  not resent, so that call waits until a stop; the server never saw it.) The server's `server.timeout` for the tool is 24 hours
  (`DISPATCH_TIMEOUT_MS`), so a long child does not hit the CLI's own tool
  timeout. The tool shows in the parent's stream as an ordinary
  `ToolStarted`/`ToolFinished` pair named `mcp__huddle__dispatch_agent`, and
  the Activity label for an agent running it reads "Waiting on a sub-agent".
  **Unverified live** (no live model calls here): that the CLI sends the tool
  use id in `_meta` (read from the CLI binary's strings, not run; the hook's
  id is the fallback, then the request id) and that its per-server
  `timeout` is honoured for an SDK server beyond the CLI's default. A call the
  CLI aborts sends `dispatch_cancel` and then waits for the server's error
  reply (which carries any kept worktree), up to `DISPATCH_CANCEL_WAIT_MS`
  (35s, a little over twice the server's stop timeout), so the parent's
  provider slot is back before the tool result is sent; an interrupted turn
  and a structured or fresh query that ends while the session lives cancel
  every pending call at once (a send now's interrupt detaches, as above; an
  abort that the interrupt itself causes is detached too, via
  `DispatchBroker.beginInterrupt`; a Cancel turn's cancels). **Background (IMM-3096, default since IMM-3103):** a
  call that omits `background` sends it unset and the server decides:
  background for a session that can receive the result, a blocking wait for
  a single-reply one (a sub-agent, a workflow step session). `background: false`
  waits. The harness handles either answer. A new harness on a
  server older than IMM-3096 blocks, because that server ignores the field.
  An old harness (IMM-3096 to IMM-3102) on a new server blocks, because it
  does not advertise the `dispatch_background_default` capability (this
  harness sets it in its Hello), and the server runs an unset call in the
  background only for a Hello that does. There is no rollout-order
  requirement (`docs/sessions.md`).
  With `background: true` the request carries `background` and the server answers
  at once with `child_session_id` and `child_title`; the call returns that
  at once, so the turn can end. The child's result then arrives later as a
  new prompt starting `[Sub-agent finished]`, with no `[From ...]` prefix,
  which starts a new turn. A single-reply session (a sub-agent itself) is
  refused an explicit `background: true` by the server with an error result. A stop or the session's end sends no cancel:
  the server stops a parent's children with it (IMM-2659). The stop is the cascade's: a pod still starting starts, then stops.
- **list_agents, read_agent, stop_agent (IMM-3097):** three more tools on
  the same `huddle` MCP server, offered wherever `dispatch_agent` is (attended
  sessions; not under a profile), in `src/agents.ts` (`AgentsBroker`,
  `agentTools`; `createDispatchServer(broker, agents)` registers them). Each
  call sends `FromHarness.list_agents_requested`, `read_agent_requested` or
  `stop_agent_requested` and waits for `ToHarness.agents_result` with the same
  request id (a backstop of `AGENTS_WAIT_MS`, 70s, because a stop waits for
  the child to end). The server scopes them to this session's own direct
  children and answers a refusal (another session's child, a grandchild, an
  unknown id) with `error`, returned as an error tool result. A stopped
  child's result is not delivered as `[Sub-agent finished]`. They work only on
  a stream whose `Attached.agent_control` is true (`AgentsBroker.setSupported`,
  from `dispatchHandlers`); against an older server each fails at once with an
  error result and sends nothing. The calls are in the allowlist
  (`ALLOWED_TOOLS`, so Hello's `allowed_tools` lists them) and end with the
  query (`failAll`).
- **A worktree per dispatched child** (IMM-2656): the server sets
  `HUDDLE_WORKTREE_ID` to the child's session id on a dispatched child
  only (`src/worktree.ts`). At start, when the workspace root is a git
  repository with a commit, the harness runs `git worktree add -b
  huddle/<id> <workspace>/.huddle/worktrees/<id>` at HEAD and sets the
  agent's working directory (`HUDDLE_WORKDIR`'s value, `config.workdir`) to
  it; otherwise the child shares the directory. At the end (`endWorktree`,
  in the one finish path, so a stop counts) a clean worktree (no changes, no
  new commits) is removed with its branch; anything else is kept; either way it sends
  `FromHarness.worktree_report`. The image carries `git` for this, and `curl` with
  `ca-certificates` (IMM-2901), and nothing else new. See `docs/design/subagent-pods.md` section 5b.
- **The session's git branch** (IMM-2952, `src/branch.ts`): every session, root or child, reports the
  branch its workspace is on as `FromHarness.branch_report`. `BranchWatcher` reads it with
  `git rev-parse --verify HEAD` then `git symbolic-ref HEAD` in the agent's working directory
  (`config.workdir`, then each `WorkspaceChanged.cwd`) at start (beside the session, never awaited: it retries for up to 5s until the stream is up), and after every
  `ToolFinished`, `TurnCompleted` and `WorkspaceChanged` the runner emits, and sends only when the branch differs
  from the last one that reached a live stream (`HubClient.sendBranchReport` is false without one, so an unsent
  branch is retried at the next check). Reads never overlap: a check that arrives during a read runs once more after it.
  No branch is an empty report, never an error: not a repository or no git, an unborn branch (symbolic-ref would still
  name it, so HEAD is checked first) or a detached HEAD. A read has its own git with a 5s timeout that kills it (`branchGit`) and a 5s deadline in the
  watcher; a read that times out is "could not read" (reported to stderr, nothing sent, the last branch kept), never "no branch".
- **The project's MCP servers** (IMM-2676, `src/mcp.ts`): `HUDDLE_MCP_SERVERS`
  is a comma separated list of server names (names only: the API holds each
  URL and credential). A name must match `^[a-z]([a-z0-9]|_[a-z0-9])*$`, at
  most 20 characters, and not be `huddle`; others are skipped and reported by
  name. For each valid name the harness registers an in-process SDK MCP server
  of that name (`@modelcontextprotocol/sdk` `McpServer`, with its own
  `tools/list` and `tools/call` handlers, so the remote `inputSchema` and the
  result's `content`, `structuredContent` and `isError` pass through as sent).
  `tools/list` sends `FromHarness.mcp_list_tools` each time the CLI asks until
  one succeeds, then keeps the answer; a failure is logged by kind only, the
  server has no tools that query, and the session goes on. `tools/call` sends
  `mcp_call_tool`; an abort or an interrupt sends `mcp_cancel` and ends the
  call. Each `McpErrorKind` becomes a fixed error text for the model
  (`NEEDS_AUTH`: "the <name> server needs reconnecting in project settings").
  A request with no answer in `MCP_CALL_TIMEOUT_MS` (75s, a little over the
  server's 60s call deadline) fails with a timeout and sends `mcp_cancel`.
  The tools are not on the allowlist and not in Hello's `allowed_tools`:
  `mcp__<name>__*` of a configured name goes to the person like any other
  tool (an always-allow rule for the exact tool, `mcp__<name>__<tool>`, stored by the server, is the only way it runs unasked (IMM-2678); Auto mode does not allow it either, the server's `autoAllowPending` skips every `mcp__*` call), and any other `mcp__*` name is
  denied outright even where other tools are asked. Only a session that holds
  calls (`HUDDLE_ASK_PERMISSION`, attended) registers the servers; an
  unattended session reads no names and does no MCP work. A dispatched child
  is a harness of its own and gets the servers from the env the server gives
  it.
- **The session's skills** (IMM-2879, `src/skills.ts`): `HUDDLE_SKILLS` is a
  JSON array of `{id, name, sha256}` (the launch's resolved skills, no bytes;
  unset for none). `readEnv` keeps the valid, distinct entries (a UUID id, a
  skill name `^[a-z0-9]+(-[a-z0-9]+)*$` of at most 64 characters, a 64-digit
  lower-case sha256, at most 64 entries) and names the others in the log; an
  unattended session reads none. Before the first query starts (`main.ts`
  waits for it, and holds the first prompt, which the server sends with its
  Hello) `loadSkills` removes `$CLAUDE_CONFIG_DIR/huddle-skills` (so no skill
  of an earlier start survives), asks the server for each bundle with
  `FromHarness.skill_fetch` on the hub stream (3 at a time, 30s each, 90s in
  all; no credential is in the pod) and, for each, (1) unpacks the zip with
  its own reader (`unzipBundle`): the caps of `skills/bundle.go`, no
  encryption, zip64, link or device entry, no `..`, absolute, backslash,
  NUL or drive-letter path, no case clash or file that is also a directory,
  size and CRC checked, the inflated size bounded by the declared one; (2)
  computes the canonical content hash (`contentHash`, the same bytes as
  `skills.contentHash` in Go, pinned by `skills.test.ts` against Go's
  golden value and a zip Go wrote) and refuses the skill unless it equals the
  launched `sha256` (a skill re-uploaded since the launch is skipped; it
  arrives with the next launch); (3) writes it under
  `huddle-skills/skills/<name>/`, files `0444` and directories `0555`,
  created exclusively and checked to stay inside the folder. The folder is
  built beside its final place and renamed in. A skill that fails any step is
  skipped, logged by name and reason, and never ends the session. The result
  goes to the server as `FromHarness.skills_loaded` (`loaded` names, and
  `skipped` with `skill_id`, `name` and a fixed `reason`), a message of its own
  because the Hello that opens the stream comes before the fetches.
  **Where the SDK finds them** (`probes/skills-discovery/`, run against the
  real CLI under `env -i` and a loopback fake): with `settingSources: []`,
  which the runner needs so no `settings.json` can add hooks, a skill in
  `$CLAUDE_CONFIG_DIR/skills` is not found; with `['user']` it is, and a
  `settings.json` there would be read too. A local plugin is found with
  `settingSources: []`, and `skills: []` hides it. So the folder is a plugin
  named `huddle` passed as `Options.plugins`, and the model sees its skills as
  `huddle:<name>`. `Skill` is already in `ALLOWED_TOOLS`; the plugin is passed
  only when the allowlist keeps it. An unattended session gets none (no plugin,
  `skills: []`).
- **Unattended sessions** (IMM-2217): with `HUDDLE_UNATTENDED` set to
  `true` or `1` (it turns `HUDDLE_ASK_PERMISSION` off and empties the
  allowlist), every query starts with Agent SDK options that leave nothing
  to call and nobody to ask: `tools: []` (no built-in tool, so no `Agent`,
  `Task` or `Skill` either, and no `dispatch_agent`: no `mcpServers` is passed), `strictMcpConfig: true` with no `mcpServers`
  (no MCP from `.mcp.json`, settings, plugins or agent frontmatter),
  `skills: []` (leaving it out is not "off"), `verbatimPrompts: true` (each
  prompt goes with `client_composed`, so untrusted text dispatches no slash
  command and expands no `@path`), `permissionMode: 'dontAsk'` and
  `permissionPrompts: 'none'`, with no `canUseTool`. `settingSources: []`,
  as for every session, loads no settings-file hooks, and no `agents` or
  `plugins` are passed. The `PreToolUse` hook denies any call that still
  arrives, with "This session is unattended: it runs no tools, so answer
  from the prompt alone; do not retry", except a structured query's
  `StructuredOutput` for the root agent. `Hello` reports
  `capabilities.unattended`. The session is unattended for its life, so no
  query swap depends on it. `tools: []` leaves the SDK's `StructuredOutput`
  tool in place: **measured** on 2026-11-15 against the real bundled CLI
  2.1.322 (Agent SDK 0.3.322) with a fake API, where it was the only tool
  offered and its value came back as `structured_output` (IMM-2224; the
  probe and how to run it safely are in
  `probes/structured-output-unattended/`).
- **Permission prompts** (IMM-2063): with `HUDDLE_ASK_PERMISSION` set to
  `true` or `1`, a tool outside `ALLOWED_TOOLS` is held for a person's
  decision instead of denied. `PreToolUse` answers `ask` (so even a tool the
  SDK would run unasked is asked about) and does not wait itself; the SDK's
  `canUseTool` callback, registered only then with `permissionMode:
  'default'`, sends `PermissionRequested` under a random request id and
  waits, with no deadline of its own, for the hub's `PermissionDecision` or
  the call's abort signal. Allow runs the call (with the edited input when
  the decision has one, and the picked suggestions as session-scoped rules);
  deny, an edited input that is not a JSON object, an abort and a stop all
  close it `DENIED`; each ends with `PermissionResolved`. Several calls can
  be held at once. Only the SDK's `addRules` suggestions are offered, at
  session scope, and only those the harness can enforce itself (IMM-2011):
  a hook decision overrides the SDK's own rules, so the `PreToolUse` hook
  checks the picked rules before asking, allowing or denying a matching call
  without a prompt (deny wins). It matches whole-tool rules, `Bash` exact
  commands and `prefix:*` rules (refusing any command with shell control
  characters, so `npm test && rm -rf` never matches `npm test:*`), and
  `WebFetch` `domain:` rules by exact URL host. A `prefix:*` rule whose
  first word runs other commands (a shell, interpreter or wrapper such as
  `bash`, `sh -c`, `env`, `xargs`, `python3`, `sudo` or `timeout`, a
  variable assignment or a quoted word) is never offered, since it would
  allow everything. Nor is a one-word `prefix:*` rule such as `git:*`,
  `npm:*`, `sed:*`, `tar:*` or `make:*`, or one whose second word is an
  option (`git -c:*`): most tools run other commands from their arguments
  (`git -c alias.x=!id x`), so the prefix must name a subcommand, as
  `git status:*` does (IMM-2012 review). Exact-command rules are unaffected.
  A two-word prefix can still be broad (`npm run:*` runs any script in
  `package.json`); such a rule only appears when the SDK suggests it and a
  person ticks it. A suggestion with any other rule is not offered. The
  rules live in the harness process: they apply to every later call of the
  session, the sub-agents' included, whoever answered, and are lost when
  the harness stops (a stop). `PermissionResolved` echoes the applied `answered_by` and
  `answerer`. Hello reports `permission_requests` true. Off (the default) keeps the deny.
- **Project rules** (IMM-2417): Huddle's `PermissionRules` message replaces the
  harness's list of the project's always-allow rules (`setProjectRules`),
  checked after the session's picked rules in the PreToolUse hook and in
  `canUseTool`, with the same fail-closed `ruleMatches`. A match allows the
  call with no hold and emits `PermissionRequested` then `PermissionResolved`
  (ALLOWED, answered by RULE, `rule` the text), setting no state. The list
  survives anything but a replace, which is how a deletion takes effect. A
  compound Bash command (`&&`, `||`, `;`, newline) is allowed when every
  part matches a rule or is a `cd` inside the working directory (IMM-2580,
  `bashAllowedByRules`, `bashParts.ts`; docs/sessions.md). A
  suggestion that is one rule is offered with `tool_name` and `rule_content`
  so Huddle can store it. Hello reports `project_permission_rules` when the
  session holds calls.
- **Tool input and output** (IMM-2409): `ToolStarted.input_json` is the
  `tool_use` input whole as compact JSON and `ToolFinished.output` is the
  `tool_result` content as text (text blocks joined with a newline, any other
  block shown as `[image]`, `[document]` and so on). Both go through the
  same secret redaction as hook payloads (the `secretValues()` set, also the
  JSON-escaped spelling), redacted before the cut so a secret straddling the
  cap is never half kept, then cut at `MAX_TOOL_IO_BYTES` (16 KiB of UTF-8)
  with `input_truncated` / `output_truncated` set. `input_summary` is still
  the 500 character summary, now redacted the same way (before its cut). A `DENIED` tool has no output.
- **Questions** (IMM-2015): with permission prompts on, `AskUserQuestion`
  reaches `canUseTool` and is held: the harness sends `QuestionAsked` under
  a random request id, with the questions and options from the tool input
  (secrets redacted), and waits, with no deadline of its own, for the hub's
  `QuestionAnswer`. It then sends `QuestionAnswered` with each answer and
  returns `allow` with `updatedInput` set to the input plus `answers`, keyed
  by question text, the SDK's format: the picked labels and your own answer
  joined with `, ` (`answerFor`), or for None of these / discuss the fixed
  `DISCUSS_ANSWER` plus any note. An answer with `answered_by` TIMEOUT (the
  server's held-call timeout, IMM-2177) gives every question the fixed
  `TIMEOUT_ANSWER` instead, whatever its replies say: nobody answered in
  time, do not assume an answer. A stop cancels a held question
  (`QUESTION_OUTCOME_CANCELLED`). Input the harness cannot read is denied.
  Hello reports `question_requests` true. Off, the
  `PreToolUse` hook still denies it.
- **Attachments** (IMM-2220, capabilities `inline_media_types` and
  `attachment_files`): a `Prompt`'s `attachments` are delivered by type
  (`attachmentsFromWire`, `promptContent` and `writeAttachmentFiles` in
  `src/runner.ts`).
  - An **inline** one goes in the same user message, whose content becomes
    an array: a text block with the prompt's text, then one block per
    inline attachment, in order. An image (`image/png`, `image/jpeg`,
    `image/webp`, `image/gif`) is an `image` block and a PDF a `document`
    block, each with a `{ type: 'base64', media_type, data }` source.
    `SDKUserMessage.message` is a Messages API `MessageParam`, and
    `@anthropic-ai/sdk`'s `ContentBlockParam` holds `ImageBlockParam` and
    `DocumentBlockParam` with `Base64PDFSource` (checked statically in
    `sdk.d.ts` and the SDK's `messages.d.ts`). Hello's
    `inline_media_types` lists these five. One marked inline of any other
    type is written as a file instead.
  - **Any other** is written into the working directory at
    `attachments/<prompt_id>/<name>`. The name is sanitised by
    `safeFileName`: its last path segment only, anything but letters,
    digits, dot, dash, underscore and space replaced by `_`, no leading
    dots, at most 100 characters, a fallback `attachment-<n>` when nothing
    is left; the prompt id is sanitised the same way. `uniqueFileNames`
    then gives each a path of its own, a numeric prefix (`2-`, `3-`, ...)
    skipping any name already taken. No symlink is followed: each
    directory level is made or checked with `lstat`, the directory's real
    path must be where it was meant to be, and each file is opened with
    `O_CREAT | O_EXCL | O_NOFOLLOW`, so a symlink the agent put at
    `attachments/`, at the prompt's directory or at a file's path fails
    the turn instead of being written through. A regular file already at
    the path (the same prompt delivered again after a resume) is
    replaced. A note is appended to the
    prompt's text listing each file's path, type and size. A file that
    cannot be written fails the prompt's turn without running it. Hello
    says `attachment_files` true. The files stay after the turn: the
    working directory is the project's, so nothing deletes them.
  - A prompt without inline attachments stays a plain string, exactly as
    before.
  - **A prompt with attachments is never folded**: it waits in the queue
    until no prompt sent before it is in flight and no turn is open, a
    turn the CLI started on its own included, and only then is pushed, so
    it starts a turn of its own; prompts behind it wait with it. Huddle
    holds such a message back the same way, so this is the second of two
    guards. The CLI's echo of the message carries array content rather than
    a string; the mapper never reads an echo's content, so binding is
    unchanged (`runner.test.ts`).
  - **Unverified against a live model**: the tests use `FakeCli`, not the
    bundled CLI.
- **Session goal** (IMM-3058, `src/goal.ts`): `HUDDLE_SESSION_GOAL` is the
  active goal as JSON (`objective`, `criteria`, `version`), absent for none;
  `ToHarness.SessionGoal` replaces it live (an edit, or `cleared`).
  While a goal is active a second `Stop` hook (after the observing one)
  blocks the agent's attempt to end its turn, with a reason that gives the
  objective and criteria and asks it to check each against evidence, until
  the agent calls `goal_report` (the in-process MCP server `huddle_goal`,
  tool `mcp__huddle_goal__goal_report`, `{status: "met" | "blocked", text}`).
  The server is created with `alwaysLoad: true` (IMM-3075): with tool search on
  (Anthropic) the SDK otherwise defers an MCP tool's schema until the model
  searches for it, and an agent told to call a tool it cannot see says it has
  none. The hold reason, the kick prompt and session.md all name the tool as
  the model sees it.
  `met` carries the evidence, `blocked` what the agent needs from the owner;
  either ends the hold for that goal version and is sent as a
  `GoalOutcome` with the version. A tool, not parsed text, so the verdict is
  typed. `HUDDLE_GOAL_STOP_LIMIT` (a whole number from 1 to 20, default 3)
  bounds the hold: after that many blocked stops (counted per harness process
  and goal version, not only consecutive ones) the hook lets the
  stop through and sends `GoalOutcome` `stop_limit`; the goal is not
  enforced again until it is edited. The hook and the tool are registered on
  every attended query (a utility query, structured or fresh, is not held)
  and do nothing without a goal, so a goal that arrives mid-run needs no new
  query. An outcome sent while the stream is down is sent again at the next
  stop. Not held to a goal: an unattended session and one under a launch
  profile, which have no tools to report with. The tool is allowed by the
  PreToolUse hook but is not in `ALLOWED_TOOLS`, so the Hello's tool list is
  unchanged; `huddle_goal` is a reserved MCP server name.
  `goal_propose` (IMM-3060, `{objective, criteria, note?}`, same server) lets
  the main agent propose a goal for the owner to approve; a sub-agent is
  denied. It sends `GoalProposal` and answers "Proposed; the owner will
  decide": it never sets, edits or clears the active goal, and the harness
  has no way to approve. At most 10 are sent per process; the server keeps the
  newest as the one pending proposal.
- **Session** (IMM-2010): `HUDDLE_SESSION_ID`, a uuid, names the SDK
  session (`src/session.ts`). Huddle sets it to the session id on
  every container of one session. Before connecting, the harness looks
  for that session's transcript with the SDK's `getSessionMessages` (under
  `$CLAUDE_CONFIG_DIR/projects/`, keyed by the working directory): found,
  it resumes it (`Options.resume`), so the agent remembers the earlier
  turns; not found, it starts the session under that id
  (`Options.sessionId`), so the next container can resume it. Unset or
  empty, or a lookup that fails (logged), lets the SDK pick a fresh id.
  Resuming needs the same `CLAUDE_CONFIG_DIR` and working directory as the
  container that wrote the transcript; the kube driver fixes both
  (`/sessions` and `/workspace`, docs/harness-runtime-kubernetes.md).
- **Structured output** (IMM-2192): a `Prompt` with `output_schema` runs
  its turn with the SDK's structured output (`Options.outputFormat = { type:
  'json_schema', schema }`), and `TurnCompleted.structured_output` is the
  result's `structured_output`. Hello reports `structured_output` true. A
  prompt without a schema runs as before. Prompts of one format go to the
  SDK at once and may fold (*Follow-ups fold*); one of another format waits
  (below).
  - *Patterns are the harness's, not the SDK's* (IMM-2195, `src/patterns.ts`).
    The CLI checks a reply with Ajv on JavaScript's backtracking `RegExp`,
    which the SDK gives no way to replace, and measured under Bun 1.3.9 one
    pattern can take 37 s on one 800-character string. So `relaxPatterns`
    gives the SDK the schema without `pattern` and `patternProperties`, as a
    relaxation (every value the schema accepts, the SDK's copy accepts):
    `patternProperties` goes with its schema's `additionalProperties` and
    every `unevaluatedProperties`; a `not` over a pattern or a `$ref` goes; a
    `oneOf` with one becomes `anyOf`; an `if` with one becomes anyOf of (if
    and then) and else; and a `maxContains` whose `contains` has one goes.
    A subschema left with no keyword Ajv applies becomes `{not: false}`,
    since Ajv skips an always-valid `contains` and then marks no item
    evaluated for `unevaluatedItems`. Huddle refuses at submit a `$ref` into
    any of the moved or removed locations, so the SDK's copy compiles.
    `patternCheck` then checks the reply against the whole schema with Ajv
    (by its `$schema`: 2020-12, 2019-09, draft-07, draft-06 or draft-04) on
    RE2 (re2js), linear in the string, and a reply that fails completes
    the turn failed with `TURN_FAILURE_STRUCTURED_OUTPUT_INVALID` and the
    path and reason. The SDK cannot retry on that. Huddle refuses at submit
    any pattern RE2 and ECMA-262 would read differently
    (`server/schemaregex.go`), so RE2 gives the answer JSON Schema means. A
    schema with no pattern goes to the SDK unchanged and gets no check.
  - *One query per format.* The SDK fixes the format when a query starts: it
    goes to the CLI as `--json-schema` and in the initialize request, and no
    control request changes it (sdk.d.ts and sdk.mjs, agent-sdk 0.3.322).
    So when the next prompt's schema differs from the running query's (by
    `canonicalJson`, so key order does not matter), the runner closes the
    query and starts the next one resumed from the same session
    (`getSessionMessages` decides resume or start under the id, as at
    launch). Prompts with the same schema share one query; the next
    unstructured prompt swaps back.
  - *Why not one query for every format.* The alternative is one query with
    a per-turn SDK MCP tool marked `_meta['claude/endTurn']`, its input
    schema the turn's schema, set with `setMcpServers`. Measured against the
    fake API on 0.3.322 it does not work: the CLI picks up a tool added
    later at once, but never a tool removed or a schema changed under the
    same name, by `setMcpServers({})` or by `notifications/tools/list_changed`,
    even 31 s later. The model would see the first turn's schema for good,
    and a tool per schema would pile up for the life of the query. It also
    exposes the tool to sub-agents.
  - *A swap never kills work.* A prompt that needs another format waits
    until no prompt is in flight and no turn is open (prompts of the same
    format go in at once and may fold, see *Follow-ups fold* above), and
    until the running query is quiet: the CLI reports its session `idle`, no non-ambient task
    is in its latest `background_tasks_changed` set (sub-agents, shell and
    monitor tasks alike), and no permission request or question is held.
    The same set is reported to Huddle as `BackgroundTasksChanged` on main (IMM-2926, `docs/harness-contract.md`),
    only while the reporting query is the running one, and cleared when that query ends.
    Those are the CLI's level signals. The `task_started` and
    `task_notification` bookends are not enough: a finished background
    task's result reaches main in a turn the CLI runs after the bookend, and
    measured against the fake API, closing on the bookend cut that turn
    short (its reply became "No response requested." in the transcript and
    never reached Huddle). `idle` alone is not enough either: the CLI
    reports `idle` while a background shell or monitor task runs (only a
    background sub-agent keeps it `running`), and when the task ends the set
    shrinks at once while `running` comes about 30 ms later, from the loop
    top, as the notification turn starts. So a task leaving the set of a
    query that reads `idle` makes it *settling*: busy until the CLI says
    `idle` again, or until `SETTLE_MS` (10 s) pass with no word, for a task
    that ends with no notification turn. A resumed query starts settling
    too: one resumed after a monitor timeout redelivered that task's notice
    and ran a turn on its own 222 ms after it started, with no prompt sent,
    while one with nothing to redeliver says nothing at all. A fresh query
    that was never sent a prompt is quiet: the CLI says nothing before its
    first prompt. Measured against the fake API: a background sub-agent, a
    background shell, a shell stopped by `TaskStop` in the turn, Monitor,
    and a Monitor stopped by its timeout each kept main's reply to the
    result. `session_state_changed` reaches the harness only
    with `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1`, which the runner sets;
    it reads that message itself and does not map it, so main's reported
    states do not change. Since IMM-2201 the wait has no bound by default:
    the prompt waits for as long as that work is alive, as the CLI's level
    signals (`background_tasks_changed`, `session_state_changed`) and the
    held calls say, and the server times held calls out (10 minutes by
    default). If the session query dies meanwhile, the waiting prompt fails
    with `QUERY_ENDED_REASON`, as the running turn does; nothing else fails
    it. `HUDDLE_STRUCTURED_SWAP_WAIT_MS` sets a bound instead, as an
    operator's safety net (at least 10000, the settling time, as a smaller
    or unreadable value means no bound, and at most 2147483647); when it
    runs out, that prompt fails (`SWAP_WAIT_REASON`, naming what kept the
    query busy) and the running work goes on. The cost of no bound: a CLI
    that never says idle again, or a background task that never exits,
    keeps the prompt waiting while the harness stays alive. The server's
    per-provider run cap bounds it when one is set (it times a message sent
    with no turn open from when that stretch began); with no cap, only a
    person stopping the session does. This applies in both
    directions, so a plain message after a structured turn can wait too.
    While it waits, main sends `StateChanged{IDLE}` with
    `SWAP_WAITING_REASON` and the same detail. Nothing in Huddle shows a
    `StateChanged` reason today, so in the UI the wait is still silent until
    the prompt starts or fails.
  - *A redelivered notice no longer fails the first prompt of a resumed
    query* (fixed in IMM-2196). Measured after a Monitor stopped by its
    timeout: every resumed query redelivers that `stopped` notice, even
    after the query before it had run the notice's turn, and answers it
    with a result that made no API call, about 30 ms after it reports
    running. Attributing by order charged that result to the pending
    prompt, which failed before any model call, and reported the prompt's
    real turn as unprompted, dropping its structured reply. That result
    carries no `user_message_uuid`, so it is now no prompt's turn and opens
    none, and the prompt's own turn, stamped, keeps its reply. Settling a
    resumed query is still needed for the swap gate (a swap must not close
    the query while it runs that notice turn), not for attribution.
  - *Root agent only.* `StructuredOutput` is allowed for the root agent in a
    structured query and denied to a sub-agent (`SUBAGENT_STRUCTURED_REASON`)
    and in any other query. Measured: a sub-agent's API requests do not carry
    the tool. If any query dies on its own, its sub-agents finish `FAILED`
    with `SUBAGENT_QUERY_ENDED_REASON` (never `STOPPED`, which the contract
    reads as finished cleanly) and its held calls are cancelled; on `stop()`
    a sub-agent still running finishes `FAILED` with
    `SUBAGENT_SESSION_STOPPED_REASON`, while main finishes `STOPPED`.
  - *Failures.* `error_max_structured_output_retries` fails the turn with
    `TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES` and the SDK's reason. A turn the
    agent ends without calling `StructuredOutput` (the SDK reminds it once,
    then reports success with no value) fails, never passes as an
    unstructured success. A schema the SDK cannot compile (Go-only regex
    syntax such as `(?i)` or `\A...\z`, which the CLI's Ajv rejects with the
    `u` flag) makes the CLI exit before the turn; the turn fails with the
    CLI's reason (`STRUCTURED_QUERY_FAILED_REASON`) and an unstructured query
    takes over, so the session goes on; the same holds when `query()`
    itself throws, and the prompt is never retried in a loop. A schema whose
    root `type` is not exactly `"object"` fails at once
    (`ROOT_NOT_OBJECT_REASON`), as the CLI's own lint would refuse it. A
    turn the SDK starts on its own (a task notification) is never
    structured. While a structured query is live such a turn still has the
    `StructuredOutput` tool and the CLI's reminder, so it may cost one extra
    model call; the harness allows the call and ignores the value. A query
    stays structured only until the next unstructured prompt.
  - *Regex cost is not bounded here.* The CLI validates with Ajv built with
    fixed options (`allErrors`, `validateFormats: false`,
    `multipleOfPrecision: 6`) and no `regExp` engine option, inside the CLI
    process, so the harness can neither swap in RE2 nor time the validation
    out. Measured in the CLI (Bun): `^(a+)+$` stays flat in string length
    (10 to 100000 characters), but each element under `items` costs about
    0.47 s (64 elements: 31 s), and that is paid again on every retry. The
    fix belongs at submit, in Huddle. `format` is not checked
    (`validateFormats: false`).
- **Compacting on request** (IMM-2455, `runner.test.ts` *compacting the context on request*): `CompactContext { request_id }` goes to `Runner.compactContext`. The SDK has no compact method, so it sends the `/compact` slash command as a user message (with a uuid the mapper does not know, so it opens no turn); the CLI dispatches slash commands unless `verbatimPrompts` is set, which only an unattended session sets, so an unattended session advertises no `compact_context` and refuses. It refuses, with a single `Compaction FINISHED` carrying `request_id` and `error`, when the runner is stopped or not started, a compaction is already running, the query is being swapped or is fresh, or anything is queued, in flight or has an open turn. Otherwise the mapper notes the request, the runner holds every prompt until the compaction is over, and the `PreCompact` and `PostCompact` hooks become `Compaction STARTED` and `FINISHED` with `COMPACTION_TRIGGER_MANUAL` and the request id; a `system/status` with `compact_result: 'failed'` ends it with `compact_error`. Which frames a real CLI sends for `/compact` is not verified (no live CLI is run), so the request also ends, with a FINISHED saying it did not compact when no PostCompact came, on the first of: a result (an error result gives its own text), the session going idle after running (only before a `PreCompact`: once the compaction has started, an idle does not end it, its `PostCompact` does), the query ending, the runner stopping, or a 10-minute bound (`COMPACT_BOUND_MS`). Exactly one FINISHED is sent per request: when the request was settled as failed before the CLI's own `PreCompact` or `PostCompact` came, those late manual hooks of main are dropped rather than sent as a FINISHED with no request id. Then the held prompts go.
- **Context usage** (IMM-2455): after each result that closes a root turn and after each compaction, the runner calls `Query.getContextUsage({ detail: 'summary' })` (fire and forget; skipped for a fresh query, and when the method is missing) and sends `ContextUsage { used_tokens: totalTokens, window_tokens: rawMaxTokens (else maxTokens), estimated: true, model }`. `summary` answers from the last response's usage plus local estimates, with no token-counting API call, so the count is an estimate. The Hello says `context_usage_events`.
- **Interrupting a turn** (IMM-2026, `runner.test.ts` *interrupting a turn*): `InterruptTurn { turn_id }` goes to `Runner.interruptTurn`, which acts only when `turn_id` is the turn open right now (otherwise nothing happens, no SDK call). It marks the turn in the mapper and calls the SDK's `Query.interrupt()` (sdk.d.ts: it aborts the turn running and leaves the query up; on a CLI with `interrupt_receipt_v1` it resolves to `still_queued`, the uuids of messages that survive). The CLI's error result for the aborted turn then closes it: the turn and every prompt folded into it complete as `success false`, `failure TURN_INTERRUPTED`, error `TURN_INTERRUPTED_REASON`. A result that closes the turn as a success stays a success (it finished before the abort landed), and a refused `interrupt()` clears the mark. The public `Query.interrupt()` takes no `cancel_queued` argument, so a prompt the CLI was sent and has not taken in keeps its place and runs after the aborted turn, and the prompts waiting in the runner's own queue are untouched: none is lost and none runs twice. The mapper keys on `is_error`, not on the result's subtype; what a real CLI sends after an interrupt is not verified here (no live CLI is run). With `perTaskStopAffordance` unset, an interrupt also kills background tasks (sdk.d.ts); this harness does not set it. A turn that is aborted can also come back success-shaped: the result has subtype `success` and `is_error` false but `terminal_reason` `aborted_streaming` or `aborted_tools` (sdk.d.ts, `TerminalReason`), so a marked turn closes as `TURN_INTERRUPTED` on either, whatever `is_error` says, while an unmarked turn with such a `terminal_reason` is left as the CLI reported it. Known limitations, both narrow races with no code for them: (1) a no-op interrupt leaves the mark: `Query.interrupt()` resolves without error even if the abort lands on nothing (the turn was already finishing), so the turn stays marked, and if it then ends in some other error result it is labelled `TURN_INTERRUPTED` though the interrupt did not cause it (a success result without an aborted `terminal_reason` is still a success, and the next turn starts unmarked); (2) turn A closes and queued prompt B opens while `interrupt()` for A is in flight: the CLI may abort B, but only A was marked, so B ends as an ordinary failure (or an unmarked aborted result), not `TURN_INTERRUPTED`.
- **Fresh turns** (IMM-2221, `src/fresh.test.ts`): a `Prompt` with `fresh`
  runs its turn with none of the session's earlier turns, in the same
  harness process. Hello reports `fresh_turns` true. The SDK has no control
  request that clears a query's conversation (sdk.d.ts, `Query`, agent-sdk
  0.3.322), so a fresh prompt gets an SDK query of its own, by the same swap
  as a change of output format (above): the runner closes the running query
  and starts one under a new random session id (`Options.sessionId`), never
  resumed, with `Options.persistSession` false, so nothing of it is written
  to the sessions volume. Its options are otherwise the session's (model,
  tools, hooks, permissions, unattended), and its schema if it has one.
  - *A side turn.* The next prompt that is not fresh goes back to a query
    resumed from the session's own id (`HUDDLE_SESSION_ID`, or the id the
    SDK picked, remembered before the first swap away), so it continues the
    conversation as it stood before the fresh turn and never sees it. Each
    fresh prompt gets a query of its own, so two fresh turns never see each
    other. This keeps a session that runs thousands of independent tasks
    from carrying any of them, and needs nothing from Huddle across a
    relaunch: the session's transcript is always the one under its own id.
  - *Never folded* (IMM-2209). A fresh prompt waits, like a prompt of
    another format, until no prompt is in flight, no turn is open and the
    query is quiet; so does the next prompt that is not fresh, and nothing
    is ever pushed into a fresh query but the prompt it was started for.
    While one waits, main's `StateChanged{IDLE}` reason is
    `FRESH_WAITING_REASON` (or `RETURN_WAITING_REASON` on the way back),
    and a wait that runs out fails it with `FRESH_WAIT_REASON` (or
    `RETURN_WAIT_REASON`). A fresh query that dies fails only its turn
    (`FRESH_QUERY_FAILED_REASON`), and the session goes on.
  - *Cost.* Each fresh turn closes one query and starts one: with the real
    CLI that is a new CLI process per fresh turn, and the way back resumes
    the session's transcript, a second start (unmeasured: no live CLI was
    run). In the fake (`fresh.test.ts`'s SDK, 300 turns, Node 20) a fresh
    turn took 0.53-0.57 ms against 0.31-0.45 ms for a plain one, with no
    wait. The wait is the swap gate's: none when the turn before ended
    `idle`; up to `SETTLE_MS` (10 s) for the first fresh prompt after each
    relaunch that resumed the session (a resumed query settles, so a
    session that goes idle and is resumed pays it again on its first
    fresh message); and for as long as background work of the previous
    turn runs (no bound by default since IMM-2201, or
    `HUDDLE_STRUCTURED_SWAP_WAIT_MS`).
  - *No auto-memory.* The SDK's auto-memory is kept per working directory,
    not per session, so memories another turn of the workspace saved would
    otherwise reach a fresh turn. A fresh query turns it off both ways the
    CLI reads it: `Options.settings` `{ autoMemoryEnabled: false }` (the
    flag-settings layer, which `settingSources: []` does not suppress) and
    `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` in its env. The session's own
    queries are left as they were. (Unverified against a live CLI: both
    switches are read from sdk.d.ts and the bundle, statically.)
  - *Wiring.* `Runner.prompt` takes the Prompt's fields other than the id
    and the text as one `PromptOptions` object, by name, and
    `wiring.test.ts` fails if `promptHandler` leaves out any Prompt field,
    so a new field cannot be dropped between the hub and the runner.
- **Network tools**: `WebSearch` and `WebFetch` are outside `ALLOWED_TOOLS`,
  so they are denied, and a harness pod could not run a tool that needs the
  network anyway: its NetworkPolicy allows egress only to cluster DNS, the
  hub and the provider endpoint (docs/harness-runtime-kubernetes.md).
  (Unverified: whether `WebSearch` would instead run on the provider's side
  for an Anthropic provider; a local provider such as Ollama has no such
  tool either way.)
- **Shutdown**: `SIGTERM`/`SIGINT` interrupts the SDK session, emits
  `AgentFinished{STOPPED}` for every agent that has not ended, flushes the
  stream, and exits 0. A hub that stays unreachable, or an SDK session that
  ends on its own, exits 1.

## Bumping the Agent SDK

The fakes in the tests (`src/cliStamp.ts`) model the CLI bundled with
0.3.322, so the suite stays green whatever a new CLI does. Before bumping
`@anthropic-ai/claude-agent-sdk`, probe the new CLI against a fake API
(never a live model: `env -i`, a scratch `HOME` and `CLAUDE_CONFIG_DIR`, a
localhost `ANTHROPIC_BASE_URL`, a fake key) and check:

- **The replay echo**: with `--replay-user-messages`, each message sent is
  echoed once as an `isReplay` user frame with the message's `uuid`, when
  the CLI takes it up.
- **The stamp**: the first top-level assistant message of a prompted turn,
  and its `result`, carry `user_message_uuid` and `user_message_uuids`
  naming the message; a notification turn carries neither.
- **Error results**: whether they carry both fields, which is still
  unverified on 0.3.322; update `src/cliStamp.ts` with what is measured.

If the CLI dropped both the echo and the stamp, the harness fails every
prompt with `NO_REPLAY_REASON` rather than wedging, but nothing works: do
not ship the bump. If it dropped one, update `cliStamp.ts` to match before
trusting the suite.

## Container image

`deploy/harness-claude.Dockerfile` builds this package into a runnable
image: stage 1 installs from the lockfile and emits `dist/` (pruned to
production deps); stage 2 is the slim node image with `dist/`,
`node_modules` and `package.json` under `/app`, run as the non-root
`harness` user (uid 10001) with `CLAUDE_CONFIG_DIR=/sessions` and
`HOME=/sessions/home`. Built by the `build-harness-claude` pipeline step
on every push to main, and locally from the repository root:

```sh
docker build -f deploy/harness-claude.Dockerfile -t huddle-go-harness-claude .
```

The image bakes in no credentials and writes nothing under `/app`, so run
it with a read-only root filesystem and only `/workspace`, `/sessions`
and `/tmp` writable:

```sh
docker run --read-only --tmpfs /tmp \
  -v "$PWD/workdir":/workspace \
  -v "$PWD/sessions":/sessions \
  -e HUDDLE_HUB_ADDR=... \
  huddle-go-harness-claude
```

`HUDDLE_HUB_TOKEN` and `HUDDLE_LAUNCH_ID` are passed with the same `-e`
flags at launch; see the [Environment](#environment) contract.

## End-to-end test

`harness/e2e` runs the built harness through the hub's local driver against
a local Ollama model: one prompt in (a `Read` of a file it places in the
workdir, a `Bash` call, and an `Agent` call whose sub-agent reads the same
file), the structured stream out. It checks Hello and its `allowed_tools`,
the root agent, a `Read` that `SUCCEEDED`, a `Bash` that was `DENIED`, that
no allowed tool was denied and every other tool was, raw hooks with
categories, `TurnCompleted`, a sub-agent whose parent link names the
`Agent` call that started it, and that the hub's normal `Session.Stop`
(the local driver sends `SIGTERM`, then `SIGKILL` after a 10s grace)
ends with `AgentFinished{STOPPED}` and exit 0 inside the grace. It builds
nothing and is skipped unless `HUDDLE_TEST_CLAUDE_HARNESS=1`. From the
repository root:

```sh
(cd harnesses/claude && pnpm install --frozen-lockfile && pnpm build)
HUDDLE_TEST_CLAUDE_HARNESS=1 go test ./harness/e2e -run . -v -count=1 -timeout 15m
```

| Variable | Default |
| --- | --- |
| `HUDDLE_TEST_OLLAMA_URL` | `http://192.168.77.11:11434` (an Anthropic-compatible `/v1/messages`) |
| `HUDDLE_TEST_OLLAMA_MODEL` | `qwen3.8:27b` |
| `HUDDLE_TEST_NODE` | `node` |

The harness gets an explicit environment (the local driver passes nothing
else), with `ANTHROPIC_API_KEY=ollama` and `HOME` and `CLAUDE_CONFIG_DIR` in
temp dirs, so no host credential reaches it.

## Environment

`readEnv()` (see `src/env.ts`) reads the contract Huddle's local driver
injects into the container:

- **Required**: `HUDDLE_HUB_ADDR`, `HUDDLE_HUB_TOKEN`, `HUDDLE_LAUNCH_ID`. A
  missing one throws naming the variable, never its value.
- **Optional**: `HUDDLE_SKILLS` (the session's skills, above), `HUDDLE_MODEL`, `HUDDLE_PROVIDER` (default `anthropic`),
  `HUDDLE_TOOL_SEARCH` (`off` runs without tool search whatever the provider, IMM-2835),
  `HUDDLE_WORKDIR` (default `process.cwd()`), `CLAUDE_CONFIG_DIR`.

`secretValues()` returns the hub token plus every `ANTHROPIC_*` value of at
least 8 characters; the harness must keep those out of its logs.
