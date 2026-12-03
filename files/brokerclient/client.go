// Package brokerclient is the API's typed client for huddle-files, the
// broker that owns reads and writes on the shared project files export
// (docs/files-broker.md, IMM-2425). It shares the wire types with the
// broker (files/broker), maps the broker's status table to typed errors
// (errors.go) and never buffers a body: content downloads are handed back as
// the response body, uploads are streamed from the caller's reader.
//
// Timeouts depend on the call class. Metadata calls (project lifecycle,
// list, stat, mkdir, move, delete) run under MetaTimeout per attempt.
// Content and download calls have no total deadline, since a download lasts
// as long as the reader takes (the broker cuts a stalled one itself); the
// broker has StreamHeaderTimeout to start answering, and the caller's
// context ends the rest. An upload runs under UploadTimeout, a little above
// the broker's own cap on one.
//
// Only idempotent reads (list, stat, content, download) are retried, and
// only on a 503: up to MaxRetries more attempts, each after the broker's
// Retry-After (DefaultRetryAfter when it sends none), capped at
// MaxRetryWait. Writes are never retried, a transport failure is never
// retried, and nothing is retried once a body has started.
package brokerclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

// Defaults of Config.
const (
	DefaultMetaTimeout         = 10 * time.Second
	DefaultStreamHeaderTimeout = 30 * time.Second
	// DefaultUploadTimeout is above the broker's default total cap on one
	// upload (430s), so the broker's 408 arrives before the client gives up.
	DefaultUploadTimeout = 450 * time.Second
	DefaultMaxRetries    = 2
	DefaultRetryAfter    = time.Second
	DefaultMaxRetryWait  = 5 * time.Second
)

// Config configures a Client. Zero values take the defaults above.
type Config struct {
	// BaseURL is the broker's http or https base URL.
	BaseURL string
	// Token is the bearer token. Never logged.
	Token string

	MetaTimeout         time.Duration
	StreamHeaderTimeout time.Duration
	UploadTimeout       time.Duration
	// MaxRetries is the retries after the first attempt of an idempotent
	// read; a negative value means none.
	MaxRetries   int
	MaxRetryWait time.Duration

	// Transport, when set, replaces the default transport (tests).
	Transport http.RoundTripper
}

// Client talks to one broker. It is safe for concurrent use.
type Client struct {
	base    *url.URL
	token   string
	http    *http.Client
	cfg     Config
	sleep   func(ctx context.Context, d time.Duration) error
	retries int
}

