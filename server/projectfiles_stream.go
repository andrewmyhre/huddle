package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
)

// Live folder listings (IMM-2563).
//
// GET .../files/stream?path= keeps one folder's listing current: it sends the
// listing at once, then again each time it changes. The source of change is the
// files broker itself: the stream lists the folder every filesStreamPoll and
// compares it with what it last sent. That sees every writer (the API's own
// writes, and an agent writing inside its volume, which is the common case),
// at the price of one broker list per open stream per tick. What it misses: a
// change that is undone within one tick, and a folder below the broker's
// listing limit being truncated differently (a truncated listing is compared as it comes).
// Several streams of one folder each list on their own; there is no shared
// watcher. A stream ends after filesStreamLifetime so its credentials are
// checked again by the guard when the browser's EventSource reconnects.

const (
	defaultFilesStreamPoll      = 2 * time.Second
	defaultFilesStreamHeartbeat = 15 * time.Second
	defaultFilesStreamLifetime  = 5 * time.Minute
)

// ProjectFilesStreamPath streams a folder's listing as server-sent events.
const ProjectFilesStreamPath = ProjectFilesPath + "/stream"

// StreamProjectFilesInput is the request of GET .../files/stream.
type StreamProjectFilesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" required:"false" doc:"A directory relative to the project's folder, with no leading or trailing slash; empty is the root."`
}

// StreamFiles is GET /api/v1/projects/{projectID}/files/stream.
func (a *ProjectFilesAPI) StreamFiles(ctx context.Context, in *StreamProjectFilesInput) (*huma.StreamResponse, error) {
	if _, err := a.readerOrUnavailable(); err != nil {
		return nil, err
	}
	// The first listing is read before the stream opens, so a missing path,
	// a busy broker or a bad path is a plain error status, as for the list route.
	first, err := a.ListFiles(ctx, &ListProjectFilesInput{ProjectID: in.ProjectID, Path: in.Path})
	if err != nil {
		return nil, err
	}
	if a.streamReauth == nil {
		// Fail closed: a stream that cannot be re-authorized is never opened.
		return nil, huma.Error503ServiceUnavailable("file streams are not configured on this server")
	}
	actor, _ := actorFromContext(ctx)
	limit := a.streamsPerActor
	if limit <= 0 {
		limit = defaultStreamsPerActor
	}
	release, ok := a.streams.acquire(actor, limit)
	if !ok {
		return nil, huma.Error429TooManyRequests("too many open file streams; close one and retry")
	}
	poll, hb, life := a.streamPoll, a.streamHeartbeat, a.streamLifetime
	if poll <= 0 {
		poll = defaultFilesStreamPoll
	}
	if hb <= 0 {
		hb = defaultFilesStreamHeartbeat
	}
	if life <= 0 {
		life = defaultFilesStreamLifetime
	}
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		defer release()
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache, no-transform")
		hctx.SetHeader("X-Accel-Buffering", "no")
		w := hctx.BodyWriter()
		flush := func() {}
		if f, ok := w.(http.Flusher); ok {
			flush = f.Flush
		}
		r, _ := humachi.Unwrap(hctx)
		a.serveFilesStream(hctx.Context(), w, flush, in, first, poll, hb, life, recheckWith(r, a.streamReauth))
	}}, nil
}

func (a *ProjectFilesAPI) serveFilesStream(ctx context.Context, w io.Writer, flush func(), in *StreamProjectFilesInput, first *ListProjectFilesOutput, poll, hb, life time.Duration, recheck func(context.Context) int) {
	var last string
	send := func(out *ListProjectFilesOutput) bool {
		data, err := json.Marshal(out.Body)
		if err != nil {
			return false
		}
		if string(data) == last {
			return true
		}
		last = string(data)
		if _, err := fmt.Fprintf(w, "event: listing\ndata: %s\n\n", data); err != nil {
			return false
		}
		flush()
		return true
	}
	if _, err := io.WriteString(w, "retry: 2000\n\n"); err != nil {
		return
	}
	if !send(first) {
		return
	}
	failures := 0
	pt, ht, lt := time.NewTicker(poll), time.NewTicker(hb), time.NewTimer(life)
	defer pt.Stop()
	defer ht.Stop()
	defer lt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-lt.C:
			return
		case <-ht.C:
			// Re-authorize on the heartbeat: a revoked token, a signed-out session or a removed
			// role ends the stream (a 5xx is no verdict, but streamRecheckFailures in a row end it).
			switch st := recheck(ctx); {
			case st >= 400 && st < 500:
				io.WriteString(w, "event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":false}\n\n")
				flush()
				return
			case st >= 500:
				if failures++; failures >= streamRecheckFailures {
					io.WriteString(w, "event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":true}\n\n")
					flush()
					return
				}
			default:
				failures = 0
			}
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flush()
		case <-pt.C:
			out, err := a.ListFiles(ctx, &ListProjectFilesInput{ProjectID: in.ProjectID, Path: in.Path})
			if err != nil {
				var he huma.StatusError
				if errors.As(err, &he) && he.GetStatus() == http.StatusNotFound {
					// The folder is gone: say so and end; the client shows its missing state.
					io.WriteString(w, "event: gone\ndata: {}\n\n")
					flush()
					return
				}
				continue // a busy broker is tried again next tick
			}
			if !send(out) {
				return
			}
		}
	}
}

// NewFilesStreamReauth gives f the handler its streams re-authorize with, as NewStreamReauth does for
// sessions: a router of its own over the same Access and sessions, with the stream's own path
// and permission, whose handler answers 200 with nothing.
func NewFilesStreamReauth(a *Access, sessions SessionStore, f *ProjectFilesAPI) error {
	core := coreserver.NewRouter("reauth", "0").
		WithResources(resourceRegistry()).
		WithGuard(a.Guard()).
		WithMiddleware(a.Middleware()...)
	if sessions != nil {
		core = core.WithAuth(sessions, nil, SessionCookie)
	}
	r := Adopt(core, a)
	if err := Register(r, Operation{
		OperationID: "reauth-stream-project-files", Method: http.MethodGet, Path: ProjectFilesStreamPath,
		Permission: InProject(Permission{Resource: ProjectFiles, Verb: Read}),
	}, func(context.Context, *StreamProjectFilesInput) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(huma.Context) {}}, nil
	}); err != nil {
		return err
	}
	h, err := r.Build(a.g.log)
	if err != nil {
		return err
	}
	f.streamReauth = h
	return nil
}
