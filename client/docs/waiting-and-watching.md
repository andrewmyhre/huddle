# Waiting and watching

Two ways to learn how a message's turn went:

- `WaitForReply` waits for the turn to complete and answers the stored message: the agent's answer as `Reply` and, for a structured message, its value, without reading any events.
- `Watch` delivers the session's events, as they are stored, to typed handlers, one per event kind, and returns with an error you can act on. `WatchAsync` runs a watch in its own goroutine.

```go
sent, err := c.SendMessage(ctx, project, client.SendMessageRequest{Message: "List the top risks in the plan."})
if err != nil {
	return err
}
err = sent.Watch(ctx, client.Handlers{
	ToolStarted: func(e client.ToolStarted) error { fmt.Println("tool", e.Name); return nil },
	Message: func(e client.Message) error {
		if e.ParentAgentID == "" { // the root agent's text, the reply
			fmt.Println(e.Text)
		}
		return nil
	},
	TurnCompleted: func(e client.TurnCompleted) error {
		fmt.Println("done:", e.Success) // e.PromptID, e.StructuredOutput, e.Failure, e.Error
		return nil
	},
})
// nil once the turn succeeded; a *TurnFailedError, *SessionEndedError, ctx's or an API error otherwise.
```

`ExampleSendMessageResponse_Watch` in `client/example_test.go` is the full version, decoding a structured reply with `DecodeTurnStructured`.

## Wait for the reply

```go
m, err := c.WaitForReply(ctx, project, next.SessionID, next.PromptID)
```

`WaitForReply` follows the session's event stream until the turn that answers the prompt id completes, then reads the answer once with `GetSessionSince` (see [Following the event stream](#following-the-event-stream)); where the stream is unavailable it polls `GetSessionSince` every second instead. Each read covers only the messages from that prompt id on (IMM-2456), so it stays small however long the session is, and a server older than that parameter answers every message, which works the same. It returns that message: `CompletedAt`, `Success`, `Reply` and, for a structured message, `StructuredOutput`. A queued message is waited for like any other, through the resume the server starts for it if the session stops between turns first. The server keeps retrying that resume while it is refused for now (as during a rolling deploy), so the wait can be long: give ctx a deadline.

`m.Reply` is the agent's answer: the text of the root agent's last message in the turn. That is usually the text after its last tool call, but when no text follows the last tool call (a turn that hit its turn limit, or ended on thinking only), it is the last text from before it. A sub-agent's text never counts. `m.Message` is the message you sent, your prompt, not the answer. `Reply` is empty when the turn failed or ended with no text, and on a message stored by an older server (IMM-2212). The server keeps at most 256 KiB of it; a longer reply is cut and ends in `...`, and the events hold it whole. It ends with:

- the message and a `*client.TurnFailedError` when the turn completed and failed (its `Reason`, and its `Failure` constant: for a structured message the structured output's, `FailureUnattendedTool` for an unattended session's tool attempt or ask, and for any message `FailureStopped` when a person stopped the session mid-turn or `FailureInterrupted` when the server stopped the harness mid-turn (a restart or rolling deploy, or the provider's run cap), so a restart can be told from a real failure. A harness that stops responding sends no completion, so its turn ends as a `*SessionEndedError` instead);
- the message and a `*client.SessionEndedError` when the session stopped, failed or was interrupted before the turn completed, so it never will, or when the server gave the queued message up because the session cannot be resumed (its provider deleted, its model no longer allowed, its project gone; the session's summary says why). `Status` names the status. A later message resumes an `idle` or `interrupted` session but does not resend this one;
- ctx's error when ctx ends. Put a deadline on it: a turn can run for a long time, and one waiting on a person lasts until someone answers or the server's timeout does;
- `ErrNoPromptID`, `ErrPromptNotFound` or the poll's error. A poll that fails transiently (a network error, or a 502, 503 or 504, as while the API restarts in a deploy) is retried, waiting 0.5s and doubling up to 5s, until the failures have lasted 30 seconds in a row; then the last error is returned. Any other error answer, a 4xx among them, ends the wait at once.

It delivers no events. Earlier text in the turn, before the last tool call say, is only on the events: use `Watch` for it.

## Watch a session

`c.Watch(ctx, project, sessionID, handlers, opts...)` reads the events and delivers each stored event once, in `Seq` order, to `handlers`:

- `client.Handlers` has one optional func per event kind of the harness contract (`AgentStarted`, `TurnStarted`, `Message`, `Thought`, `ToolStarted`, `ToolFinished`, `TurnCompleted`, `StateChanged`, `ProviderError`, `Hook`, `Compaction`, `TaskUpdated`, `WorkspaceChanged`, `Progress`, `Usage`, `ContextUsage`, `PermissionRequested`, `PermissionResolved`, `QuestionAsked`, `QuestionAnswered`, `PromptConsumed`, `AgentFinished`, `Hello`, `Heartbeat`, `Snapshot`, `RepoCloneReport`), each taking the kind's own struct, plus `Any func(client.Event) error` for every event as `ListEvents` answers it (including a kind this client does not know yet). A nil field is skipped, and its event is not decoded into its struct. Watch itself always reads a little whatever is set: each `agent_started`'s parent and, for a response's `Watch`, each turn's prompt id; one of those it cannot read is skipped unless its own handler is set. For each event the kind's handler runs first, then `Any`.
- Every agent event's struct embeds `AgentMeta`: `Seq` (the session-wide position, the one to resume from), `ReceivedAt` (server time), `AgentID`, `ParentAgentID` (empty for a root agent), `AgentSeq` (the agent's own sequence) and `At` (harness time). `Hello`, `Heartbeat`, `Snapshot` and `RepoCloneReport` embed only `EventMeta` (`Seq`, `ReceivedAt`). The stored event does not carry `ParentAgentID`: Watch learns it from each agent's `AgentStarted`, so it reads the session's events from the first even when it delivers only later ones.
- Enum fields are a `client.Enum`, the proto enum name, such as `IDLE`, `DENIED` or `HOOK_CATEGORY_TURN`. A value newer than the server's proto, which protojson writes as a number, reads as `UNKNOWN_<n>` rather than failing. `TurnCompleted.Failure` is the exception: it uses the client's `FailureStructuredOutputRetries`, `FailureStructuredOutputInvalid`, `FailureUnattendedTool`, `FailureStopped` and `FailureInterrupted`, like `SessionMessage.Failure`. `TurnCompleted.StructuredOutput` is the value's JSON; `client.DecodeTurnStructured[T](e)` decodes it with `DecodeStructured`'s rules.

`Watch` blocks until:

| what happened | `Watch` returns |
|---|---|
| ctx ended | ctx's error. ctx is checked before each event, so once it ends the rest of the page already read is not delivered, a final `TurnCompleted` included. `WaitForReply` likewise returns ctx's error in that window rather than the reply |
| a handler returned an error | that error, at once: later handlers and events are not called. `client.StopWatch` stops it with nil |
| the session is `stopped`, `failed` or `interrupted`, and every event it stored has been delivered | nil |
| an API error answer other than 502, 503 or 504 (a 404 for an unknown session, say) | the `*client.APIError`, at once |
| a network error or a 502, 503 or 504 lasting 30 seconds in a row | the last error. Shorter ones are retried as `WaitForReply` retries them: 0.5s, doubling up to 5s |
| an event of a kind with a handler cannot be decoded | a `*client.DecodeError` with its `Kind` and `Seq`: `Watch` again with `AfterSeq(Seq)` to skip it |

An `idle` session does **not** end `Watch`: it is between turns, and its next message continues the same events. To stop after the turn you wanted, return `client.StopWatch` from its `TurnCompleted`, or use the response's `Watch` below. An `interrupted` session ends it even though a message can resume it; call `Watch` again then. `Watch` reads the stored events with `ListEvents` to the end first, then follows the event stream while the session can still store events. Where the stream is unavailable, or after it ends, it polls `ListEvents` every 500ms while it has every event and reads the session's status at most every 2s.

`Watch`'s options are `client.WatchOption`s, and `client.AfterSeq(seq)` is the one there is: it resumes after the last `Seq` you handled, without duplicates, for example after a restart. `ExampleClient_Watch` shows it. Watch still reads the events before it, undelivered, to learn each agent's parent, asking for pages of 1000 (the server's maximum): a 5000-event history is 5 extra requests. The live agent tree is not used for this, since it holds only the running harness's agents and a resumed session's earlier ones would lose their parent.

## Following the event stream

`WaitForReply` and `Watch` (also `WaitForReplyAsync`, `WatchAsync` and the response's `Watch`) follow `GET .../sessions/{id}/events/stream` (server-sent events) instead of polling (IMM-2467). Signatures and results are unchanged, so a program gains it by upgrading the client. A waiting call used to cost a request a second (about 7 KB each on a long session) and noticed an answer up to a second late; now it holds one connection and learns of the answer as it is stored.

- `WaitForReply` reads the session once (to find the message), follows the stream until a `turn_completed` event names the prompt id, then reads the session again for the stored answer. It opens the stream after the session's `last_seq` (the highest stored event seq, returned by the session read and the since read), so the history is not replayed, and looks only at `turn_completed` events. A server that does not report `last_seq` is polled instead. A stream that stays quiet for 30 seconds is cut off for one read of the session in case an event was missed. When the stream says the session is no longer live (an `end` frame) and the message is still to come (queued on an `idle` session, say), it polls from there.
- `Watch` reads the stored events to the end with `ListEvents`, as before, and reads the session. If the session can still store events it then follows the stream from the last seq read, delivering each event once, in order. An `end` frame, which the server sends when the session is no longer live, hands over to the session's status and the polling loop, so an `idle` session still does not end `Watch`; the stream is opened again, from the cursor, at the first status read that finds the session `running` or `queued`. A response's `Watch` whose prompt was folded into a running turn reads that turn's start again from the pages and polls from there.
- The reader resumes after a dropped connection with `Last-Event-ID` and `after_seq` set to the last seq it handled, so no event is missed and none repeated. It waits the server's `retry` (2 seconds unless the server says otherwise), doubled for each failure in a row up to 30 seconds. A connection silent for 45 seconds (three missed `: keep-alive` comments) is dropped and reopened. `event: skipped` (an event the server could not decode) moves the cursor past it.
- **Polling is the fallback.** The calls poll instead, with the rules above, when the route is missing (404, 405 or 501: an older server, or an unknown session, which the poll then reports), when the server refuses another stream (429: it allows 20 open streams per user, and every call made with one project token counts against that one budget), when the answer is not `text/event-stream` (a proxy in the way), or after the stream has kept failing for 90 seconds (a deploy's restart is shorter; a connection that did not open, was dropped, or ended in a retry-able `event: error`, with nothing received in between; a keep-alive counts as something received). A 401, 403 or other error answer is returned as the `*client.APIError`, because polling would meet the same one.
- `event: error` with `retry` false (the caller is no longer authorized) ends the call with a `*client.StreamError` whose `Reason` is the server's.
- ctx ends the stream at once and nothing is left running when the call returns.
- `client.WithoutEventStream()` makes a client poll as before: use it behind a proxy that cannot carry a long response, or to stay out of the stream limit. If the `http.Client` has a `Timeout`, it cuts a stream off at that duration; the reader reconnects, so give it no `Timeout`, or a long one, for tidiness.

### Example: a full set of handlers

This watches a whole session. It builds up the root agent's reply, logs tools, state changes and provider retries, notes when the agent is waiting for permission, and stops once the turn answering `promptID` completes. Every handler is optional: set only the ones you need. `Any` sees every event after its own handler, so it records the `Seq` to resume from with `AfterSeq`.

```go
// watchSession prints one session's activity and returns the root agent's
// reply to the turn that answers promptID. Pass the last Seq you handled as
// afterSeq to resume (0 to start from the beginning).
func watchSession(ctx context.Context, c *client.Client, project, sessionID, promptID string, afterSeq int64) (string, int64, error) {
	var reply strings.Builder
	last := afterSeq
	h := client.Handlers{
		// The root agent's text is the reply. A sub-agent's text has a
		// ParentAgentID, and goes back to its parent rather than to you.
		Message: func(e client.Message) error {
			if e.ParentAgentID == "" {
				reply.WriteString(e.Text)
			}
			return nil
		},
		ToolStarted: func(e client.ToolStarted) error {
			log.Printf("%s: tool %s %s", e.AgentID, e.Name, e.InputSummary)
			return nil
		},
		ToolFinished: func(e client.ToolFinished) error {
			if e.Error != "" {
				log.Printf("%s: tool %s %s: %s", e.AgentID, e.ToolCallID, e.Status, e.Error)
			}
			return nil
		},
		StateChanged: func(e client.StateChanged) error {
			log.Printf("%s: %s %s", e.AgentID, e.State, e.Reason)
			return nil
		},
		ProviderError: func(e client.ProviderError) error {
			if e.Retrying {
				log.Printf("provider %d %s, retry %d of %d", e.StatusCode, e.Kind, e.Attempt, e.MaxRetries)
			}
			return nil
		},
		// The agent is waiting for a person to allow or deny a tool call.
		// Answer it in the UI or through the API; Watch keeps going.
		PermissionRequested: func(e client.PermissionRequested) error {
			log.Printf("%s waits for permission to run %s", e.AgentID, e.ToolName)
			return nil
		},
		TurnCompleted: func(e client.TurnCompleted) error {
			if e.PromptID != promptID {
				return nil // an earlier turn, or one with no prompt
			}
			if !e.Success {
				return fmt.Errorf("turn failed: %s", e.Error)
			}
			return client.StopWatch // done: Watch returns nil
		},
		// Any runs after the kind's own handler, for every event, so it is
		// the place to remember where to resume from.
		Any: func(e client.Event) error {
			last = e.Seq
			return nil
		},
	}
	err := c.Watch(ctx, project, sessionID, h, client.AfterSeq(afterSeq))
	return reply.String(), last, err
}
```

Calling it after `SendMessage`, and resuming after a restart:

```go
req, err := client.NewMessage().WithMessage("List the top risks in the plan.").Build()
if err != nil {
	return err
}
sent, err := c.SendMessage(ctx, project, req)
if err != nil {
	return err
}
reply, last, err := watchSession(ctx, c, project, sent.SessionID, sent.PromptID, 0)
// After a restart, watchSession(ctx, c, project, sent.SessionID, sent.PromptID, last)
// delivers only the events after last.
```

For one message's turn alone, `sent.Watch(ctx, handlers)` below does the `PromptID` check and the stop for you.

## Watch the reply to a message

`resp.Watch(ctx, handlers)` on `SendMessage`'s answer watches the session the message went to, for that message's turn only:

- it starts at the `TurnStarted` carrying the message's `PromptID`, so the turns ahead of a queued message are not delivered; a message that started its session is watched from the session's first event;
- a message folded into a turn already running has no `TurnStarted` of its own, only a `TurnCompleted` naming it with that turn's `TurnID` ([docs/harness-contract.md](../../docs/harness-contract.md)). Then delivery starts at that turn's latest `TurnStarted` (turn ids are unique within a session (IMM-2209); a log from before reuses them after a resume, which is why it is the latest), and you see the turn up to the message's `TurnCompleted`. That includes the `TurnCompleted` of the prompt it was folded into when the host's completion precedes it, as the Claude harness emits them; the contract does not require that order. If that `TurnStarted` is not in the log, only the folded `TurnCompleted` is delivered;
- it returns once that turn's `TurnCompleted` has been handled: nil when it succeeded, a `*client.TurnFailedError` when it failed (as `WaitForReply` reports it). A handler returning `client.StopWatch` makes it nil, even for a failed turn;
- a session that stops running first (stopped, failed, interrupted, or idle with the message never sent) is a `*client.SessionEndedError`; a message still queued on an idle or interrupted session is waited for, since the server resumes the session to send it;
- otherwise it ends as `c.Watch` does.

If the session says the turn completed but its `TurnCompleted` event has not arrived 10 seconds later (a dropped write), the response's `Watch` answers from the stored message instead, as `WaitForReply` would. A prompt id the session does not hold is `ErrPromptNotFound`.

The response remembers the `Client` and project `SendMessage` was called with, so a hand-built `SendMessageResponse` has nothing to watch with: `client.ErrNoClient`. An empty `PromptID` (an older server (IMM-2198), or a hand-built response) is `ErrNoPromptID`; `SendMessage` itself already refuses an answer without one.

## Watch without blocking

`WatchAsync` runs a watch in its own goroutine and returns a `*client.Watcher` at once (IMM-2214). There is one for each blocking form: `c.WatchAsync(ctx, project, sessionID, handlers, opts...)`, `resp.WatchAsync(ctx, handlers)` and, for a structured reply, `resp.WatchReplyAsync(ctx, handlers, reply)`. The Watcher runs the blocking call, so it delivers, logs (`WithLogger`) and ends exactly as that call does, except that it recovers a panic (see below):

```go
w := sent.WatchAsync(ctx, client.Handlers{
	Message: func(e client.Message) error { fmt.Println(e.Text); return nil },
})
select {
case <-w.Done():
	if err := w.Err(); err != nil {
		return err // what sent.Watch would have returned
	}
case <-userCancelled:
	w.Stop()        // returns at once
	err := w.Wait() // waits for the watch to end; err is client.ErrWatchStopped
	_ = err
}
```

- `Done()` is closed once the watch has ended, for any reason, and only once. `Err()` is nil before that, and afterwards it is what the blocking call returned. A handler returning `client.StopWatch` gives nil. `Wait()` blocks until `Done` is closed and returns `Err()`.
- `Stop()` asks the watch to end and returns at once, without waiting, so it is safe to call from anywhere. No event is delivered once the watch sees the Stop, but a handler already running may still be finishing until `Done` is closed. Call `Wait()` to wait for that: after `w.Stop(); err := w.Wait()`, no handler runs, and `err` is `client.ErrWatchStopped`. If the watch had already ended, Stop changes nothing, and calling it twice is safe.
- `client.ErrWatchStopped` wraps `context.Canceled`, so `errors.Is(err, context.Canceled)` holds for both a Stop and a cancelled ctx. Test `errors.Is(err, client.ErrWatchStopped)` to tell them apart: a ctx that ended the watch gives its own error, never `ErrWatchStopped`.
- Handlers run on the Watcher's goroutine, one event at a time. They must not block for long, because nothing is read while one runs. They must also synchronise any state they share with your goroutine.
- To end the watch from a handler, return `client.StopWatch` rather than calling `Stop`; `Err()` is then nil. Calling `Stop` from a handler is still safe: no further handler runs, and the handler's own result decides `Err` (nil gives `ErrWatchStopped`, and an error is that error, except that one wrapping `context.Canceled`, what a call the Stop cut short returns, reads as `ErrWatchStopped`).
- **Never call `Wait` from a handler (or `reply`).** The watch waits for the handler to return and the handler waits for the watch to end, so it deadlocks for good: neither `Stop` nor the ctx ending can recover it, and the watcher goroutine leaks.
- A Watcher that is not stopped runs until the blocking call ends. `c.WatchAsync` on an `idle` session keeps polling until its ctx ends or you call `Stop`, as `c.Watch` does.
- A panic in a handler (or `reply`), or `WatchAsync` on a nil `*Client`, does not crash the process: the Watcher recovers it on its own goroutine, closes `Done`, and `Err()` is a `*client.WatchPanicError` with the panic's `Value` and the `Stack`. Its `Error()` includes the value, and when the value is an error, `errors.Is` and `errors.As` see through to it. The blocking `Watch` does not recover: its panic is yours to recover, on your goroutine.
- The zero `client.Watcher{}` is one that has already ended with a nil `Err`: `Done` is closed, `Stop` does nothing, and `Wait` returns nil. Start a real one with a `WatchAsync` function.

## Stream is deprecated

`Stream(ctx, project, sessionID, afterSeq)` still works: a channel of events in `Seq` order. Its channel closes when ctx ends and also on any API error, with no way to tell which, and it never ends with the session. `Watch` covers what it did and reports why it stopped, so use `Watch`.

## What an event holds

Each kind's struct is in `client/events.go`. The raw `Event` that `Any` and `ListEvents` give has `Kind` and `Event`, the harness message as protobuf JSON with snake_case field names (agent events under `agent_event`, zero values left out). [docs/harness-contract.md](../../docs/harness-contract.md) describes every kind.

| kind | struct | what it means |
|---|---|---|
| `agent_started` | `AgentStarted` | an agent began. An empty `ParentAgentID` means the root agent, the one that answers you |
| `turn_started` | `TurnStarted` | a turn began. `PromptID` names your message (empty for a turn with no prompt, such as a background sub-agent finishing) |
| `message` | `Message` | text from the agent |
| `thought` | `Thought` | reasoning the model showed |
| `tool_started`, `tool_finished` | `ToolStarted`, `ToolFinished` | a tool call |
| `turn_completed` | `TurnCompleted` | the turn ended: `PromptID`, `Success`, `Error`, and for a structured message `StructuredOutput` or `Failure` (see [Structured replies](structured-output.md)). A prompt folded into a running turn gets one with that turn's `TurnID` and no `turn_started` of its own |
| `permission_requested`, `question_asked` | `PermissionRequested`, `QuestionAsked` | the agent is waiting for a person (see [Questions and permissions](questions-and-permissions.md)), closed by `PermissionResolved` and `QuestionAnswered` |
| `prompt_consumed` | `PromptConsumed` | the agent took your message (`PromptID`) in: at the start of its turn, or folded into the turn already running (IMM-2209) |
| `provider_error` | `ProviderError` | the model provider failed; never terminal |
| `state_changed`, `agent_finished` | `StateChanged`, `AgentFinished` | an agent's state, and its end |
| `hook`, `progress`, `usage`, `task_updated`, `compaction`, `workspace_changed` | the same names | observation |
| `hello`, `heartbeat`, `snapshot` | `Hello`, `Heartbeat`, `Snapshot` | the harness itself: its capabilities, liveness, and a full view of its agent tree |
| `repo_clone` | `RepoCloneReport` | a linked repository was `cloning` (started; the final report of the same `Repository` and `Path` replaces it), `cloned` (a `Reason` of `retried after an interrupted clone` when it replaced a partial folder), `updated` or `failed` (with a `Reason`) into the session under `/repos/`; the harness's `repo_clone_report`, stored under the shorter kind |


`Hello` carries the harness's `Capabilities`: what it can report and do, such as `StructuredOutput`, `Unattended`, `FreshTurns`, `Temperature`, `InlineMediaTypes` and `AttachmentFiles`. The server checks the ones a request needs before it sends the message, so you rarely need them, but they say why a session ended `failed` before a message was sent. `PermissionRequested` and the question events are in [Questions and permissions](questions-and-permissions.md).

## Page the events yourself

`ListEvents(ctx, project, sessionID, afterSeq)` is one page of the stored events after `afterSeq` (0 for the first), an `*EventPage`: its `Events`, each a raw `Event`, and `NextAfterSeq`, the `afterSeq` of the next page. It asks for the server's default page size, where `Watch` asks for its maximum of 1000. Use `Watch` unless you need the raw pages: it decodes each event, learns each agent's parent, retries transient failures and says why it ended.

## Run limits and end reasons

A session has no maximum run time while its harness is alive (IMM-2201; the old 2-hour cap is gone). When a liveness rule or a stop ends the harness, the reason is recorded on the session as `Session.Summary.EndReason`. It is empty while the session is in flight, and for any ending not in this table:

| `EndReason` | what happened | the session ends |
|---|---|---|
| `stopped` | a person stopped it (`StopSession`, or the UI), or a single-reply session stopped itself | `stopped` |
| `idle_timeout` | legacy, no longer written (the idle timeout was removed, IMM-2638); stored rows from before carry it | `idle`; the next message resumes it |
| `lost` | the harness stopped responding for 2 minutes | `failed` if a turn was running, `idle` between turns |
| `run_cap` | work for a message ran past its provider's run cap (`run_cap_seconds`, at least 60, off unless the provider sets it). The running turn fails with `FailureInterrupted`; queued messages are unqueued, not dropped silently | `failed` |
| `no_hello` | a new session's harness never said `Hello` within the runtime's start deadline plus a minute (3 minutes by default; the deadline is `runtime_kubernetes_start_deadline`) | `failed` |
| `out_of_memory` | the harness's container was killed for using more than its memory limit (Kubernetes `OOMKilled`, exit 137), at any point; `Summary.Errors` says the agent ran out of memory, and a person with admin rights raises the image's memory limit (IMM-2619) | `failed` if a turn was open or it never said `Hello`, otherwise `idle` |
| `interrupted` | only a single-reply session: the server shut down before its turn completed | `failed`, since nothing can resume it |
| `deadline` | only on sessions stored before the 2-hour cap was dropped | |

**While a stop is in progress** the live view says so (IMM-2263): `GetSession`'s `View.Stopping` is true from the moment a stop of the run in flight is accepted until the run has ended and its final status is written, and the admin `ListActivity` shows the session's `State` as `stopping` (its live sub-agents too, with `Waiting` false: the open prompts can no longer be answered, and `Lost` still wins). It covers a person's stop (`StopSession`, the UI) and the server's own stops of a run: `run_cap`, `lost`, a superseded harness. It does not cover a harness ended between turns: nothing is running then. The stored `Status` stays `running` or `idle` until the end, and `stopping` is never a stored status. `StopSession` answers once the session has ended, or with a 503 "the session is still stopping; try again" when its own wait runs out, so a second stop during it waits the same way.

**A restart or rolling deploy** records no `EndReason` for an ordinary session. What a caller sees:

- the session's status is `interrupted` if a turn was running, else `idle`;
- the running turn fails with `FailureInterrupted`, so `WaitForReply` and the response's `Watch` return a `*TurnFailedError` for its message, and any message folded into it. Send it again to retry it;
- a message still queued is not lost: the server resumes the session on its own to send it, and `WaitForReply` keeps waiting for it through the resume;
- `c.Watch` returns nil once an `interrupted` session's events have all been delivered (an `idle` one keeps it polling); call it again with `AfterSeq` to follow the resume.

A newer launch of the same session supersedes the old harness, which stores no final status of its own.

So read the outcome from the message and the status first: a `*TurnFailedError` with `FailureInterrupted` or `FailureStopped` for a turn that was cut off, a `*SessionEndedError` with the status for a turn that never completed, and `GetSession`'s `Session.Summary.EndReason` for which rule, if any, ended the harness. The live view's `View.Lost` is set while the harness is not responding, before `lost` ends it, and `WithLogger` logs it (see [Logging](logging.md)).
