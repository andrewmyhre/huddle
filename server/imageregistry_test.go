package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRegistry is a RegistryChecker with a scripted answer per reference;
// a reference it was not told about exists. It records every question.
type fakeRegistry struct {
	mu    sync.Mutex
	err   map[string]error
	calls []string
	// tags is what a tag resolves to; a tag it was not told about
	// resolves to regDigest. tagErr scripts a failure per tag.
	tags   map[string]string
	tagErr map[string]error
	// resolved records every tag asked about.
	resolved []string
}

func (f *fakeRegistry) ResolveTag(_ context.Context, registry, repo, t string) (string, error) {
	tag := registry + "/" + repo + ":" + t
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, tag)
	if err := f.tagErr[tag]; err != nil {
		return "", err
	}
	if d, ok := f.tags[tag]; ok {
		return d, nil
	}
	return regDigest, nil
}

// setTag moves a tag to a digest; a nil err and empty digest leaves it alone.
func (f *fakeRegistry) setTag(tag, digest string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tags == nil {
		f.tags, f.tagErr = map[string]string{}, map[string]error{}
	}
	f.tags[tag], f.tagErr[tag] = digest, err
}

func (f *fakeRegistry) tagAsks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.resolved)
}

func (f *fakeRegistry) Exists(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ref)
	return f.err[ref]
}

func (f *fakeRegistry) set(ref string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		f.err = map[string]error{}
	}
	f.err[ref] = err
}

func (f *fakeRegistry) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// foundRegistry says every reference exists.
type foundRegistry struct{}

func (foundRegistry) Exists(context.Context, string) error { return nil }

func (foundRegistry) ResolveTag(context.Context, string, string, string) (string, error) {
	return regDigest, nil
}

const regDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// regServer is a registry that answers one repository's manifest route and
// records the requests it got.
func regServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var mu sync.Mutex
	var got []*http.Request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r)
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s, &got
}

func refAt(s *httptest.Server) string {
	return strings.TrimPrefix(s.URL, "http://") + "/huddle-go-harness-python@" + regDigest
}

// TestHTTPRegistryExists: the wire request, and each answer's meaning:
// found (with the digest, and with no digest header), not found (404, and a
// 200 for another digest) and could not run (5xx, 401, a redirect).
func TestHTTPRegistryExists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(http.ResponseWriter, *http.Request)
		want    string // "", "notfound" or "unable"
		wantErr string
	}{
		{"found with its digest", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Docker-Content-Digest", regDigest) }, "", ""},
		{"found with no digest header", func(http.ResponseWriter, *http.Request) {}, "", ""},
		{"a 200 for another digest", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("f", 64))
		}, "notfound", "sha256:fff"},
		{"404", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }, "notfound", ""},
		{"500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, "unable", "answered 500"},
		{"401", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }, "unable", "answered 401"},
		// The redirect's target answers 200 with the matching digest, so a
		// followed redirect reads as found and only an unfollowed one is
		// could-not-run.
		{"a redirect is not followed", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				w.Header().Set("Docker-Content-Digest", regDigest)
				return
			}
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}, "unable", "answered 302"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, reqs := regServer(t, tc.answer)
			err := NewHTTPRegistry("http", time.Second).Exists(context.Background(), refAt(s))
			switch tc.want {
			case "":
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
			case "notfound":
				if !errors.Is(err, ErrManifestNotFound) {
					t.Fatalf("err = %v, want ErrManifestNotFound", err)
				}
			case "unable":
				if err == nil || errors.Is(err, ErrManifestNotFound) {
					t.Fatalf("err = %v, want a could-not-run error", err)
				}
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			if len(*reqs) != 1 {
				t.Fatalf("%d requests, want 1 and no retry or redirect", len(*reqs))
			}
			r := (*reqs)[0]
			if r.Method != http.MethodHead || r.URL.Path != "/v2/huddle-go-harness-python/manifests/"+regDigest {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			for _, mt := range []string{"application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json",
				"application/vnd.docker.distribution.manifest.v2+json", "application/vnd.docker.distribution.manifest.list.v2+json"} {
				if !strings.Contains(r.Header.Get("Accept"), mt) {
					t.Errorf("Accept %q lacks %s", r.Header.Get("Accept"), mt)
				}
			}
		})
	}
}

