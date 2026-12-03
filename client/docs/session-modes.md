# Session modes

Four options change how a session or a turn runs: a single reply, no tools and nobody to ask, a turn without the session's history, and a sampling temperature. Single reply and unattended are chosen when the session starts; fresh and temperature are chosen per message.

## Single-reply sessions

For a session per task, ask for one reply and let the session stop itself (IMM-2222):

```go
req, err := client.NewMessage().
	WithMessage("Classify this ticket.").
	SingleReply().
	Build()
if err != nil {
	return err
}
sent, err := c.SendMessage(ctx, project, req)
if err != nil {
	return err
}
m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
// m.Reply is the answer; the session is now stopping, or stopped.
```

Once the first message's turn completes, whether it succeeded or failed, the server stores the turn's `turn_completed` event and the message's reply, then stops the session as `StopSession` does: it ends `stopped`, within seconds, and its harness is freed. Because the turn completed first, `WaitForReply` and `Watch` return the reply (or a `*TurnFailedError` for a failed turn), never a `*SessionEndedError`. If the turn never completes (the harness dies or stops responding, or the server shuts down first), the session ends `failed` and you get a `*SessionEndedError`; retry with a new session. A turn its provider's run cap stops completes failed with `FailureInterrupted`, so you get a `*TurnFailedError`, and the session ends `failed`. A person's stop before the turn completes ends it `stopped`, with the same error. A single-reply session never ends `idle` or `interrupted`, since nothing can resume it.

A single-reply session takes no follow-up: `SendMessage` with its `SessionID` is a 409, while its turn runs and after it has stopped. `Session.SingleReply` and `ActivitySession.SingleReply` say which sessions are single-reply. In the Activity listing these sessions are marked rather than hidden: the default filter (running and idle) already drops them seconds after their reply, because they end stopped.

## Unattended sessions

Set `Unattended` (or call `.Unattended()` on the builder) to start a session that runs no tools and asks nobody anything, for a job with no person watching (IMM-2217):

```go
sent, err := c.SendMessage(ctx, "my-project", client.SendMessageRequest{
	Message:    "Classify this ticket.",
	Unattended: true,
})
// sent.Session.Unattended is true.
```

The agent can only answer from the message, in text or as a structured reply (`OutputSchema` works as usual). It is set when the session starts and holds for the session's life: with a `SessionID` it is `ErrNewSessionOnly`, and the server answers a follow-up that sends it with a 422. A turn whose agent attempts a tool fails with `Failure` `FailureUnattendedTool` (`unattended_tool`). If the harness asks for a permission or a question anyway, that turn fails the same way and the session ends `failed`, because nobody is there to answer. A harness that cannot run unattended ends the session `failed` before the message is sent. See [docs/sessions.md](../../docs/sessions.md), *Unattended sessions*, for the server's side. A structured reply works unattended: the SDK still offers its own `StructuredOutput` reply tool under `tools: []`, measured against the real CLI (IMM-2224). A session that is both single-reply and unattended ends `failed`, not `stopped`, when its turn failed for a tool attempt or an ask, or its harness asked after the reply.

## Temperature

Set a sampling temperature for one message's turn with `WithTemperature` (or `SendMessageRequest.Temperature`), on a provider whose models take one (IMM-2219):

```go
req, err := client.NewMessage().
	WithMessage("Score this CV against the posting.").
	WithTemperature(0).
	Build()
```

The turn's main model calls, the root agent's and its sub-agents', are made with it; other calls the harness makes on its own (a session title, for one) are not promised it. It applies to that message only: a follow-up without one runs at the provider's default again, and it works the same for a new session and an existing one (it is not `ErrNewSessionOnly`), with `SingleReply`, `Unattended` and `OutputSchema`. Leave it out (nil) for the provider's default, as before. It is a sampling hint only: the session keeps its provider and model. `SessionMessage.Temperature` says what a message was sent with.

`Build` and `SendMessage` refuse a value that is not a number from `MinTemperature` (0) to `MaxTemperature` (2) with `ErrTemperatureRange`, before anything is sent. That is the widest range any provider takes; the client cannot narrow it further, because a listed `Provider` does not say its kind. The server then holds it to the session's provider, 0 to 2 on Ollama and OpenAI-compatible ones, and answers 422 with an `APIError.Errors` entry at `body.temperature` outside that range, or when the session's harness cannot set a temperature (only `claude-agent-sdk` can).

**Claude models take no temperature.** On an Anthropic provider (`anthropic_api_key`) the server refuses any temperature with that 422, whatever the value: the Claude models it serves do not take one, and the Claude harness's CLI would drop it rather than send it. For repeatable answers from Claude, use `WithOutputSchema` instead: a structured reply fixes the shape, and it is checked. 

A harness too old to honour a temperature ends the session `failed` before the message is sent, rather than run the turn at the default.

On the Claude harness a message whose temperature differs from the turn before it restarts the harness's SDK query, resumed on the same session, so its history is kept; that costs one more CLI start before the turn, and another when the temperature changes back (not measured; a CLI start is seconds, not milliseconds). Keep one temperature for a run of messages to avoid it. A message whose temperature differs from the running turn's is never folded into it, but waits for it to finish. See [docs/sessions.md](../../docs/sessions.md), *Temperature*.

## Fresh turns

To run a task in a session without its history, mark the message fresh (IMM-2221):

```go
req, err := client.NewMessage().
	ForSession(sent.SessionID).
	WithMessage("Classify this ticket: ...").
	Fresh().
	Build()
if err != nil {
	return err
}
next, err := c.SendMessage(ctx, project, req)
// next.Message.Fresh is true.
```

The turn sees only this message and the session's own setup (system prompt, tools, model, unattended or not), none of the earlier turns, and the session stays warm, so many independent tasks can share one session without a launch each. `Fresh` is never implied: leave it out (or false) and the message continues the session. It is a side turn: the next message that is not fresh continues the session as it stood before, without the fresh message or its reply, and every fresh message is fresh on its own. A fresh message is never folded into a running turn; it waits for the turn before it, and the first message that is not fresh after it waits for the fresh turn in turn. It works with `OutputSchema` and in an unattended session.

`Fresh` needs a `SessionID`: without one it is `client.ErrFreshNeedsSession` and nothing is sent (a new session has no history to leave out). `SessionMessage.Fresh` says which messages were fresh. A server that predates fresh turns refuses the field with a 422 rather than running the turn with the history, and if an answer ever does not mark a fresh message fresh, `SendMessage` returns the response with an error wrapping `client.ErrFreshNotHonoured`. A session whose harness cannot run fresh turns ends `failed` before the message is sent, and the send is a 502 `*APIError`. A new session's message with `fresh` set (which the client refuses first) is a 422. See [docs/sessions.md](../../docs/sessions.md), *Fresh turns*, for the server's side and the cost.

