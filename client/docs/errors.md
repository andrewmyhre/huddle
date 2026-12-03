# Errors

Every error the client returns is one of these, or wraps one, so test them with `errors.Is` and `errors.As`. Nothing in this table is sent to the server: the client errors are returned before any request, unless the row says otherwise.

## Client errors

| error | from | means |
|---|---|---|
| `ErrMissingID` (wrapped) | `ListProjectProviders`, `SendMessage`, `SendStructured`, `ListSessions`, `GetSession`, `GetSessionSince`, `ListEvents`, `StopSession`, `DeleteSession`, `DeleteSessions`, `CountSessions`, `WaitForReply`, `Watch`, `WatchAsync`, `WatchReply`, `WatchReplyAsync` | a project, session or prompt id that is empty or only whitespace. The error names the method and the id, as in `client: StopSession: session id is empty`. An empty `SessionID` on `SendMessage` still starts a session, and an empty prompt id is still `ErrNoPromptID` itself; a blank one wraps both. `Stream` sends nothing and closes its channel |
| `ErrEmptyMessage` | `Build` | the message is blank; set it with `WithMessage` |
| `ErrEmptySessionID` | `Build` | `ForSession` was given an empty or blank id; leave `ForSession` out to start a session |
| `ErrOutputConflict` | `Build` | more than one output method was called |
| `ErrNewSessionOnly` | `Build`, `SendMessage` | a `SessionID` with a new-session-only field: `Provider`, `Harness`, `Title`, `SingleReply`, `Unattended` or `HarnessImage` |
| `ErrFreshNeedsSession` | `Build`, `SendMessage` | `Fresh` without a `SessionID` |
| `ErrTemperatureRange` | `Build`, `SendMessage` | a temperature that is not a number from `MinTemperature` (0) to `MaxTemperature` (2) |
| `ErrInvalidIdempotencyKey` (wrapped) | `Build`, `SendMessage`, `CheckIdempotencyKey` | a key that is empty, longer than `MaxIdempotencyKeyLength` (255) bytes, or holds a byte outside printable ASCII or a space |
| an output schema error | `Build`, `SendMessage`, `SendStructured`, `SchemaFor` | schema text that is not a JSON object, a nil map or type passed to an output method, or a Go type `SchemaFor` refuses (see [Structured replies](structured-output.md)) |
| `ErrSchemaConflict` | `SendStructured` | the request already asks for a schema other than `T`'s |
| `ErrNoPromptID` (wrapped) | `SendMessage`, `SendStructured` | the server answered without a prompt id (an older server, IMM-2198). The message was accepted: the response comes back with the error |
| `ErrFreshNotHonoured` (wrapped) | `SendMessage` | the server's answer did not mark a fresh message fresh. The message was accepted: the response comes back with the error |
| `ErrNoPromptID` | `WaitForReply`, `Watch` on a response, `WatchReply` | an empty prompt id |
| `ErrPromptNotFound` (wrapped) | `WaitForReply`, `Watch` on a response | the session has no message with that prompt id (for `WaitForReply`, also the server's 422 at `query.since`, IMM-2456) |
| `ErrNoClient` | `Watch` and `WatchAsync` on a response, `StructuredResponse.WaitForReply`, `WatchReply` | the response was not returned by `SendMessage` or `SendStructured` |
| `*TurnFailedError` | `WaitForReply`, `Watch` on a response, `DecodeStructured`, `DecodeTurnStructured` | the turn completed and failed. `Reason` is the server's, and `Failure` one of the `Failure` constants below, or empty |
| `*SessionEndedError` | `WaitForReply`, `Watch` on a response | the session stopped running before the turn completed, so it never will. `Status` is `stopped`, `failed`, `interrupted` or `idle` |
| `ErrTurnNotCompleted` | `DecodeStructured` | the message's turn has not completed (or never will) |
| `ErrNotStructured` | `DecodeStructured`, `DecodeTurnStructured` | the message asked for no structured reply |
| `*StructuredDecodeError` | `DecodeStructured`, `DecodeTurnStructured`, `StructuredResponse.WaitForReply`, `WatchReply` | the value does not decode into `T`; `Raw` is the JSON as sent, and it unwraps to the decode error |
| `*DecodeError` | `Watch` | an event of a kind with a handler could not be decoded. `Watch` again with `AfterSeq(e.Seq)` to skip it |
| `StopWatch` | your handler | return it to end `Watch` with a nil error. `Watch` never returns it |
| `ErrWatchStopped` | `Watcher.Err`, `Watcher.Wait` | `Stop` ended the watch. It wraps `context.Canceled` |
| `*WatchPanicError` | `Watcher.Err`, `Watcher.Wait` | a handler (or `reply`) panicked, or the watch started on a nil `*Client`. `Value` is the panic's value and `Stack` the stack; it unwraps to `Value` when that is an error |
| ctx's error | every call | the context ended. `WaitForReply` and `Watch` retry a transient poll failure for up to 30 seconds and then return the last error |

The `Failure` constants, on `TurnFailedError.Failure`, `SessionMessage.Failure` and `TurnCompleted.Failure`:

| constant | value | the turn failed because |
|---|---|---|
| `FailureStructuredOutputRetries` | `structured_output_retries` | the model could not produce a reply matching the output schema within the SDK's retries |
| `FailureStructuredOutputInvalid` | `structured_output_invalid` | the harness gave no structured reply, or one that is unreadable, too large, holds a NUL or does not match the schema's patterns. Sending the message again is the retry |
| `FailureUnattendedTool` | `unattended_tool` | an unattended session's agent attempted a tool, or its harness asked a person for a decision or an answer |
| `FailureStopped` | `stopped` | a person stopped the session before the turn finished |
| `FailureTurnInterrupted` | `turn_interrupted` | the turn was cut short on request (IMM-2026) while the harness kept running; the session goes on and the message is not run again |
| `FailureCancelled` | `cancelled` | a person cancelled the turn (cancel turn, IMM-2452) while the harness kept running; `TurnCompleted.Cancellation` says who and when. The session goes on and the message is not run again |
| `FailureInterrupted` | `interrupted` | the server stopped the harness mid-turn: a restart or rolling deploy, or the provider's run cap. Send the message again to retry it. A harness that stops responding sends no completion, so its turn ends as a `*SessionEndedError` instead |

## API errors

An error answer from the server is an `*APIError`: `Status`, `Detail` and the field errors in `Errors`, each an `ErrorDetail` with a `Location` such as `body.output_schema` and a `Message`. `errors.Is(err, client.ErrIdempotencyKeyLost)` matches the one 410 below.

The status codes the server answers a caller of this client, and what to do:

| status | when | what to do |
|---|---|---|
| 400 | a project named by slug when the caller can reach several organizations, or none, and names none (`WithOrganization`) | name the organization, or use the project's id |
| 401 | no credential, or one the server does not accept | check `WithToken` or the session cookie |
| 403 | the caller may not do this: a token outside its own project or organization (an install token anywhere but the operator reads), `ListActivity` with a project or install token, a project in another organization than `WithOrganization` names | use a credential that may |
| 404 | an unknown session, or a project hidden from a caller with global permission | check the id |
| 409 | a message to a `stopped` or `failed` session, or to one whose resume cannot work (its provider deleted); any follow-up to a single-reply session; `StopSession` on a session not in flight on the server that answers (ended, idle, or in flight on another server); a message to a session in flight on another server, or whose earlier harness is still running (`try again shortly`); a racing idempotent repeat (`try again shortly`); a session keeping more than 64 MiB of attachments for its queued messages | read the detail: send to a new session, or retry later |
| 410 | a new session's idempotency key whose first send was lost: `errors.Is(err, client.ErrIdempotencyKeyLost)` | decide whether to send again, with a new key |
| 422 | a request the server refuses: a missing model or project default, a model or provider the project may not use, a schema over its limits (`body.output_schema`), a temperature the provider or harness does not take (`body.temperature`), a message holding a NUL (`body.message`), a key reused with another request (`body.idempotency_key`), `unattended` or `fresh` where they do not apply, an attachment over its caps or from an origin not allowed, or one whose host answered 4xx | fix the request; `APIError.Errors` says where |
| 502 | an attachment's host could not be reached, timed out or answered 5xx (transient: retry); a message the session's harness cannot run, so the session fails before it is sent: a fresh message to a harness without fresh turns, a temperature to one that cannot set it, an attachment it can neither take inline nor write as a file | retry, or start a new session |
| 503 | a provider whose models cannot be listed right now; a send cut off after the server accepted it (still accepted: retry with the same idempotency key) | retry |

`WaitForReply` and `Watch` retry a network error or a 502, 503 or 504 on their polls, waiting 0.5s and doubling up to 5s, until the failures have lasted 30 seconds in a row. Any other error answer ends them at once. [docs/sessions.md](../../docs/sessions.md) lists every endpoint's answers.
