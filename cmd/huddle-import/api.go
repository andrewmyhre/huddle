package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// API is the slice of the huddle-go public API this tool uses. The client/
// package has no project-create or files-write methods (it is the session
// API), so these routes are called directly here.
type API struct {
	Base   string
	Token  string // bearer token
	Cookie string // Cookie header value (a session; needed to create a project)
	Host   string
	Org    string
	HTTP   *http.Client
	Sleep  func(time.Duration)
	// Retries counts 503 retries.
	Retries int
}

// client is HTTP with redirects switched off: a redirect would carry the
// credential to wherever it points, and an API answer is never one.
func (a *API) client() *http.Client {
	c := *a.HTTP
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// StatusError is a non-2xx answer. The text never holds a credential.
type StatusError struct {
	Method, Path string
	Status       int
	Detail       string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, e.Detail)
}

// ProjectInfo is the part of the Project answer used here.
type ProjectInfo struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

func (a *API) newReq(ctx context.Context, method, p string, q url.Values, body io.Reader) (*http.Request, error) {
	u := a.Base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	if a.Cookie != "" {
		req.Header.Set("Cookie", a.Cookie)
		// A person may belong to several organizations; a project token
		// must not send this header.
		req.Header.Set("Huddle-Organization", a.Org)
	}
	if a.Host != "" {
		req.Host = a.Host
	}
	return req, nil
}

func statusErr(method, p string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var pb struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	d := ""
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &StatusError{Method: method, Path: p, Status: resp.StatusCode,
			Detail: "redirected to " + resp.Header.Get("Location") + " and not followed; check the -api URL (http vs https, trailing path)"}
	}
	if json.Unmarshal(b, &pb) == nil && (pb.Title != "" || pb.Detail != "") {
		d = pb.Title
		if pb.Detail != "" {
			d += ": " + pb.Detail
		}
	}
	return &StatusError{Method: method, Path: p, Status: resp.StatusCode, Detail: d}
}

func (a *API) sleep(d time.Duration) {
	if a.Sleep != nil {
		a.Sleep(d)
		return
	}
	time.Sleep(d)
}

// send runs one request, retrying a 503 up to three more times, waiting the
// Retry-After (capped at 10s, default 1s). mk builds the request afresh so a
// body can be reopened. The caller closes the response.
func (a *API) send(ctx context.Context, mk func() (*http.Request, error)) (*http.Response, error) {
	for try := 0; ; try++ {
		req, err := mk()
		if err != nil {
			return nil, err
		}
		resp, err := a.client().Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusServiceUnavailable || try >= 3 {
			return resp, nil
		}
		wait := time.Second
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n >= 0 {
			wait = min(time.Duration(n)*time.Second, 10*time.Second)
		}
		resp.Body.Close()
		a.Retries++
		a.sleep(wait)
	}
}

// GetProject is GET /api/v1/projects/{slug}: nil, nil when it does not exist.
func (a *API) GetProject(ctx context.Context, slug string) (*ProjectInfo, error) {
	p := "/api/v1/projects/" + url.PathEscape(slug)
	resp, err := a.send(ctx, func() (*http.Request, error) { return a.newReq(ctx, http.MethodGet, p, nil, nil) })
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, statusErr("GET", p, resp)
	}
	var out ProjectInfo
	return &out, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
}

