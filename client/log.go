package client

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"
)

// WithLogger makes the Client log what it reads of a session's harness
// events, and its failed requests, to l (IMM-2206). Without it, or with a
// nil l, nothing is logged. It takes the standard library's *slog.Logger so
// the client stays standard library only; a zap user passes
// client/zaplog's WithLogger instead, or adapts zap to slog themselves.
//
// What is logged:
//
//   - every event Watch delivers (and SendMessageResponse.Watch, and
//     WatchReply), once, whether or not a handler is set for its kind. An
//     event Watch reads but does not deliver (before AfterSeq, or before a
//     response's turn) is not logged, so a resumed Watch does not log an
//     event again. WaitForReply logs the events of the message's turn too;
//     see WaitForReply;
//   - a session whose harness Huddle reports lost (the live view's lost:
//     nothing has arrived for longer than the liveness timeout), once each
//     time it becomes lost, while Watch or WaitForReply polls it;
//   - a request that fails: an error answer, or no answer at all, at
//     Error. A poll of Watch or WaitForReply that fails transiently is
//     retried, and each retry is Debug; if the retries are spent, one
//     Error record says so. A request that ends because its ctx ended is
//     not logged, and a network error names the path, not the URL and its
//     query.
//
// Each event is logged as "huddle event" with its session_id, seq, kind,
// and, where the event has them, agent_id, prompt_id and the kind's own
// fields: a tool's name, status and whether it failed, a state, an error
// or failure, a provider error's kind and status code. A tool's error text
// is its output and can hold its input or a secret, so it is only a Debug
// record of its own ("huddle tool error"). A message's text is logged, cut to
// 500 characters; nothing else the agent wrote is (no thought text, no tool
// input, no question text), and no credential is: never the token, a
// WithHeader value or a request body.
//
// Levels: heartbeats, snapshots, hooks, progress, usage, thoughts, state
// changes, tool error text and retried poll failures are Debug; messages, tool starts and finishes, turn starts and
// completions and the other lifecycle events are Info; provider errors and
// permission and question requests are Warn; a failed turn, a failed
// agent, a lost harness and a failed request are Error. A kind this client
// does not know is Debug.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) { c.log = l }
}

// logTextLimit is how many characters of a message's text, or of an error,
// are logged.
const logTextLimit = 500

// truncate is s cut to logTextLimit characters, ending in ... when cut.
func truncate(s string) string {
	n := 0
	for i := range s {
		if n == logTextLimit {
			return s[:i] + "..."
		}
		n++
	}
	return s
}

// logPayload is the fields of an event's payload a log line may carry. A
// proto bool that is false is left out of the stored JSON, so a missing
// success is false.
type logPayload struct {
	PromptID   string `json:"prompt_id"`
	TurnID     string `json:"turn_id"`
	Success    bool   `json:"success"`
	Error      string `json:"error"`
	Failure    Enum   `json:"failure"`
	Text       string `json:"text"`
	Name       string `json:"name"`
	ToolName   string `json:"tool_name"`
	ToolCallID string `json:"tool_call_id"`
	Status     Enum   `json:"status"`
	State      Enum   `json:"state"`
	Kind       string `json:"kind"`
	StatusCode int32  `json:"status_code"`
	Retrying   bool   `json:"retrying"`
	Attempt    uint32 `json:"attempt"`
	RequestID  string `json:"request_id"`
}

// eventLevel is the level an event of kind is logged at.
func eventLevel(kind string, p logPayload) slog.Level {
	switch kind {
	case "provider_error", "permission_requested", "question_asked":
		return slog.LevelWarn
	case "turn_completed":
		if !p.Success {
			return slog.LevelError
		}
		return slog.LevelInfo
	case "agent_finished":
		if p.State == "FAILED" {
			return slog.LevelError
		}
		return slog.LevelInfo
	case "hello", "repo_clone", "volume_mount", "agent_started", "tool_started", "tool_finished", "turn_started", "message",
		"compaction", "workspace_changed", "task_updated", "permission_resolved", "question_answered":
		return slog.LevelInfo
	}
	return slog.LevelDebug
}

