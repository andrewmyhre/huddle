# Harness SDK survey (IMM-2054, Phase 4a)

Huddle will run one harness container per SDK, and each container maps its SDK onto one SDK-neutral contract (the Phase 4a contract issue that follows IMM-2054: agent states, a live tree of agent and sub-agents, tool calls in flight, sequence numbers, snapshots, heartbeats and per-harness capability flags). This spike establishes what each candidate actually exposes, with captured event streams, and recommends the first harness. Andrew has not picked an SDK yet; this doc is input to that choice.

Evidence: prototypes were run on 2026-11-10 against the local Ollama (`qwen3.8:27b`, v0.40.15 at `192.168.77.11:11434`) with dummy credentials. No Huddle, cluster or Anthropic subscription credential was used. Each prompt made the agent spawn a sub-agent that itself used a tool to count the files in a temp dir; most runs spawned two at once. The raw streams are in `docs/harness-sdks/` alongside the prototype scripts, with local paths shortened to `$PROTO`. Every captured line is `{t, ms, kind, data}`.

## The short answer

In all three SDKs **a sub-agent is a tool call that runs a nested agent loop in the same process**. None spawns a separate process. They differ in how much of the nested loop they report, and how they tie it back to the parent.

- **Claude Agent SDK**: the richest. Each sub-agent gets its own id on every hook, explicit start, progress and stop messages tied to the parent's tool call, depth and parent-task fields for nesting, and a session-level `running | idle | requires_action` state. Two surprises: the model can run a sub-agent in the background, leaving the parent idle while the child works and then starting a new parent turn on its own; and the permission callback is skipped for tools the CLI considers safe.
- **OpenAI Agents SDK**: good, if you read the tracing spans or the `as_tool(on_stream=...)` callback rather than the hooks (which do not identify parallel copies of the same sub-agent). Handoffs are a different thing: a change of speaker, not a child. Permission is pause-and-resume of the whole run, not a callback.
- **Cline SDK**: a real embeddable TypeScript SDK (`@cline/sdk` = `@cline/core` 0.2.0, experimental). Sub-agents via a parallel `spawn_agent` tool; hooks name each agent, but **the parent link is missing from the payloads**, and the host's approval callback **was not consulted for the sub-agents' tool calls**. Both are fixable by registering our own `spawn_agent` through the exported `createSpawnAgentTool`, which is untested.

## Comparison

