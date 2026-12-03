package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// sseSession is a legacy HTTP+SSE session: one long GET stream carries the
// server's answers, and requests are POSTed to the endpoint it announces.
type sseSession struct {
	c        *Client
	creds    Credentials
	endpoint string
	cancel   context.CancelFunc

	mu      sync.Mutex
	pending map[int64]chan sseAnswer
	failed  error
}

type sseAnswer struct {
	res json.RawMessage
	err error
}

func openSSE(ctx context.Context, c *Client, t Target) (*sseSession, error) {
	base, err := url.Parse(t.URL)
	if err != nil {
		return nil, err
	}
	var resp *http.Response
	streamCtx, cancel := context.WithCancel(c.base)
	for attempt := 0; ; attempt++ {
		h, err := authHeaders(ctx, t.Credentials, attempt > 0)
		if err != nil {
			cancel()
			return nil, err
		}
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, t.URL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		for k, v := range h {
			req.Header[k] = v
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err = doWithCtx(ctx, cancel, c.hc, req)
		if err != nil {
			cancel()
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			drain(resp)
			if attempt == 0 && t.Credentials != nil {
				continue
			}
			cancel()
			return nil, ErrNeedsAuth
		}
		break
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		status := resp.StatusCode
		drain(resp)
		cancel()
		return nil, fmt.Errorf("%w: status %d", ErrUnreachable, status)
	}
	s := &sseSession{c: c, creds: t.Credentials, cancel: cancel, pending: map[int64]chan sseAnswer{}}
	r := newSSEReader(resp.Body, c.opts.MaxResponseBytes)
	// The first event names the endpoint requests go to.
	type first struct {
		ev  sseEvent
		err error
	}
	fc := make(chan first, 1)
	go func() {
		for {
			ev, err := r.next()
			if err != nil || ev.Name == "endpoint" {
				fc <- first{ev, err}
				return
			}
		}
	}()
	select {
	case f := <-fc:
		if f.err != nil {
			resp.Body.Close()
			cancel()
			return nil, fmt.Errorf("%w: no endpoint event: %v", ErrUnreachable, f.err)
		}
		ep, err := base.Parse(strings.TrimSpace(f.ev.Data))
		if err != nil || ep.Host != base.Host || ep.Scheme != base.Scheme {
			resp.Body.Close()
			cancel()
			return nil, fmt.Errorf("%w: the endpoint event names another host", ErrUnreachable)
		}
		s.endpoint = ep.String()
	case <-ctx.Done():
		resp.Body.Close()
		cancel()
		return nil, ctx.Err()
	}
	go s.readLoop(r, resp.Body)
	return s, nil
}

// doWithCtx is hc.Do that also gives up when ctx ends: the request itself
// lives on the stream's own context.
func doWithCtx(ctx context.Context, cancel context.CancelFunc, hc *http.Client, req *http.Request) (*http.Response, error) {
	type out struct {
		r   *http.Response
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, err := hc.Do(req)
		ch <- out{r, err}
	}()
	select {
	case o := <-ch:
		return o.r, o.err
	case <-ctx.Done():
		cancel()
		if o := <-ch; o.r != nil {
			o.r.Body.Close()
		}
		return nil, ctx.Err()
	}
}

func (s *sseSession) readLoop(r *sseReader, body io.Closer) {
	defer body.Close()
	var err error
	for {
		var ev sseEvent
		ev, err = r.next()
		if err != nil {
			break
		}
		if ev.Name != "message" && ev.Name != "" {
			continue
		}
		var env rpcEnvelope
		if json.Unmarshal([]byte(ev.Data), &env) != nil || env.Method != "" || len(env.ID) == 0 {
			continue
		}
		id, perr := strconv.ParseInt(strings.TrimSpace(string(env.ID)), 10, 64)
		if perr != nil {
			continue
		}
		s.mu.Lock()
		ch := s.pending[id]
		delete(s.pending, id)
		s.mu.Unlock()
		if ch == nil {
			continue
		}
		if e := env.err(); e != nil {
			ch <- sseAnswer{err: e}
		} else if len(env.Result) == 0 {
			ch <- sseAnswer{res: json.RawMessage(`{}`)}
		} else {
			ch <- sseAnswer{res: env.Result}
		}
	}
	if errors.Is(err, io.EOF) {
		err = fmt.Errorf("%w: the event stream ended", ErrUnreachable)
	}
	s.fail(err)
}

func (s *sseSession) fail(err error) {
	s.mu.Lock()
	if s.failed == nil {
		s.failed = err
	}
	pending := s.pending
	s.pending = map[int64]chan sseAnswer{}
	s.mu.Unlock()
	for _, ch := range pending {
		ch <- sseAnswer{err: err}
	}
}

func (s *sseSession) dead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed != nil
}

func (s *sseSession) close() {
	s.fail(ErrClosed)
	s.cancel()
}

func (s *sseSession) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := rpcID.Add(1)
	body, err := marshalRequest(id, method, params)
	if err != nil {
		return nil, err
	}
	ch := make(chan sseAnswer, 1)
	s.mu.Lock()
	if s.failed != nil {
		err := s.failed
		s.mu.Unlock()
		return nil, err
	}
	s.pending[id] = ch
	s.mu.Unlock()
	if err := s.post(ctx, body); err != nil {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return nil, err
	}
	select {
	case a := <-ch:
		return a.res, a.err
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *sseSession) notify(ctx context.Context, method string, params any) error {
	body, err := marshalRequest(0, method, params)
	if err != nil {
		return err
	}
	return s.post(ctx, body)
}

func (s *sseSession) post(ctx context.Context, body []byte) error {
	for attempt := 0; ; attempt++ {
		h, err := authHeaders(ctx, s.creds, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		for k, v := range h {
			req.Header[k] = v
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.c.hc.Do(req)
		if err != nil {
			return err
		}
		drain(resp)
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			if attempt == 0 && s.creds != nil {
				continue
			}
			return ErrNeedsAuth
		case resp.StatusCode < 200 || resp.StatusCode > 299:
			return fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
		}
		return nil
	}
}
