package brokerclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

const (
	proj  = "0a1b2c3d-0000-4000-8000-000000000001"
	token = "0123456789abcdef0123456789abcdef"
)

// newTest returns a client on an httptest broker running h, with the retry
// sleep recorded and instant.
func newTest(t *testing.T, h http.HandlerFunc, mod ...func(*Config)) (*Client, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := Config{BaseURL: srv.URL, Token: token}
	for _, m := range mod {
		m(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var slept []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		slept = append(slept, d)
		mu.Unlock()
		return ctx.Err()
	}
	return c, &slept
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, broker.ErrorResponse{Error: msg})
}

func TestNewValidates(t *testing.T) {
	for _, base := range []string{"", "ftp://h", "h:8081", "http://"} {
		if _, err := New(Config{BaseURL: base, Token: token}); err == nil {
			t.Errorf("New(%q) succeeded", base)
		}
	}
	if _, err := New(Config{BaseURL: "http://h:1"}); err == nil {
		t.Error("New with no token succeeded")
	}
}

// TestRequestShape: bearer token, the route and the escaped query reach the
// broker, and a base URL path prefix is kept.
func TestRequestShape(t *testing.T) {
	var got *http.Request
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		writeJSON(w, 200, broker.ListResponse{Path: "a b/c&d", Entries: []broker.Entry{{Name: "x", Kind: broker.KindFile, Size: 3}}})
	})
	c.base.Path = "/prefix/"
	out, err := c.List(context.Background(), proj, "a b/c&d")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/prefix/v1/projects/"+proj+"/list" || got.URL.Query().Get("path") != "a b/c&d" {
		t.Errorf("request = %s", got.URL)
	}
	if got.Header.Get("Authorization") != "Bearer "+token {
		t.Errorf("Authorization = %q", got.Header.Get("Authorization"))
	}
	if len(out.Entries) != 1 || out.Entries[0].Name != "x" {
		t.Errorf("list = %+v", out)
	}
}

// TestProjectIDIsChecked: a malformed id never leaves the process, so it
// cannot rewrite the route.
func TestProjectIDIsChecked(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	for _, id := range []string{"", "../x", proj + "/list", strings.ToUpper(proj), "a"} {
		if _, err := c.Stat(context.Background(), id, "f"); !errors.Is(err, ErrBadRequest) {
			t.Errorf("Stat(%q) = %v, want ErrBadRequest", id, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("%d requests reached the broker", calls.Load())
	}
}

// TestStatusMapping: each status of the broker's table is its own kind, with
// the broker's message, and no other kind.
func TestStatusMapping(t *testing.T) {
	kinds := map[int]*Kind{
		400: ErrBadRequest, 401: ErrUnauthorized, 403: ErrForbidden, 404: ErrNotFound, 408: ErrTimeout,
		409: ErrConflict, 413: ErrTooLarge, 416: ErrRangeNotSatisfiable, 422: ErrUnprocessable,
		503: ErrBusy, 500: ErrInternal, 502: ErrInternal, 418: ErrInternal,
	}
	all := []*Kind{ErrBadRequest, ErrUnauthorized, ErrForbidden, ErrNotFound, ErrTimeout, ErrConflict, ErrTooLarge,
		ErrRangeNotSatisfiable, ErrUnprocessable, ErrBusy, ErrInternal, ErrUnavailable}
	for status, want := range kinds {
		c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, status, "msg-"+http.StatusText(status)) },
			func(c *Config) { c.MaxRetries = -1 })
		err := c.Mkdir2(t, status)
		var be *Error
		if !errors.As(err, &be) || be.Status != status || !strings.HasPrefix(be.Message, "msg-") {
			t.Fatalf("status %d: err = %#v", status, err)
		}
		for _, k := range all {
			if got := errors.Is(err, k); got != (k == want) {
				t.Errorf("status %d: errors.Is(%v) = %v", status, k, got)
			}
		}
	}
}

// Mkdir2 is a helper so the mapping test reads one call.
func (c *Client) Mkdir2(t *testing.T, _ int) error {
	t.Helper()
	_, err := c.Mkdir(context.Background(), proj, "d", false)
	return err
}

