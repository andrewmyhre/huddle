package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/jackc/pgx/v5/pgtype"
)

// Live lists (IMM-2649).
//
// GET /api/v1/listing/stream is one server-sent event stream per signed-in
// user. It sends `event: listing` with an empty object at once, and again
// whenever something the caller's lists show may have changed (listingbroker.go).
// The data is {"reason":"structure"} or {"reason":"events"}, a category and not
// data: events means a run only stored events, so a client skips the reads that
// cannot change (invitations), and such wakes are spaced further apart.
// The sessions list, the Agents dialog, Activity and Queue read their lists
// again on each one instead of on a timer. The event carries nothing, so it
// cannot show what the lists would not. A stream ends after
// defaultListingLifetime so its credentials are checked again when the
// browser's EventSource reconnects, and it re-authorizes on every heartbeat.

const (
	defaultListingLifetime = 5 * time.Minute
	// defaultListingGap is the least time between two signals on one stream
	// when something changed in structure: a list needs one read per burst.
	defaultListingGap = 500 * time.Millisecond
	// defaultListingEventsGap is the same for a wake that is only events: a
	// busy run stores events several times a second.
	defaultListingEventsGap = 2 * time.Second
)

// ListingStreamPath streams listing changes as server-sent events.
const ListingStreamPath = APIPrefix + "/listing/stream"

// StreamListingInput is the request of GET /api/v1/listing/stream.
type StreamListingInput struct{}

// listingScopeOf is where sub reads sessions or requests: the Activity
// listing's readable set joined with the requests' full-read set. A request the
// caller may read only as its sender is covered by the per-user key instead.
func (a *SessionAPI) listingScopeOf(ctx context.Context, sub string) (listingScope, error) {
	all, orgs, projects, err := a.activityReadable(ctx, sub)
	if err != nil {
		return listingScope{}, err
	}
	sc, err := a.requestScopeOf(ctx, sub)
	if err != nil {
		return listingScope{}, err
	}
	return scopeOf(all, orgs, projects).union(scopeOf(sc.all, sc.orgs, sc.projects)), nil
}

// StreamListing is GET /api/v1/listing/stream.
func (a *SessionAPI) StreamListing(ctx context.Context, _ *StreamListingInput) (*huma.StreamResponse, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	if a.listingReauth == nil {
		// Fail closed: a stream that cannot be re-authorized is never opened.
		return nil, huma.Error503ServiceUnavailable("listing streams are not configured on this server")
	}
	scope, err := a.listingScopeOf(ctx, s.UserID)
	if err != nil {
		return nil, a.internal(ctx, "read listing access", err)
	}
	limit := a.streamsPerActor
	if limit <= 0 {
		limit = defaultStreamsPerActor
	}
	release, ok := a.runner.broker.acquire("listing:"+s.UserID, limit)
	if !ok {
		return nil, huma.Error429TooManyRequests("too many open listing streams; close one and retry")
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
		a.serveListing(hctx.Context(), w, flush, s.UserID, scope, recheckWith(r, a.listingReauth))
	}}, nil
}

func (a *SessionAPI) serveListing(ctx context.Context, w io.Writer, flush func(), user string, scope listingScope, recheck func(context.Context) int) {
	heartbeat, gap, eventsGap, life := a.streamHeartbeat, a.listingGap, a.listingEventsGap, a.listingLifetime
	if heartbeat <= 0 {
		heartbeat = defaultStreamHeartbeat
	}
	if gap <= 0 {
		gap = defaultListingGap
	}
	if eventsGap <= 0 {
		eventsGap = defaultListingEventsGap
	}
	if life <= 0 {
		life = defaultListingLifetime
	}
	// Subscribe before the first signal, so a change after it is never lost.
	sub := a.runner.listing.subscribe(user, scope)
	defer sub.close()
	send := func(frame string) bool {
		if _, err := io.WriteString(w, frame); err != nil {
			return false
		}
		flush()
		return true
	}
	if !send("retry: 2000\n\n") || !send("event: listing\ndata: {\"reason\":\"structure\"}\n\n") {
		return
	}
	last := time.Now()
	hb, lt := time.NewTicker(heartbeat), time.NewTimer(life)
	defer hb.Stop()
	defer lt.Stop()
	stop := a.runner.stopSignal()
	failures := 0
	// A wake is held until its gap since the last signal has passed: a wide one for events alone, a narrow one for
	// structure, which a structure wake arriving later shortens. The timer is one, re-armed from the last send.
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	fire := func() bool {
		reason := sub.take()
		if !send("event: listing\ndata: {\"reason\":\"" + reason + "\"}\n\n") {
			return false
		}
		last = time.Now()
		return true
	}
	arm := func() bool {
		g := gap
		if sub.peek() == listingEvents {
			g = eventsGap
		}
		if wait := g - time.Since(last); wait > 0 {
			timer.Reset(wait)
			return true
		}
		timer.Stop()
		return fire()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-lt.C:
			return
		case <-stop:
			fmt.Fprint(w, "event: error\ndata: {\"reason\":\"shutdown\",\"retry\":true}\n\n")
			flush()
			return
		case <-sub.C:
			if !arm() {
				return
			}
		case <-timer.C:
			if !fire() {
				return
			}
		case <-hb.C:
			switch st := recheck(ctx); {
			case st >= 400 && st < 500:
				send("event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":false}\n\n")
				return
			case st >= 500:
				if failures++; failures >= streamRecheckFailures {
					send("event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":true}\n\n")
					return
				}
			default:
				failures = 0
				// What the caller reads may have changed since the stream opened.
				// A failed read leaves the stream reading nowhere (fail closed) until the next heartbeat.
				sc, err := a.listingScopeOf(ctx, user)
				failed := err != nil
				if failed {
					sc = listingScope{}
				}
				// A grant or a revoke changes what the lists show, so a changed scope is a structure wake: the
				// caller need not wait for the stream's five minutes to see it (IMM-2831).
				// A read that failed is not a change the caller can see: the stream reads nowhere, and says nothing.
				changed := !failed && !scopeEqual(sub.scope(), sc)
				sub.setScope(sc)
				if changed {
					sub.wakeStructure()
				}
			}
			if !send(": keep-alive\n\n") {
				return
			}
		}
	}
}

// NewListingStreamReauth gives c the handler its listing streams re-authorize with, as NewStreamReauth
// does for sessions.
func NewListingStreamReauth(a *Access, sessions SessionStore, c *SessionAPI) error {
	core := coreserver.NewRouter("reauth", "0").
		WithResources(resourceRegistry()).
		WithGuard(a.Guard()).
		WithMiddleware(a.Middleware()...)
	if sessions != nil {
		core = core.WithAuth(sessions, nil, SessionCookie)
	}
	r := Adopt(core, a)
	if err := Register(r, Operation{
		OperationID: "reauth-stream-listing", Method: http.MethodGet, Path: ListingStreamPath,
		Permission: Authenticated,
	}, func(context.Context, *StreamListingInput) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(huma.Context) {}}, nil
	}); err != nil {
		return err
	}
	h, err := r.Build(a.g.log)
	if err != nil {
		return err
	}
	c.listingReauth = h
	return nil
}

// listingChangedFor wakes only users' streams (a per-person change, such as a read marker).
func (a *SessionAPI) listingChangedFor(users ...string) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.listing.notify("", users...)
}

// listingChanged wakes the listing streams that read project, and those of
// users: call it after a write that changes what a list shows (IMM-2649). It
// is deferred at a write site, so it runs after the write and its answer.
func (a *SessionAPI) listingChanged(project pgtype.UUID, users ...string) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.listing.notify(uuidString(project), users...)
}