// logEvent logs one stored event of session, if the client has a logger.
// tools names each tool call seen so far, for a tool_finished.
func (c *Client) logEvent(ctx context.Context, sessionID string, s storedEvent, env envelope, tools map[string]string) {
	if c.log == nil {
		return
	}
	var p logPayload
	bad := unmarshalPayload(env.payload, &p) != nil
	level := eventLevel(s.Kind, p)
	if !c.log.Enabled(ctx, level) {
		return
	}
	attrs := []slog.Attr{
		slog.String("session_id", sessionID),
		slog.Int64("seq", s.Seq),
		slog.String("kind", s.Kind),
	}
	if env.agent {
		attrs = append(attrs, slog.String("agent_id", env.agentID))
	}
	if bad {
		attrs = append(attrs, slog.Bool("unreadable", true))
	}
	str := func(key, v string) {
		if v != "" {
			attrs = append(attrs, slog.String(key, v))
		}
	}
	str("prompt_id", p.PromptID)
	str("turn_id", p.TurnID)
	switch s.Kind {
	case "turn_completed":
		attrs = append(attrs, slog.Bool("success", p.Success))
		str("failure", turnFailures[string(p.Failure)])
		str("error", truncate(p.Error))
	case "message":
		str("text", truncate(p.Text))
	case "tool_started":
		str("tool", p.Name)
		str("tool_call_id", p.ToolCallID)
	case "tool_finished":
		// A tool's error is its output (stderr, say), which can carry the
		// tool's input or a secret: only whether it failed is logged here,
		// and the text at Debug, as its own record.
		str("tool", tools[p.ToolCallID])
		str("tool_call_id", p.ToolCallID)
		str("status", string(p.Status))
		failed := p.Error != "" || p.Status == "ERRORED" || p.Status == "DENIED"
		attrs = append(attrs, slog.Bool("failed", failed))
		if p.Error != "" && c.log.Enabled(ctx, slog.LevelDebug) {
			defer c.log.LogAttrs(ctx, slog.LevelDebug, "huddle tool error",
				slog.String("session_id", sessionID), slog.Int64("seq", s.Seq),
				slog.String("tool", tools[p.ToolCallID]), slog.String("tool_call_id", p.ToolCallID),
				slog.String("error", truncate(p.Error)))
		}
	case "state_changed", "agent_finished":
		str("state", string(p.State))
		str("error", truncate(p.Error))
	case "provider_error":
		str("provider_error_kind", p.Kind)
		attrs = append(attrs, slog.Int("status_code", int(p.StatusCode)),
			slog.Bool("retrying", p.Retrying), slog.Int("attempt", int(p.Attempt)))
	case "permission_requested":
		str("tool", p.ToolName)
		str("request_id", p.RequestID)
	case "question_asked", "permission_resolved", "question_answered":
		str("request_id", p.RequestID)
	}
	c.log.LogAttrs(ctx, level, "huddle event", attrs...)
}

// logLost logs a session whose live view says its harness is lost, once
// per time it becomes lost: *was is whether it was lost at the last poll.
func (c *Client) logLost(ctx context.Context, sessionID string, d *SessionDetail, was *bool) {
	lost := d != nil && d.View != nil && d.View.Lost
	if lost && !*was && c.log != nil {
		c.log.LogAttrs(ctx, slog.LevelError, "huddle harness lost",
			slog.String("session_id", sessionID), slog.String("status", d.Session.Status))
	}
	*was = lost
}

// pollingKey marks the ctx of a Watch or WaitForReply poll, whose transient
// failures are retried (retrier).
type pollingKey struct{}

// polling is ctx marked as a retried poll's: logRequestError then logs a
// transient failure at Debug, since it is retried, and the poll logs the
// failure at Error only if the retries are spent (logRetriesSpent).
func polling(ctx context.Context) context.Context {
	return context.WithValue(ctx, pollingKey{}, true)
}

// logRequestError logs a request that failed, unless ctx ended it: at
// Error, or at Debug for a poll's transient failure, which is retried. The
// path holds ids only; the query, headers and body are not logged, and a
// transport error's URL is replaced by the path, since it holds the query.
func (c *Client) logRequestError(ctx context.Context, method, path string, err error) {
	if c.log == nil || ctx.Err() != nil {
		return
	}
	level, msg := slog.LevelError, "huddle request failed"
	if ctx.Value(pollingKey{}) != nil && transientPollError(err) {
		level, msg = slog.LevelDebug, "huddle request failed, retrying"
	}
	attrs := []slog.Attr{slog.String("method", method), slog.String("path", path)}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		attrs = append(attrs, slog.Int("status", apiErr.Status))
	}
	attrs = append(attrs, slog.String("error", truncate(requestErrorText(err))))
	c.log.LogAttrs(ctx, level, msg, attrs...)
}

// requestErrorText is err's text, with a transport error's URL (which holds
// the query) cut to its path.
func requestErrorText(err error) string {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err.Error()
	}
	path := "the request"
	if u, perr := url.Parse(ue.URL); perr == nil {
		path = u.Path
	}
	return ue.Op + " " + path + ": " + ue.Err.Error()
}

// logRetriesSpent logs, at Error, a poll's transient failure once its
// retries are spent, with how long the failures lasted. Not when ctx
// ended it, nor for an error that is not transient, which
// logRequestError has logged at Error already.
func (c *Client) logRetriesSpent(ctx context.Context, since time.Time, err error) {
	if c.log == nil || ctx.Err() != nil || !transientPollError(err) {
		return
	}
	c.log.LogAttrs(ctx, slog.LevelError, "huddle request failed, retries spent",
		slog.Duration("failing_for", time.Since(since)),
		slog.String("error", truncate(requestErrorText(err))))
}
