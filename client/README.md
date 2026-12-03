# huddle-go client

A Go client for the project session API (the `/sessions` endpoints, served by `server/sessions.go`). It sends messages to an agent session, new or existing, and gets the agent's reply back: waited for, watched event by event, or decoded into a Go type. It uses only the standard library, so you can vendor it into another project. The optional `client/zaplog` subpackage, which adapts a zap logger, is the one part that needs zap.

```go
import "github.com/andrewmyhre/huddle/client"
```

The repo is private. Before `go get`, set `GOPRIVATE=github.com/andrewmyhre/*` and give git your GitHub credentials (SSH or a token).

## Example

Connect with a project token, start a session with a message, and wait for the agent's reply:

```go
ctx := context.Background()
c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
	client.WithToken(os.Getenv("HUDDLE_TOKEN")))

req, err := client.NewMessage().
	WithMessage("List the top risks in the plan.").
	Build() // no ForSession: a new session, on the project's default provider
if err != nil {
	return err
}
sent, err := c.SendMessage(ctx, "my-project", req) // answers at once
if err != nil {
	return err
}
m, err := c.WaitForReply(ctx, "my-project", sent.SessionID, sent.PromptID)
if err != nil {
	return err // *TurnFailedError, *SessionEndedError, ctx's or an API error
}
fmt.Println(m.Reply) // the root agent's last text in the turn
```

Three calls cover most programs:

- `SendMessage` sends a message, to a new session or an existing one, and answers at once with the session id and the message's prompt id.
- `WaitForReply` waits for the message's turn to complete and answers the stored message: the agent's answer as `Reply` and, for a structured message, its value. The message's `Message` is your own prompt text, not the answer.
- `Watch` (on the response, or `c.Watch` for a whole session) delivers the session's events to typed handlers, one per event kind, and returns with an error you can act on.

For a reply typed as a Go value, `SendStructured[T]` sends the message and its response's `WaitForReply` decodes the value. `client/example_test.go` holds the runnable examples, which `go vet ./client` compiles.

## Documentation

- [Getting started](docs/getting-started.md): install, `New` and its options, project tokens, organizations, projects and providers, a first message, and which calls block.
- [Sending messages](docs/sending-messages.md): `SendMessage`, the `MessageBuilder` and `Build`'s checks, starting a session and sending to one, queued and folded messages, reading, listing and stopping sessions.
- [Structured replies](docs/structured-output.md): `SendStructured[T]`, `SchemaFor`, what `OutputSchema` takes, and the schemas the server refuses.
- [Waiting and watching](docs/waiting-and-watching.md): `WaitForReply`, `Watch` and its `Handlers`, the response's `Watch`, `WatchAsync` and the `Watcher`, the event kinds, `ListEvents`, and when a watch ends.
- [Session modes](docs/session-modes.md): single-reply, unattended and fresh turns, and temperature.
- [Attachments](docs/attachments.md): files on a message, by URL, and the server's caps.
- [Idempotency keys](docs/idempotency.md): sending at most once with `WithIdempotencyKey`.
- [Questions and permissions](docs/questions-and-permissions.md): what the agent asks a person, the events that carry it, and how to answer.
- [Errors](docs/errors.md): every error the client returns, and the status codes the server answers.
- [Logging](docs/logging.md): `WithLogger` with slog, `client/zaplog` for zap, the levels, and what is never logged.
- [Breaking changes](docs/breaking-changes.md): the IMM-2662, IMM-2204 and IMM-2198 migrations.

The server's side of every call is in [docs/sessions.md](../docs/sessions.md).
