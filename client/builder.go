package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ErrEmptyMessage is Build's error for a message with no text.
var ErrEmptyMessage = errors.New("the message is empty; set it with WithMessage")

// ErrEmptySessionID is Build's error for ForSession with an empty or blank
// id, which would otherwise start a new session unasked. Leave ForSession
// out to start one.
var ErrEmptySessionID = errors.New("ForSession was given an empty session id; leave ForSession out to start a new session")

// ErrOutputConflict is Build's error when more than one of WithOutputType,
// WithOutputSchema, WithOutputJSONSchema and WithOutputSchemaMap was
// called: a message asks for one reply shape.
var ErrOutputConflict = errors.New("more than one output schema was given; call only one of WithOutputType, WithOutputSchema, WithOutputJSONSchema and WithOutputSchemaMap")

// ErrInvalidIdempotencyKey is the error for an idempotency key that is
// empty, longer than MaxIdempotencyKeyLength bytes, or holds a byte that
// is not printable ASCII (a space, a NUL or another control character, or
// anything outside ASCII). Build and SendMessage wrap it.
var ErrInvalidIdempotencyKey = errors.New("invalid idempotency key")

// MaxIdempotencyKeyLength is the longest idempotency key, in bytes.
const MaxIdempotencyKeyLength = 255

// CheckIdempotencyKey reports whether key is one the server takes: 1 to
// MaxIdempotencyKeyLength bytes, each printable ASCII other than space
// (0x21 to 0x7E). Its error wraps ErrInvalidIdempotencyKey.
func CheckIdempotencyKey(key string) error {
	switch {
	case key == "":
		return fmt.Errorf("%w: it is empty", ErrInvalidIdempotencyKey)
	case len(key) > MaxIdempotencyKeyLength:
		return fmt.Errorf("%w: it is %d bytes, at most %d", ErrInvalidIdempotencyKey, len(key), MaxIdempotencyKeyLength)
	}
	for i := 0; i < len(key); i++ {
		if c := key[i]; c < 0x21 || c > 0x7E {
			return fmt.Errorf("%w: byte %d is %q; use printable ASCII with no space", ErrInvalidIdempotencyKey, i, c)
		}
	}
	return nil
}

// MinTemperature and MaxTemperature bound SendMessageRequest.Temperature
// (IMM-2219): the widest range any provider takes. The server narrows it to
// the session's provider, which the client cannot know (a listed Provider
// does not say its kind): 0 to 2 on Ollama and OpenAI-compatible ones, and
// none at all on an Anthropic one, which refuses any temperature with a
// 422 at body.temperature.
const (
	MinTemperature = 0.0
	MaxTemperature = 2.0
)

// ErrTemperatureRange is the error, from Build and SendMessage, for a
// Temperature that is not a number from MinTemperature to MaxTemperature.
var ErrTemperatureRange = fmt.Errorf("temperature must be a number from %g to %g", MinTemperature, MaxTemperature)

// checkTemperature is nil for no temperature or one in range, else an error
// wrapping ErrTemperatureRange.
func checkTemperature(t *float64) error {
	// NaN fails both comparisons, so it is refused too.
	if t == nil || (*t >= MinTemperature && *t <= MaxTemperature) {
		return nil
	}
	return fmt.Errorf("%w; got %v", ErrTemperatureRange, *t)
}

// ErrFreshNeedsSession is Build's and SendMessage's error for Fresh
// without a session id (IMM-2221): a fresh turn is one that ignores an
// existing session's history, and a new session has none to ignore. Send
// the first message without Fresh, or name the session with ForSession.
var ErrFreshNeedsSession = errors.New("fresh is for a message to an existing session; name it with ForSession")

// MessageBuilder builds a SendMessageRequest that Build has checked, so
// SendMessage never sends a request the client could have refused. Start
// one with NewMessage; every method returns the builder, so the calls
// chain:
//
//	req, err := client.NewMessage().
//		WithMessage("List the top risks.").
//		WithOutputType(Risks{}).
//		Build()
//
// Without ForSession the request starts a new session. A builder is not
// safe for concurrent use.
type MessageBuilder struct {
	req SendMessageRequest
	// outputs counts the output methods called; err is the first error one
	// of them met, both reported by Build.
	outputs int
	err     error
	// forSession is whether ForSession was called, so an empty id is
	// told apart from no ForSession at all.
	forSession bool
	// keyed is whether WithIdempotencyKey was called, so an empty key is
	// an error rather than no key.
	keyed bool
}

// NewMessage starts a MessageBuilder for a new session's first message,
// unstructured, until its methods say otherwise.
func NewMessage() *MessageBuilder { return &MessageBuilder{} }

// WithMessage sets the message's text. Build refuses a blank one.
func (b *MessageBuilder) WithMessage(text string) *MessageBuilder {
	b.req.Message = text
	return b
}