// TestEveryCallMapsErrors: each method returns the typed error, not a
// decoded zero value, on a 404.
func TestEveryCallMapsErrors(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "nope") })
	ctx := context.Background()
	calls := map[string]func() error{
		"ensure":   func() error { _, err := c.EnsureProject(ctx, proj); return err },
		"delete":   func() error { return c.DeleteProject(ctx, proj) },
		"list":     func() error { _, err := c.List(ctx, proj, ""); return err },
		"stat":     func() error { _, err := c.Stat(ctx, proj, "f"); return err },
		"content":  func() error { _, err := c.Content(ctx, proj, "f", ReadOptions{}); return err },
		"download": func() error { _, err := c.Download(ctx, proj, "f", ReadOptions{}); return err },
		"upload": func() error {
			_, _, err := c.Upload(ctx, proj, "f", strings.NewReader("x"), 1, WriteOptions{})
			return err
		},
		"zip":       func() error { _, err := c.Zip(ctx, proj, []string{"f"}); return err },
		"zippreflt": func() error { _, err := c.ZipPreflight(ctx, proj, []string{"f"}); return err },
		"mkdir":     func() error { _, err := c.Mkdir(ctx, proj, "f", true); return err },
		"move":      func() error { return c.Move(ctx, proj, "a", "b", false) },
		"rmentry":   func() error { return c.DeleteEntry(ctx, proj, "f", true) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
}

// TestRetryOnlyIdempotentReadsOn503: reads retry after Retry-After and then
// succeed; writes and non-503 failures are attempted once.
func TestRetryOnlyIdempotentReadsOn503(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		call     func(c *Client) error
		wantCall int32 // attempts when the broker is busy once then fine
	}{
		{"list", func(c *Client) error { _, err := c.List(ctx, proj, ""); return err }, 2},
		{"stat", func(c *Client) error { _, err := c.Stat(ctx, proj, "f"); return err }, 2},
		{"content", func(c *Client) error {
			ct, err := c.Content(ctx, proj, "f", ReadOptions{})
			if err == nil {
				ct.Body.Close()
			}
			return err
		}, 2},
		{"download", func(c *Client) error {
			ct, err := c.Download(ctx, proj, "f", ReadOptions{})
			if err == nil {
				ct.Body.Close()
			}
			return err
		}, 2},
		{"zip", func(c *Client) error {
			ct, err := c.Zip(ctx, proj, []string{"f"})
			if err == nil {
				ct.Body.Close()
			}
			return err
		}, 2},
		{"zip preflight", func(c *Client) error { _, err := c.ZipPreflight(ctx, proj, []string{"f"}); return err }, 2},
		{"ensure", func(c *Client) error { _, err := c.EnsureProject(ctx, proj); return err }, 1},
		{"delete", func(c *Client) error { return c.DeleteProject(ctx, proj) }, 1},
		{"upload", func(c *Client) error {
			_, _, err := c.Upload(ctx, proj, "f", strings.NewReader("x"), 1, WriteOptions{})
			return err
		}, 1},
		{"mkdir", func(c *Client) error { _, err := c.Mkdir(ctx, proj, "f", false); return err }, 1},
		{"move", func(c *Client) error { return c.Move(ctx, proj, "a", "b", false) }, 1},
		{"rmentry", func(c *Client) error { return c.DeleteEntry(ctx, proj, "f", false) }, 1},
	} {
		var n atomic.Int32
		c, slept := newTest(t, func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				w.Header().Set("Retry-After", "3")
				fail(w, 503, "busy")
				return
			}
			writeJSON(w, 200, map[string]any{"name": "f", "kind": "file", "entries": []any{}})
		})
		err := tc.call(c)
		if tc.wantCall == 2 {
			if err != nil || n.Load() != 2 || len(*slept) != 1 || (*slept)[0] != 3*time.Second {
				t.Errorf("%s: err=%v attempts=%d slept=%v, want one retry after 3s", tc.name, err, n.Load(), *slept)
			}
		} else if !errors.Is(err, ErrBusy) || n.Load() != 1 || len(*slept) != 0 {
			t.Errorf("%s: err=%v attempts=%d slept=%v, want a single attempt and ErrBusy", tc.name, err, n.Load(), *slept)
		}
	}
}

