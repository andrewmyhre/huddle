package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// ErrSchemaConflict is SendStructured's error for a request that already
// asks for a structured reply with a schema other than T's. Nothing is
// sent. A request built with WithOutputType of the same type is not a
// conflict.
var ErrSchemaConflict = errors.New("the request already has a different output schema; leave it out, or ask for the same type")

// StructuredDecodeError is the error for a structured reply that does not
// decode into the caller's type. Raw is the value as the server sent it,
// so a caller can log it or decode it some other way. The harness's SDK
// holds the reply to the schema, but Huddle does not check it again, so
// this is the caller's own check of the type.
type StructuredDecodeError struct {
	Raw json.RawMessage
	Err error
}

func (e *StructuredDecodeError) Error() string {
	return "decode the structured reply: " + e.Err.Error()
}

func (e *StructuredDecodeError) Unwrap() error { return e.Err }

// decodeStructuredValue decodes raw into a T, a decode failure as a
// *StructuredDecodeError keeping raw.
func decodeStructuredValue[T any](raw json.RawMessage) (T, error) {
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, &StructuredDecodeError{Raw: append(json.RawMessage(nil), raw...), Err: err}
	}
	return out, nil
}

// StructuredResponse is SendStructured's answer: the message as stored,
// with its reply typed as T. It embeds the *SendMessageResponse, so
// SessionID, PromptID, Queued, Message, Session and Watch are all there.
// (Go methods cannot take type parameters, so the send is a function and
// this type carries T instead.)
type StructuredResponse[T any] struct {
	*SendMessageResponse
}

// SendStructured sends req as SendMessage does, asking for a structured
// reply shaped like T, the schema SchemaFor[T] derives. It works for a
// new session and, with req.SessionID (or ForSession), an existing one.
//
// req may already ask for a structured reply only with T's own schema (as
// NewMessage().WithOutputType(T{}) builds); any other schema is
// ErrSchemaConflict, and a T SchemaFor refuses is its error, both before
// anything is sent. Every other error is SendMessage's, and like
// SendMessage it returns the response along with an error wrapping
// ErrNoPromptID, so its SessionID is kept.
//
//	sent, err := client.SendStructured[Risks](ctx, c, project, req)
//	risks, msg, err := sent.WaitForReply(ctx)
func SendStructured[T any](ctx context.Context, c *Client, projectID string, req SendMessageRequest) (*StructuredResponse[T], error) {
	schema, err := schemaForType(reflect.TypeFor[T]())
	if err != nil {
		return nil, fmt.Errorf("SendStructured: %w", err)
	}
	given, err := resolveOutputSchema(req.OutputSchema)
	if err != nil {
		return nil, err
	}
	if given != nil && !sameJSON(given, schema) {
		return nil, ErrSchemaConflict
	}
	req.OutputSchema = schema
	sent, err := c.SendMessage(ctx, projectID, req)
	if sent == nil {
		return nil, err
	}
	return &StructuredResponse[T]{SendMessageResponse: sent}, err
}

// sameJSON reports whether a and b are the same JSON text, ignoring
// insignificant whitespace.
func sameJSON(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// WaitForReply waits for the message's turn as Client.WaitForReply does,
// then decodes its structured reply into a T. It returns the value and the
// message as stored. The errors are WaitForReply's (a *TurnFailedError for
// a failed turn, with the message; a *SessionEndedError; ctx's; an API
// error) and, for a reply that does not decode into a T, a
// *StructuredDecodeError holding the raw value, with the message. A
// response not from SendStructured has no client: ErrNoClient.
func (r *StructuredResponse[T]) WaitForReply(ctx context.Context) (T, *SessionMessage, error) {
	var zero T
	if r == nil || r.SendMessageResponse == nil || r.client == nil {
		return zero, nil, ErrNoClient
	}
	m, err := r.client.WaitForReply(ctx, r.projectID, r.SessionID, r.PromptID)
	if err != nil {
		return zero, m, err
	}
	v, err := DecodeStructured[T](m)
	return v, m, err
}

// WatchReply is Watch with the reply typed: it delivers the events to h as
// Watch does, and when this message's turn completes successfully it
// calls reply with the turn's value decoded into a T, after
// h.TurnCompleted. reply is called for that turn even when h.TurnCompleted
// returns StopWatch from it (the watch ends there anyway); any other error
// from h.TurnCompleted is returned without calling reply.
//
// When the session says the turn completed but its TurnCompleted event
// never arrives (Watch's fallback after a grace, for a dropped write),
// reply is called with the value from the stored message, and with a
// TurnCompleted built from that message: its TurnID, PromptID, Success,
// Error, Failure and StructuredOutput, and a zero AgentMeta, since no
// event carried it. h.TurnCompleted is not called on that path, as with
// Watch.
//
// So WatchReply returns nil only once reply has been called, unless a
// handler of h ended the watch with StopWatch before this message's turn
// completed, or h.TurnCompleted returned StopWatch from a failed turn.
// Otherwise it returns as Watch does: a *TurnFailedError for a failed
// turn, with reply not called; a value that does not decode is a
// *StructuredDecodeError; and reply's own error is returned as a
// handler's is (nil for StopWatch). reply may be nil.
func (r *StructuredResponse[T]) WatchReply(ctx context.Context, h Handlers, reply func(T, TurnCompleted) error) error {
	if r == nil || r.SendMessageResponse == nil || r.client == nil {
		return ErrNoClient
	}
	if r.PromptID == "" {
		return ErrNoPromptID
	}
	if err := r.checkIDs("WatchReply"); err != nil {
		return err
	}
	inner := h.TurnCompleted
	promptID := r.PromptID
	h.TurnCompleted = func(e TurnCompleted) error {
		var stop error
		if inner != nil {
			if err := inner(e); err != nil {
				if !errors.Is(err, StopWatch) {
					return err
				}
				stop = err
			}
		}
		if e.PromptID != promptID || !e.Success || reply == nil {
			return stop
		}
		v, err := DecodeTurnStructured[T](e)
		if err != nil {
			return err
		}
		return reply(v, e)
	}
	fromMessage := func(m *SessionMessage) error {
		if reply == nil {
			return turnResult(m.Success != nil && *m.Success, m.Failure, m.Error)
		}
		// A failed turn is DecodeStructured's *TurnFailedError.
		v, err := DecodeStructured[T](m)
		if err != nil {
			return err
		}
		// Success is true only because DecodeStructured has already
		// returned the *TurnFailedError for a failed turn.
		e := TurnCompleted{TurnID: m.TurnID, PromptID: m.PromptID, Success: true,
			Error: m.Error, Failure: m.Failure, StructuredOutput: m.StructuredOutput}
		if len(e.StructuredOutput) == 0 {
			// SessionMessage reads a reply of JSON null as nil; the event
			// keeps "null", so DecodeTurnStructured on e decodes as null
			// does rather than answering ErrNotStructured.
			e.StructuredOutput = json.RawMessage("null")
		}
		if err := reply(v, e); err != nil && !errors.Is(err, StopWatch) {
			return err
		}
		return nil
	}
	return r.watch(ctx, h, fromMessage)
}