// TestHTTPRegistryUnreachable: a closed port and a registry that never
// answers within the timeout are both could-not-run, and a timeout is not
// retried.
func TestHTTPRegistryUnreachable(t *testing.T) {
	t.Parallel()
	s, _ := regServer(t, func(http.ResponseWriter, *http.Request) {})
	ref := refAt(s)
	s.Close()
	if err := NewHTTPRegistry("http", time.Second).Exists(context.Background(), ref); err == nil || errors.Is(err, ErrManifestNotFound) {
		t.Errorf("closed port: err = %v, want a could-not-run error", err)
	}

	// A handler that holds the request until the client gives up. The check
	// must end at its own 200ms timeout, long before the 3s guard.
	slow, reqs := regServer(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	// The cancel frees a stuck request when the check fails to time out, so
	// the server's Close at cleanup is not left waiting on it.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- NewHTTPRegistry("http", 200*time.Millisecond).Exists(ctx, refAt(slow))
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, ErrManifestNotFound) {
			t.Errorf("slow registry: err = %v, want a could-not-run error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("check did not time out")
	}
	if len(*reqs) != 1 {
		t.Errorf("%d requests, want 1", len(*reqs))
	}
}

// TestHTTPRegistryScheme: the scheme is the setting's, not assumed: an
// https checker against a plain HTTP server cannot run the check.
func TestHTTPRegistryScheme(t *testing.T) {
	t.Parallel()
	s, reqs := regServer(t, func(http.ResponseWriter, *http.Request) {})
	if err := NewHTTPRegistry("https", time.Second).Exists(context.Background(), refAt(s)); err == nil {
		t.Error("an https check of a plain HTTP registry succeeded")
	}
	if err := NewHTTPRegistry("http", time.Second).Exists(context.Background(), refAt(s)); err != nil {
		t.Errorf("an http check: %v", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("%d well-formed requests reached the server, want only the http one", len(*reqs))
	}
}

// TestSplitReference: a reference that cannot be split is an error, not a
// request to a made-up host.
func TestSplitReference(t *testing.T) {
	t.Parallel()
	h, r, d, err := splitReference("192.168.77.10:30500/huddle-go-harness-x@" + regDigest)
	if err != nil || h != "192.168.77.10:30500" || r != "huddle-go-harness-x" || d != regDigest {
		t.Errorf("split = %q %q %q %v", h, r, d, err)
	}
	for _, bad := range []string{"host/repo", "repo@" + regDigest, "/repo@" + regDigest, "host/@" + regDigest} {
		if _, _, _, err := splitReference(bad); err == nil {
			t.Errorf("splitReference(%q) succeeded", bad)
		}
		if err := NewHTTPRegistry("http", time.Second).Exists(context.Background(), bad); err == nil {
			t.Errorf("Exists(%q) succeeded", bad)
		}
	}
}

// TestHTTPRegistryResolveTag (IMM-3109): the wire request for a tag, and the
// digest read from Docker-Content-Digest; a 404 is not found, and a 200
// with no usable digest, a 5xx and a redirect are could-not-run.
func TestHTTPRegistryResolveTag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(http.ResponseWriter, *http.Request)
		want    string
		notFnd  bool
		wantErr string
	}{
		{"found", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Docker-Content-Digest", regDigest) }, regDigest, false, ""},
		{"found with no digest header", func(http.ResponseWriter, *http.Request) {}, "", false, "Docker-Content-Digest"},
		{"a malformed digest", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Docker-Content-Digest", "sha256:abc") }, "", false, "Docker-Content-Digest"},
		{"404", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }, "", true, ""},
		{"500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, "", false, "answered 500"},
		{"a redirect is not followed", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }, "", false, "answered 302"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, reqs := regServer(t, tc.answer)
			got, err := NewHTTPRegistry("http", time.Second).ResolveTag(context.Background(), strings.TrimPrefix(s.URL, "http://"), "huddle-go-harness-ops", "main")
			switch {
			case tc.notFnd:
				if !errors.Is(err, ErrManifestNotFound) {
					t.Fatalf("err = %v, want ErrManifestNotFound", err)
				}
			case tc.wantErr != "":
				if err == nil || errors.Is(err, ErrManifestNotFound) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want could-not-run containing %q", err, tc.wantErr)
				}
			case err != nil || got != tc.want:
				t.Fatalf("got %q, %v, want %q", got, err, tc.want)
			}
			r := (*reqs)[0]
			if r.Method != http.MethodHead || r.URL.Path != "/v2/huddle-go-harness-ops/manifests/main" || !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
				t.Errorf("request %s %s Accept %q, want HEAD of the tag's manifest accepting the index types", r.Method, r.URL.Path, r.Header.Get("Accept"))
			}
		})
	}
	if _, err := NewHTTPRegistry("http", time.Second).ResolveTag(context.Background(), "", "huddle-go-harness-ops", "main"); err == nil {
		t.Error("a tag with no host resolved")
	}
}