// TestRetryIsBounded: a broker that stays busy is asked MaxRetries+1 times,
// each wait capped at MaxRetryWait, defaulting to a second without a header,
// and the last 503 is returned with its Retry-After.
func TestRetryIsBounded(t *testing.T) {
	var n atomic.Int32
	c, slept := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 2 {
			w.Header().Set("Retry-After", "600")
		}
		fail(w, 503, "busy")
	})
	_, err := c.Stat(context.Background(), proj, "f")
	var be *Error
	if !errors.As(err, &be) || !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != 3 {
		t.Errorf("attempts = %d, want 3 (the first and 2 retries)", n.Load())
	}
	if len(*slept) != 2 || (*slept)[0] != DefaultRetryAfter || (*slept)[1] != DefaultMaxRetryWait {
		t.Errorf("waits = %v, want [%s %s]", *slept, DefaultRetryAfter, DefaultMaxRetryWait)
	}
	if be.RetryAfter != 0 { // the last answer had no header
		t.Errorf("RetryAfter = %s", be.RetryAfter)
	}
}

func TestRetryStopsWhenContextEnds(t *testing.T) {
	var n atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); fail(w, 503, "busy") })
	ctx, cancel := context.WithCancel(context.Background())
	c.sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	_, err := c.List(ctx, proj, "")
	if !errors.Is(err, context.Canceled) || n.Load() != 1 {
		t.Errorf("err = %v after %d attempts, want context.Canceled after 1", err, n.Load())
	}
}

func TestNoRetryOnTransportFailureOrOtherStatus(t *testing.T) {
	var n atomic.Int32
	c, slept := newTest(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); fail(w, 500, "boom") })
	if _, err := c.Stat(context.Background(), proj, "f"); !errors.Is(err, ErrInternal) || n.Load() != 1 || len(*slept) != 0 {
		t.Errorf("500: err=%v attempts=%d", err, n.Load())
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	c2, err := New(Config{BaseURL: base, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Stat(context.Background(), proj, "f"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("refused connection: err = %v, want ErrUnavailable", err)
	}
	if _, err := c2.EnsureProject(context.Background(), proj); !errors.Is(err, ErrUnavailable) {
		t.Errorf("refused connection: err = %v, want ErrUnavailable", err)
	}
}

func TestEnsureAndDeleteProject(t *testing.T) {
	var methods []string
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		writeJSON(w, 201, map[string]bool{"created": true})
	})
	created, err := c.EnsureProject(context.Background(), proj)
	if err != nil || !created {
		t.Fatalf("EnsureProject = %v, %v", created, err)
	}
	if err := c.DeleteProject(context.Background(), proj); err != nil {
		t.Fatal(err)
	}
	want := []string{"PUT /v1/projects/" + proj, "DELETE /v1/projects/" + proj}
	if strings.Join(methods, "|") != strings.Join(want, "|") {
		t.Errorf("requests = %v, want %v", methods, want)
	}
}

// TestMetadataTimeout: a broker that never answers fails ErrUnavailable
// after MetaTimeout, for reads (no retry on it) and writes alike.
func TestMetadataTimeout(t *testing.T) {
	release := make(chan struct{})
	var n atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); <-release },
		func(c *Config) { c.MetaTimeout = 80 * time.Millisecond })
	t.Cleanup(func() { close(release) })
	for name, call := range map[string]func() error{
		"stat":   func() error { _, err := c.Stat(context.Background(), proj, "f"); return err },
		"ensure": func() error { _, err := c.EnsureProject(context.Background(), proj); return err },
	} {
		start := time.Now()
		err := call()
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v, want ErrUnavailable", name, err)
		}
		if d := time.Since(start); d < 70*time.Millisecond || d > 2*time.Second {
			t.Errorf("%s took %s, want about 80ms", name, d)
		}
	}
	if n.Load() != 2 {
		t.Errorf("attempts = %d, want 2 (no retry on a timeout)", n.Load())
	}
}