var projectID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// New returns a client for cfg.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("brokerclient: base URL must be an http or https URL with a host")
	}
	if cfg.Token == "" {
		return nil, errors.New("brokerclient: token is empty")
	}
	if cfg.MetaTimeout <= 0 {
		cfg.MetaTimeout = DefaultMetaTimeout
	}
	if cfg.StreamHeaderTimeout <= 0 {
		cfg.StreamHeaderTimeout = DefaultStreamHeaderTimeout
	}
	if cfg.UploadTimeout <= 0 {
		cfg.UploadTimeout = DefaultUploadTimeout
	}
	if cfg.MaxRetryWait <= 0 {
		cfg.MaxRetryWait = DefaultMaxRetryWait
	}
	retries := cfg.MaxRetries
	switch {
	case retries == 0:
		retries = DefaultMaxRetries
	case retries < 0:
		retries = 0
	}
	rt := cfg.Transport
	if rt == nil {
		rt = &http.Transport{
			Proxy:                 nil, // in-cluster traffic never goes through a proxy
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			ResponseHeaderTimeout: cfg.StreamHeaderTimeout,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       60 * time.Second,
		}
	}
	return &Client{
		base: u, token: cfg.Token, cfg: cfg, retries: retries,
		// Never follow a redirect: a 307 or 308 would replay the request,
		// a PUT and its bearer token included, at a host the operator did
		// not configure. The redirect is returned as the answer and maps to
		// ErrInternal.
		http:  &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		sleep: sleepCtx,
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Content is a content or download answer. The caller must Close Body.
type Content struct {
	Body io.ReadCloser
	// Status is 200, or 206 for a range.
	Status int
	Header http.Header
	// MediaType is the broker's detected type (X-Huddle-Media-Type); the
	// Content-Type of the answer is always application/octet-stream.
	MediaType string
	// Size is Content-Length, -1 when unknown.
	Size int64
}

// ReadOptions are the optional headers of a content or download read.
type ReadOptions struct {
	// Range is a Range header value such as "bytes=0-99"; empty is the
	// whole file.
	Range string
	// IfRange is an If-Range value (an HTTP date); empty sends none.
	IfRange string
}

// WriteOptions are the flags of an upload.
type WriteOptions struct {
	Overwrite      bool
	ExpectedSHA256 string
	Parents        bool
}

// request is one HTTP call.
type request struct {
	method string
	path   []string // after /v1/projects/
	query  url.Values
	header http.Header
	body   io.Reader
	size   int64 // body length, -1 unknown
}

func (c *Client) newRequest(ctx context.Context, project string, r request) (*http.Request, error) {
	if !projectID.MatchString(project) {
		return nil, &Error{Kind: ErrBadRequest, Message: "project id is not a lowercase uuid"}
	}
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + "/v1/projects/" + project
	for _, seg := range r.path {
		u.Path += "/" + seg
	}
	u.RawPath = ""
	u.RawQuery = r.query.Encode()
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), r.body)
	if err != nil {
		return nil, &Error{Kind: ErrUnavailable, Err: err}
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if r.body != nil && r.size >= 0 {
		req.ContentLength = r.size
		if r.size == 0 {
			req.Body = http.NoBody
		}
	}
	return req, nil
}

// do sends r once and returns the response, or a typed error (the response
// body already closed). On success the caller owns resp.Body.
func (c *Client) do(ctx context.Context, project string, r request) (*http.Response, error) {
	req, err := c.newRequest(ctx, project, r)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Kind: ErrUnavailable, Err: err}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	e := &Error{Kind: kindOf(resp.StatusCode), Status: resp.StatusCode}
	var body broker.ErrorResponse
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body) == nil {
		e.Message = body.Error
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && n >= 0 {
			e.RetryAfter = time.Duration(n) * time.Second
		}
	}
	return nil, e
}

// doRead is do with the bounded retry of an idempotent read: a 503 is
// retried after its Retry-After, nothing else is. Each attempt gets its own
// timeout when timeout is positive; the returned cancel must be called when
// the caller is done with the response body.
func (c *Client) doRead(ctx context.Context, project string, r request, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	for attempt := 0; ; attempt++ {
		actx, cancel := ctx, context.CancelFunc(func() {})
		if timeout > 0 {
			actx, cancel = context.WithTimeout(ctx, timeout)
		}
		resp, err := c.do(actx, project, r)
		if err == nil {
			return resp, cancel, nil
		}
		cancel()
		var be *Error
		if !errors.As(err, &be) || be.Kind != ErrBusy || attempt >= c.retries {
			return nil, nil, c.classify(ctx, err)
		}
		wait := be.RetryAfter
		if wait <= 0 {
			wait = DefaultRetryAfter
		}
		wait = min(wait, c.cfg.MaxRetryWait)
		if err := c.sleep(ctx, wait); err != nil {
			return nil, nil, err
		}
	}
}

// classify turns an attempt's own deadline into ErrUnavailable while a
// cancellation of the caller's context stays as it is.
func (c *Client) classify(parent context.Context, err error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: ErrUnavailable, Err: err}
	}
	return err
}

// meta runs a metadata call (no retry unless idempotent) and decodes a JSON
// answer into out when out is not nil.
func (c *Client) meta(ctx context.Context, project string, r request, idempotent bool, out any) (*http.Response, error) {
	var resp *http.Response
	var cancel context.CancelFunc
	var err error
	if idempotent {
		resp, cancel, err = c.doRead(ctx, project, r, c.cfg.MetaTimeout)
	} else {
		actx, cn := context.WithTimeout(ctx, c.cfg.MetaTimeout)
		cancel = cn
		resp, err = c.do(actx, project, r)
		if err != nil {
			cancel()
			return nil, c.classify(ctx, err)
		}
	}
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, &Error{Kind: ErrUnavailable, Err: err}
			}
			return nil, &Error{Kind: ErrInternal, Status: resp.StatusCode, Message: "undecodable answer", Err: err}
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	}
	return resp, nil
}

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func flag(b bool) string { return strconv.FormatBool(b) }

