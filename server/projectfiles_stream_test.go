package server

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// streamRig is the stream route over reader with fast timings, and the grants it can revoke.
type streamRig struct {
	h     http.Handler
	api   *ProjectFilesAPI
	authz *domainGrants
}

func newStreamRig(t *testing.T, reader ProjectFileReader, reauth bool, grants ...Permission) *streamRig {
	t.Helper()
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, grants...))
	store := newMemStore()
	r := NewRouter("t", "0").WithAuth(store, authz)
	api := NewProjectFilesAPI(reader, nil)
	api.streamPoll, api.streamHeartbeat, api.streamLifetime = 20*time.Millisecond, 30*time.Millisecond, 5*time.Second
	if err := Register(r, Operation{OperationID: "stream", Method: http.MethodGet, Path: ProjectFilesStreamPath, Permission: InProject(filesRead), EventStream: true}, api.StreamFiles); err != nil {
		t.Fatal(err)
	}
	if reauth {
		if err := NewFilesStreamReauth(r.Access, store, api); err != nil {
			t.Fatal(err)
		}
	}
	return &streamRig{h: mustBuild(t, r, nil), api: api, authz: authz}
}

func streamRouter(t *testing.T, reader ProjectFileReader, grants ...Permission) http.Handler {
	return newStreamRig(t, reader, true, grants...).h
}

func TestFilesStreamNeedsProjectFilesRead(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{}
	for _, c := range []struct {
		name    string
		grants  []Permission
		project string
	}{
		{"no permission", nil, readProject},
		{"permission in another project", []Permission{filesRead}, otherProject},
	} {
		rec := serve(t, streamRouter(t, f, c.grants...), http.MethodGet, filesPath(c.project, "/stream", ""))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", c.name, rec.Code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("the broker was listed for a caller without the permission: %v", f.calls)
	}
}

func TestFilesStreamErrorsBeforeOpening(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{list: func(string, string) (*broker.ListResponse, error) {
		return nil, brokerErr(brokerclient.ErrNotFound, 404)
	}}
	rec := serve(t, streamRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, "/stream", "?path=nope"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404: %s", rec.Code, rec.Body)
	}
	rec = serve(t, streamRouter(t, nil, filesRead), http.MethodGet, filesPath(readProject, "/stream", ""))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no broker: status %d, want 503", rec.Code)
	}
}

// TestFilesStreamSendsOnChangeOnly: the first listing at once, nothing while
// the folder is unchanged, a new listing when it changes, scoped to the project and path asked.
func TestFilesStreamSendsOnChangeOnly(t *testing.T) {
	t.Parallel()
	var phase atomic.Int32
	var calls atomic.Int32
	f := &syncReader{}
	f.list = func(project, path string) (*broker.ListResponse, error) {
		calls.Add(1)
		if project != readProject || path != "docs" {
			t.Errorf("listed %s %q", project, path)
		}
		es := []broker.Entry{{Name: "a.txt", Kind: broker.KindFile, Size: 1}}
		if phase.Load() > 0 {
			es = append(es, broker.Entry{Name: "b.txt", Kind: broker.KindFile, Size: 2})
		}
		return &broker.ListResponse{Path: path, Entries: es}, nil
	}
	srv := httptest.NewServer(streamRouter(t, f, filesRead))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+filesPath(readProject, "/stream", "?path=docs"), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	var listings []string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			listings = append(listings, line)
			if len(listings) == 1 {
				// let several unchanged ticks pass: they must send nothing
				for calls.Load() < 5 {
					time.Sleep(5 * time.Millisecond)
				}
				if len(listings) != 1 {
					t.Fatal("sent while unchanged")
				}
				phase.Store(1)
			}
			if len(listings) == 2 {
				break
			}
		}
	}
	if len(listings) != 2 || strings.Contains(listings[0], "b.txt") || !strings.Contains(listings[1], "b.txt") {
		t.Fatalf("listings = %v", listings)
	}
}

// syncReader is a ProjectFileReader safe for the concurrent lists of open streams.
type syncReader struct {
	fakeReadFiles
	mu sync.Mutex
}

func (r *syncReader) List(ctx context.Context, project, path string) (*broker.ListResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.list(project, path)
}

func okReader() *syncReader { return &syncReader{fakeReadFiles: fakeReadFiles{list: okList}} }

func okList(string, string) (*broker.ListResponse, error) {
	return &broker.ListResponse{Entries: []broker.Entry{{Name: "a.txt", Kind: broker.KindFile}}}, nil
}

func openStream(t *testing.T, srv *httptest.Server) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+filesPath(readProject, "/stream", ""), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestFilesStreamsPerUserAreCapped: the cap answers 429, and a closed stream frees its slot.
func TestFilesStreamsPerUserAreCapped(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, okReader(), true, filesRead)
	rig.api.streamsPerActor = 2
	srv := httptest.NewServer(rig.h)
	defer srv.Close()
	a, b := openStream(t, srv), openStream(t, srv)
	if a.StatusCode != 200 || b.StatusCode != 200 {
		t.Fatalf("first two: %d %d", a.StatusCode, b.StatusCode)
	}
	c := openStream(t, srv)
	c.Body.Close()
	if c.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third: %d, want 429", c.StatusCode)
	}
	a.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		d := openStream(t, srv)
		d.Body.Close()
		if d.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a closed stream never freed its slot: %d", d.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.Body.Close()
}

// TestFilesStreamEndsWhenAccessIsRevoked: the heartbeat re-checks, and a withdrawn permission ends the
// stream with a non-retry unauthorized frame.
func TestFilesStreamEndsWhenAccessIsRevoked(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, okReader(), true, filesRead)
	srv := httptest.NewServer(rig.h)
	defer srv.Close()
	resp := openStream(t, srv)
	defer resp.Body.Close()
	rig.authz.set(grantsIn(readProject)) // revoked
	done := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		var all []string
		for sc.Scan() {
			all = append(all, sc.Text())
		}
		done <- strings.Join(all, "\n")
	}()
	select {
	case body := <-done:
		if !strings.Contains(body, "event: error") || !strings.Contains(body, `"reason":"unauthorized","retry":false`) {
			t.Fatalf("stream ended without the unauthorized frame: %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream outlived the revoked permission")
	}
}

func TestFilesStreamFailsClosedWithoutReauth(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, okReader(), false, filesRead)
	rec := serve(t, rig.h, http.MethodGet, filesPath(readProject, "/stream", ""))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}