// TestMetadataTimeoutCoversTheBody: a broker that sends headers and stalls
// the JSON body is also cut off by MetaTimeout.
func TestMetadataTimeoutCoversTheBody(t *testing.T) {
	release := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"path":`))
		w.(http.Flusher).Flush()
		<-release
	}, func(c *Config) { c.MetaTimeout = 80 * time.Millisecond })
	t.Cleanup(func() { close(release) })
	if _, err := c.List(context.Background(), proj, ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

// TestCallerCancellationIsNotUnavailable: the caller's own cancel comes back
// as the context error, so a route can tell a gone client from a down broker.
func TestCallerCancellationIsNotUnavailable(t *testing.T) {
	release := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Stat(ctx, proj, "f"); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want the caller's deadline", err)
	}
}

// TestStreamHeaderTimeout: content has no total deadline but the broker must
// start answering within StreamHeaderTimeout.
func TestStreamHeaderTimeout(t *testing.T) {
	release := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { <-release },
		func(c *Config) { c.StreamHeaderTimeout = 80 * time.Millisecond })
	t.Cleanup(func() { close(release) })
	start := time.Now()
	_, err := c.Content(context.Background(), proj, "f", ReadOptions{})
	if !errors.Is(err, ErrUnavailable) || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %s, want ErrUnavailable after about 80ms", err, time.Since(start))
	}
}

// TestSlowDownloadIsNotCutOff: a download that takes longer than MetaTimeout
// and StreamHeaderTimeout succeeds, because only the headers are timed.
func TestSlowDownloadIsNotCutOff(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(broker.MediaTypeHeader, "text/plain")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ab"))
		w.(http.Flusher).Flush()
		time.Sleep(250 * time.Millisecond)
		_, _ = w.Write([]byte("cd"))
	}, func(c *Config) { c.MetaTimeout = 60 * time.Millisecond; c.StreamHeaderTimeout = 60 * time.Millisecond })
	ct, err := c.Content(context.Background(), proj, "f", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ct.Body.Close()
	b, err := io.ReadAll(ct.Body)
	if err != nil || string(b) != "abcd" || ct.MediaType != "text/plain" {
		t.Errorf("body = %q, %v, media %q", b, err, ct.MediaType)
	}
}

func TestRangeIsForwarded(t *testing.T) {
	var rng, ifr string
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		rng, ifr = r.Header.Get("Range"), r.Header.Get("If-Range")
		w.Header().Set("Content-Range", "bytes 0-1/4")
		w.WriteHeader(206)
		_, _ = w.Write([]byte("ab"))
	})
	ct, err := c.Content(context.Background(), proj, "f", ReadOptions{Range: "bytes=0-1", IfRange: "x"})
	if err != nil {
		t.Fatal(err)
	}
	ct.Body.Close()
	if rng != "bytes=0-1" || ifr != "x" || ct.Status != 206 || ct.Size != 2 || ct.Header.Get("Content-Range") == "" {
		t.Errorf("range %q if-range %q status %d size %d", rng, ifr, ct.Status, ct.Size)
	}
	c2, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, 416, "bad range") })
	if _, err := c2.Content(context.Background(), proj, "f", ReadOptions{Range: "bytes=99-"}); !errors.Is(err, ErrRangeNotSatisfiable) {
		t.Errorf("416: err = %v", err)
	}
}

// genReader yields n bytes and counts how many were pulled.
type genReader struct {
	n, pulled atomic.Int64
}

func (g *genReader) Read(p []byte) (int, error) {
	left := g.n.Load() - g.pulled.Load()
	if left <= 0 {
		return 0, io.EOF
	}
	k := int64(len(p))
	if k > left {
		k = left
	}
	for i := int64(0); i < k; i++ {
		p[i] = 'x'
	}
	g.pulled.Add(k)
	return int(k), nil
}

// TestUploadStreamsWithoutBuffering: a 25 MiB body is read from the caller
// as the broker consumes it. When the broker has seen its first MiB the
// reader must be nowhere near the end, which a buffered upload could not be.
func TestUploadStreamsWithoutBuffering(t *testing.T) {
	const size = broker.MaxFileBytes
	g := &genReader{}
	g.n.Store(size)
	var (
		pulledAtFirstMiB int64
		contentLength    int64
		query            string
		received         int64
	)
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		contentLength, query = r.ContentLength, r.URL.RawQuery
		buf := make([]byte, 64<<10)
		for {
			n, err := r.Body.Read(buf)
			received += int64(n)
			if pulledAtFirstMiB == 0 && received >= 1<<20 {
				pulledAtFirstMiB = g.pulled.Load()
			}
			if err != nil {
				break
			}
		}
		writeJSON(w, 201, broker.Entry{Name: "big", Kind: broker.KindFile, Size: received, SHA256: "ab"})
	})
	e, created, err := c.Upload(context.Background(), proj, "d/big", g, size, WriteOptions{Overwrite: true, Parents: true, ExpectedSHA256: "deadbeef"})
	if err != nil || !created || e.Size != size {
		t.Fatalf("Upload = %+v, %v, %v", e, created, err)
	}
	if contentLength != size {
		t.Errorf("Content-Length = %d, want %d (not chunked)", contentLength, size)
	}
	if pulledAtFirstMiB == 0 || pulledAtFirstMiB > 16<<20 {
		t.Errorf("the reader had produced %d bytes when the broker had 1 MiB; want a few MiB at most (streamed)", pulledAtFirstMiB)
	}
	for _, want := range []string{"overwrite=true", "parents=true", "path=d%2Fbig", "expectedSha256=deadbeef"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %s", query, want)
		}
	}
}

func TestUploadUnknownSizeIsChunkedAndReplaceIsNotCreated(t *testing.T) {
	var te []string
	var cl int64
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		te, cl = r.TransferEncoding, r.ContentLength
		_, _ = io.Copy(io.Discard, r.Body)
		writeJSON(w, 200, broker.Entry{Name: "f", Kind: broker.KindFile})
	})
	_, created, err := c.Upload(context.Background(), proj, "f", io.MultiReader(strings.NewReader("abc")), -1, WriteOptions{ExpectedSHA256: "h"})
	if err != nil || created {
		t.Errorf("created = %v, err = %v, want a replace", created, err)
	}
	if cl != -1 || len(te) != 1 || te[0] != "chunked" {
		t.Errorf("content length %d, transfer encoding %v, want chunked", cl, te)
	}
}

func TestUploadOverTheCapIsRefusedLocally(t *testing.T) {
	var n atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1) })
	g := &genReader{}
	g.n.Store(broker.MaxFileBytes + 1)
	_, _, err := c.Upload(context.Background(), proj, "f", g, broker.MaxFileBytes+1, WriteOptions{})
	if !errors.Is(err, ErrTooLarge) || n.Load() != 0 || g.pulled.Load() != 0 {
		t.Errorf("err = %v, requests %d, pulled %d; want ErrTooLarge and nothing sent", err, n.Load(), g.pulled.Load())
	}
	// Exactly the cap is sent.
	c2, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeJSON(w, 201, broker.Entry{Name: "f"})
	})
	g2 := &genReader{}
	g2.n.Store(broker.MaxFileBytes)
	if _, _, err := c2.Upload(context.Background(), proj, "f", g2, broker.MaxFileBytes, WriteOptions{}); err != nil {
		t.Errorf("a file of exactly the cap: %v", err)
	}
}

func TestUploadBrokerRefusalsMap(t *testing.T) {
	for status, want := range map[int]*Kind{409: ErrConflict, 413: ErrTooLarge, 408: ErrTimeout, 403: ErrForbidden} {
		c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, status, "x") })
		if _, _, err := c.Upload(context.Background(), proj, "f", strings.NewReader("abc"), 3, WriteOptions{}); !errors.Is(err, want) {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

// TestUploadTimeout: the whole upload is bounded by UploadTimeout, and the
// caller's own cancel is still reported as such.
func TestUploadTimeout(t *testing.T) {
	release := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { <-release },
		func(c *Config) { c.UploadTimeout = 80 * time.Millisecond })
	t.Cleanup(func() { close(release) })
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	_, _, err := c.Upload(context.Background(), proj, "f", pr, -1, WriteOptions{})
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

// TestDownloadStreamsWithoutBuffering: the broker writes 25 MiB; once the
// client has read its first chunk the broker must still be blocked mid-file.
func TestDownloadStreamsWithoutBuffering(t *testing.T) {
	const size = broker.MaxFileBytes
	var written atomic.Int64
	done := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		w.Header().Set("Content-Length", "26214400")
		chunk := make([]byte, 64<<10)
		for written.Load() < size {
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	})
	ct, err := c.Download(context.Background(), proj, "big", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 4096)
	if _, err := io.ReadFull(ct.Body, first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let the broker fill every buffer it can
	if w := written.Load(); w >= size || ct.Size != size {
		t.Errorf("broker wrote %d of %d (size %d) before the client read on; want it blocked mid-file", w, size, ct.Size)
	}
	n, err := io.Copy(io.Discard, ct.Body)
	if err != nil || n+4096 != size {
		t.Errorf("rest = %d, %v", n, err)
	}
	ct.Body.Close()
	<-done
}

// TestClosingBodyAbandonsDownload: Close mid-stream releases the broker's
// handler (its writes fail) rather than draining the file.
func TestClosingBodyAbandonsDownload(t *testing.T) {
	stopped := make(chan struct{})
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		chunk := make([]byte, 64<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	ct, err := c.Content(context.Background(), proj, "big", ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(ct.Body, make([]byte, 100))
	ct.Body.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the broker handler kept writing after Close")
	}
}

// TestRedirectsAreNeverFollowed: a 307 would replay a PUT and its bearer
// token at another host; the redirect is the answer, and it is an error.
func TestRedirectsAreNeverFollowed(t *testing.T) {
	var other atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1) }))
	t.Cleanup(target.Close)
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	ctx := context.Background()
	_, _, err := c.Upload(ctx, proj, "f", strings.NewReader("abc"), 3, WriteOptions{})
	if !errors.Is(err, ErrInternal) {
		t.Errorf("upload through a redirect: err = %v, want ErrInternal", err)
	}
	if _, err := c.Stat(ctx, proj, "f"); !errors.Is(err, ErrInternal) {
		t.Errorf("stat through a redirect: err = %v, want ErrInternal", err)
	}
	if err := c.DeleteProject(ctx, proj); !errors.Is(err, ErrInternal) {
		t.Errorf("delete through a redirect: err = %v, want ErrInternal", err)
	}
	if other.Load() != 0 {
		t.Errorf("the redirect target received %d requests", other.Load())
	}
}

// TestZipRequestShapeAndTooLarge: every path is sent, repeated, in order
// (the empty path too); a 413 is ErrTooLarge; the body is handed back
// unbuffered and the preflight decodes.
func TestZipRequestShapeAndTooLarge(t *testing.T) {
	var got []string
	var route string
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		route = r.URL.Path
		got = r.URL.Query()["path"]
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != "GET" {
			t.Errorf("auth %q method %s", r.Header.Get("Authorization"), r.Method)
		}
		if got[0] == "big" {
			fail(w, 413, "over")
			return
		}
		if strings.HasSuffix(route, "/preflight") {
			writeJSON(w, 200, broker.ZipPreflight{Files: 2, Bytes: 9, MaxBytes: 100, MaxEntries: 5})
			return
		}
		w.Write([]byte("PKzip"))
	})
	ctx := context.Background()
	paths := []string{"a b", "", "d/é&x=1"}
	ct, err := c.Zip(ctx, proj, paths)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(ct.Body)
	ct.Body.Close()
	if string(b) != "PKzip" || route != "/v1/projects/"+proj+"/zip" || strings.Join(got, "|") != strings.Join(paths, "|") {
		t.Fatalf("route %q paths %q body %q", route, got, b)
	}
	pf, err := c.ZipPreflight(ctx, proj, paths)
	if err != nil || pf.Files != 2 || pf.MaxBytes != 100 || route != "/v1/projects/"+proj+"/zip/preflight" {
		t.Fatalf("%+v %v %q", pf, err, route)
	}
	if _, err := c.Zip(ctx, proj, []string{"big"}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zip over cap: %v", err)
	}
	if _, err := c.ZipPreflight(ctx, "nope", paths); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad project: %v", err)
	}
}

// TestZipStreamIsNotBoundedByATotalTimeout: a zip that takes longer than the
// metadata timeout still arrives, and a cut stream surfaces as a read error.
func TestZipStreamIsNotBoundedByATotalTimeout(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("PK"))
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		w.Write([]byte("rest"))
	}, func(cfg *Config) { cfg.MetaTimeout = 50 * time.Millisecond })
	ct, err := c.Zip(context.Background(), proj, []string{""})
	if err != nil {
		t.Fatal(err)
	}
	defer ct.Body.Close()
	b, err := io.ReadAll(ct.Body)
	if err != nil || string(b) != "PKrest" {
		t.Fatalf("%q %v", b, err)
	}
	cut, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("PK"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	ct, err = cut.Zip(context.Background(), proj, []string{""})
	if err != nil {
		t.Fatal(err)
	}
	defer ct.Body.Close()
	if _, err := io.ReadAll(ct.Body); err == nil {
		t.Fatal("a stream cut by the broker read as complete")
	}
}
