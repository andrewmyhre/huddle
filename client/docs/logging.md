# Logging

Give the client a logger and it logs the harness events it reads, with no handler code (IMM-2206). `client.WithLogger` takes a standard library `*slog.Logger`:

```go
c := client.New(base, hc, client.WithToken(token),
	client.WithLogger(slog.New(slog.NewJSONHandler(os.Stderr, nil))))
```

For zap, import `github.com/andrewmyhre/huddle/client/zaplog`. That subpackage is the only part of the client that depends on zap, so a program that does not import it keeps the client standard library only:

```go
c := client.New(base, hc, client.WithToken(token), zaplog.WithLogger(logger)) // a *zap.Logger you have

opt, err := zaplog.WithDefaultLogger(true) // zap's development config; false is production, both unsampled
if err != nil {
	return err
}
c = client.New(base, hc, client.WithToken(token), opt)
```

`zaplog.WithLogger` maps slog's Debug, Info, Warn and Error to zap's levels, and `zaplog.NewHandler(l)` is the `slog.Handler` behind it, for building a `*slog.Logger` of your own. The development config logs Debug and above to the console, the production one Info and above as JSON; sampling is off in both, because every event is logged under the same message and sampling keyed on it would drop all but a few.

Without a logger, or with a nil one, nothing is logged, which is the default.

## What is logged

- **Every event `Watch` delivers**, once, whether or not you set a handler for its kind. That covers `SendMessageResponse.Watch`, `WatchReply` and the `WatchAsync` forms too. Each is logged as `huddle event`, with `session_id`, `seq`, `kind`, `agent_id`, and `prompt_id` and `turn_id` where the event has them, plus the kind's own fields: a tool's name, status and whether it `failed`, a state, an error or failure, a provider error's kind and status code, a permission request's tool and request id. An event whose payload cannot be read is logged with `unreadable` true. A tool's error text is its output (stderr, say), so it can hold the tool's input or a secret. It is never on the Info record: it is logged only as a separate Debug record, `huddle tool error`. An event `Watch` reads but does not deliver (at or before `AfterSeq`, or before a response's turn) is not logged, so resuming with `AfterSeq` logs nothing twice.
- **`WaitForReply`'s turn.** With a logger, `WaitForReply` follows the message's turn as `SendMessageResponse.Watch` does and logs its events, then polls `GetSessionSince` for the answer as it always does. So it answers the same with a logger as without one, and through an outage it gives up at the same time: the two phases share one retry deadline. The cost is reading the events, and the event log is read from seq 0, because the turn has to be found first. On a long session that is every page of its history, 1000 events a request, before the turn's own events; after that the turn is followed on the event stream (or polled where the stream is unavailable). If the turn's completion event is never stored, it also takes up to 10 seconds longer. Without a logger it reads no events.
- **A lost harness** (`huddle harness lost`, with `session_id` and `status`, when the session's live view reports `lost`), once each time it becomes lost, while `Watch` or `WaitForReply` polls the session.
- **A failed request** (`huddle request failed`, with `method`, `path`, `status` and the error). A poll by `Watch` or `WaitForReply` that fails transiently (a network error, a 502, 503 or 504) is retried, and each retry is logged at Debug (`huddle request failed, retrying`). If the retries run out, one Error record says so: `huddle request failed, retries spent`, with how long the failures lasted (`failing_for`). A request that ended because its `ctx` ended is not logged. A network error names the request's path, never its URL with the query.

## Levels

| level | events |
|---|---|
| Debug | heartbeat, snapshot, hook, progress, usage, thought, state_changed, prompt_consumed, any kind the client does not know, a tool's error text, a poll's retried failure |
| Info | hello, repo_clone, agent_started, agent_finished, tool_started, tool_finished, turn_started, turn_completed, message, compaction, workspace_changed, task_updated, permission_resolved, question_answered |
| Warn | provider_error, permission_requested, question_asked |
| Error | a turn_completed that failed, an agent_finished that FAILED, a lost harness, a failed request (a poll's once its retries are spent) |

## What is never logged

A message's text is logged, cut to 500 characters with `...` after the cut. Errors are cut the same way. Nothing else the agent wrote is logged: no thought text, no tool input, no permission input, no question text, and a tool's error text only at Debug. No credential is logged either: not the token, not a `WithHeader` value, not a request body.
