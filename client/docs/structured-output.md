# Structured replies

A message can carry an output schema, a JSON Schema the turn's reply must match (IMM-2191). The harness then has the agent answer with a JSON value of that shape, and the value arrives as the message's `StructuredOutput`. A message without one (`OutputSchema` nil, or no output method on the builder) is unstructured.

## With a Go type: SendStructured

When the shape is a Go type, send with `SendStructured[T]` and read the reply as a `T` (IMM-2215). Go methods cannot take type parameters, so the send is a package function, and the response it returns, a `*StructuredResponse[T]`, carries `T`:

```go
req, err := client.NewMessage().WithMessage("List the top risks in the plan.").Build() // or ForSession(id) for a follow-up
if err != nil {
	return err
}
sent, err := client.SendStructured[Risks](ctx, c, project, req)
if err != nil {
	return err
}
risks, m, err := sent.WaitForReply(ctx) // risks is a Risks; m is the stored *SessionMessage
```

This is `ExampleSendStructured` in `client/example_test.go`.

- `SendStructured[T]` sets the request's output schema to `SchemaFor[T]`'s. A request that already asks for a different schema is `ErrSchemaConflict`, and a `T` that `SchemaFor` refuses is its error, both before anything is sent. A request built with `WithOutputType(T{})` asks for the same schema and is accepted. Its other errors are `SendMessage`'s, and like `SendMessage` it returns the response with an `ErrNoPromptID` error, so `SessionID` is kept. It works for a new session and, with `ForSession` or `SessionID`, an existing one.
- `sent.WaitForReply(ctx)` is `WaitForReply` then `DecodeStructured[T]`. A failed turn is the same `*TurnFailedError` (with `m`), and a session that ended first the same `*SessionEndedError`. A value that does not decode into `T` is a `*client.StructuredDecodeError` whose `Raw` holds the JSON as sent, again with `m`. `DecodeStructured` and `DecodeTurnStructured` return that error too. A `StructuredResponse` not from `SendStructured` is `ErrNoClient`.
- `sent` embeds the `*SendMessageResponse`, so `sent.SessionID`, `sent.PromptID` and `sent.Watch` work as they do there. `sent.WatchReply(ctx, handlers, func(v Risks, e client.TurnCompleted) error {...})` is `Watch` with the reply typed: once this message's turn succeeds it calls the function with the value decoded, after your own `TurnCompleted` handler (even if that handler returns `StopWatch`), and only for this message's turn, not a turn it was folded into. If the turn's `TurnCompleted` event never arrives and `Watch` answers from the stored message instead (after 10 seconds), the function is still called, with the message's value and a `TurnCompleted` built from the message (no `AgentMeta`). So a nil error means the function ran, unless one of your handlers stopped the watch first. `sent.WatchReplyAsync` runs it in its own goroutine (see [Watch without blocking](waiting-and-watching.md#watch-without-blocking)).

## Without a Go type

For a schema known only at run time, or to handle the JSON yourself, the builder's `WithOutputSchema`, `WithOutputJSONSchema` and `WithOutputSchemaMap` (and `WithOutputType` for a type) carry it on an ordinary `SendMessage`. By hand, `SchemaFor[T]` derives the schema from a Go type, `SendMessageRequest.OutputSchema` carries it, `WaitForReply` waits for the turn and `DecodeStructured[T]` decodes the value:

```go
type Risks struct {
	Risks []struct {
		Title    string `json:"title" description:"One line."`
		Severity int    `json:"severity" description:"1 (low) to 5 (high)."`
	} `json:"risks"`
}

schema, err := client.SchemaFor[Risks]()
if err != nil {
	return err
}
sent, err := c.SendMessage(ctx, project, client.SendMessageRequest{
	Message:      "List the top risks in the plan.", // no SessionID: a new session
	OutputSchema: schema,                            // nil: an unstructured reply
})
if err != nil {
	return err
}
m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
var failed *client.TurnFailedError
if errors.As(err, &failed) {
	fmt.Println("no structured reply:", failed.Failure, failed.Reason)
}
if err != nil {
	return err
}
risks, err := client.DecodeStructured[Risks](m)
```

This is `ExampleSchemaFor` in `client/example_test.go`, which `go vet ./client` compiles. The same `OutputSchema` works on a new session's first message and on a message to an existing session.

## What OutputSchema takes

On a hand-built `SendMessageRequest` it is `any`, and the value decides how it is read (the builder's methods say which reading you mean instead) (IMM-2197, IMM-2198):

- `nil`: unstructured.
- A `json.RawMessage` or a `*string`: the schema's JSON text, sent as is, for a schema known only at run time (a workflow step's, say) or one `SchemaFor` already made, as above. It must be a JSON object, or it is refused before anything is sent. Empty text, `null` or a nil `*string` is unstructured.
- A `map[string]any`, exactly that type (`map[string]interface{}` is the same): the schema itself, encoded with `encoding/json` and checked as schema text is. A nil one is unstructured, and an empty, non-nil one is sent as the schema `{}`, which any JSON value matches. A `*map[string]any` is not this case: like any pointer, it asks for its Go type's schema.
- Anything else: the schema of the value's Go type, as `SchemaFor` derives it. The value is never read or encoded, so `OutputSchema: Risks{}` and `OutputSchema: (*Risks)(nil)` both send `SchemaFor[Risks]`'s schema, and a `map[string]string`, a `map[string]int` or a named map type sends a map's. A type `SchemaFor` refuses is refused the same way, before anything is sent.

**Changed:** a plain `string` or `[]byte` is no longer schema text (IMM-2197). It is a Go type like any other, and since its root is not an object it is an error, which says to pass `json.RawMessage(text)` or a `*string` instead (so does the error for a `*json.RawMessage` or a named byte-slice type).

**Changed:** a `map[string]any` is the schema it holds again (IMM-2198), encoded, rather than the schema of the type `map[string]any`. For the type's schema, use `WithOutputType(map[string]any{})` or `SchemaFor[map[string]any]()`.

## What SchemaFor makes

A struct is an object of its exported fields under their `json` names, with `additionalProperties` false. A field is required unless it is a pointer or tagged `omitempty` or `omitzero`. A `description:"..."` tag becomes the field's description, which the model reads, so use it to say what you want. Slices and arrays are arrays and maps are objects, and a pointer, slice or map also allows `null`, as `encoding/json` writes a nil one, except at the root: the root is never nullable, so `SchemaFor[*T]` is `SchemaFor[T]` and a map root is plain `"object"`. A structured reply is a JSON object, so `T` must be a struct or a map (or a pointer to one); for any other type (`[]int`, `string`, `any`) `SchemaFor` returns an error. `time.Time` is a `date-time` string, a type with its own `MarshalText` (`netip.Addr`, say) is a string, and `json.RawMessage`, an interface or a type with its own `MarshalJSON` is any value. A recursive type, an embedded one included, is an error, and so is a channel, a function or a complex number.

## What the server accepts

A JSON object of at most 64 KiB and 32 levels that compiles as JSON Schema (draft 2020-12 unless its `$schema` names another draft), and refers to nothing outside itself: no remote or file `$ref` and no unknown `$schema`. What compiling it costs is bounded too, since the harness compiles the same schema: no recursion (a schema may not refer to itself), a weight of at most 2048 (each subschema once for every place a `$ref` uses it, plus enum values and `required` names), and at most 32 regular expressions of 256 bytes, each within the subset RE2 and ECMA-262 share and at most 512 compiled instructions. No string may hold a NUL character. Anything else is a 422 `*client.APIError` naming `body.output_schema` and the limit, and the message is not stored. [docs/sessions.md](../../docs/sessions.md) has the details.

## What comes back

`StructuredOutput` is set only when a structured turn succeeded. The harness holds the reply to the schema (its SDK, and for the schema's regular expressions the harness itself, with RE2, after the reply); the server does not check it again, it only bounds it (at most 256 KiB as compact JSON, no NUL) and carries it, so `DecodeStructured` decoding into your type is your check. A reply of JSON `null` decodes as T's zero value. Numbers travel as doubles, so an integer above 2^53 loses precision.

Otherwise the turn completes failed (`Success` false), with `Error` saying why and `Failure` one of `FailureStructuredOutputRetries` (the model could not produce a matching reply within the SDK's retries) or `FailureStructuredOutputInvalid` (the harness gave none, does not support structured output, or gave one that is unreadable, too large, holds a NUL or does not match the schema's patterns; patterns are checked by RE2 after the reply, so the SDK did not retry, and sending the message again is the retry). `DecodeStructured` returns those as a `*TurnFailedError`, and `ErrTurnNotCompleted` or `ErrNotStructured` when there is nothing to decode yet or ever. A harness that cannot do structured output fails the turn this way rather than answer unstructured.

## On the event stream

The `turn_completed` event carries the same value as `structured_output` and the failure as `failure` (`TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES` or `TURN_FAILURE_STRUCTURED_OUTPUT_INVALID`). The client's `TurnCompleted` gives them as `StructuredOutput` and `Failure` (one of the client's `Failure` constants), and `client.DecodeTurnStructured[T](e)` decodes the value with `DecodeStructured`'s rules. The root agent's `message` events still arrive as text.

## Treat it as data

The value is the agent's output. The SDK held it to your schema, but Huddle does not check it, so validate what your program relies on.
