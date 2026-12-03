# Idempotency keys

A pipeline that may run one step twice (at-least-once delivery, a retry after a crash between the send and recording its answer) names the send with a key, and the second send answers the first instead of starting a second session or turn (IMM-2218):

```go
req, err := client.NewMessage().
	WithMessage("Summarise the posting.").
	WithIdempotencyKey("task-" + taskID + ":step-summarise").
	Build()
sent, err := c.SendMessage(ctx, "my-project", req)
// Run again with the same key and request: the same sent.SessionID and
// sent.PromptID, sent.Replayed true, and nothing new is sent or billed.
m, err := c.WaitForReply(ctx, "my-project", sent.SessionID, sent.PromptID)
```

- **The key** is 1 to `MaxIdempotencyKeyLength` (255) printable ASCII characters with no space (`CheckIdempotencyKey`; `ErrInvalidIdempotencyKey` otherwise, before anything is sent). Build it from your own ids, so a redelivery computes the same key. It is unique per caller in the project for a new session (another caller's session is never the answer) and in the session for a follow-up (`ForSession`), and the server keeps it for 7 days; after that the same key is a new send.
- **A repeat** with the same key and the same request answers the first send: the same `SessionID` and `PromptID`, `Replayed` true, and the `Message` (and `Session`, for a new session) **as they are now**, not as first accepted. So a repeat after the turn completed has `Queued` false and the reply already on `Message.Reply`, and `WaitForReply` returns at once. A repeat answers even once the session has ended, stopped or failed, and the repeat of a single-reply session's first message answers it with its reply rather than the single-reply 409.
- **The same request** is the same sender and the same fields: for a new session the message, provider and model as given (a nil `Provider` and naming the default are different), harness, title, `SingleReply`, `Unattended`, `HarnessImage` (IMM-2483), `OutputSchema` and `Temperature`; for a follow-up the message, `OutputSchema`, `Temperature` and `Fresh`. A schema's key order and spacing do not matter. The same key with a different request is a 422 `*APIError` at `body.idempotency_key`: use a new key for a new request.
- **Attachments** count by their URL without its query string or fragment, their `MediaType` and their `Name`, in order. So a retry that re-signs its presigned URLs replays, and nothing is fetched again; one that changes, adds, drops or reorders an attachment is a different request (422).
- **Racing repeats.** Of two sends racing with one key exactly one is sent, and the other gets its answer. A repeat that reaches another server while the first send is still being stored waits for it, for a new session up to 10 seconds, and then gets a 409 `try again shortly`; a follow-up's repeat gets that 409 at once. Retry it. A send whose request was cut off after the server accepted it (a 503 from a cancelled context) is still accepted, so retry it with the same key.
- **A lost first send.** A new session's key is stored with the session itself, so a create is never sent twice. If its server stopped before storing the session's first message, a repeat is a 410 that `errors.Is(err, client.ErrIdempotencyKeyLost)` matches, for the 7 days the key is kept: whether the message was sent is unknown, so it is never sent again. Do not retry it with that key; decide whether to send again with a new key. It is distinct from the transient 409 above, which a retry gets past.
- **One gap.** Any failed store of an accepted follow-up (a server that dies within a quarter second of accepting it, or a write the database refuses) loses the stored record of it and its key, and a retry once its run has ended sends it again. The usual case is a rollout: the new server's startup sweep fences the old server's next keyed accept.

Any message holding a NUL character, keyed or not, is refused with a 422 at `body.message` before it is accepted, since it could never be stored.

See [docs/sessions.md](../../docs/sessions.md), *Idempotency keys*, for the exact digest, what happens when the first send was lost to a server restart, and retention.

