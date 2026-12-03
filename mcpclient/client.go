package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Transport is the wire a server speaks.
type Transport string

const (
	// TransportHTTP is Streamable HTTP, the current MCP transport.
	TransportHTTP Transport = "http"
	// TransportSSE is the legacy HTTP+SSE transport (protocol 2024-11-05).
	TransportSSE Transport = "sse"
)

// Credentials supplies the headers that authorize a request, usually one
// Authorization header. Headers is called before each request. force is true
// on the retry after a 401: the provider must then refresh (or re-read) the
// credential rather than return the one that was just rejected. A provider
// with nothing to offer returns ErrNeedsAuth. A nil Credentials sends no
// credential. Values returned are never logged or put in an error by this
// package.
type Credentials interface {
	Headers(ctx context.Context, force bool) (http.Header, error)
}

// CredentialsFunc adapts a function to Credentials.
type CredentialsFunc func(ctx context.Context, force bool) (http.Header, error)

// Headers calls f.
func (f CredentialsFunc) Headers(ctx context.Context, force bool) (http.Header, error) {
	return f(ctx, force)
}

// Target is where and how to reach one MCP server. It is passed on every
// call, so a changed URL, transport or credential takes effect at once: a
// cached session for a different URL or transport is closed and replaced.
type Target struct {
	URL         string
	Transport   Transport
	Credentials Credentials
	// Fingerprint names what the credential is made from (the server's id,
	// auth kind, header and secret names). A cached session keeps the
	// credentials it was opened with, so a call whose Fingerprint differs
	// from the session's closes it and opens a new one: a server re-pointed
	// at another secret, or deleted and registered again, never keeps using
	// the old credential. It must carry no secret value.
	Fingerprint string
}

// Key identifies a cached session: one per project and server.
type Key struct {
	Project string
	Server  string
}

// Options configures a Client. The zero value is usable.
type Options struct {
	// CheckAddr refuses an address by returning an error. Every address a
	// host resolves to is checked before any is dialled (one refused address
	// refuses the host), and the address actually connected to is checked
	// again in the dialer, so a name that changes its answer between a check
	// and a connect (DNS rebinding) is refused. Nil refuses every address:
	// the client fails closed. The server passes CheckMCPAddr; tests may
	// pass AllowAll.
	CheckAddr func(addr netip.Addr) error
	// LookupHost resolves a host name. Nil uses the system resolver on the
	// name made absolute (a trailing dot), so search domains never apply.
	// The server passes LookupMCPHost.
	LookupHost func(ctx context.Context, host string) ([]netip.Addr, error)
	// CallTimeout bounds one ListTools or CallTool, including connecting and
	// initializing. Default 60s.
	CallTimeout time.Duration
	// MaxResponseBytes bounds one remote response (one JSON body, one SSE
	// event, or all pages of a listing together). Default 4 MiB.
	MaxResponseBytes int64
	// IdleTimeout closes a cached session unused for this long. Default 5m.
	IdleTimeout time.Duration
	// DialTimeout bounds one connect. Default 10s.
	DialTimeout time.Duration
	// MaxInFlight bounds the calls running at once across every session of
	// this Client. A call over it waits for a place until its deadline.
	// Default 64.
	MaxInFlight int
	// MaxPages bounds the pages of one listing. Default 50.
	MaxPages int
	// ClientName and ClientVersion identify this client to servers.
	ClientName, ClientVersion string
}

func (o Options) withDefaults() Options {
	if o.CheckAddr == nil {
		o.CheckAddr = func(netip.Addr) error { return errors.New("no address check is configured") }
	}
	if o.LookupHost == nil {
		o.LookupHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", strings.TrimSuffix(host, ".")+".")
		}
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = 60 * time.Second
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = 4 << 20
	}
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 5 * time.Minute
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = 10 * time.Second
	}
	if o.MaxInFlight <= 0 {
		o.MaxInFlight = 64
	}
	if o.MaxPages <= 0 {
		o.MaxPages = 50
	}
	if o.ClientName == "" {
		o.ClientName = "huddle"
	}
	if o.ClientVersion == "" {
		o.ClientVersion = "1"
	}
	return o
}