| | Claude Agent SDK | OpenAI Agents SDK | Cline SDK | Thin loop of our own |
|---|---|---|---|---|
| version read | `@anthropic-ai/claude-agent-sdk` 0.3.322 (CLI 2.1.322) | `openai-agents` 0.24.0 (Python) | `@cline/core` 0.2.0 (`cline` CLI 3.0.74) | n/a |
| maturity | 0.x, but drives the shipping Claude Code CLI | 0.x, stable API, widely used | 0.x, self-described experimental | ours |
| language, runtime | TS or Python host; bundled native CLI binary | Python (or JS port) | TypeScript, Node 20 | any |
| sub-agent mechanism | `Agent` tool call, in-process, foreground or background (model's choice) | `as_tool()` tool call (child), or handoff (change of speaker) | `spawn_agent` tool call, in-process; also "agent teams" | whatever we build |
| per-sub-agent start / stop | yes, `task_started` / `task_notification` + `SubagentStart` / `SubagentStop` | yes, spans and `on_stream` | yes, `beforeRun` / `afterRun` per agent id | yes |
| per-sub-agent tool calls | yes, `agent_id` on every tool hook | yes, via spans or `on_stream`; not via hooks | yes, via hooks; not via the event stream | yes |
| parent link | exact (`tool_use_id`, `parent_task_id`, `spawn_depth`) | exact (span `parent_id`, `tool_call_id`) | missing by default; exact with a custom `spawn_agent` (unverified) | exact |
| parallel sub-agents | yes, observed | yes, observed | yes, observed | yes |
| working / idle signal | `session_state_changed` (env flag), `result` per turn | run start and end (host-defined) | session `status` | ours |
| pre-tool deny | `canUseTool` (not called for every tool) and `PreToolUse` hook (called for every tool) | `needs_approval` pauses the run; resume with approve or reject | `requestToolApproval` (lead only, observed), `beforeTool` hook can skip | ours |
| compaction events | `PreCompact` / `PostCompact`, `compact_boundary` | Responses-API session only | `notice` with `auto_compaction` | ours |
| providers | Anthropic protocol only: Anthropic, Bedrock, Vertex, or any Anthropic-compatible endpoint (Ollama, LiteLLM, DeepSeek) | OpenAI protocol natively; others via LiteLLM | many natively, including Ollama, DeepSeek, OpenAI-compatible, LiteLLM | ours |
| session storage | JSONL under `$CLAUDE_CONFIG_DIR/projects/...` | host-chosen `Session` (SQLite file, Redis, ...) | JSON under `$CLINE_DATA_DIR/sessions/...` | ours |
| built-in coding tools | full Claude Code set | none (sandbox extension not evaluated) | read, edit, patch, shell, search, web | none |
| licence | proprietary ("All rights reserved", Anthropic legal agreements); reached by an API key, or by the user's own Claude subscription signed in through Claude Code's own login (`docs/subscriptions.md`); Huddle never reads, copies or stores it | MIT | Apache-2.0 (declared on `@cline/sdk` only) | ours |

## Mapping onto the contract

How each SDK's signals become the contract's states. "Observable" means a payload says it. "Inferable" means the harness can derive it from other events with a stated rule. "Not observable" means the SDK gives nothing and the harness must supply it or report the capability as absent.

| contract item | Claude Agent SDK | OpenAI Agents SDK | Cline SDK |
|---|---|---|---|
| starting | inferable: from process launch until `system/init` | inferable: harness sets it before `Runner.run` | inferable: until the first `status: running` |
| working | observable: `session_state_changed: running` (with `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1`); otherwise from prompt to `result` | inferable: from run start to run end | observable: session `status: running` |
| idle | observable: `session_state_changed: idle`, which by its type comment fires only after background sub-agents finish (observed only with a foreground sub-agent); `result` alone is not enough (parent can be idle with a child running) | inferable: run returned with no interruptions | observable: `status: completed` and `done` |
| awaiting permission | observable: a `canUseTool` call in flight, `PermissionRequest` hook, `requires_action` state | observable: run ended with `interruptions` (durable, serialisable) | observable: session `status: pending` while the callback is open |
| stopped | observable: `SessionEnd` hook, iterator end | inferable: host ends the session | observable: `ended` event |
| failed | observable: `result` subtypes `error_*`, `StopFailure` hook, `api_retry` | observable: exception from the run | observable: `done` with `reason: error`, `error` with `recoverable` |
| lost | not observable (harness heartbeat) | not observable (harness heartbeat) | not observable (harness heartbeat) |
| tool in flight | observable: `PreToolUse` to `PostToolUse` / `PostToolUseFailure`, by `tool_use_id` | observable: `on_tool_start` / `on_tool_end` and `function` spans | observable: `content_start` / `content_end` (tool), `beforeTool` / `afterTool` |
| sub-agent node created | observable: `task_started` (`task_id`, `subagent_type`, `is_backgrounded`) | observable: nested `agent` span under the parent's `function` span | observable: `beforeRun` with a new `snapshot.agentId` |
| sub-agent parent link | observable: `tool_use_id`, `parent_task_id`, `spawn_depth` | observable: span `parent_id`; `on_stream` `tool_call_id` | inferable only when one sub-agent starts at a time; observable with a custom `spawn_agent` (unverified) |
| sub-agent working / idle | inferable: working from `task_started` to `task_notification`; it has no idle phase of its own | inferable: `llm_start` / `llm_end` and generation spans | observable per agent: `beforeModel` / `afterModel`, `snapshot.status` |
| sub-agent tool calls | observable: `agent_id` on tool hooks; `parent_tool_use_id` on messages | observable via spans and `on_stream`; not via nested hooks | observable via hooks; not via the session event stream |
| sub-agent stopped / failed | observable: `SubagentStop`, `task_notification` `completed|failed|stopped` | observable: nested `agent_end`, span `error` | observable: `afterRun`, `done` `reason` |
| handoff (change of speaker) | not applicable | observable: `on_handoff`, `handoff` span | not applicable |

## Recommendation: build the Claude Agent SDK harness first

Reasons, in order of weight:

1. **It answers Andrew's question best with the least harness code.** Every item in the goal (working or idle, which tools, whether sub-agents run, what each is doing) is in a payload, with exact parent links and nesting depth. The other two need the harness to reconstruct identity (OpenAI from spans, Cline from a replacement spawn tool).
2. **It exercises the hardest cases in the contract**, so a contract designed against it will not be too narrow later: a parent idle while a child works, a turn that starts with no user prompt, nested sub-agents, background tasks.
3. **It brings the tools models are trained on** (Bash, Read, Edit, Write, Glob, Grep, web, MCP, skills), compaction and resumable JSONL sessions with an env var (`CLAUDE_CONFIG_DIR`, verified here: it relocates transcripts and sub-agent transcripts).

Costs to accept: it speaks only the Anthropic protocol (fine for Anthropic, Ollama, LiteLLM and DeepSeek, which all have Anthropic-compatible endpoints; OpenAI-only providers need LiteLLM in front); it ships a closed native binary; it must use an API key, never a subscription token; and deny-by-default has to be a `PreToolUse` hook, because `canUseTool` is skipped for tools the CLI deems safe.

**Second harness: Cline**, because it is open source, multi-provider natively, and its gaps are exactly what the capability flags are for. Before building it, a half-day spike should confirm that a custom `createSpawnAgentTool` gives exact parent links and that approval reaches sub-agents. The OpenAI Agents SDK is the cleanest library of the three but has no coding tools, so it suits Workflow Steps more than conversations.

## What the contract must accommodate

From the differences above:

- **State is per node, and "busy" is derived.** A parent can be idle while a child works (Claude, observed). The agent-level answer to "is it working?" is "any node working", not the root's state.
- **Turns can start without a prompt.** Claude starts a parent turn when a background sub-agent finishes. The contract cannot assume one prompt gives one turn.
- **Node ids are harness-assigned**, and each sub-agent node records the id of the parent's tool call that spawned it. All three SDKs give that tool call id; only Claude gives it on the child's own events.
- **Awaiting permission comes in two shapes.** A synchronous callback (Claude, Cline: the agent waits inside the call) and pause-and-resume (OpenAI: the run ends and is resumed from serialised state, pausing parallel siblings too). The contract's permission request should carry the node id and tool call id and should not assume the agent process is blocked while it waits.
- **Liveness is ours.** No SDK emits a heartbeat; the harness must, and "lost" is always computed by Huddle.
- **Capability flags**, at least: `subagent_parent_link` (exact, inferred, none), `subagent_tool_detail` (per node or none), `subagent_nesting` (depth reported or flat), `background_subagents` (yes or no), `unprompted_turns` (yes or no), `permission_scope` (every tool, or some tools), `permission_shape` (callback or pause-resume), `compaction_events` (yes or no). The values for the three SDKs follow from the tables above.

## Open questions

- Which `permissionMode` makes Claude's `canUseTool` fire for read-only Bash, if any? If none, the `PreToolUse` hook is the only deny-by-default path (it fired for every call here).
- Does a custom Cline `spawn_agent` (via `createSpawnAgentTool` and `extraTools`) give exact parent links and sub-agent approvals in practice? (Parent links: yes, for a `createDelegatedAgent` host tool, see *Sub-agents on a different model or provider*. Approvals: still untested.)
- Resume of a session from a mounted volume in a fresh container was not tested for any SDK.
- Claude's `requires_action` state was not observed, because the callback always answered at once.
- Nested sub-agents (depth 2) were not exercised for any SDK.

## Sub-agents on a different model or provider

IMM-2057 asked, for each SDK, whether a sub-agent can run on a **different model**, and on a **different provider** (its own base URL and credential), from its parent. Runs on 2026-11-11, same installs as above, parent on `qwen3.8:27b`, child on `gpt-oss:20b`, local Ollama, dummy tokens only (`HOME`, `CLAUDE_CONFIG_DIR`, `CLINE_DIR`, `CLINE_DATA_DIR` in scratch dirs; OpenAI tracing to a local processor). Each agent was pointed at `docs/harness-sdks/record-proxy.mjs`, which listens on one port per "provider" (A, B), forwards to Ollama and logs, per request, the provider label, path, `model` field and which dummy token arrived (never a token value). The proxy logs are `proxy-<sdk>-<mode>.jsonl`; the SDK captures are `<sdk>-subagent-<mode>.jsonl`, from `claude-subagent-model.mjs`, `openai-subagent-model.py` and `cline-subagent-model.mjs`.

| SDK | different model | different provider | how it is set | parent model can choose at run time | events report model / provider |
|---|---|---|---|---|---|
| Claude Agent SDK | yes, any string | **no** (one base URL and credential per process); only through a router that routes by model name | `agents.<name>.model`, or the four alias env vars | only among `sonnet`/`opus`/`haiku`/`fable`, each mapped by env var to any model string | model yes (child's assistant messages carry `parent_tool_use_id` and `message.model`); provider no |
| OpenAI Agents SDK | yes | **yes** | each `Agent(model=...)` takes its own model object and client | not with `as_tool()`; yes with a few lines of host tool | model and base URL both, on `generation` spans and through `agent.model` in hooks |
| Cline `@cline/core` | yes | built-in: **no**; custom host tool: **yes** | agent file `.cline/agents/*.yaml` (`modelId`, `providerId`); or `extraTools` + `createDelegatedAgent` | not with built-in `spawn_agent`; yes with a host tool | model and provider id in the `afterModel` hook (`assistantMessage.modelInfo`) and in the sub-agent's persisted messages; base URL nowhere |

### Claude Agent SDK

- **Different model: yes, verified.** `AgentDefinition.model` is typed as an alias or a full model id (`sdk.d.ts`), and an arbitrary Ollama name works. With `model: "gpt-oss:20b"` the proxy saw the parent's two requests as `qwen3.8:27b` and the child's two as `gpt-oss:20b`, all on provider A with token A (`proxy-claude-def.jsonl`, `claude-subagent-def.jsonl`). The CLI warns `unrecognized_model` with `query_source: "agent:custom:counter"` and carries on.
- **Run-time choice: aliases only, verified.** The `Agent` tool input has `model?: "sonnet" | "opus" | "haiku" | "fable"` (`sdk-tools.d.ts`), overriding the definition. Told to pass `model: "haiku"`, with `ANTHROPIC_DEFAULT_HAIKU_MODEL=route-b/gpt-oss:20b`, the parent did, and the child's requests went out as `route-b/gpt-oss:20b` (`claude-subagent-alias.jsonl`). Told to pass `model: "devstral:24b"`, the call failed with `InputValidationError ... expected one of "sonnet"|"opus"|"haiku"|"fable"` and the parent retried without it (`claude-subagent-freeform.jsonl`; the error is appended from the session transcript, since the SDK stream does not carry tool results in this capture). So the parent model picks among four slots, and the host decides what each slot means.
- **Different provider: no, except through a router.** The binary reads one `ANTHROPIC_BASE_URL` and one credential (and one `ANTHROPIC_CUSTOM_HEADERS`) per process; `AgentDefinition` has no URL, key or env field. The alias run used the proxy in routing mode (`ROUTE=1`) as a stand-in for LiteLLM: it labelled the `route-b/` requests `B-via-router` and stripped the prefix (`proxy-claude-alias.jsonl`). Those requests still carried **token A**, which is the point: the router, not the SDK, must hold provider B's credential and pick it by model name. LiteLLM does this with its model list, so in practice a Claude harness gets cross-provider sub-agents by pointing at LiteLLM and naming models.
- **Events.** Assistant messages from the child carry `parent_tool_use_id` and `message.model`. That is the model name the server returned (`gpt-oss:20b` behind the router, not the `route-b/` name that was requested), so it identifies the model and not the provider. `task_started`, `SubagentStart` and `SubagentStop` carry no model. `result.modelUsage` is keyed by requested model name (`qwen3.8:27b`, `route-b/gpt-oss:20b`), totalled per model across all agents, so it shows which models ran but not which agent ran which.
- **Unverified:** `CLAUDE_CODE_SUBAGENT_MODEL` and `CLAUDE_CODE_SUBAGENT_MODEL_FORCE` exist in the binary, and the types mention "the default subagent model when one is configured"; neither was run.

### OpenAI Agents SDK

- **Different model and provider: yes, verified.** Each `Agent` takes its own `OpenAIChatCompletionsModel(model, openai_client=AsyncOpenAI(base_url, api_key))`. With the parent on provider A and the `as_tool()` child on provider B, the proxy saw `qwen3.8:27b` on A with token A and `gpt-oss:20b` on B with token B, on `/v1/chat/completions` (`proxy-openai-fixed.jsonl`).
- **Run-time choice: not built in, trivial to add.** `as_tool()` binds one agent and has no model argument. A `function_tool` taking `provider` and `model` that builds the child `Agent` and calls `Runner.run` lets the parent model choose; told to pass B and `gpt-oss:20b`, it did, and the proxy confirms (`openai-subagent-runtime.jsonl`, `proxy-openai-runtime.jsonl`). The host keeps the credentials and the allow-list of providers; the model only names one.
- **Events.** Every `generation` span exports `model` and `model_config.base_url` (`http://127.0.0.1:18402/v1/` for the child), parented under the child's `agent` span. Hooks get the `Agent`, so `agent.model` (model and client) is readable in `on_llm_start`. This is the only SDK of the three that reports the provider's address without help.

### Cline `@cline/core`

- **Built-in `spawn_agent`: same model and provider as the parent.** Its input is `{systemPrompt, task}` only (`spawn-agent-tool.d.ts`), and it builds the child from the session's own config provider, so neither the model nor the host can vary it per call.
- **Configured agents: different model, same base URL and key, verified.** With `enableSpawnAgent`, Cline loads `<workspace>/.cline/agents/*.yaml` (YAML frontmatter plus a system-prompt body; schema `name`, `description`, `tools`, `skills`, `providerId`, `modelId`, `maxIterations`) and offers each as a `subagent_<name>` tool. With `modelId: gpt-oss:20b` the child's requests went to provider A as `gpt-oss:20b` with token A (`proxy-cline-configured.jsonl`). In the bundle the merge is `{...parent, providerId: agent.providerId ?? parent.providerId, modelId: agent.modelId ?? parent.modelId, ...}`, so a different `providerId` is accepted but `baseUrl` and `apiKey` stay the parent's (read, not run). The tool input is `{prompt}`, so the parent model cannot choose.
- **Custom host tool: different provider, verified, and the parent can choose.** `config.extraTools` takes any `createTool(...)`; its `execute` called `createDelegatedAgent({kind: "subagent", configProvider: createDelegatedAgentConfigProvider({providerId, modelId, baseUrl, apiKey, hooks}), parentAgentId: ctx.agentId, ...})`. Told to pass provider B and `gpt-oss:20b`, the parent did, and the child ran as `openai-compatible` on B with token B (`/v1/chat/completions`) while the parent stayed on Ollama native `/api/chat` on A (`proxy-cline-custom.jsonl`, `cline-subagent-custom.jsonl`). The child's hooks carry `parentAgentId`, so this also gives an exact parent link.
- **Events.** Hook snapshots (`beforeRun`, `beforeModel`, `afterRun`) carry `agentId` and `parentAgentId` but no model. The `afterModel` hook's `assistantMessage.modelInfo` does: `{"id": "gpt-oss:20b", "provider": "openai-compatible"}` for the custom child, `{"id": "qwen3.8:27b", "provider": "ollama"}` for the parent. The persisted `agent_<id>.messages.json` records the same `modelInfo` per assistant message. The session stream does not: its `session_snapshot.model` is the session's, and its `agent_event`s carry no agent id or model. A custom child's events reach the host only through the `onEvent` it was given, not through `cline.subscribe`. No surface reports the base URL.

### What follows for Huddle

- Per-sub-agent model choice works in all three. Per-sub-agent **provider** is native in OpenAI, needs a small host tool in Cline, and needs a model-name router (LiteLLM) in front of Claude.
- Where the parent picks, the host should own the menu: Claude's four alias slots are already that shape, and the OpenAI and Cline host tools should take a provider label from a fixed list, never a URL or key.
- The contract's sub-agent node should carry `model` and optionally `provider`, filled by the harness from what it configured (it knows the label it chose) rather than parsed from events, because only OpenAI reports the address and Claude reports only the server's model name.

# Per-SDK detail

## Claude Agent SDK

Read and run: `@anthropic-ai/claude-agent-sdk` 0.3.322 (TypeScript), which bundles the Claude Code CLI 2.1.322 as a native binary (`@anthropic-ai/claude-agent-sdk-linux-x64`). Types read from the installed `sdk.d.ts` and `sdk-tools.d.ts` on 2026-11-10. Prototype: `docs/harness-sdks/claude-run.mjs`. Three captured runs:

- `claude-stream-single.jsonl`: one sub-agent, which the model chose to run in the background.
- `claude-stream-single-state.jsonl`: one sub-agent in the foreground, with `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1`.
- `claude-stream-parallel-write.jsonl`: two sub-agents at once, each using Bash and Write, with one Write denied by `canUseTool`.

The committed script is the final version; the first capture predates two later edits (streaming input, and the state env flag). Every line is `{t, ms, kind, data}`, where `kind` is `message` (an SDK message from the `query()` iterator), `hook` (a programmatic hook callback), `canUseTool`, or `stderr`. Paths are shortened to `$PROTO`.

Ran against Ollama's Anthropic-compatible endpoint (`ANTHROPIC_BASE_URL=http://192.168.77.11:11434`, dummy `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CONFIG_DIR` and `HOME` pointed at scratch dirs so no real credential could be read). It works, with one warning on stderr (`unrecognized_model`).

**A local model's context window (IMM-2828).** The SDK assumes 200k for a model it does not know, so a local session never auto-compacted before llama.cpp's limit (qwen38-27b-general, n_ctx 65024) and the compaction request itself was refused. A launch on an `openai_compatible` or `ollama` provider now sets `CLAUDE_CODE_MAX_CONTEXT_TOKENS` to `default_generation_settings.n_ctx` from `<base without /v1>/upstream/<model>/props` (`server/contextwindow.go`, `HarnessPlanner.forLaunch`). Read from the 0.3.322 binary, not run: `CLAUDE_CODE_AUTO_COMPACT_WINDOW` has a 100k floor and cannot express 65024, while `CLAUDE_CODE_MAX_CONTEXT_TOKENS` sets the window itself for a model id not starting `claude-`. The SDK compacts at window - min(max output, 20000) - 13000 (32024 for 65024), so n_ctx is passed unchanged. A read that fails or takes over 2s (a cold model llama-swap must load) uses the last good n_ctx for the same provider, URL and model, kept indefinitely, and logs a warning naming the provider and model and "using last known N"; with no prior value, or for an n_ctx at or below 33000 (which would compact every turn), the variable is left unset with a warning. Successes are reused for 10 minutes; failures are not cached.

### Sub-agents: a tool call, run in-process, with first-class task events

The parent calls a tool named `Agent` (the init message still lists it as `Task`) with `{description, prompt, subagent_type, run_in_background?, ...}`. Sub-agent types are declared by the host in `options.agents`. The sub-agent runs inside the same CLI process, not a separate one. Observed, per sub-agent:

| what | evidence in the stream |
|---|---|
| start | `system/task_started` with `task_id`, `tool_use_id` (the parent's `Agent` call), `subagent_type`, `is_backgrounded`, `spawn_depth`; plus hook `SubagentStart` with `agent_id` (equal to `task_id`) and `agent_type` |
| its tool calls | hooks `PreToolUse` / `PostToolUse` carry `agent_id`; assistant and user messages carry `parent_tool_use_id` = the `Agent` call id; `system/task_progress` carries `last_tool_name` |
| working or idle | not a state of its own. A sub-agent is working from `task_started` until `task_notification`; between model turns there is no signal, so "thinking" is inferred from the absence of an open tool call |
| stop | hook `SubagentStop` (with `agent_transcript_path`, `last_assistant_message`), then `system/task_updated` `patch.status=completed`, then `system/task_notification` `status=completed|failed|stopped` |
| parallelism | yes. In the parallel run two `Agent` calls were open at once and the two sub-agents' Bash and Write calls interleaved (ms 9678 to 37620) |
| nesting | `spawn_depth` and `parent_task_id` on `task_started` describe the tree. Only depth 1 was exercised |

Two findings matter for the contract:

1. **The model decides foreground or background.** In the first run the model set `run_in_background`; the `Agent` tool returned "Async agent launched" at once, the parent finished its turn (`result/success`, `Stop` hook) and so was idle while its sub-agent was still working. When the sub-agent finished, the CLI started a new parent turn by itself (`UserPromptSubmit`, a second `init`, a second `result`). So "parent idle, child working" is a real state, and a turn can start without a user prompt.
2. **`canUseTool` is not called for every tool call.** Read-only Bash (`ls`) and the `Agent` tool itself were allowed without a callback. `canUseTool` fired only for `Write`, with `agentID` set to the sub-agent. Deny-by-default (Phase 4c) therefore needs a `PreToolUse` hook returning `permissionDecision: "deny"` (which fires for every call, observed) or a permission mode that sends everything through the callback. Which mode does that against a read-only Bash call is unverified.

### Lifecycle

Hooks (programmatic callbacks in `options.hooks`, 33 event names in `HOOK_EVENTS`): `PreToolUse`, `PostToolUse`, `PostToolUseFailure`, `PostToolBatch`, `UserPromptSubmit`, `SessionStart`, `SessionEnd`, `Stop`, `StopFailure`, `SubagentStart`, `SubagentStop`, `PreCompact`, `PostCompact`, `PermissionRequest`, `PermissionDenied`, `Notification`, `TaskCreated`, `TaskCompleted`, `TeammateIdle` and others. Every hook input has `session_id`, `transcript_path`, `cwd`, `prompt_id`, and `agent_id` / `agent_type` when it fires inside a sub-agent. Tool hooks add `tool_name`, `tool_input`, `tool_use_id`.

Messages (from the `query()` async iterator): `system/init`, `assistant` (one per content block, with `parent_tool_use_id`), `user` (tool results), `result` (exactly one per turn: the turn-complete signal), `system/task_started|task_progress|task_updated|task_notification`, `system/compact_boundary`, `system/api_retry`, `system/session_state_changed` (`running|idle|requires_action`, only with `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1`; observed `running` at ms 225 and `idle` at ms 13634, after the `result`), `system/thinking_tokens` (many per second while thinking; a liveness signal).

`requires_action` is the SDK's own "awaiting permission or input" state. It was not exercised (the callback answered synchronously).

### Permissions

`canUseTool(toolName, input, {toolUseID, agentID, suggestions, ...})` returns `{behavior: "allow", updatedInput}` or `{behavior: "deny", message}`. The deny message reached the model as the tool result (observed twice; the sub-agent retried the denied Write once, then gave up). `PermissionRequest` hook fires alongside. `PreToolUse` hooks can also allow, deny or ask.

### Providers

Anthropic API natively; Bedrock, Vertex and Foundry by env var. Anything else needs an Anthropic-compatible endpoint: Ollama has one (used here), LiteLLM has one, DeepSeek publishes one. OpenAI-compatible-only providers need a proxy (LiteLLM). Model names outside Claude's list produce an `unrecognized_model` warning and work.

### Sessions

Transcripts are JSONL under `$CLAUDE_CONFIG_DIR/projects/<cwd-slug>/<session_id>.jsonl`, with sub-agent transcripts in `<session_id>/subagents/agent-<agent_id>.jsonl` (observed). `CLAUDE_CONFIG_DIR` relocates all of it, so a mounted volume works; `resume: <session_id>` resumes. The cwd slug is part of the path, so a resumed container must use the same cwd. Resume in a new container is unverified here; IMM-2010 relies on it (docs/sessions.md, *Resume*) and verifies the transcript lookup against the installed SDK, while the end-to-end check needs a cluster.

### Packaging

Node 18+ (or Python `claude-agent-sdk`, which drives the same CLI). The npm package pulls a platform-specific native binary (linux-x64, linux-arm64, musl variants), so the image needs the right optional dependency. Container size not measured.

## OpenAI Agents SDK

Read and run: `openai-agents` 0.24.0 (Python) with `openai` 3.49.0, installed 2026-11-10; source read from `site-packages/agents` (`agent.py`, `lifecycle.py`, `run_state.py`, `memory/`). A TypeScript port (`@openai/agents`) exists and was not run. Prototype: `docs/harness-sdks/openai-run.py`, against Ollama's OpenAI-compatible `/v1` through `OpenAIChatCompletionsModel` with a dummy key. Tracing was captured with a local `TracingProcessor` installed through `set_trace_processors`, which replaces the default exporter, so nothing went to OpenAI. Three captured runs:

- `openai-stream-parallel.jsonl`: the sub-agent wrapped with `Agent.as_tool()`, called twice in parallel.
- `openai-stream-handoff.jsonl`: the same sub-agent reached by a handoff instead.
- `openai-stream-approval.jsonl`: `as_tool()` again, with `needs_approval=True` on the sub-agent's own tool.

Kinds: `hook` (`RunHooks`), `stream` (the outer `run_streamed` events, token deltas dropped), `nested_stream` (the `as_tool(on_stream=...)` callback), `span_start` / `span_end` (tracing), `interruption`.

### Sub-agents: two mechanisms, neither a separate process

1. **Agent as tool** (`agent.as_tool(...)`). The parent calls an ordinary function tool; the tool body runs a nested `Runner.run` of the sub-agent and returns its final output. The parent keeps control. This is the one that matches "dispatch a sub-agent".
2. **Handoff** (`Agent(handoffs=[...])`). The model calls a generated `transfer_to_<agent>` tool and control moves to the other agent for the rest of the run; the first agent does not resume. This is a change of speaker, not a child. In the capture the orchestrator's agent span ended at ms 1052 and the counter's agent span opened as its sibling under the same task span.

What is observable for an as-tool sub-agent:

| what | evidence |
|---|---|
| start | parent `tool_start` hook for the wrapping tool (with `tool_call_id`), then a nested `agent_start`; a tracing `agent` span whose ancestor is the parent's `function` span |
| its tool calls | `on_stream` events carry the parent's `tool_call_id` and the nested `tool_called` / `tool_output` items; nested `RunHooks` (`tool_start`, `tool_end`) and `function` spans |
| working or idle | inferable: `llm_start` / `llm_end` hooks and `generation` spans bracket each model call, so "thinking" versus "running a tool" is visible |
| stop | nested `agent_end` hook, then the parent's `tool_end` for the wrapping tool |
| parallelism | yes: with `parallel_tool_calls=True` both sub-agents ran at once (spans opened at ms 1648, nested tool calls at 2571 and 3322, ends at 3886 and 4263) |
| identity | the nested `RunHooks` callbacks carry only the agent object, so two parallel copies of the same sub-agent are indistinguishable there. The `on_stream` callback (with `tool_call_id`) and the span tree (with `parent_id`) do carry identity. A harness should build the tree from spans or `on_stream`, not from hooks |

### Lifecycle

`RunHooks` and per-agent `AgentHooks`: `on_agent_start`, `on_agent_end`, `on_llm_start`, `on_llm_end`, `on_tool_start`, `on_tool_end`, `on_handoff`. Streaming (`Runner.run_streamed`): `raw_response_event` (token deltas), `run_item_stream_event` (`tool_called`, `tool_output`, `message_output_created`, `reasoning_item_created`, `handoff_requested`, `handoff_occured` (sic), `mcp_approval_requested` and others; there is no run item for a function-tool approval, which surfaces only as `result.interruptions`), `agent_updated_stream_event`. Tracing spans: `task`, `agent`, `turn`, `generation`, `function`, `handoff`, `guardrail`, each with `span_id` and `parent_id`. There is no "waiting for input" event: a run simply ends, and the host decides what idle means. Compaction is a session feature (`OpenAIResponsesCompactionSession`), only for the Responses API; nothing for chat-completions providers.

### Permissions

There is no synchronous pre-tool callback. A tool marked `needs_approval` (a bool or an async predicate) makes the **whole run stop**: in the approval capture every span closed at ms 1937 and the result carried a `ToolApprovalItem` naming the sub-agent `counter`. The host then calls `state.approve(item)` or `state.reject(item)` on `result.to_state()` and starts a new run from that state, which resumed the sub-agent inside the parent's tool (ms 1940 onwards). The state serialises, so the pause can outlive the process. Deny-by-default means setting `needs_approval=True` on every tool, including MCP tools; tool guardrails are a second hook point. The good part for Phase 4c: "awaiting permission" is an explicit, durable state. The cost: the parent's turn is torn down and resumed, and parallel siblings are paused too.

### Providers

OpenAI natively (Responses and Chat Completions). Any OpenAI-compatible endpoint through `OpenAIChatCompletionsModel` (Ollama used here, DeepSeek, LiteLLM proxy). Anthropic and others through the bundled `LitellmModel` or `any_llm` extension, or through Anthropic's OpenAI-compatible endpoint. Hosted tools (web search, file search, code interpreter) need the OpenAI Responses API.

### Sessions

The SDK stores nothing by default. A `Session` protocol supplies history: `SQLiteSession(session_id, db_path)` (a file path the host chooses, so a mounted volume works), `OpenAIConversationsSession` (server side at OpenAI), plus Redis and SQLAlchemy variants in extensions. There is no env var; the harness passes the path. A paused approval is a separate serialised `RunState`.

### Packaging

Pure Python 3.10+ (or Node for the JS port). No native binary, no CLI subprocess. Easiest of the candidates to containerise. It brings no file, shell or edit tools of its own (a `sandbox` extension exists, not evaluated), so a coding harness has to supply its own tools.

## Cline SDK

**What it is.** The "Cline SDK" is a real, embeddable TypeScript SDK, published on npm as `@cline/sdk` 0.2.0, which is a one-line alias for `@cline/core` 0.2.0. Its README is headed `[experimental] @cline/core`. The packages are `@cline/core` (sessions, storage, built-in tools, MCP, hub), `@cline/agents` (a stateless agent loop), `@cline/llms` (providers, built on the Vercel AI SDK) and `@cline/shared` (types), source in `github.com/cline/cline` under `sdk/packages/` (`@cline/sdk` declares Apache-2.0; `@cline/core` and `@cline/llms` declare no license field in package.json). The `cline` CLI installed on this host (3.0.74, `apps/cli` in `cline/cline`) is an app built on these same 0.2.0 packages; `cline --json` (as `~/.agents/scripts/cline-issue` runs it) prints an NDJSON event stream. The older gRPC "cline-core" service of the VS Code era is not what this is. `@cline/core` can also run behind a websocket "hub" daemon (`backendMode: "hub" | "remote"`), so a remote-process shape exists, but the default is in-process. Versions read 2026-11-10 from the installed `node_modules/@cline/*/dist/*.d.ts` and bundled `index.js`. Maturity: 0.x and self-described experimental, so expect breaking changes.

Prototype: `docs/harness-sdks/cline-run.mjs`, using `ClineCore.create({backendMode: "local", toolPolicies: {"*": {autoApprove: false}}, capabilities: {requestToolApproval}})` and `cline.start({config: {providerId: "ollama", baseUrl, enableSpawnAgent: true, hooks}})`, with `HOME`, `CLINE_DIR` and `CLINE_DATA_DIR` set to scratch dirs. Capture: `docs/harness-sdks/cline-stream-parallel.jsonl` (two sub-agents in parallel). Kinds: `core` (the `cline.subscribe` session stream: `status`, `session_snapshot`, `agent_event`, `ended`), `hook` (runtime hooks, with each context's `snapshot` reduced to its scalar fields), `approval` (the host approval callback).

### Sub-agents: a tool call, run in-process, parallel

The lead calls a built-in tool `spawn_agent` with `{systemPrompt, task}`. Its definition in the bundle has `executionMode: "parallel"`, and it "waits for the sub-agent to finish and returns its result". The result is `{text, iterations, finishReason, usage}`. In the capture both spawns started at ms 2749 and their sub-agents' `run_commands` calls ran at 3386 and 4010, so they overlapped. There is a second, larger mechanism, **agent teams** (`enableAgentTeams`, tools `team_spawn_teammate`, `team_run_task`, `team_send_message`, `team_await_runs` and others, events through `onTeamEvent`), for long-lived named teammates with mailboxes. It was not exercised.

What is observable per sub-agent, in the default `spawn_agent`:

| what | evidence |
|---|---|
| start | the lead's `content_start` for `spawn_agent` (with `toolCallId` and `task`); then a `beforeRun` hook whose `snapshot.agentId` is new (ms 2755, twice) |
| its tool calls | `beforeTool` / `afterTool` hooks with `snapshot.agentId` of the sub-agent; `agent_event` `content_start` / `content_end` with `toolName` and `toolCallId` |
| working or idle | `beforeModel` / `afterModel` hooks bracket each model call, per agent id, so thinking versus tool is visible; `snapshot.status` is `running` / `completed` |
| stop | `afterRun` hook (`status: completed`), `agent_event` `done` with `reason`, then the lead's `content_end` for `spawn_agent` with the output |
| parallelism | yes, observed |

**The gap: the link from a sub-agent to its parent call is not in the payloads.** The `AgentEvent` type declares `agentId` and `parentAgentId`, but on the session stream every captured `agent_event` had neither, and all were tagged `teamRole: "lead"`, sub-agents included. Hook snapshots carry the agent's own `agentId` but no parent and no spawning `toolCallId`. With two sub-agents started in the same millisecond, which `beforeRun` belongs to which `spawn_agent` call cannot be told from the stream. The fix is in the SDK's public API: `createSpawnAgentTool(config)` is exported and takes `onSubAgentStart` / `onSubAgentEnd` (with `subAgentId`, `parentAgentId`, `input`), `onSubAgentEvent`, `hooks`, `toolPolicies` and `requestToolApproval`. A harness would disable the built-in spawn and register its own through `extraTools`. That is read from the types and not run.

### Lifecycle

Runtime hooks (`config.hooks`): `beforeRun`, `afterRun`, `beforeModel`, `afterModel`, `beforeTool`, `afterTool`, `onEvent`. Each context carries a `snapshot` with `agentId`, `conversationId`, `runId`, `status`, `iteration`, `pendingToolCalls`, `usage`. Session stream (`cline.subscribe`): `status` (`running`, `pending` while an approval is open, `completed`), `session_snapshot`, `agent_event` (`iteration_start|end`, `content_start|update|end` for text, reasoning and tools, `usage`, `notice` with reasons including `auto_compaction` and `api_error`, `done` with `completed|max_iterations|aborted|mistake_limit|error`, `error` with `recoverable`), `hook`, `team_progress`, `pending_prompts`, `ended`. The session-level `pending` status is the "awaiting permission" signal, observed for 1 to 2 ms each time here because the callback answered at once.

### Permissions

`capabilities.requestToolApproval(req)` gets `{sessionId, agentId, conversationId, iteration, toolCallId, toolName, input, policy}` and returns `{approved, reason?}`. A `"*"` key in `toolPolicies` applies to every tool. **Observed defect for deny-by-default:** the callback fired for the lead's two `spawn_agent` calls and **not** for the sub-agents' `run_commands` calls, which ran without approval. The policy did not reach the sub-agents. The `beforeTool` hook did fire inside sub-agents and its result type has `skip`, `stop` and `reason`, so a hook can deny there, as can a custom `spawn_agent` with its own `requestToolApproval`. Neither was run.

### Providers

`@cline/llms` has provider ids for Anthropic, OpenAI, OpenAI-compatible, Ollama (native), DeepSeek, LiteLLM, OpenRouter, Bedrock, Vertex, Gemini, Mistral, LM Studio and others (string literals counted in its bundle), with a `baseUrl` per session. Ollama native worked here.

### Sessions

`$CLINE_DATA_DIR/sessions/<sessionId>/` holds `<sessionId>.json` (manifest: status, provider, model, cwd, flags), `<sessionId>.messages.json`, and one `agent_<id>.messages.json` per sub-agent (observed), plus `sessions.index.json` and a SQLite `db/`. `CLINE_DIR` and `CLINE_DATA_DIR` move it, so a mounted volume works. The manifest records no sub-agent lineage. Resume in a new container is unverified.

### Packaging

Node 20 (also runs under Bun), pure JS, no native binary in `@cline/core` itself. It pulls a large dependency tree (Vercel AI SDK providers, OpenTelemetry, MCP SDK, Langfuse), but containerises like any Node app. The SDK sends telemetry only if a telemetry service is passed; the CLI has its own defaults (not checked).

## A thin loop of our own

Not prototyped: there is nothing to observe until it is written. A loop over the provider APIs (in Go, inside the harness container, or in TypeScript over the Vercel AI SDK) makes every contract state observable by construction, because we would emit the events ourselves, and sub-agents would be whatever we define (most simply, a tool that runs a nested loop, as all three SDKs do). Deny-by-default would be a single code path. The cost is everything the SDKs already ship: file, shell and edit tools that models are trained against, prompt caching, compaction, retries, provider quirks (tool-call formats, reasoning blocks), MCP, skills, and session persistence. That is months of work to reach parity with Claude Code's tools, and the tool behaviour models are tuned for would be ours to get right. It is the fallback if no SDK can be made to report the tree, not a first harness.

## Other candidates seen, not evaluated

- **OpenCode** (`sst/opencode`): runs as an HTTP server with a server-sent event stream and has sub-agents through a task tool. A plausible fifth harness; not read in this spike.
- **Codex CLI** (`codex exec --json`, and its JSON-RPC app server): OpenAI's coding agent with a structured event stream. Sub-agent support not checked.
- General agent frameworks (Google ADK, Pydantic AI, LangGraph) bring no coding tools, so they sit with the thin loop rather than with the coding SDKs.
