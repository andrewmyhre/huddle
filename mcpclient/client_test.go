package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fake is a fake MCP server over Streamable HTTP (and, with sse set, the
// legacy HTTP+SSE transport).
type fake struct {
	t   *testing.T
	srv *httptest.Server

	sse        bool // legacy transport
	eventReply bool // answer POSTs as text/event-stream (http transport)
	token      string
	pageSize   int
	bigText    int           // size of a tools/call text answer
	delay      time.Duration // before answering tools/call
	expireOnce atomic.Bool   // answer the next session request with 404
	chunked    bool          // flush before writing, so there is no Content-Length
	silentCall bool          // legacy transport: accept tools/call and never answer
	endpoint   string        // legacy transport: the endpoint event's data, if set

	mu         sync.Mutex
	inits      int
	listCalls  int
	callArgs   []string
	deletes    int
	authSeen   []string
	streams    map[string]chan string // legacy: session -> events
	sessionSeq int
}

func newFake(t *testing.T, mod func(*fake)) *fake {
	f := &fake{t: t, token: "tok1", streams: map[string]chan string{}}
	if mod != nil {
		mod(f)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) tools() []map[string]any {
	var out []map[string]any
	for i := 0; i < 5; i++ {
		out = append(out, map[string]any{"name": fmt.Sprintf("tool%d", i), "description": "d", "inputSchema": map[string]any{"type": "object", "x-extra": i}})
	}
	return out
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.authSeen = append(f.authSeen, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
		w.WriteHeader(401)
		return
	}
	if f.sse && r.Method == http.MethodGet {
		f.serveStream(w, r)
		return
	}
	if r.Method == http.MethodDelete {
		f.mu.Lock()
		f.deletes++
		f.mu.Unlock()
		w.WriteHeader(200)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.Unmarshal(body, &req)
	if len(req.ID) == 0 {
		w.WriteHeader(202)
		return
	}
	if r.Header.Get("Mcp-Session-Id") != "" && f.expireOnce.CompareAndSwap(true, false) {
		w.WriteHeader(404)
		return
	}
	var result any
	switch req.Method {
	case "initialize":
		f.mu.Lock()
		f.inits++
		f.sessionSeq++
		sid := fmt.Sprintf("sess%d", f.sessionSeq)
		f.mu.Unlock()
		if !f.sse {
			w.Header().Set("Mcp-Session-Id", sid)
		}
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake"}}
	case "tools/list":
		f.mu.Lock()
		f.listCalls++
		f.mu.Unlock()
		var p struct{ Cursor string }
		_ = json.Unmarshal(req.Params, &p)
		all := f.tools()
		start := 0
		if p.Cursor != "" {
			fmt.Sscanf(p.Cursor, "c%d", &start)
		}
		end := len(all)
		res := map[string]any{}
		if f.pageSize > 0 && start+f.pageSize < len(all) {
			end = start + f.pageSize
			res["nextCursor"] = fmt.Sprintf("c%d", end)
		}
		res["tools"] = all[start:end]
		result = res
	case "tools/call":
		if f.silentCall {
			w.WriteHeader(202)
			return
		}
		var p struct {
			Name      string
			Arguments json.RawMessage
		}
		_ = json.Unmarshal(req.Params, &p)
		f.mu.Lock()
		f.callArgs = append(f.callArgs, p.Name+" "+string(p.Arguments))
		f.mu.Unlock()
		if f.delay > 0 {
			select {
			case <-time.After(f.delay):
			case <-r.Context().Done():
				return
			}
		}
		text := "hello"
		if f.bigText > 0 {
			text = strings.Repeat("x", f.bigText)
		}
		result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": p.Name == "fail",
			"structuredContent": map[string]any{"n": 1}}
	default:
		f.reply(w, r, req.ID, nil, map[string]any{"code": -32601, "message": "no such method"})
		return
	}
	f.reply(w, r, req.ID, result, nil)
}

func (f *fake) reply(w http.ResponseWriter, r *http.Request, id json.RawMessage, result any, rpcErr any) {
	env := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if rpcErr != nil {
		env["error"] = rpcErr
	} else {
		env["result"] = result
	}
	b, _ := json.Marshal(env)
	if f.sse {
		sid := r.URL.Query().Get("s")
		f.mu.Lock()
		ch := f.streams[sid]
		f.mu.Unlock()
		ch <- string(b)
		w.WriteHeader(202)
		return
	}
	if f.eventReply {
		w.Header().Set("Content-Type", "text/event-stream")
		// A notification first, then the answer.
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if f.chunked {
		w.(http.Flusher).Flush()
	}
	w.Write(b)
}

func (f *fake) serveStream(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.sessionSeq++
	sid := fmt.Sprintf("s%d", f.sessionSeq)
	ch := make(chan string, 16)
	f.streams[sid] = ch
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	fl := w.(http.Flusher)
	ep := "/messages?s=" + sid
	if f.endpoint != "" {
		ep = f.endpoint
	}
	fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", ep)
	fl.Flush()
	for {
		select {
		case m := <-ch:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", m)
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func creds(f *fake) (Credentials, *atomic.Int32) {
	var forced atomic.Int32
	cur := "tok0" // stale until refreshed
	return CredentialsFunc(func(ctx context.Context, force bool) (http.Header, error) {
		if force {
			forced.Add(1)
			cur = f.token
		}
		return http.Header{"Authorization": {"Bearer " + cur}}, nil
	}), &forced
}

func newClient(o Options) *Client {
	o.CheckAddr = AllowAll
	c := New(o)
	return c
}

var key = Key{Project: "p", Server: "s"}

func TestListAndCallHTTP(t *testing.T) {
	for _, mode := range []string{"json", "events"} {
		t.Run(mode, func(t *testing.T) {
			f := newFake(t, func(f *fake) { f.eventReply = mode == "events"; f.token = "" })
			c := newClient(Options{})
			defer c.Close()
			tg := Target{URL: f.srv.URL}
			raw, err := c.ListTools(context.Background(), key, tg)
			if err != nil {
				t.Fatal(err)
			}
			var tools []map[string]any
			if err := json.Unmarshal(raw, &tools); err != nil || len(tools) != 5 {
				t.Fatalf("tools = %s, %v", raw, err)
			}
			// Verbatim: an unknown schema keyword survives.
			if !strings.Contains(string(raw), `"x-extra":3`) {
				t.Fatalf("schema not verbatim: %s", raw)
			}
			res, err := c.CallTool(context.Background(), key, tg, "echo", json.RawMessage(`{"a":1}`))
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError || !strings.Contains(string(res.Content), `"hello"`) || string(res.Structured) != `{"n":1}` {
				t.Fatalf("result = %+v", res)
			}
			bad, _ := c.CallTool(context.Background(), key, tg, "fail", nil)
			if !bad.IsError {
				t.Fatal("isError lost")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.inits != 1 {
				t.Fatalf("session not reused: %d initializes", f.inits)
			}
			if f.callArgs[0] != `echo {"a":1}` || f.callArgs[1] != `fail {}` {
				t.Fatalf("args = %q", f.callArgs)
			}
		})
	}
}

func TestPagination(t *testing.T) {
	f := newFake(t, func(f *fake) { f.pageSize = 2; f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	raw, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var tools []map[string]any
	_ = json.Unmarshal(raw, &tools)
	if len(tools) != 5 || tools[4]["name"] != "tool4" {
		t.Fatalf("tools = %s", raw)
	}
	if f.listCalls != 3 {
		t.Fatalf("list calls = %d, want 3", f.listCalls)
	}
}

func TestPaginationBounded(t *testing.T) {
	f := newFake(t, func(f *fake) { f.pageSize = 1; f.token = "" })
	c := newClient(Options{MaxPages: 2})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v", err)
	}
}

func TestRefreshOn401(t *testing.T) {
	for _, tr := range []Transport{TransportHTTP, TransportSSE} {
		t.Run(string(tr), func(t *testing.T) {
			f := newFake(t, func(f *fake) { f.sse = tr == TransportSSE; f.token = "good" })
			cr, forced := creds(f)
			c := newClient(Options{})
			defer c.Close()
			raw, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL, Transport: tr, Credentials: cr})
			if err != nil || !strings.Contains(string(raw), "tool0") {
				t.Fatalf("list = %s, %v", raw, err)
			}
			// Refreshed once, and the retry then carried on: later requests
			// reuse the refreshed credential (cur stays refreshed).
			if forced.Load() != 1 {
				t.Fatalf("forced refreshes = %d, want 1", forced.Load())
			}
		})
	}
}

func TestSecond401IsNeedsAuth(t *testing.T) {
	for _, tr := range []Transport{TransportHTTP, TransportSSE} {
		t.Run(string(tr), func(t *testing.T) {
			f := newFake(t, func(f *fake) { f.sse = tr == TransportSSE; f.token = "never" })
			var forced atomic.Int32
			cr := CredentialsFunc(func(ctx context.Context, force bool) (http.Header, error) {
				if force {
					forced.Add(1)
				}
				return http.Header{"Authorization": {"Bearer wrong"}}, nil
			})
			c := newClient(Options{})
			defer c.Close()
			_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL, Transport: tr, Credentials: cr})
			if !errors.Is(err, ErrNeedsAuth) {
				t.Fatalf("err = %v", err)
			}
			if forced.Load() != 1 {
				t.Fatalf("forced = %d, want exactly one retry", forced.Load())
			}
			if c.Sessions() != 0 {
				t.Fatal("a failed session was cached")
			}
		})
	}
}

func TestNoCredentialsIs401NeedsAuth(t *testing.T) {
	f := newFake(t, nil)
	c := newClient(Options{})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL})
	if !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("err = %v", err)
	}
}

func TestCredentialErrorIsRedacted(t *testing.T) {
	f := newFake(t, nil)
	cr := CredentialsFunc(func(context.Context, bool) (http.Header, error) {
		return nil, errors.New("vault says secret-value-123")
	})
	c := newClient(Options{})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL, Credentials: cr})
	if !errors.Is(err, ErrNeedsAuth) || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("err = %v", err)
	}
}