// CallResult is a tools/call result, as the remote server sent it.
type CallResult struct {
	// Content is the JSON array of content blocks, verbatim; "[]" if absent.
	Content json.RawMessage
	// IsError is the result's isError: the tool ran and failed.
	IsError bool
	// Structured is structuredContent, verbatim; nil if absent.
	Structured json.RawMessage
}

// Client is safe for concurrent use.
type Client struct {
	opts Options
	hc   *http.Client
	base context.Context
	stop context.CancelFunc
	// sem has a slot per call allowed in flight.
	sem chan struct{}

	mu      sync.Mutex
	entries map[Key]*entry
	closed  bool
}

type entry struct {
	mu       sync.Mutex // held while creating the session
	sess     session
	url      string
	trans    Transport
	fp       string
	inflight int
	last     time.Time
	timer    *time.Timer
}

// session is one initialized MCP session over one transport.
type session interface {
	// request sends one JSON-RPC request and returns its result.
	request(ctx context.Context, method string, params any) (json.RawMessage, error)
	// notify sends one notification.
	notify(ctx context.Context, method string, params any) error
	dead() bool
	close()
}

// errSessionExpired says the server no longer knows the session.
var errSessionExpired = errors.New("mcpclient: session expired")

// SafeTransport is the transport every call of a Client goes through, for any
// other HTTP client that must be as careful: no proxy, each name resolved
// through opts.LookupHost, every answer checked with opts.CheckAddr, and the
// checked address dialled itself (so the name is never resolved a second time
// and a rebinding answer cannot be dialled), with the same check repeated on
// the address actually connected to. Only opts' CheckAddr, LookupHost,
// DialTimeout and CallTimeout are used.
func SafeTransport(opts Options) *http.Transport {
	opts = opts.withDefaults()
	check := opts.CheckAddr
	dialer := &net.Dialer{
		Timeout: opts.DialTimeout,
		// Control runs with the address of every connect attempt: the final
		// guard on the address really connected to.
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrForbiddenAddr, err)
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return fmt.Errorf("%w: not an IP", ErrForbiddenAddr)
			}
			if err := check(ip); err != nil {
				return fmt.Errorf("%w: %v", ErrForbiddenAddr, err)
			}
			return nil
		},
	}
	// dial resolves the host through LookupHost, checks every answer, and
	// dials one of the checked addresses itself, so the name is never
	// resolved a second time by the dialer.
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		var addrs []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			addrs = []netip.Addr{ip}
		} else if addrs, err = opts.LookupHost(ctx, host); err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("%w: the host has no address", ErrUnreachable)
		}
		for _, a := range addrs {
			if err := check(a); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrForbiddenAddr, err)
			}
		}
		var last error
		for _, a := range addrs {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSHandshakeTimeout:   opts.DialTimeout,
		ResponseHeaderTimeout: opts.CallTimeout,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
	}
}