// WithAttachment adds a file to the message, by URL (IMM-2220): any type,
// fetched once by the server when it accepts the message. mediaType and
// name are optional (""); see Attachment. Call it once per file; they go
// in order.
func (b *MessageBuilder) WithAttachment(url, mediaType, name string) *MessageBuilder {
	b.req.Attachments = append(b.req.Attachments, Attachment{URL: url, MediaType: mediaType, Name: name})
	return b
}

// WithProjectFile adds a file of the session's project to the message, by its
// path in the project's files (IMM-2432), such as one uploaded to
// chat_attachments/. The server reads it through the files broker when it
// accepts the message; the sender needs ProjectFiles: Read in the project.
// mediaType and name are optional ("").
func (b *MessageBuilder) WithProjectFile(projectPath, mediaType, name string) *MessageBuilder {
	b.req.Attachments = append(b.req.Attachments, Attachment{ProjectPath: projectPath, MediaType: mediaType, Name: name})
	return b
}

// WithImage adds an image to the message, by URL: WithAttachment with no
// media type or name, since the server sniffs an image's type from its
// bytes.
func (b *MessageBuilder) WithImage(url string) *MessageBuilder {
	return b.WithAttachment(url, "", "")
}

// ForSession sends the message to an existing session instead of starting
// one. It cannot be combined with WithProvider, WithHarness, WithTitle or
// SingleReply (ErrNewSessionOnly at Build), and an empty id is ErrEmptySessionID at
// Build rather than a new session.
func (b *MessageBuilder) ForSession(sessionID string) *MessageBuilder {
	b.forSession = true
	b.req.SessionID = sessionID
	return b
}

// WithIdempotencyKey names the send with key, so that sending it again
// answers the first send rather than sending twice (IMM-2218,
// SendMessageRequest.IdempotencyKey). It works with or without
// ForSession. Build refuses a key CheckIdempotencyKey refuses, the empty
// key included.
func (b *MessageBuilder) WithIdempotencyKey(key string) *MessageBuilder {
	b.keyed = true
	b.req.IdempotencyKey = key
	return b
}

// WithProvider is a new session's provider and model, as
// SendMessageRequest.Provider reads it. Without it, or with nil, the
// project's default provider and model are used. Provider.WithModel picks
// a listed provider with a model, and on nil a model on the default
// provider:
//
//	NewMessage().WithProvider(&client.Provider{ID: "Claude", Model: "gpt-5"})
//	NewMessage().WithProvider(choices.Providers[0].WithModel("gpt-5"))
//	NewMessage().WithProvider((*client.Provider)(nil).WithModel("gpt-5"))
//
// The builder keeps a copy of p, so changing p afterwards does not change
// the request.
func (b *MessageBuilder) WithProvider(p *Provider) *MessageBuilder {
	b.req.Provider = nil
	if p != nil {
		c := *p
		b.req.Provider = &c
	}
	return b
}

// WithHarness is a new session's harness, claude-agent-sdk by default.
func (b *MessageBuilder) WithHarness(harness string) *MessageBuilder {
	b.req.Harness = harness
	return b
}

// WithHarnessImage is a new session's harness image (IMM-2483,
// SendMessageRequest.HarnessImage): the id of a catalog image the project
// allows, kept on every resume. Without it the project's default image
// runs. With ForSession it is ErrNewSessionOnly at Build. (WithImage is
// something else: an image attachment by URL.)
func (b *MessageBuilder) WithHarnessImage(imageID string) *MessageBuilder {
	b.req.HarnessImage = imageID
	return b
}

// WithTitle is a new session's title.
func (b *MessageBuilder) WithTitle(title string) *MessageBuilder {
	b.req.Title = title
	return b
}

// SingleReply makes the new session stop itself once this message's turn
// completes (IMM-2222), as SendMessageRequest.SingleReply says. With
// ForSession it is ErrNewSessionOnly at Build.
func (b *MessageBuilder) SingleReply() *MessageBuilder {
	b.req.SingleReply = true
	return b
}

// WithTemperature sets the sampling temperature for this message's turn
// (IMM-2219, SendMessageRequest.Temperature), for a new session or an
// existing one. Out of range is ErrTemperatureRange at Build.
func (b *MessageBuilder) WithTemperature(t float64) *MessageBuilder {
	b.req.Temperature = &t
	return b
}

// Unattended starts the session unattended (IMM-2217,
// SendMessageRequest.Unattended): no tools, and nobody asked for a
// decision or an answer, for the session's life. With ForSession it is
// ErrNewSessionOnly at Build.
func (b *MessageBuilder) Unattended() *MessageBuilder {
	b.req.Unattended = true
	return b
}

// Fresh runs the message's turn with none of the session's earlier turns
// (IMM-2221), as SendMessageRequest.Fresh says, keeping the session warm:
//
//	NewMessage().ForSession(id).WithMessage(task).Fresh()
//
// Without ForSession it is ErrFreshNeedsSession at Build.
func (b *MessageBuilder) Fresh() *MessageBuilder {
	b.req.Fresh = true
	return b
}