// OwnProjects is GET /api/v1/projects: for a project token, its own project
// only (the route needs no Projects permission for a token).
func (a *API) OwnProjects(ctx context.Context) ([]ProjectInfo, error) {
	p := "/api/v1/projects"
	resp, err := a.send(ctx, func() (*http.Request, error) { return a.newReq(ctx, http.MethodGet, p, nil, nil) })
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusErr("GET", p, resp)
	}
	var out struct {
		Projects []ProjectInfo `json:"projects"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

// CreateProject is POST /api/v1/orgs/{org}/projects. A 409 means the slug is
// taken (a race with another run) and is returned as a *StatusError.
func (a *API) CreateProject(ctx context.Context, slug, name string) (*ProjectInfo, error) {
	p := "/api/v1/orgs/" + url.PathEscape(a.Org) + "/projects"
	body, _ := json.Marshal(map[string]string{"slug": slug, "name": name})
	resp, err := a.send(ctx, func() (*http.Request, error) {
		r, err := a.newReq(ctx, http.MethodPost, p, nil, bytes.NewReader(body))
		if r != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		return r, err
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return nil, statusErr("POST", p, resp)
	}
	var out ProjectInfo
	return &out, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
}

// RenameProject is PATCH /api/v1/projects/{slug} with a name.
func (a *API) RenameProject(ctx context.Context, slug, name string) error {
	p := "/api/v1/projects/" + url.PathEscape(slug)
	body, _ := json.Marshal(map[string]string{"name": name})
	resp, err := a.send(ctx, func() (*http.Request, error) {
		r, err := a.newReq(ctx, http.MethodPatch, p, nil, bytes.NewReader(body))
		if r != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		return r, err
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusErr("PATCH", p, resp)
	}
	return nil
}

// Mkdir is POST .../files/mkdir?parents=true. The server answers success for
// a directory that already exists; its 409 means a file blocks the path, so
// it is an error here.
func (a *API) Mkdir(ctx context.Context, slug, rel string) error {
	p := "/api/v1/projects/" + url.PathEscape(slug) + "/files/mkdir"
	q := url.Values{"path": {rel}, "parents": {"true"}}
	resp, err := a.send(ctx, func() (*http.Request, error) { return a.newReq(ctx, http.MethodPost, p, q, nil) })
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		return nil
	}
	return statusErr("POST", p, resp)
}

// IsFile reports whether a regular file exists at rel, by listing its parent
// (GET .../files?path=parent). An upload 409 alone does not say: a directory
// at the path, or a file where a parent should be, answers 409 as well.
func (a *API) IsFile(ctx context.Context, slug, rel string) (bool, error) {
	parent, name := "", rel
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		parent, name = rel[:i], rel[i+1:]
	}
	p := "/api/v1/projects/" + url.PathEscape(slug) + "/files"
	q := url.Values{}
	if parent != "" {
		q.Set("path", parent)
	}
	resp, err := a.send(ctx, func() (*http.Request, error) { return a.newReq(ctx, http.MethodGet, p, q, nil) })
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, statusErr("GET", p, resp)
	}
	var out struct {
		Entries []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"entries"`
		Truncated bool `json:"truncated"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&out); err != nil {
		return false, err
	}
	for _, e := range out.Entries {
		if e.Name == name {
			return e.Kind == "file", nil
		}
	}
	if out.Truncated {
		return false, errors.New("listing truncated; cannot confirm the file exists")
	}
	return false, nil
}

// Result of one file copy.
type Result int

const (
	Created Result = iota
	Replaced
	Exists
)

// ErrTooLarge is a 413 from the server.
var ErrTooLarge = errors.New("over the server's upload cap")

// Upload streams abs to rel: POST (never replaces) and, only when overwrite
// is set and the file exists, PUT overwrite=true.
func (a *API) Upload(ctx context.Context, slug, rel, abs string, size int64, overwrite bool) (Result, error) {
	p := "/api/v1/projects/" + url.PathEscape(slug) + "/files/content"
	do := func(method string, q url.Values) (*http.Response, error) {
		return a.send(ctx, func() (*http.Request, error) {
			f, err := os.Open(abs)
			if err != nil {
				return nil, err
			}
			r, err := a.newReq(ctx, method, p, q, f)
			if err != nil {
				f.Close()
				return nil, err
			}
			r.ContentLength = size
			if size == 0 {
				r.Body = http.NoBody
				f.Close()
			}
			r.Header.Set("Content-Type", "application/octet-stream")
			return r, nil
		})
	}
	resp, err := do(http.MethodPost, url.Values{"path": {rel}, "parents": {"true"}})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK:
		return Created, nil
	case http.StatusRequestEntityTooLarge:
		return 0, ErrTooLarge
	case http.StatusConflict:
		ok, err := a.IsFile(ctx, slug, rel)
		if err != nil {
			return 0, fmt.Errorf("upload answered 409 and the path could not be checked: %w", err)
		}
		if !ok {
			return 0, errors.New("upload answered 409 but no regular file is at the path (a directory, or a file where a parent should be)")
		}
		if !overwrite {
			return Exists, nil
		}
	default:
		return 0, statusErr("POST", p, resp)
	}
	resp2, err := do(http.MethodPut, url.Values{"path": {rel}, "overwrite": {"true"}})
	if err != nil {
		return 0, err
	}
	defer resp2.Body.Close()
	switch resp2.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return Replaced, nil
	case http.StatusRequestEntityTooLarge:
		return 0, ErrTooLarge
	}
	return 0, statusErr("PUT", p, resp2)
}