// New returns a Client.
func New(opts Options) *Client {
	opts = opts.withDefaults()
	tr := SafeTransport(opts)
	base, stop := context.WithCancel(context.Background())
	return &Client{
		opts: opts,
		hc: &http.Client{
			Transport: tr,
			// A redirect could point anywhere, and carries the credential.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: base, stop: stop,
		sem:     make(chan struct{}, opts.MaxInFlight),
		entries: map[Key]*entry{},
	}
}

// ListTools returns the JSON array of every tool of the server, following
// pagination, each tool object verbatim.
func (c *Client) ListTools(ctx context.Context, key Key, t Target) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.run(ctx, key, t, func(ctx context.Context, s session) error {
		var tools []json.RawMessage
		var total int64
		cursor := ""
		for page := 0; ; page++ {
			if page >= c.opts.MaxPages {
				return fmt.Errorf("%w: more than %d pages of tools", ErrUnreachable, c.opts.MaxPages)
			}
			params := map[string]any{}
			if cursor != "" {
				params["cursor"] = cursor
			}
			raw, err := s.request(ctx, "tools/list", params)
			if err != nil {
				return err
			}
			var res struct {
				Tools      []json.RawMessage `json:"tools"`
				NextCursor string            `json:"nextCursor"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("%w: bad tools/list result: %v", ErrUnreachable, err)
			}
			for _, tl := range res.Tools {
				total += int64(len(tl))
			}
			if total > c.opts.MaxResponseBytes {
				return ErrTooLarge
			}
			tools = append(tools, res.Tools...)
			if res.NextCursor == "" || res.NextCursor == cursor {
				break
			}
			cursor = res.NextCursor
		}
		if tools == nil {
			tools = []json.RawMessage{}
		}
		b, err := json.Marshal(tools)
		if err != nil {
			return err
		}
		out = b
		return nil
	})
	return out, err
}

// CallTool calls one tool. args is a JSON object, nil or empty for none.
func (c *Client) CallTool(ctx context.Context, key Key, t Target, tool string, args json.RawMessage) (*CallResult, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return nil, errors.New("mcpclient: arguments are not valid JSON")
	}
	var out *CallResult
	err := c.run(ctx, key, t, func(ctx context.Context, s session) error {
		raw, err := s.request(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
		if err != nil {
			return err
		}
		var res struct {
			Content    json.RawMessage `json:"content"`
			IsError    bool            `json:"isError"`
			Structured json.RawMessage `json:"structuredContent"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("%w: bad tools/call result: %v", ErrUnreachable, err)
		}
		if len(res.Content) == 0 || string(res.Content) == "null" {
			res.Content = json.RawMessage(`[]`)
		}
		if string(res.Structured) == "null" {
			res.Structured = nil
		}
		out = &CallResult{Content: res.Content, IsError: res.IsError, Structured: res.Structured}
		return nil
	})
	return out, err
}

// run gets (or creates) the session for key and runs fn on it under the
// per-call deadline. A session the server dropped is replaced and fn retried
// once.
func (c *Client) run(ctx context.Context, key Key, t Target, fn func(context.Context, session) error) error {
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return mapErr(ctx, ctx.Err())
	}
	for attempt := 0; ; attempt++ {
		e, s, err := c.acquire(ctx, key, t)
		if err != nil {
			return mapErr(ctx, err)
		}
		err = fn(ctx, s)
		c.release(key, e, s)
		if errors.Is(err, errSessionExpired) && attempt == 0 {
			continue
		}
		if errors.Is(err, errSessionExpired) {
			err = fmt.Errorf("%w: session kept expiring", ErrUnreachable)
		}
		return mapErr(ctx, err)
	}
}

func mapErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrCredentialBusy) || errors.Is(err, ErrTooLarge) ||
		errors.Is(err, ErrForbiddenAddr) || errors.Is(err, ErrClosed) {
		return err
	}
	var rpc *RPCError
	if errors.As(err, &rpc) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreachable) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrUnreachable, err)
}

func (c *Client) acquire(ctx context.Context, key Key, t Target) (*entry, session, error) {
	if t.Transport == "" {
		t.Transport = TransportHTTP
	}
	if t.Transport != TransportHTTP && t.Transport != TransportSSE {
		return nil, nil, fmt.Errorf("mcpclient: unknown transport %q", t.Transport)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, nil, ErrClosed
	}
	e := c.entries[key]
	if e == nil {
		e = &entry{}
		c.entries[key] = e
	}
	e.inflight++
	c.mu.Unlock()

	sess, err := c.ensure(ctx, e, t)
	if err != nil {
		c.mu.Lock()
		e.inflight--
		c.mu.Unlock()
		return nil, nil, err
	}
	return e, sess, nil
}

// ensure returns e's session, opening one when there is none, it died, or it
// is for another URL or transport. It holds only e.mu, never c.mu.
func (c *Client) ensure(ctx context.Context, e *entry, t Target) (session, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil && (e.sess.dead() || e.url != t.URL || e.trans != t.Transport || e.fp != t.Fingerprint) {
		go e.sess.close()
		e.sess = nil
	}
	if e.sess == nil {
		s, err := c.open(ctx, t)
		if err != nil {
			return nil, err
		}
		e.sess, e.url, e.trans, e.fp = s, t.URL, t.Transport, t.Fingerprint
	}
	return e.sess, nil
}