func TestOversize(t *testing.T) {
	for _, mode := range []string{"json", "events"} {
		t.Run(mode, func(t *testing.T) {
			f := newFake(t, func(f *fake) { f.bigText = 10000; f.token = ""; f.eventReply = mode == "events" })
			c := newClient(Options{MaxResponseBytes: 2000})
			defer c.Close()
			_, err := c.CallTool(context.Background(), key, Target{URL: f.srv.URL}, "echo", nil)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// No Content-Length, so only the reader's own limit can stop an oversize body.
func TestOversizeWithoutContentLength(t *testing.T) {
	f := newFake(t, func(f *fake) { f.bigText = 10000; f.token = ""; f.chunked = true })
	c := newClient(Options{MaxResponseBytes: 2000})
	defer c.Close()
	_, err := c.CallTool(context.Background(), key, Target{URL: f.srv.URL}, "echo", nil)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// A call past the Client-wide cap waits for a place and gives up at its
// deadline without reaching the server.
func TestGlobalInFlightCap(t *testing.T) {
	f := newFake(t, func(f *fake) { f.delay = 600 * time.Millisecond; f.token = "" })
	c := newClient(Options{MaxInFlight: 1})
	defer c.Close()
	tg := Target{URL: f.srv.URL}
	if _, err := c.ListTools(context.Background(), key, tg); err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := c.CallTool(context.Background(), key, tg, "slow", nil)
		first <- err
	}()
	waitFor(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.callArgs) == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := c.CallTool(ctx, Key{"p", "other"}, tg, "second", nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("second call err = %v, want ErrTimeout", err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.callArgs) != 1 {
		t.Fatalf("the server saw %d calls, want only the first: %q", len(f.callArgs), f.callArgs)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestSSEEndpointOnAnotherHostRefused(t *testing.T) {
	other := newFake(t, func(f *fake) { f.token = "" })
	f := newFake(t, func(f *fake) { f.sse = true; f.token = ""; f.endpoint = other.srv.URL + "/messages" })
	c := newClient(Options{})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL + "/sse", Transport: TransportSSE})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v", err)
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	if len(other.authSeen) != 0 {
		t.Fatalf("the other host got %d requests", len(other.authSeen))
	}
}

// The answer never arrives on the stream, though every HTTP response has
// already come back, so only the per-call deadline can end the wait.
func TestTimeoutWhenAnswerNeverComes(t *testing.T) {
	f := newFake(t, func(f *fake) { f.sse = true; f.token = ""; f.silentCall = true })
	c := newClient(Options{CallTimeout: 300 * time.Millisecond})
	defer c.Close()
	start := time.Now()
	bound, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.CallTool(bound, key, Target{URL: f.srv.URL + "/sse", Transport: TransportSSE}, "echo", nil)
	if !errors.Is(err, ErrTimeout) || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestTimeout(t *testing.T) {
	f := newFake(t, func(f *fake) { f.delay = 2 * time.Second; f.token = "" })
	c := newClient(Options{CallTimeout: 150 * time.Millisecond})
	defer c.Close()
	start := time.Now()
	_, err := c.CallTool(context.Background(), key, Target{URL: f.srv.URL}, "echo", nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("deadline not enforced: %v", time.Since(start))
	}
}

func TestCallerCancelIsNotTimeout(t *testing.T) {
	f := newFake(t, func(f *fake) { f.delay = 2 * time.Second; f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	_, err := c.CallTool(ctx, key, Target{URL: f.srv.URL}, "echo", nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestSSETransport(t *testing.T) {
	f := newFake(t, func(f *fake) { f.sse = true; f.token = ""; f.pageSize = 3 })
	c := newClient(Options{})
	defer c.Close()
	tg := Target{URL: f.srv.URL + "/sse", Transport: TransportSSE}
	raw, err := c.ListTools(context.Background(), key, tg)
	if err != nil || !strings.Contains(string(raw), "tool4") {
		t.Fatalf("list = %s, %v", raw, err)
	}
	res, err := c.CallTool(context.Background(), key, tg, "echo", json.RawMessage(`{"q":"z"}`))
	if err != nil || !strings.Contains(string(res.Content), "hello") {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if c.Sessions() != 1 {
		t.Fatalf("sessions = %d", c.Sessions())
	}
}

func TestSessionExpiredIsReopened(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	tg := Target{URL: f.srv.URL}
	if _, err := c.ListTools(context.Background(), key, tg); err != nil {
		t.Fatal(err)
	}
	f.expireOnce.Store(true)
	if _, err := c.CallTool(context.Background(), key, tg, "echo", nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inits != 2 {
		t.Fatalf("initializes = %d, want 2", f.inits)
	}
}

func TestSessionCachePerKeyAndTargetChange(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	f2 := newFake(t, func(f *fake) { f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	ctx := context.Background()
	c.ListTools(ctx, key, Target{URL: f.srv.URL})
	c.ListTools(ctx, Key{"p2", "s"}, Target{URL: f.srv.URL})
	if f.inits != 2 || c.Sessions() != 2 {
		t.Fatalf("inits=%d sessions=%d, want a session per key", f.inits, c.Sessions())
	}
	// The same key at a new URL replaces the session.
	c.ListTools(ctx, key, Target{URL: f2.srv.URL})
	if f2.inits != 1 {
		t.Fatalf("new URL did not open a session: %d", f2.inits)
	}
}

// A session keeps the credentials it was opened with, so a changed
// fingerprint (another secret, a re-registered server) opens a new one.
func TestFingerprintChangeReopensTheSession(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	ctx := context.Background()
	for _, fp := range []string{"a", "a", "b", "b"} {
		if _, err := c.ListTools(ctx, key, Target{URL: f.srv.URL, Fingerprint: fp}); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inits != 2 {
		t.Fatalf("initializes = %d, want 2 (a reused, b a new session)", f.inits)
	}
}

func TestIdleClose(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	c := newClient(Options{IdleTimeout: 80 * time.Millisecond})
	defer c.Close()
	if _, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL}); err != nil {
		t.Fatal(err)
	}
	if c.Sessions() != 1 {
		t.Fatal("not cached")
	}
	deadline := time.Now().Add(3 * time.Second)
	for c.Sessions() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c.Sessions() != 0 {
		t.Fatal("idle session not closed")
	}
	// The server was told.
	for i := 0; i < 100; i++ {
		f.mu.Lock()
		d := f.deletes
		f.mu.Unlock()
		if d == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no DELETE sent on close")
}

func TestSSRFHookRefusesAtConnect(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	var seen atomic.Value
	c := New(Options{
		CheckAddr: func(ip netip.Addr) error {
			seen.Store(ip.String())
			return errors.New("private")
		},
		// The host's name is resolved by the hook (CI's resolver has no
		// "localhost.").
		LookupHost: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	})
	defer c.Close()
	// "localhost" resolves at dial time, so the hook sees the address.
	u := strings.Replace(f.srv.URL, "127.0.0.1", "localhost", 1)
	_, err := c.ListTools(context.Background(), key, Target{URL: u})
	if !errors.Is(err, ErrForbiddenAddr) {
		t.Fatalf("err = %v", err)
	}
	if s, _ := seen.Load().(string); s != "127.0.0.1" && s != "::1" {
		t.Fatalf("hook saw %q, want the resolved address", s)
	}
}

func TestDefaultRefusesEverything(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	c := New(Options{})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: f.srv.URL})
	if !errors.Is(err, ErrForbiddenAddr) {
		t.Fatalf("err = %v", err)
	}
}

// Names go through LookupHost, and the address that was checked is the one
// dialled; one refused answer refuses the host.
func TestLookupHostIsUsedAndEveryAnswerChecked(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	port := strings.TrimPrefix(f.srv.URL, "http://127.0.0.1:")
	var looked []string
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		looked = append(looked, host)
		switch host {
		case "good.example":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		case "mixed.example":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.0.0.5")}, nil
		}
		return nil, errors.New("nxdomain")
	}
	check := func(a netip.Addr) error {
		if a.Is4() && a.As4()[0] == 10 {
			return errors.New("private")
		}
		return nil
	}
	c := New(Options{CheckAddr: check, LookupHost: lookup})
	defer c.Close()
	if _, err := c.ListTools(context.Background(), key, Target{URL: "http://good.example:" + port}); err != nil {
		t.Fatalf("good: %v", err)
	}
	_, err := c.ListTools(context.Background(), Key{"p", "mixed"}, Target{URL: "http://mixed.example:" + port})
	if !errors.Is(err, ErrForbiddenAddr) {
		t.Fatalf("mixed: err = %v, want ErrForbiddenAddr", err)
	}
	if len(looked) != 2 {
		t.Fatalf("lookups = %v", looked)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	target := newFake(t, func(f *fake) { f.token = "" })
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.srv.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	c := newClient(Options{})
	defer c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: redir.URL})
	if !errors.Is(err, ErrUnreachable) || target.inits != 0 {
		t.Fatalf("err = %v, inits = %d", err, target.inits)
	}
}

func TestRPCErrorSurfaces(t *testing.T) {
	f := newFake(t, func(f *fake) { f.token = "" })
	c := newClient(Options{})
	defer c.Close()
	// A method the fake does not know is answered with a JSON-RPC error.
	e, s, err := c.acquire(context.Background(), key, Target{URL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.request(context.Background(), "nope", nil)
	c.release(key, e, s)
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != -32601 {
		t.Fatalf("err = %v", err)
	}
}

func TestClosedClient(t *testing.T) {
	c := newClient(Options{})
	c.Close()
	_, err := c.ListTools(context.Background(), key, Target{URL: "http://x"})
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}
