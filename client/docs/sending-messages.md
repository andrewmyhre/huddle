# Sending messages

`SendMessage` sends a message, to a new session or an existing one, and answers at once with the message as stored: a `*SendMessageResponse` with the `SessionID`, the message's `PromptID`, `Queued`, the stored `Message`, the new `Session` (nil for a message to an existing session) and `Replayed` (see [Idempotency keys](idempotency.md)). It never waits for the agent; [Waiting and watching](waiting-and-watching.md) covers that.

## Build the request

`NewMessage` starts a `*MessageBuilder`, and `Build` checks the request before anything is sent, so `SendMessage` never sends a request the client could have refused. Every method returns the builder, so the calls chain. A builder is not safe for concurrent use.

```go
req, err := client.NewMessage().
	WithMessage("List the top risks in the plan.").
	WithOutputType(Risks{}). // a structured reply shaped like Risks
	WithTitle("Plan risks"). // no ForSession: a new session
	Build()
if err != nil {
	return err
}
sent, err := c.SendMessage(ctx, project, req)
if err != nil {
	return err
}
m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
if err != nil {
	return err // *TurnFailedError, *SessionEndedError, or ctx's error
}
risks, err := client.DecodeStructured[Risks](m)

// A follow-up in the same session:
req, err = client.NewMessage().ForSession(sent.SessionID).WithMessage("Which first?").Build()
```

This is `ExampleNewMessage` in `client/example_test.go`, which `go vet ./client` compiles.