// release ends one use of a session, and drops it if it died. Locks are
// taken one at a time: acquire's order is c.mu then e.mu, never both held.
func (c *Client) release(key Key, e *entry, s session) {
	if s.dead() {
		e.mu.Lock()
		if e.sess == s {
			e.sess = nil
		}
		e.mu.Unlock()
		go s.close()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e.inflight--
	e.last = time.Now()
	if e.timer == nil && !c.closed {
		e.timer = time.AfterFunc(c.opts.IdleTimeout, func() { c.sweep(key, e) })
	}
}

// sweep closes the session when it has been idle for the idle timeout, and
// otherwise looks again when it would be.
func (c *Client) sweep(key Key, e *entry) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	idle := time.Since(e.last)
	if e.inflight > 0 || idle < c.opts.IdleTimeout {
		wait := c.opts.IdleTimeout - idle
		if e.inflight > 0 || wait <= 0 {
			wait = c.opts.IdleTimeout
		}
		e.timer.Reset(wait)
		c.mu.Unlock()
		return
	}
	delete(c.entries, key)
	e.timer = nil
	c.mu.Unlock()
	e.mu.Lock()
	s := e.sess
	e.sess = nil
	e.mu.Unlock()
	if s != nil {
		s.close()
	}
}

// Sessions is how many sessions are cached.
func (c *Client) Sessions() int {
	c.mu.Lock()
	entries := make([]*entry, 0, len(c.entries))
	for _, e := range c.entries {
		entries = append(entries, e)
	}
	c.mu.Unlock()
	n := 0
	for _, e := range entries {
		e.mu.Lock()
		if e.sess != nil {
			n++
		}
		e.mu.Unlock()
	}
	return n
}

// Close closes every session and refuses further calls.
func (c *Client) Close() {
	c.mu.Lock()
	c.closed = true
	entries := c.entries
	c.entries = map[Key]*entry{}
	for _, e := range entries {
		if e.timer != nil {
			e.timer.Stop()
		}
	}
	c.mu.Unlock()
	for _, e := range entries {
		e.mu.Lock()
		s := e.sess
		e.sess = nil
		e.mu.Unlock()
		if s != nil {
			s.close()
		}
	}
	c.stop()
	c.hc.CloseIdleConnections()
}

// open connects and runs the initialize handshake.
func (c *Client) open(ctx context.Context, t Target) (session, error) {
	var s session
	var err error
	if t.Transport == TransportSSE {
		s, err = openSSE(ctx, c, t)
	} else {
		s = newHTTPSession(c, t)
	}
	if err != nil {
		return nil, err
	}
	raw, err := s.request(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": c.opts.ClientName, "version": c.opts.ClientVersion},
	})
	if err != nil {
		s.close()
		return nil, err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(raw, &init)
	if hs, ok := s.(*httpSession); ok && init.ProtocolVersion != "" {
		hs.setVersion(init.ProtocolVersion)
	}
	if err := s.notify(ctx, "notifications/initialized", nil); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

const protocolVersion = "2025-06-18"

var rpcID atomic.Int64

// rpcEnvelope is a JSON-RPC message.
type rpcEnvelope struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (e *rpcEnvelope) err() error {
	if e.Error == nil {
		return nil
	}
	return &RPCError{Code: e.Error.Code, Message: e.Error.Message}
}

func marshalRequest(id int64, method string, params any) ([]byte, error) {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != 0 {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	return json.Marshal(m)
}

// authHeaders asks creds for headers; a nil creds has none.
func authHeaders(ctx context.Context, creds Credentials, force bool) (http.Header, error) {
	if creds == nil {
		return nil, nil
	}
	h, err := creds.Headers(ctx, force)
	if err != nil {
		if errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrCredentialBusy) {
			return nil, err
		}
		// The provider's error may name a secret; say only that it failed.
		return nil, fmt.Errorf("%w: credential unavailable", ErrNeedsAuth)
	}
	return h, nil
}