// WithOutputType asks for a structured reply shaped like v's Go type, as
// SchemaFor derives it. It always derives from the type, even for a
// map[string]any (which SendMessageRequest.OutputSchema would read as a
// schema), and never reads v, so Risks{} and (*Risks)(nil) are the same.
// A type SchemaFor refuses, or a nil v, is Build's error.
func (b *MessageBuilder) WithOutputType(v any) *MessageBuilder {
	if v == nil {
		return b.output(nil, errors.New("WithOutputType: nil has no type; pass a value of the type, such as Risks{}"))
	}
	s, err := schemaForType(reflect.TypeOf(v))
	if err != nil {
		err = fmt.Errorf("WithOutputType: %w", err)
	}
	return b.output(s, err)
}

// WithOutputSchema asks for a structured reply matching schema, a JSON
// Schema as JSON text. It must be a JSON object; empty text or null is
// Build's error (leave the output methods out for an unstructured
// message).
func (b *MessageBuilder) WithOutputSchema(schema string) *MessageBuilder {
	return b.output(checkedSchemaText("WithOutputSchema", []byte(schema)))
}

// WithOutputJSONSchema is WithOutputSchema for schema JSON held as a
// json.RawMessage, such as one SchemaFor made or one decoded from a
// workflow's definition.
func (b *MessageBuilder) WithOutputJSONSchema(schema json.RawMessage) *MessageBuilder {
	return b.output(checkedSchemaText("WithOutputJSONSchema", schema))
}

// WithOutputSchemaMap asks for a structured reply matching schema, a JSON
// Schema held as a map (one decoded from JSON at run time, say), which is
// encoded with encoding/json. A nil map is Build's error.
func (b *MessageBuilder) WithOutputSchemaMap(schema map[string]any) *MessageBuilder {
	if schema == nil {
		return b.output(nil, errors.New("WithOutputSchemaMap: the map is nil"))
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return b.output(nil, fmt.Errorf("WithOutputSchemaMap: encode the schema: %w", err))
	}
	return b.output(checkedSchemaText("WithOutputSchemaMap", raw))
}

// output records one output method's schema, or its error.
func (b *MessageBuilder) output(schema json.RawMessage, err error) *MessageBuilder {
	b.outputs++
	if err != nil && b.err == nil {
		b.err = err
	}
	b.req.OutputSchema = schema
	return b
}

// checkedSchemaText is schema text as resolveOutputSchema reads it, except
// that text which would be unstructured is an error: an output method was
// called to ask for a structure.
func checkedSchemaText(method string, raw []byte) (json.RawMessage, error) {
	s, err := resolveOutputSchema(json.RawMessage(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if s == nil {
		return nil, fmt.Errorf("%s: the schema is empty or null; leave the output methods out for an unstructured message", method)
	}
	return s, nil
}

// Build checks the request and returns it for SendMessage. Its errors: the
// first output method's error (a schema SchemaFor refuses, or text that is
// not a JSON object), ErrEmptyMessage, ErrEmptySessionID, ErrOutputConflict,
// ErrTemperatureRange, ErrNewSessionOnly for ForSession with a
// new-session-only option, and an error wrapping ErrInvalidIdempotencyKey.
// The server still checks what only it can (a schema that does not
// compile, a model the project may not use, a temperature outside the
// provider's own range).
func (b *MessageBuilder) Build() (SendMessageRequest, error) {
	switch {
	case b.outputs > 1:
		return SendMessageRequest{}, ErrOutputConflict
	case b.err != nil:
		return SendMessageRequest{}, b.err
	case strings.TrimSpace(b.req.Message) == "":
		return SendMessageRequest{}, ErrEmptyMessage
	case b.forSession && strings.TrimSpace(b.req.SessionID) == "":
		return SendMessageRequest{}, ErrEmptySessionID
	case b.req.SessionID != "" && newSessionFields(b.req):
		return SendMessageRequest{}, ErrNewSessionOnly
	case b.req.Fresh && b.req.SessionID == "":
		return SendMessageRequest{}, ErrFreshNeedsSession
	}
	if err := checkTemperature(b.req.Temperature); err != nil {
		return SendMessageRequest{}, err
	}
	if b.keyed {
		if err := CheckIdempotencyKey(b.req.IdempotencyKey); err != nil {
			return SendMessageRequest{}, err
		}
	}
	return b.req, nil
}

// newSessionFields reports whether req sets a field only a new session
// takes.
func newSessionFields(req SendMessageRequest) bool {
	return !req.Provider.unset() || req.Harness != "" || req.Title != "" || req.SingleReply || req.Unattended || req.HarnessImage != "" || req.SubscriptionID != ""
}