| builder method | sets |
|---|---|
| `WithMessage(text)` | the message (required: a blank one is `ErrEmptyMessage` at `Build`) |
| `ForSession(id)` | send to an existing session; without it, a new session starts. An empty id is `ErrEmptySessionID` at `Build`, not a new session |
| `SingleReply()` | a new session that stops itself once this message's turn completes (see [Session modes](session-modes.md#single-reply-sessions)). With `ForSession` it is `ErrNewSessionOnly` at `Build` |
| `WithProvider(p)`, `WithHarness(h)`, `WithTitle(t)`, `Unattended()` | a new session's choices. `p` is a `*Provider`: `&client.Provider{ID: "Claude", Model: m}`, or a listed provider with `.WithModel(m)` (see [Start a session](#start-a-session)). `Unattended()` runs the session with no tools and nobody to ask (see [Session modes](session-modes.md#unattended-sessions)). With `ForSession` they are `ErrNewSessionOnly` at `Build` |
| `Fresh()` | run this message's turn without the session's earlier turns (see [Session modes](session-modes.md#fresh-turns)). Without `ForSession` it is `ErrFreshNeedsSession` at `Build` |
| `WithTemperature(t)` | the sampling temperature for this message's turn (see [Session modes](session-modes.md#temperature)). Outside `MinTemperature` to `MaxTemperature` it is `ErrTemperatureRange` at `Build` |
| `WithAttachment(url, mediaType, name)`, `WithImage(url)` | a file for the message, by URL; call once per file (see [Attachments](attachments.md)) |
| `WithOutputType(v)` | a structured reply shaped like `v`'s Go type (`SchemaFor`). Always the type, a `map[string]any` included |
| `WithOutputSchema(text)` | a structured reply matching JSON Schema text |
| `WithOutputJSONSchema(raw)` | the same, from a `json.RawMessage` |
| `WithOutputSchemaMap(m)` | the same, from a `map[string]any` (one decoded at run time, say) |
| `WithIdempotencyKey(k)` | sending the request again answers the first send instead of sending twice (see [Idempotency keys](idempotency.md)). New session or `ForSession` alike. A key `CheckIdempotencyKey` refuses is an error wrapping `ErrInvalidIdempotencyKey` at `Build` |

Call at most one output method (more is `ErrOutputConflict`); none is an unstructured message. Empty or `null` text, a nil map or a nil type passed to one is an error, since it asked for a structure.

`Build`'s errors, then, are: the first output method's error (a schema `SchemaFor` refuses, or text that is not a JSON object), `ErrOutputConflict`, `ErrEmptyMessage`, `ErrEmptySessionID`, `ErrNewSessionOnly`, `ErrFreshNeedsSession`, `ErrTemperatureRange` and an error wrapping `ErrInvalidIdempotencyKey`. The server still checks what only it can: a schema that does not compile, a model the project may not use, a temperature the provider does not take.

You can also fill a `SendMessageRequest` by hand and pass it to `SendMessage`, which makes the same checks but for an empty message: `ErrNewSessionOnly`, `ErrFreshNeedsSession`, the idempotency key (when one is set), the output schema (its rules are in [Structured replies](structured-output.md#what-outputschema-takes)) and `ErrTemperatureRange`, all before anything is sent.

## Start a session

```go
sent, err := c.SendMessage(ctx, "my-project", client.SendMessageRequest{
	// The provider's name or its id, and a model it allows.
	Provider: &client.Provider{ID: "Claude", Model: model},
	Message:  "Summarise yesterday's standup notes.",
	Title:    "Standup summary", // optional
})
if err != nil {
	return err
}
// sent.SessionID is the session; sent.PromptID ("conv-<id>-1") names the
// turn that answers its first message.
```

An answer with no prompt id (an older server, IMM-2198) is an error wrapping `client.ErrNoPromptID`. The message was still accepted, so `SendMessage` returns the response with that error, and its `SessionID` names the session to stop or read. A plain `if err != nil { return err }` drops it; keep it like this:

```go
if errors.Is(err, client.ErrNoPromptID) {
	_, _ = c.StopSession(ctx, "my-project", sent.SessionID) // or read it
}
```

With `NewMessage` that is `.WithProvider(&client.Provider{ID: "Claude", Model: model}).WithMessage(...).WithTitle(...)`. The project is its slug (`"my-project"`) or its id. `Provider.ID` takes the provider's name or its id; with `ID` empty, `Name` is sent instead, so a `Provider` with only its `Name` names that provider rather than falling back to the default. `Model` must be one the provider and the project allow. A provider from `ListProjectProviders` can be passed with a model: `choices.Providers[i].WithModel(model)` is a copy with `Model` set, and its `Models` are ignored on a request. `Harness` is optional and defaults to `claude-agent-sdk`, the only harness today.

A project can have a default provider and model, set in its settings. Leave `Provider` nil to use it, or set only its `Model` (`&client.Provider{Model: m}`, or `(*client.Provider)(nil).WithModel(m)`) for that model on the default provider:

```go
sent, err := c.SendMessage(ctx, "my-project", client.SendMessageRequest{
	Message: "Summarise yesterday's standup notes.",
})
```

With no default the answer is a 422 saying to pass both or set one, and a default the project may no longer use (its provider deleted, or a model no longer allowed) is refused saying so, rather than starting. A provider without a `Model` is a 422 too, and a provider whose models cannot be listed right now (an empty `Models` in `ListProjectProviders`) is a 503.

A `Provider` that sets none of `ID`, `Name` and `Model` is the same as no provider, so it is accepted with a `SessionID` too.

## Send to a session

```go
next, err := c.SendMessage(ctx, project, client.SendMessageRequest{
	SessionID: sent.SessionID,
	Message:   "Now list the open actions.",
})
if err != nil {
	return err
}
// next.PromptID identifies the turn that will answer it.
// next.Queued is true until the agent takes it in.
// next.Message.ConsumedAt is when it did, once it has.
```

`Provider`, `Harness`, `Title`, `SingleReply` and `Unattended` are for a new session only: with a `SessionID` they are `client.ErrNewSessionOnly`, and nothing is sent.

You can send while a turn is still running. The message is accepted and sent to the agent at once, as the Claude CLI takes a message typed while it works: the agent folds it into the running turn between tool rounds, or runs it as the next turn if it came after the last tool round. A folded message completes with the turn it joined: same `TurnID`, same `Reply` and `StructuredOutput`, one answer for every message the turn took in.

Some messages are never folded. Each waits until every message before it has finished and runs as a turn of its own, and the messages behind it wait with it (IMM-2209):

- a message with attachments ([Attachments](attachments.md));
- a fresh message, and the first message that is not fresh after one ([Fresh turns](session-modes.md#fresh-turns));
- a message whose `OutputSchema` differs from the running turn's;
- a message whose `Temperature` differs from the running turn's ([Temperature](session-modes.md#temperature)).

`Queued` is true until the agent takes the message in: while it waits for a free slot under its provider's concurrency limit, (a new session's first message) for the harness to start, or for the agent to pick it up mid-turn or after the turn in flight. A queued message never expires: if the session stops between turns before the agent takes it in, the server resumes the session to send it. Only a stop by a person, a failure, or a session that can no longer be resumed (its provider deleted, its model no longer allowed, its project gone) leaves it unsent, and then `Queued` is false. A message to an `idle` or `interrupted` session resumes it. A `stopped` or `failed` session answers 409, and so does a single-reply session, whatever its status.

## Read, list and stop sessions

- `GetSessionSince(ctx, project, sessionID, promptID)` is `GetSession` with only the messages from that prompt id on (IMM-2456): a 422 `*APIError` at `query.since` when no message of the session has it, and every message from a server older than the parameter.
- `GetSession(ctx, project, sessionID)` is the session (`SessionDetail.Session`), its `Messages` and, while it is in flight, its live agent tree (`View`). Each message gets a `CompletedAt` and a `Success` when its turn ends, a `Reply` when it succeeded with text, an `Error` and a `Failure` when it failed, and a `StructuredOutput` when it asked for one. `Session.Summary` counts what the session did; its `EndReason` says what ended the harness (see [Run limits and end reasons](waiting-and-watching.md#run-limits-and-end-reasons)), and `FinalAnswer` is the last answer of a run once the run has ended, not a per-message reply.
- `ListSessions(ctx, project, limit, offset)` is a page of the project's sessions, newest first. A limit or offset of zero lets the server's default stand.
- `StopSession(ctx, project, sessionID)` stops the harness and returns the session with its final status. It answers 409 for a session that is not in flight on the server that answers: one already ended or `idle`, or one in flight on another server. A message sent afterwards gets 409.

```go
detail, err := c.StopSession(ctx, project, sent.SessionID)
```

- `DeleteSession(ctx, project, sessionID)` deletes the session for good, with its messages, events and attachment records (files staged in the project stay), stopping it first when it is in flight on the server that answers. It needs `AgentConversations: Delete` (a Project Manager), which no project token holds. It answers 404 for an unknown session and 409 while the session is in flight on another server or a harness of it is still up with no run on the answering server; try again shortly. A `Watch` on a deleted session ends with the 404 of its next status read.
- `CountSessions(ctx, project, statuses...)` deletes nothing: it returns how many of the project's sessions are in those statuses (`Matched`, and `HasMore` past 100), for a confirmation.
- `DeleteSessions(ctx, project, limit, statuses...)` deletes the oldest `limit` (1 to 100, required) of the project's sessions in those statuses, and returns how many `Matched`, how many it `Deleted`, how many it `Skipped` (in flight on another server, a harness still up, busy or starting, or still stopping when the call's 30-second budget ran out), the `StoppedIDs` it stopped but could not delete (now stopped, so delete each with `DeleteSession`) and whether it `HasMore`. The limit is required so a delete names the number it was confirmed for; take it from `CountSessions`.

```go
n, err := c.CountSessions(ctx, project, "queued")
// ... confirm min(n.Matched, 100) ...
res, err := c.DeleteSessions(ctx, project, min(n.Matched, 100), "queued")
```

## List the sessions of the projects you read

```go
sessions, err := c.ListActivity(ctx, client.ActivityFilter{
	Statuses: []string{"failed"},
	Model:    "claude-sonnet-5-5",
})
```

`ListActivity` is `GET /api/v1/activity`, the Activity listing: the sessions of the projects where the caller holds `AgentConversations: Read`, newest first, each an `ActivitySession` with its organization and project, whether its root agent is waiting for a person (`Waiting`), whether anything in it is (`Attention`) or it is lost (`Lost`), what it waits for or why it failed (`Detail`), its time in that state (`StateSince`) and its sub-agents. The zero `ActivityFilter` lists the live sessions (running and idle), the first page of 50; `Limit` takes 1 to 200. Any signed-in user may call it and gets only what its bindings read (an empty list when none), so a project token always gets 403; the global Admin reads nothing here unless it is bound in an organization (IMM-2254). See [docs/activity.md](../../docs/activity.md).
