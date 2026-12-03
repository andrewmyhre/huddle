package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// limitedReader fails with ErrTooLarge when more than n bytes are read,
// rather than quietly truncating like io.LimitReader.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, ErrTooLarge
	}
	return n, err
}

// httpSession is a Streamable HTTP session.
type httpSession struct {
	c     *Client
	url   string
	creds Credentials

	mu      sync.Mutex
	id      string // Mcp-Session-Id
	version string // negotiated protocol version
	gone    bool
}

func newHTTPSession(c *Client, t Target) *httpSession {
	return &httpSession{c: c, url: t.URL, creds: t.Credentials}
}

func (s *httpSession) setVersion(v string) {
	s.mu.Lock()
	s.version = v
	s.mu.Unlock()
}

func (s *httpSession) dead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gone
}

func (s *httpSession) close() {
	s.mu.Lock()
	id, ver := s.id, s.version
	s.gone, s.id = true, ""
	s.mu.Unlock()
	if id == "" {
		return
	}
	// Best effort: tell the server the session is over.
	ctx, cancel := context.WithTimeout(s.c.base, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", id)
	if ver != "" {
		req.Header.Set("MCP-Protocol-Version", ver)
	}
	if h, err := authHeaders(ctx, s.creds, false); err == nil {
		for k, v := range h {
			req.Header[k] = v
		}
	}
	if resp, err := s.c.hc.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
}

func (s *httpSession) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := rpcID.Add(1)
	body, err := marshalRequest(id, method, params)
	if err != nil {
		return nil, err
	}
	return s.post(ctx, body, id)
}

func (s *httpSession) notify(ctx context.Context, method string, params any) error {
	body, err := marshalRequest(0, method, params)
	if err != nil {
		return err
	}
	_, err = s.post(ctx, body, 0)
	return err
}

// post sends body. wantID is the request id to wait for, 0 for a
// notification. A 401 gets one forced credential refresh and a retry.
func (s *httpSession) post(ctx context.Context, body []byte, wantID int64) (json.RawMessage, error) {
	for attempt := 0; ; attempt++ {
		h, err := authHeaders(ctx, s.creds, attempt > 0)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for k, v := range h {
			req.Header[k] = v
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		s.mu.Lock()
		sid, ver := s.id, s.version
		s.mu.Unlock()
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}
		if ver != "" {
			req.Header.Set("MCP-Protocol-Version", ver)
		}
		resp, err := s.c.hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			drain(resp)
			if attempt == 0 && s.creds != nil {
				continue
			}
			return nil, ErrNeedsAuth
		}
		res, err := s.handle(resp, sid != "", wantID)
		return res, err
	}
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
}

func (s *httpSession) handle(resp *http.Response, hadSession bool, wantID int64) (json.RawMessage, error) {
	defer resp.Body.Close()
	if v := resp.Header.Get("Mcp-Session-Id"); v != "" {
		s.mu.Lock()
		s.id = v
		s.mu.Unlock()
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && hadSession:
		s.mu.Lock()
		s.gone = true
		s.mu.Unlock()
		return nil, errSessionExpired
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		if wantID != 0 {
			return nil, fmt.Errorf("%w: no answer to a request (status %d)", ErrUnreachable, resp.StatusCode)
		}
		return nil, nil
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		// The body is not quoted: it is the remote server's text.
		return nil, fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
	}
	lim := s.c.opts.MaxResponseBytes
	if resp.ContentLength > lim {
		return nil, ErrTooLarge
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	body := &limitedReader{r: resp.Body, n: lim}
	if wantID == 0 {
		_, err := io.Copy(io.Discard, body)
		return nil, err
	}
	switch mt {
	case "text/event-stream":
		r := newSSEReader(body, lim)
		for {
			ev, err := r.next()
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = fmt.Errorf("%w: stream ended with no answer", ErrUnreachable)
				}
				return nil, err
			}
			if res, ok, err := matchEnvelope(ev.Data, wantID); ok {
				return res, err
			}
		}
	case "application/json", "":
		b, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		res, ok, err := matchEnvelope(string(b), wantID)
		if !ok {
			return nil, fmt.Errorf("%w: answer does not match the request", ErrUnreachable)
		}
		return res, err
	default:
		return nil, fmt.Errorf("%w: unexpected content type %q", ErrUnreachable, mt)
	}
}

// matchEnvelope parses one message and reports whether it is the response to
// wantID. Messages that are notifications or server requests are not.
func matchEnvelope(data string, wantID int64) (json.RawMessage, bool, error) {
	var env rpcEnvelope
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		return nil, false, nil
	}
	if env.Method != "" || len(env.ID) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(env.ID)) != strconv.FormatInt(wantID, 10) {
		return nil, false, nil
	}
	if err := env.err(); err != nil {
		return nil, true, err
	}
	if len(env.Result) == 0 {
		return json.RawMessage(`{}`), true, nil
	}
	return env.Result, true, nil
}