// EnsureProject creates the project's folder if it is missing (PUT
// /v1/projects/{project}). created is false when it already existed.
func (c *Client) EnsureProject(ctx context.Context, project string) (created bool, err error) {
	var out struct {
		Created bool `json:"created"`
	}
	if _, err = c.meta(ctx, project, request{method: http.MethodPut}, false, &out); err != nil {
		return false, err
	}
	return out.Created, nil
}

// DeleteProject removes the project's folder and its tree. It is a success
// when the folder was already gone.
func (c *Client) DeleteProject(ctx context.Context, project string) error {
	_, err := c.meta(ctx, project, request{method: http.MethodDelete}, false, nil)
	return err
}

// Ensure and Remove are the lifecycle pair the project API calls
// (server.ProjectFolders).
func (c *Client) Ensure(ctx context.Context, project string) error {
	_, err := c.EnsureProject(ctx, project)
	return err
}

// Remove is DeleteProject under the lifecycle name.
func (c *Client) Remove(ctx context.Context, project string) error {
	return c.DeleteProject(ctx, project)
}

// List lists a directory ("" is the project root).
func (c *Client) List(ctx context.Context, project, path string) (*broker.ListResponse, error) {
	var out broker.ListResponse
	if _, err := c.meta(ctx, project, request{method: http.MethodGet, path: []string{"list"}, query: q("path", path)}, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stat describes one entry.
func (c *Client) Stat(ctx context.Context, project, path string) (*broker.Entry, error) {
	var out broker.Entry
	if _, err := c.meta(ctx, project, request{method: http.MethodGet, path: []string{"stat"}, query: q("path", path)}, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Content streams a file; Download is the same with Content-Disposition:
// attachment. The caller must Close the Body, which also releases the
// broker's in-flight slot.
func (c *Client) Content(ctx context.Context, project, path string, opt ReadOptions) (*Content, error) {
	return c.read(ctx, project, "content", path, opt)
}

// Download is Content for the download route.
func (c *Client) Download(ctx context.Context, project, path string, opt ReadOptions) (*Content, error) {
	return c.read(ctx, project, "download", path, opt)
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }

func (c *Client) read(ctx context.Context, project, route, path string, opt ReadOptions) (*Content, error) {
	h := http.Header{}
	if opt.Range != "" {
		h.Set("Range", opt.Range)
	}
	if opt.IfRange != "" {
		h.Set("If-Range", opt.IfRange)
	}
	// timeout 0: no total deadline; the transport's header timeout applies.
	resp, cancel, err := c.doRead(ctx, project, request{method: http.MethodGet, path: []string{route}, query: q("path", path), header: h}, 0)
	if err != nil {
		return nil, err
	}
	return &Content{
		Body: cancelBody{resp.Body, cancel}, Status: resp.StatusCode, Header: resp.Header,
		MediaType: resp.Header.Get(broker.MediaTypeHeader), Size: resp.ContentLength,
	}, nil
}

// Upload streams body to path. size is the body length, or -1 when unknown
// (sent chunked; the broker still cuts it at broker.MaxFileBytes). A known
// size over the cap is refused with ErrTooLarge before anything is sent.
// created is true for a 201, false for a replace (200). Uploads are never
// retried: body is consumed. The call is bounded by Config.UploadTimeout; a
// deadline of that kind, like any failure to get an answer, comes back as
// ErrUnavailable (the broker may or may not have stored the file), while the
// caller's own cancellation comes back as the context error. The body is
// closed if it is an io.Closer and the deadline passes.
func (c *Client) Upload(ctx context.Context, project, path string, body io.Reader, size int64, opt WriteOptions) (entry *broker.Entry, created bool, err error) {
	if size > broker.MaxFileBytes {
		return nil, false, &Error{Kind: ErrTooLarge, Message: fmt.Sprintf("%d bytes is over the %d byte cap", size, broker.MaxFileBytes)}
	}
	if body == nil {
		body, size = http.NoBody, 0
	}
	qv := q("path", path)
	if opt.Overwrite {
		qv.Set("overwrite", flag(true))
	}
	if opt.ExpectedSHA256 != "" {
		qv.Set("expectedSha256", opt.ExpectedSHA256)
	}
	if opt.Parents {
		qv.Set("parents", flag(true))
	}
	h := http.Header{"Content-Type": {"application/octet-stream"}}
	var out broker.Entry
	actx, cancel := context.WithTimeout(ctx, c.cfg.UploadTimeout)
	defer cancel()
	// A body blocked in Read cannot see the deadline, and net/http waits for
	// it before returning. Closing the body when the deadline passes wakes
	// the common sources (a pipe, a request body); the caller hands the
	// body over, as it does to http.Request.
	if cl, ok := body.(io.Closer); ok {
		stop := context.AfterFunc(actx, func() { _ = cl.Close() })
		defer stop()
	}
	resp, err := c.do(actx, project, request{method: http.MethodPut, path: []string{"content"}, query: qv, header: h, body: body, size: size})
	if err != nil {
		return nil, false, c.classify(ctx, err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, false, &Error{Kind: ErrInternal, Status: resp.StatusCode, Message: "undecodable answer", Err: err}
	}
	return &out, resp.StatusCode == http.StatusCreated, nil
}

// Mkdir creates a directory; an existing one is success.
func (c *Client) Mkdir(ctx context.Context, project, path string, parents bool) (*broker.Entry, error) {
	var out broker.Entry
	qv := q("path", path)
	if parents {
		qv.Set("parents", flag(true))
	}
	if _, err := c.meta(ctx, project, request{method: http.MethodPost, path: []string{"mkdir"}, query: qv}, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Move renames within the project.
func (c *Client) Move(ctx context.Context, project, from, to string, overwrite bool) error {
	qv := q("from", from, "to", to)
	if overwrite {
		qv.Set("overwrite", flag(true))
	}
	_, err := c.meta(ctx, project, request{method: http.MethodPost, path: []string{"move"}, query: qv}, false, nil)
	return err
}

// DeleteEntry removes a file, symlink or (with recursive) a directory.
func (c *Client) DeleteEntry(ctx context.Context, project, path string, recursive bool) error {
	qv := q("path", path)
	if recursive {
		qv.Set("recursive", flag(true))
	}
	_, err := c.meta(ctx, project, request{method: http.MethodDelete, path: []string{"entry"}, query: qv}, false, nil)
	return err
}

// ZipPreflight asks what a zip of paths would hold and whether it is over
// the broker's caps (broker.ZipPreflight.Exceeded). Each path is a file or
// directory; "" is the whole project. Retried on a 503 like any read.
func (c *Client) ZipPreflight(ctx context.Context, project string, paths []string) (*broker.ZipPreflight, error) {
	var out broker.ZipPreflight
	r := request{method: http.MethodGet, path: []string{"zip", "preflight"}, query: url.Values{"path": paths}}
	if _, err := c.meta(ctx, project, r, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Zip streams one zip of paths. A selection over the broker's caps is
// ErrTooLarge before any byte. The caller must Close the Body, which also
// releases the broker's in-flight slot; a body that ends with an error was
// cut short by the broker and is not a complete zip, whatever it holds.
func (c *Client) Zip(ctx context.Context, project string, paths []string) (*Content, error) {
	resp, cancel, err := c.doRead(ctx, project, request{method: http.MethodGet, path: []string{"zip"}, query: url.Values{"path": paths}}, 0)
	if err != nil {
		return nil, err
	}
	return &Content{Body: cancelBody{resp.Body, cancel}, Status: resp.StatusCode, Header: resp.Header, Size: resp.ContentLength}, nil
}
