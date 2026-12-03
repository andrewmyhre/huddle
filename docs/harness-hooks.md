# Harness hooks audit (IMM-1989, Phase 4)

Every lifecycle hook and observable event in the three surveyed agent SDKs, mapped onto each other and onto the agent-state contract (`docs/harness-contract.md` and `proto/huddle/harness/v1/harness.proto` on PR #33, branch `fix/imm-2055-common-agent-state-contract-for-every-ha`, not merged). It answers three questions: what each SDK can tell us, which of it the contract types today, and which of the rest Huddle should type, in which phase.

Evidence is primary: installed type definitions and source, the Claude hooks reference, and the captured streams in `docs/harness-sdks/` (cited as `capture: <file>`). No agent was run for this audit. Anything not confirmed in a primary source is marked **unverified**. Versions and paths are in *Sources*.

## 1. Summary

### Counts

Counted as named members of the SDK's own type or list, not as concepts.

| SDK | hooks (callbacks the host registers) | stream / message events | spans / other |
|---|---|---|---|
| Claude Agent SDK 0.3.322 | **33** hook events (`HOOK_EVENTS`, equal to the `HookEvent` union and to the 33 `### <Event>` sections of the hooks reference); plus **3** host callbacks (`canUseTool`, `onElicitation`, `onUserDialog`) | **40** `SDKMessage` union members: 11 non-system types (`assistant`, `user`, user replay, `result` (2 subtypes), `stream_event`, `tool_progress`, `tool_use_summary`, `auth_status`, `rate_limit_event`, `prompt_suggestion`, `conversation_reset`) and **29** `system` subtypes. `stream_event` wraps **6** Anthropic raw stream events | none |
| OpenAI Agents SDK 0.24.0 | **7** `RunHooks` callbacks, mirrored by **7** `AgentHooks` callbacks (same 7 concepts); **4** guardrail kinds (input, output, tool input, tool output); `needs_approval`; **3** run error handlers; `call_model_input_filter`; MCP `on_approval_request` | **3** `StreamEvent` types; `RunItemStreamEvent` has **11** names over **14** `RunItem` types; `as_tool(on_stream=...)` re-emits the nested stream | **13** span types (`SpanData.type`); **4** `TracingProcessor` callbacks |
| Cline `@cline/core` 0.2.0 | **7** runtime hooks (`AgentRuntimeHooks`, incl. `onEvent`); **10** file-based subprocess hooks (`HookConfigFileName`, mapping to 10 `HookEventName`s); host callbacks `requestToolApproval`, `toolExecutors.askQuestion`, `onSubAgentStart` / `onSubAgentEnd` / `onSubAgentEvent`, `onTeamEvent` | `onEvent` carries **16** `AgentRuntimeEvent` types; the session stream (`cline.subscribe`) has **9** `CoreSessionEvent` types, one of which (`agent_event`) carries **9** `AgentEvent` types, with **8** `notice` reasons; **19** team event types | none (OpenTelemetry is a dependency; not read) |

### Key findings

1. **The contract already covers the P0 core** (agent tree, state, tools, turns, finish). What it lacks for 4a is small: a reason convention on `StateChanged` (model call vs tool vs retrying) and a background-task flag. Everything else can ride `Hook` until its phase.
2. **The decision-capable surface is large and uneven.** Claude: of 33 hooks, 16 can block (the reference's exit-code table), 4 more decide or rewrite without blocking (`PermissionRequest`, `PermissionDenied`, `PostToolUse`, `MessageDisplay`), 4 only add context (`SessionStart`, `SubagentStart`, `PostModelSwitch`, `PostToolUseFailure`) and 9 have none. OpenAI: no hook can (all return `None`); decisions live in guardrails, `needs_approval` and filters. Cline: 5 of 7 runtime hooks can stop or rewrite, plus the approval callback and file hooks. 4c needs one reply path, not one per hook.
3. **Claude's denied tool calls fire no `PostToolUse` or `PostToolUseFailure`.** Observed: `call_ffrusom4` (a Write denied by `canUseTool`) has `PreToolUse`, `PermissionRequest`, a `tool_result` user message and `PostToolBatch`, and no post hook (capture: `claude-stream-parallel-write.jsonl`, ms 13229-13237). The harness must close `ToolFinished{DENIED}` from the deny it returned, or the tool stays in flight forever.
4. **Claude's `PermissionRequest` hook input has no `tool_use_id`** (type and capture agree); the id arrives only as the callback's second argument and on `canUseTool`'s `toolUseID`. `PostToolBatch` gets a synthetic `hook-<uuid>` there instead.
5. **Claude `SessionStart` and `SessionEnd` callbacks were registered and never fired** in all three captures (`claude-run.mjs` registers 16 hooks; none of the captures has either). Cause **unverified**. Do not rely on them for `STARTING` / `STOPPED`; use `system/init` and iterator end.
6. **Model-call boundaries:** OpenAI (`on_llm_start/end`) and Cline (`beforeModel/afterModel`) have them per agent; Claude has no hook, only `system/status: requesting`, `stream_event` and `thinking_tokens`. "Thinking vs tool" for a Claude node is inferred.
7. **Typed payload fields:** tool call id, tool name, turn correlation and an SDK agent id exist in all three SDKs; section 5 proposes a typed `Hook` envelope (5 string fields plus `category` and `source` enums) and a `session_id` on `AgentStarted`, to land before PR #33 merges.

## 2. Concept matrix

Decision legend: **B** block/deny, **R** rewrite input or output, **C** inject context, **S** stop the run, **-** observation only. Contract column names the normalized event, or "Hook only" (raw passthrough), or "none" (not forwarded today). Priority is argued in section 4.

### Session lifecycle

| concept | Claude | OpenAI | Cline | contract today | decision (C / O / Cl) | prio |
|---|---|---|---|---|---|---|
| session start | `SessionStart` hook (`source` startup/resume/clear/compact/fork); `system/init` (tools, model, mcp_servers, permissionMode, agents) | trace start (`on_trace_start`); `task` span; host calls `Runner.run` | `session_snapshot`; file hook `TaskStart`; `status: running` | `AgentStarted` (root) | C (`additionalContext`, `initialUserMessage`) / - / file hook `cancel` | P0 |
| session resume | `SessionStart.source=resume`; `user` replay messages (`isReplay`) | `RunState` restore (no event) | file hook `TaskResume`; `agent_resume` | none | C / - / file hook | P1 |
| setup | `Setup` hook (`--init`, maintenance) | none | none | none | - | P3 |
| session end | `SessionEnd` (`reason`); iterator end; `system/worker_shutting_down` | trace end | `ended` (`reason`); file hook `SessionShutdown`; `hook` event `session_shutdown` | `AgentFinished` (root) | - / - / - | P0 |
| session state | `system/session_state_changed` `idle|running|requires_action` (env flag); `system/status` `requesting|compacting` | none (host-defined) | `status` (`idle|running|pending|completed|failed|cancelled`); `snapshot.status` | `StateChanged` | - | P0 |
| conversation reset | `conversation_reset` (`trigger` clear, plan_mode_exit ...) | none | none | none | - | P3 |
| liveness | `system/thinking_tokens` (many/s), `tool_progress` (`heartbeat`) | none | `chunk` stream | `Heartbeat` (harness) | - | P0 |

### Turn and prompt

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| prompt submitted | `UserPromptSubmit` (`prompt`, `source` user/sdk/system/loop_wakeup/...) | `on_agent_start` (root); `turn` span | file hook `UserPromptSubmit`; `hook` `prompt_submit`; `pending_prompt_submitted` | `TurnStarted` | B C R (`suppressOriginalPrompt`) / input guardrail B / file hook `cancel`, `overrideInput` | P0 |
| slash command expansion | `UserPromptExpansion` | none | none | Hook only | B C | P3 |
| turn without prompt | `UserPromptSubmit.source` != user; second `system/init` (capture: `claude-stream-single.jsonl`) | none | none | `TurnStarted{prompt_id=""}` | - | P0 |
| iteration / loop step | none (implicit per assistant message) | `turn` span (`turn`, `agent_name`) | `iteration_start|end`; `turn-started|finished` | none | - / - / - | P2 |
| turn complete | `result` (`success`, `error_*`, `stop_reason`, `num_turns`, `permission_denials`); `Stop` hook | run returns; `on_agent_end` | `done` (`reason`); `afterRun`; `iteration_end` | `TurnCompleted` | `Stop`: B (keep going), C / output guardrail B / `afterModel` S | P0 |
| turn failed (API) | `StopFailure` (`error` enum); `result` `error_*` | exception (`MaxTurnsExceeded`, `ModelBehaviorError`, ...) | `done.reason=error`; `run-failed`; file hook `TaskError` | `TurnCompleted{success=false}` | - / error handlers R / - | P0 |
| queued / steering prompts | `SDKUserMessage.priority` `now|next|later` (input side) | none | `pending_prompts` (`delivery` queue/steer), `pending_prompt_submitted` | none | - | P2 (4e) |
| prompt suggestions | `prompt_suggestion` | none | none | none | - | P2 |

### Model call

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| model call start | `system/status: requesting`; `stream_event` `message_start` | `on_llm_start` (`system_prompt`, `input_items`); `generation` span | `beforeModel` (`request`) | none | - / `call_model_input_filter` R / B S R (`messages`, `tools`) | P0 (as `StateChanged.reason`) |
| model call end | `assistant` message (`message.model`, `usage`, `context_usage`) | `on_llm_end` (`ModelResponse`: output, usage, response_id) | `afterModel` (`assistantMessage.modelInfo`, `finishReason`) | `Message` (text only) | - / - / S | P1 |
| model switch | `PreModelSwitch`, `PostModelSwitch` (from/to model, cost estimate) | none | none | Hook only | B / - / - | P3 |
| refusal fallback | `system/model_refusal_fallback`, `model_refusal_no_fallback` | `ModelRefusalError`; `model_refusal` error handler | none | none | - / R / - | P2 |
| retry | `system/api_retry` (`attempt`, `retry_delay_ms`, `error_status`); `control_request_progress` | `retry.py` policy (no event, **unverified**) | `notice` `recovery` / `api_error`; `error.recoverable` | none | - | P1 |

### Tool

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| tool start | `PreToolUse` (`tool_name`, `tool_input`, `tool_use_id`, `mcp_server`) | `on_tool_start` (`ToolContext.tool_call_id`, `tool_arguments`); `tool_called`; `function` span | `beforeTool`; `tool-started`; `content_start` (tool); file hook `PreToolUse` | `ToolStarted` | B R C (`permissionDecision`, `updatedInput`) / tool input guardrail B / B S R (`skip`, `input`, `policy`) | P0 |
| tool progress | `tool_progress` (`elapsed_time_seconds`, `heartbeat`); `system/task_progress.last_tool_name` | none | `tool-updated`; `content_update` | none | - | P1 |
| tool end ok | `PostToolUse` (`tool_response`, `duration_ms`); `user` `tool_result` | `on_tool_end` (`result`); `tool_output`; span end | `afterTool` (`result`, `durationMs`); `tool-finished`; `content_end` | `ToolFinished{SUCCEEDED}` | R C (`updatedToolOutput`) / tool output guardrail R / S R | P0 |
| tool end failed | `PostToolUseFailure` (`error`, `is_interrupt`) | span `error`; `ToolTimeoutError` | `content_end.error`; `afterTool` | `ToolFinished{ERRORED}` | C / - / S R | P0 |
| tool batch done | `PostToolBatch` (`tool_calls[]`) | none | `iteration_end.toolCallCount` | Hook only | B C | P3 |
| tool summary | `tool_use_summary` (`summary`, `preceding_tool_use_ids`) | none | none | none | - | P2 |

### Permission and approval

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| request | `canUseTool` callback (`toolUseID`, `agentID`, `suggestions`, `title`, `description`); `PermissionRequest` hook | `needs_approval` ends the run with `interruptions` (`ToolApprovalItem`); `mcp_approval_requested` | `requestToolApproval` (`toolCallId`, `agentId`, `policy`); `status: pending` | `StateChanged{AWAITING_PERMISSION}` | allow/deny + R / approve/reject on `RunState` / approved + reason | P1 (4c) |
| denied | `canUseTool` deny; `system/permission_denied`; `PermissionDenied` hook (auto mode only); `result.permission_denials` | `state.reject(item)` | `approved=false`; `beforeTool.skip` | `ToolFinished{DENIED}` | `PermissionDenied`: retry flag | P0 (closing the tool) |
| awaiting state | `requires_action` (not observed) | run ended with interruptions | `pending` (1-2 ms observed) | `AWAITING_PERMISSION` | - | P0 |
| permission mode | `permission_mode` on every hook; `system/status.permissionMode` | none | `ToolPolicy` per tool | none | - | P2 |

### Sub-agent

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| sub-agent start | `SubagentStart` (`agent_id`, `agent_type`); `system/task_started` (`task_id`, `tool_use_id`, `spawn_depth`, `parent_task_id`, `is_backgrounded`) | nested `on_agent_start`; `agent` span under the `function` span; `on_stream` | `beforeRun` (new `snapshot.agentId`); `onSubAgentStart` (custom spawn) | `AgentStarted` | C / - / S C | P0 |
| sub-agent progress | `system/task_progress` (`usage`, `last_tool_name`, `summary`); `task_updated.patch` | nested stream via `on_stream` | `onSubAgentEvent`; per-agent hooks | `Progress` (IMM-2064) | - | P1 |
| sub-agent end | `SubagentStop` (`last_assistant_message`, `agent_transcript_path`); `task_notification` (`status`, `summary`, `usage`) | nested `on_agent_end`; parent `on_tool_end` | `afterRun`; `done`; `onSubAgentEnd` | `AgentFinished` | B C (keep going) / - / - | P0 |
| background sub-agents | `system/background_tasks_changed` (`tasks[]`); `Stop.background_tasks` | none | none | none | - | P0 |
| handoff | n/a | `on_handoff`; `handoff_requested`, `handoff_occured`; `handoff` span; `agent_updated_stream_event` | n/a | none | `handoff_input_filter` R | P3 |
| teams | `TeammateIdle`; `TaskCreated`/`TaskCompleted` `teammate_name` | none | `team_progress`; 19 `TeamEvent` types; `teamRole` | Hook only | B / - / - | P3 |

### Compaction and context

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| compaction start | `PreCompact` (`trigger`, `custom_instructions`); `system/status: compacting` | `OpenAIResponsesCompactionSession.run_compaction` (Responses API only, no event) | file hook `PreCompact` (`contextSize`, `tokensIn`, ...); `notice` `auto_compaction` / `manual_compaction` / `compaction_budget_emergency` | `Compaction` + Hook | B / - / file hook `cancel` | P1 (IMM-2058) |
| compaction end | `PostCompact` (`compact_summary`); `system/compact_boundary` (`pre_tokens`, `post_tokens`); `status.compact_result` | `compaction_item` run item (no stream name) | none (**unverified**) | `Compaction` + Hook | - | P1 (IMM-2058) |
| context usage | `assistant.context_usage` (`percentage`, `total_tokens`, categories) | none | none | none | - | P1 |
| memory recall | `system/memory_recall` | none | none | none | - | P3 |

### Workspace and files

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| cwd change | `CwdChanged` (`old_cwd`, `new_cwd`) | none | none (`workspaceInfo` on file hooks) | `WorkspaceChanged` + Hook | `watchPaths` / - / - | P1 (IMM-2058) |
| worktree | `WorktreeCreate` (replaces git), `WorktreeRemove` | none | none | not registered (`WorkspaceChanged.worktree_path` is in the contract, unused by Claude) | R (path) B | P1 (IMM-2058) |
| directory added | `DirectoryAdded` | none | none | Hook only | - | P3 |
| file changed | `FileChanged` (`event` change/add/unlink) | none | none | Hook only | `watchPaths` | P3 |
| files persisted | `system/files_persisted` | none | none | none | - | P3 |

### Tasks and todos

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| task created / completed | `TaskCreated`, `TaskCompleted` (`task_id`, `task_subject`); tools `TaskCreate`/`TaskUpdate` | none | team `TeamTaskUpdated` (teams only) | `TaskUpdated` + Hook | B | P1 (IMM-2058) |
| todo list | `TodoWrite` tool input (via `PreToolUse`) | none | none | `ToolStarted` | - | P1 (IMM-2058) |

### Config and instructions

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| config change | `ConfigChange` (`source`, `file_path`) | none | none | Hook only | B | P3 |
| instructions loaded | `InstructionsLoaded` (`file_path`, `memory_type`, `load_reason`) | none | none | Hook only | - | P3 |
| commands / plugins / skills | `system/commands_changed`, `plugin_install`, `init.skills` | none | none | none | - | P3 |
| auth | `auth_status`; `Notification` `auth_success` | none | none | none | - | P3 |

### Notifications, questions, elicitation

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| notification | `Notification` (`notification_type`: permission_prompt, idle_prompt, agent_needs_input, ...); `system/notification`; `system/informational` | none | `notice` (`noticeType` status/stop/recovery); `status-notice` | Hook only | C / - / - | P2 |
| question to user | `AskUserQuestion` tool (through `canUseTool`); `onUserDialog` | none (host tool) | `ask_question` tool via `toolExecutors.askQuestion` | `ToolStarted` | R (answers via `updatedInput`) / - / host returns answer | P2 (4e) |
| MCP elicitation | `Elicitation`, `ElicitationResult` hooks; `onElicitation`; `system/elicitation_complete` | none | none | Hook only | B R | P2 (4e) |
| message display | `MessageDisplay` (once per message in the SDK) | none | none | Hook only | R (display only) | P3 |
| hook progress | `system/hook_started`, `hook_progress`, `hook_response` | none | session `hook` event (5 names) | none | - | P3 |

### Errors and limits

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| API / provider error | `StopFailure.error` (13-value `SDKAssistantMessageError`); `assistant.error` | `AgentsException` subclasses | `error` (`errorClass`, `recoverable`); `snapshot.lastError` | `TurnCompleted.error`, `AgentFinished.error` | - | P0 |
| max turns / budget | `result` `error_max_turns`, `error_max_budget_usd` | `MaxTurnsExceeded`; `max_turns` handler | `done.reason` `max_iterations`, `mistake_limit` | `TurnCompleted.error` | - / R / mistake-limit decision | P1 |
| rate limit | `rate_limit_event` (`status`, `resetsAt`, `utilization`) | none | `notice` `api_error` (**unverified** for 429) | none | - | P1 |
| guardrail tripped | n/a | `guardrail` span; `*TripwireTriggered` | n/a | none | B | P3 |
| storage failure | `system/session_writes_lost` (`ENOSPC`, `EDQUOT`); `mirror_error` | none | none | none | - | P1 |

### Usage and cost

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| per-call usage | `assistant.message.usage`; `usage_report` | `on_llm_end.response.usage`; `generation` span `usage` | `usage` event (tokens, `cost`); `usage-updated` | none | - | P1 |
| per-turn / session total | `result.usage`, `total_cost_usd`, `modelUsage` (per model) | `RunContextWrapper.usage`; `task` span `usage` | `usage.totalCost`; `snapshot.usage` | none | - | P1 |
| per-sub-agent total | `task_notification.usage` (`total_tokens`, `tool_uses`, `duration_ms`) | `agent` span (none; sum generations) | `afterRun.result.usage` | none | - | P1 |

### Streaming text and thinking

| concept | Claude | OpenAI | Cline | contract today | decision | prio |
|---|---|---|---|---|---|---|
| text delta | `stream_event` `content_block_delta` (needs partial messages) | `raw_response_event` | `assistant-text-delta`; `content_start` text (`accumulated`) | none | - | P2 (4d) |
| full text | `assistant` text block | `message_output_created` | `assistant-message`; `content_end` text | `Message` | - | P0 |
| reasoning | `assistant` thinking block; `thinking_tokens` (count only) | `reasoning_item_created` | `assistant-reasoning-delta`; `content_*` reasoning | none | - | P2 (4d) |
| media | none | none | `assistant-media` | none | - | P3 |

## 3. Gaps

### Concepts in one SDK only

| concept | only in | consequence |
|---|---|---|
| background sub-agents, unprompted turns | Claude (`is_backgrounded`, `background_tasks_changed`, `UserPromptSubmit.source`) | the contract must let a parent be `IDLE` with a `WORKING` child (it does) |
| workspace events (cwd, worktree, file, directory) | Claude | typed events in IMM-2058 are Claude-shaped; other harnesses report them absent |
| tasks (`TaskCreated`, `TaskCompleted`, `TodoWrite`) | Claude (Cline only for teams) | same |
| context-window usage percent | Claude (`context_usage`) | a "context full" gauge is Claude-only unless the harness computes it |
| config, instructions, plugins, auth, memory | Claude | P3, passthrough |
| MCP elicitation | Claude | 4e questions must also cover tool-based questions (all three) |
| handoff (change of speaker) | OpenAI | no typed event; P3 until an OpenAI harness exists |
| guardrail tripwires | OpenAI | maps to a denial or a failed turn |
| durable pause-and-resume approval | OpenAI (`RunState`) | 4c reply path must not assume a live callback |
| queued vs steering prompts on the stream | Cline (`pending_prompts`) | input for 4e; Claude has only input-side `priority` |
| per-agent model and provider on an event | Cline `afterModel.modelInfo`; OpenAI `generation` span | IMM-2057: harness reports its own routing |

### Concepts no SDK reports

- **Liveness / heartbeat**: none; the harness's `Heartbeat` and Huddle's `LOST` stay ours.
- **A tool queued behind a parallel batch** (requested, not yet started): no SDK separates it from running.
- **Who answered a permission** and why (a person, a rule, a timeout): every SDK reports only the outcome; 4c's reply message must carry it.
- **Per-agent cost in Claude**: `result.modelUsage` is per model, not per agent; `task_notification.usage` has tokens but no cost.
- **Provider / base URL** except OpenAI spans (IMM-2057).

### Places the contract has no typed event

Today these reach Huddle only as `Hook` (or not at all for stream messages that are not hooks): worktrees and todos (compaction, cwd and tasks have typed events since IMM-2058); permission request detail and decision (4c); usage and cost; retries and rate limits (since superseded by `ProviderError`, IMM-2103); sub-agent progress summaries (since superseded by `Progress`, IMM-2064); reasoning and text deltas (4d); questions, elicitation, queued prompts (4e); notifications. `Message` carries only final text, so tool output, reasoning and media have no home.

### Unreliable or partial SDK signals

| signal | problem | evidence |
|---|---|---|
| Claude `canUseTool` | skipped for tools the CLI deems safe (read-only Bash, `Agent`) | `harness-sdks.md` *Claude Agent SDK, Sub-agents*, finding 2 |
| Claude denied tool | no `PostToolUse` / `PostToolUseFailure`; only a `tool_result` and `PostToolBatch` | capture: `claude-stream-parallel-write.jsonl`, `call_ffrusom4` |
| Claude `PermissionRequest` | input lacks `tool_use_id`; it is the callback's second argument | `PermissionRequestHookInput` in `sdk.d.ts`; same capture |
| Claude `SessionStart` / `SessionEnd` callbacks | registered, never fired in three captures (cause **unverified**) | `claude-run.mjs` hook list; all three `claude-stream-*.jsonl` |
| Claude `session_state_changed` | only with `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1`; `requires_action` never observed | `harness-sdks.md` *Lifecycle* |
| Claude `Notification` | `permission_prompt` about 6 s late, `idle_prompt` about 60 s late; useless for state | hooks reference, *Notification* |
| Claude `MessageDisplay` | in the SDK fires once per completed message, not as a stream | hooks reference, *MessageDisplay* |
| Claude `task_started` / `SubagentStart` | carry no model | `harness-sdks.md` IMM-2057 *Events* |
| OpenAI hooks | parallel copies of one sub-agent are indistinguishable; build the tree from spans or `on_stream` | `harness-sdks.md` *OpenAI*, identity row |
| OpenAI approval | no run item stream event for a function-tool approval; only `result.interruptions` | `stream_events.py` name list; capture: `openai-stream-approval.jsonl` |
| OpenAI compaction | Responses API sessions only; no stream name for `compaction_item` | `memory/openai_responses_compaction_session.py`, `stream_events.py` |
| Cline session stream | `agent_event` carries no `agentId` / `parentAgentId`, all tagged `teamRole: lead` | `harness-sdks.md` *Cline*, the gap; capture: `cline-stream-parallel.jsonl` |
| Cline hook snapshots | `parentAgentId` typed but absent for built-in `spawn_agent` | same |
| Cline approval | `requestToolApproval` not consulted for sub-agent tools | `harness-sdks.md` *Cline, Permissions* |
| Cline `pending` status | lasts 1-2 ms when the callback answers at once | same |
| Cline file hooks | 10 subprocess hooks exist; none exercised (**unverified** in the SDK path) | `core/dist/hooks/hook-file-config.d.ts` |

## 4. Priority recommendation

Tiers tie to the user goals (reliable observable state; rich feedback) and Phase 4 sub-phases (`docs/plan-high-level.md`).

### P0: needed for 4a reliable state

| concept | reason | contract action |
|---|---|---|
| agent / sub-agent start and end | the tree is the goal | have (`AgentStarted`, `AgentFinished`) |
| session state, turn start / complete, unprompted turns | working vs idle | have |
| tool start / end / failed / denied | "which tools" | have; **harness rule**: close `DENIED` from its own deny for Claude |
| model call in flight | "thinking" vs "running a tool" per node | no new event: fix `StateChanged.reason` vocabulary (`model_call`, `tool`, `retrying`, `compacting`) in PR #33 |
| background sub-agents | parent idle, child working | per-node state covers it; add `bool background = 6` to `AgentStarted` in PR #33 |
| awaiting permission state | state, not the decision | have (`AWAITING_PERMISSION`) |
| API / provider error | failed vs stopped | have (`error` strings) |
| liveness | lost vs working | have (`Heartbeat`) |
| final assistant text | minimal feedback | have (`Message`) |

### P1: 4b-4c, rich feedback and permissions

| concept | reason | where |
|---|---|---|
| compaction start / end | user sees "compacting" and context drop | IMM-2058 (typed, as planned) |
| cwd, worktree | the project folder is mounted; show where the agent works | IMM-2058 |
| tasks, todos | best progress signal Claude gives | IMM-2058; map `TodoWrite` input too, not only `TaskCreated` |
| permission request and decision | 4c core; one `PermissionRequested{tool_call_id, tool, input_summary, suggestions}` up and a `PermissionDecision` down, shaped for callback and pause-resume | 4c issue (new) |
| sub-agent progress summary | "what each sub-agent is doing" in words | new `Progress{summary, last_tool}` event; new issue under 4b |
| usage and cost | per-agent tokens and cost in the session | new `Usage` event; new issue under 4b |
| retries, rate limits, max turns, storage failure | explains a stall rather than showing "working" | `StateChanged{reason=retrying}` plus `Hook` for detail; no new event |
| session resume | 4b sessions across containers | `AgentStarted` reason or `Hook`; decide in 4b |
| model call end detail (model echoed) | IMM-2057 says use routing instead | none |

### P2: 4d-4e

| concept | reason | where |
|---|---|---|
| text and reasoning deltas, tool output content | 4d content types and display settings | new `MessageDelta` / `Reasoning` events; 4d issue |
| questions (`AskUserQuestion`, `ask_question`), elicitation | 4e question carousel | new `Question` up / `Answer` down; 4e issue |
| queued and steering prompts | 4e message queue | Huddle owns the queue; SDK signal is input-side |
| notifications, informational, tool summaries, prompt suggestions | display-only feedback | `Hook` with category filter (section 5) |
| refusal fallback, permission mode | display-only | `Hook` |

### P3: raw passthrough is enough, or ignore

`Setup`, `UserPromptExpansion`, `PostToolBatch`, `PreModelSwitch` / `PostModelSwitch`, `ConfigChange`, `InstructionsLoaded`, `DirectoryAdded`, `FileChanged`, `MessageDisplay`, `TeammateIdle` and teams, handoffs, guardrail spans, conversation reset, commands / plugins / auth / memory messages, `hook_*` progress, `files_persisted`, media. Reason: none of them changes state or what the user must decide; the category filter is enough to show or hide them.

## 5. Common payload fields

Goal: replace the bare `Hook { name, payload_json, truncated }` with an envelope whose correlation fields are typed, so the 4d session log can group, filter and link hooks without parsing SDK JSON.

### Per SDK

**Claude Agent SDK.** Every hook input is `BaseHookInput & {hook_event_name, ...}`. Base fields (all 33 hooks): `session_id: string`, `transcript_path: string`, `cwd: string` (required); `prompt_id?: string` (the turn's prompt), `permission_mode?: string`, `agent_id?: string` and `agent_type?: string` (set when the hook fires inside a sub-agent; required on `SubagentStart` / `SubagentStop`), `effort?: {level}`. The callback's second argument is a tool use id (the real one on tool hooks and `PermissionRequest`; a synthetic `hook-<uuid>` on `PostToolBatch`; a uuid elsewhere; capture: `claude-stream-parallel-write.jsonl`). No hook carries a timestamp or model, except `SessionStart.model` and the model-switch pair. Per-hook fields are in the field matrix below. Every `SDKMessage` carries `uuid` and `session_id` (optional on `SDKUserMessage`); `assistant`, `user`, `stream_event` and `tool_progress` carry `parent_tool_use_id` (the spawning `Agent` call, null at the root); `assistant` and `user` add `agent_id?`, `subagent_type?`, `timestamp?`; task messages carry `task_id`, `tool_use_id?`, `usage`.

**OpenAI Agents SDK.** Hook callbacks get Python objects, not JSON: every callback has `context` (`RunContextWrapper`: `context` (host object), `usage: Usage`, `turn_input`); 6 of 7 have `agent: Agent` (`name`, `model`, `tools`, ...; `on_handoff` has `from_agent`, `to_agent`); `on_tool_start` / `on_tool_end` get `tool: Tool`, and for function tools `context` is a `ToolContext` with `tool_name`, `tool_call_id`, `tool_arguments` (JSON string), `tool_call`, `agent`; `on_tool_end` adds `result`; `on_llm_start` adds `system_prompt`, `input_items`; `on_llm_end` adds `response: ModelResponse` (`output`, `usage`, `response_id`); `on_agent_end` adds `output`. No callback has a session id, run id, turn number or timestamp. Spans (all 13 types) carry `trace_id`, `span_id`, `parent_id`, `started_at`, `ended_at`, `error: {message, data}`, plus per-type data (`agent`: `name`, `handoffs`, `tools`, `output_type`; `function`: `name`, `input`, `output`, `mcp_data`; `generation`: `input`, `output`, `model`, `model_config`, `usage`; `turn`: `turn`, `agent_name`, `usage`; `task`: `name`, `usage`; `handoff`: `from_agent`; `guardrail`: `name`). Run items (all 14) carry `agent`, `raw_item`, `type`; `ToolApprovalItem` adds `tool_name`.

**Cline `@cline/core`.** Runtime hook contexts (6 callback hooks) and all 16 `onEvent` events carry `snapshot: AgentRuntimeStateSnapshot`: `agentId`, `agentRole?`, `parentAgentId?` (observed absent for built-in `spawn_agent`), `conversationId?`, `runId?`, `status` (`idle|running|completed|aborted|failed`), `iteration`, `messages`, `pendingToolCalls: string[]`, `usage`, `lastError?`, `lastErrorClass?`. Tool hooks add `tool`, `toolCall: {toolCallId, toolName, input}`, `input`; `afterTool` adds `result`, `startedAt`, `endedAt`, `durationMs`; `beforeModel` adds `request`; `afterModel` adds `assistantMessage` (with `modelInfo {id, provider}`), `finishReason`, `requestId?`; `afterRun` adds `result` (`status`, `iterations`, `outputText`, `usage`, `error?`). Session-stream events all carry `sessionId`; `AgentEvent`s add optional `agentId`, `conversationId`, `parentAgentId` (observed absent). File hooks (10) share `HookEventPayloadBase`: `clineVersion`, `hookName`, `timestamp`, `taskId`, `sessionContext.rootSessionId?`, `workspaceRoots`, `workspaceInfo?`, `userId`, `agent_id`, `parent_agent_id`, plus one per-hook data object.

### Field matrix

Coverage "N of 3" counts SDKs that carry the field natively somewhere; "within SDK" counts hooks (Claude of 33, OpenAI of 7 `RunHooks`, Cline of 6 context hooks + 16 `onEvent` events) that carry it.

| field | Claude | OpenAI | Cline | N of 3 | within SDK (C / O / Cl) |
|---|---|---|---|---|---|
| hook name | `hook_event_name`; message `type` + `subtype` | callback name; span `type`; stream `name` | hook name; `onEvent.type`; file `hookName` | 3 | 33/33 / 7/7 / 22/22 |
| session / conversation id | `session_id` | none (trace `group_id`, host-set, **unverified**) | `sessionId` (stream), `snapshot.conversationId` | 2 | 33/33 / 0/7 / 22/22 (conversationId optional) |
| run / trace id | none | span `trace_id` | `snapshot.runId` | 2 | 0/33 / 0/7 (spans only) / 22/22 optional |
| agent id | `agent_id` (sub-agents only) | none (`agent` object, no id) | `snapshot.agentId` | 2 | 33/33 optional / 0/7 / 22/22 |
| parent agent id | `parent_tool_use_id` (messages), `parent_task_id` (`task_started`) | span `parent_id` | `snapshot.parentAgentId` (absent in practice) | 3 (reliable 2) | 0/33 / 0/7 / 22/22 optional |
| turn / iteration | `prompt_id` | span `turn.turn` | `snapshot.iteration`, `runId` | 3 | 33/33 optional / 0/7 / 22/22 |
| timestamp | none on hooks; `timestamp?` on some messages | span `started_at` / `ended_at` | file hooks `timestamp`; `afterTool` `startedAt` / `endedAt` | 2 | 0/33 / 0/7 / 1/22 |
| cwd / workspace | `cwd` | none | `workspaceRoots`, `workspaceInfo` (file hooks) | 2 | 33/33 / 0/7 / 0/22 |
| transcript path | `transcript_path`; `agent_transcript_path` | none | `artifacts.messagesPath` (snapshot) | 2 | 33/33 / 0 / 0 |
| permission mode | `permission_mode` | none | `policy` (`ToolPolicy`, tool hooks) | 2 | 33/33 optional / 0 / 2/22 |
| model | `SessionStart.model`, `from_model` / `to_model`, `assistant.message.model` | `agent.model`; `generation.model` | `afterModel.assistantMessage.modelInfo` | 3 | 3/33 / 6/7 (via agent) / 1/22 |
| tool name | `tool_name` | `ToolContext.tool_name`, `tool.name` | `toolCall.toolName` | 3 | 5/33 / 2/7 / 5/22 |
| tool call id | `tool_use_id` (callback arg on `PermissionRequest`) | `ToolContext.tool_call_id` | `toolCall.toolCallId` | 3 | 4/33 (+2 nested or arg) / 2/7 / 5/22 |
| tool input | `tool_input` | `tool_arguments` | `input`, `toolCall.input` | 3 | 5/33 / 2/7 / 5/22 |
| tool output | `tool_response`; `PostToolBatch.tool_calls[].tool_response` | `on_tool_end.result` | `afterTool.result`; `tool-finished.message` | 3 | 1/33 (+1 nested) / 1/7 / 2/22 |
| error | `error` (`PostToolUseFailure`, `StopFailure`) | span `error.message`; exception | `snapshot.lastError`; `run-failed.error` | 3 | 2/33 / 0/7 / 22/22 optional |
| usage / tokens | none on hooks; `usage` on `assistant`, `result`, task messages | `context.usage`; `response.usage` | `snapshot.usage` | 3 | 0/33 / 7/7 / 22/22 |
| duration | `duration_ms` (post tool hooks) | span start / end | `durationMs` (`afterTool`) | 3 | 2/33 / 0/7 / 1/22 |
| stop / finish reason | `SessionEnd.reason`; `result.stop_reason` | none | `finishReason` (`afterModel`), `done.reason`, `result.status` | 2 | 1/33 / 0/7 / 3/22 |
| prompt text | `prompt` (`UserPromptSubmit`, `UserPromptExpansion`) | `input_items` | `userPromptSubmit.prompt` (file hook) | 3 | 2/33 / 1/7 / 0/22 (file hooks 1/10) |
| last assistant text | `last_assistant_message` | `on_agent_end.output` | `afterRun.result.outputText` | 3 | 3/33 / 1/7 / 1/22 |
| sub-agent type / name | `agent_type`; `subagent_type` | `agent.name` | `agentRole` | 3 | 33/33 optional / 6/7 / 22/22 optional |

### Recommendation

Rule: type a field if it is in at least 2 of 3 SDKs and useful for correlation, or in most hooks of one SDK and needed for the goals. Fields already on `AgentEvent` (`agent_id`, `seq`, `at`) or `AgentStarted` (`model`, `provider`, `name`, parent links) are not repeated.

```proto
message Hook {
  string name = 1;          // SDK name, verbatim (unchanged)
  string payload_json = 2;  // unchanged; redacted, <= 64 KiB
  bool truncated = 3;       // unchanged
  HookCategory category = 4;  // harness-mapped from name; static per SDK
  HookSource source = 5;      // which SDK surface produced it
  string turn_id = 6;         // same id space as TurnStarted.turn_id; empty outside a turn
  string tool_call_id = 7;    // same id space as ToolStarted.tool_call_id; empty if not a tool hook
  string tool_name = 8;
  string sdk_agent_id = 9;    // the SDK's own id for this agent (Claude agent_id, Cline agentId,
                              // OpenAI span_id of the agent span); AgentEvent.agent_id stays the
                              // harness node id
  string error = 10;          // error text when the hook reports one
}

enum HookSource {
  HOOK_SOURCE_UNSPECIFIED = 0;
  HOOK_SOURCE_HOOK = 1;           // a registered lifecycle hook
  HOOK_SOURCE_STREAM = 2;         // a stream or message event (SDKMessage, StreamEvent, AgentEvent)
  HOOK_SOURCE_SPAN = 3;           // a tracing span (OpenAI)
  HOOK_SOURCE_HOST_CALLBACK = 4;  // canUseTool, requestToolApproval, onElicitation, ...
}

enum HookCategory {
  HOOK_CATEGORY_UNSPECIFIED = 0;
  HOOK_CATEGORY_SESSION = 1;
  HOOK_CATEGORY_TURN = 2;
  HOOK_CATEGORY_MODEL = 3;
  HOOK_CATEGORY_TOOL = 4;
  HOOK_CATEGORY_PERMISSION = 5;
  HOOK_CATEGORY_SUBAGENT = 6;
  HOOK_CATEGORY_COMPACTION = 7;
  HOOK_CATEGORY_WORKSPACE = 8;
  HOOK_CATEGORY_TASK = 9;
  HOOK_CATEGORY_CONFIG = 10;
  HOOK_CATEGORY_NOTIFICATION = 11;
  HOOK_CATEGORY_ERROR = 12;
  HOOK_CATEGORY_USAGE = 13;
  HOOK_CATEGORY_STREAM = 14;  // text, reasoning, media deltas
  HOOK_CATEGORY_OTHER = 15;
}

// and on AgentStarted, in the same PR:
//   bool background = 6;     // Claude is_backgrounded; false elsewhere
//   string session_id = 7;   // SDK session / conversation id, root agents only
```

- **`session_id` goes on `AgentStarted`, not on every `Hook`**: it is constant per root agent, and 2 of 3 SDKs have one.
- **Stays in `payload_json`**: cwd, transcript path, permission mode, tool input and output, prompt text, usage, durations, stop reasons, timestamps (use `AgentEvent.at`), and everything per-hook. They are single-SDK, large or sensitive (Cline file hooks even carry `userId`), and the typed events that need them (`Usage`, 4c permission, 4d content) will carry their own.
- **The category enum is worth it**: 4d display settings filter "lifecycle hooks" per user, and a filter over 33 + 7 + 22 raw names per SDK is not something a user or the UI should maintain. The harness keeps a static name-to-category table; `name` stays verbatim beside it. A before / after phase enum is **not** worth it: the name already says it, and only Claude has both halves for most concepts.
- `Capabilities.hook_names` stays as is.

## 6. Sources

| source | version | path or URL |
|---|---|---|
| Claude Agent SDK types | `@anthropic-ai/claude-agent-sdk` 0.3.322 (CLI 2.1.322) | `/path/to/scratch/sdk-protos/claude/node_modules/@anthropic-ai/claude-agent-sdk/sdk.d.ts` (`HOOK_EVENTS` line 998, `HookEvent`, `HookInput`, `SyncHookJSONOutput`, `SDKMessage`, `CanUseTool`, `OnElicitation`, `OnUserDialog`), `sdk-tools.d.ts` |
| Anthropic raw stream events | `@anthropic-ai/sdk` (bundled dependency) | `node_modules/@anthropic-ai/sdk/resources/beta/beta.d.ts` (`BetaRawMessageStreamEvent`) |
| Claude hooks reference | fetched 2026-11-11, 293,236 bytes | https://code.claude.com/docs/en/hooks (markdown at `hooks.md`): *Hook lifecycle* table, *Exit code 2 behavior per event*, *Decision control*, *Notification*, *UserPromptSubmit*, *MessageDisplay* |
| OpenAI Agents SDK source | `openai-agents` 0.24.0 | `/path/to/scratch/sdk-protos/openai2/.venv/lib/python3.12/site-packages/agents/`: `lifecycle.py`, `stream_events.py`, `items.py`, `tracing/span_data.py`, `tracing/processor_interface.py`, `tracing/spans.py`, `guardrail.py`, `tool_guardrails.py`, `run_error_handlers.py`, `run_config.py`, `run_context.py`, `tool_context.py`, `agent.py` (`AgentToolStreamEvent`), `exceptions.py`, `memory/openai_responses_compaction_session.py` |
| Cline SDK types | `@cline/core`, `@cline/shared`, `@cline/agents`, `@cline/llms` 0.2.0 | `/path/to/scratch/sdk-protos/cline/node_modules/@cline/`: `shared/dist/agent.d.ts` (`AgentRuntimeHooks`, `AgentRuntimeEvent`, snapshot), `shared/dist/agents/types.d.ts` (`AgentEvent`), `shared/dist/hooks/events.d.ts`, `shared/dist/llms/tools.d.ts`, `core/dist/types/events.d.ts` (`CoreSessionEvent`), `core/dist/hooks/hook-file-config.d.ts`, `core/dist/runtime/capabilities/runtime-capabilities.d.ts`, `core/dist/extensions/tools/team/multi-agent.d.ts`, `core/dist/extensions/tools/constants.d.ts` |
| captured streams | 2026-11-10/11 | `docs/harness-sdks/claude-stream-*.jsonl`, `claude-run.mjs`, `openai-stream-*.jsonl`, `cline-stream-parallel.jsonl` |
| survey | main at `d6e006f` | `docs/harness-sdks.md` |
| contract | PR #33, branch `fix/imm-2055-common-agent-state-contract-for-every-ha` | `docs/harness-contract.md`, `proto/huddle/harness/v1/harness.proto` |
| plan | main | `docs/plan-high-level.md` (Phase 4a-4e) |
