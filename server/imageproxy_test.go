package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2933: the image proxy. No test touches the internet: the "image host" is
// an httptest TLS server on loopback, reached through a fake resolver, with a
// check that lets loopback through as the stand-in for a public address and
// otherwise is the real CheckMCPAddr.

var png1x1 = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa7\x9a\xa0\xa0\x00\x00\x00\x00IEND\xaeB`\x82")

const proxySession = "11111111-1111-1111-1111-111111111111"

type fakeProxySessions struct {
	err   error
	calls atomic.Int64
}

func (f *fakeProxySessions) session(_ context.Context, _, id string) (sqlc.Session, error) {
	f.calls.Add(1)
	if f.err != nil {
		return sqlc.Session{}, f.err
	}
	var u pgtype.UUID
	_ = u.Scan(id)
	return sqlc.Session{ID: u}, nil
}

// proxyRig is a proxy over a TLS image host.
type proxyRig struct {
	t        *testing.T
	api      *ImageProxyAPI
	sessions *fakeProxySessions
	logs     *observer.ObservedLogs
	srv      *httptest.Server
	hits     atomic.Int64
	last     atomic.Pointer[http.Request]
	lookups  atomic.Int64
	mu       sync.Mutex
	dns      map[string][]netip.Addr
	handler  http.HandlerFunc
	now      time.Time
	router   http.Handler
	port     string
}

func stand(a string) netip.Addr { return netip.MustParseAddr(a) }

func newProxyRig(t *testing.T, mod func(*ImageProxyOptions)) *proxyRig {
	t.Helper()
	r := &proxyRig{t: t, sessions: &fakeProxySessions{}, dns: map[string][]netip.Addr{}, now: time.Unix(1_700_000_000, 0)}
	r.handler = func(w http.ResponseWriter, _ *http.Request) { w.Write(png1x1) }
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.hits.Add(1)
		r.last.Store(q.Clone(context.Background()))
		r.handler(w, q)
	}))
	t.Cleanup(r.srv.Close)
	u, _ := url.Parse(r.srv.URL)
	r.port = u.Port()
	// The httptest certificate is valid for example.com and 127.0.0.1.
	r.dns["example.com"] = []netip.Addr{stand("127.0.0.1")}
	opts := ImageProxyOptions{
		// 127.0.0.1 stands in for a public address; everything else is the real rule.
		Check: func(a netip.Addr) error {
			if a == stand("127.0.0.1") {
				return nil
			}
			return CheckMCPAddr(a)
		},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			r.lookups.Add(1)
			r.mu.Lock()
			defer r.mu.Unlock()
			if a, ok := r.dns[strings.TrimSuffix(host, ".")]; ok {
				return a, nil
			}
			return nil, errors.New("no such host")
		},
		TLS:     r.srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		AnyPort: true,
		Now:     func() time.Time { return r.now },
	}
	if mod != nil {
		mod(&opts)
	}
	core, logs := observer.New(zap.InfoLevel)
	r.logs = logs
	r.api = NewImageProxyAPI(r.sessions, zap.New(core), opts)
	mux := chi.NewMux()
	api := humachi.New(mux, huma.DefaultConfig("t", "1"))
	huma.Register(api, huma.Operation{OperationID: "p", Method: http.MethodGet, Path: "/projects/{projectID}/image-proxy"}, r.api.Fetch)
	r.router = mux
	return r
}

func (r *proxyRig) img(path string) string { return "https://example.com:" + r.port + path }

// get calls the route as person user (empty: nobody).
func (r *proxyRig) get(user, target string) *httptest.ResponseRecorder {
	return r.getCtx(func(ctx context.Context) context.Context {
		if user == "" {
			return ctx
		}
		return notePersonalToken(ctx, &PersonalToken{User: user})
	}, target)
}

func (r *proxyRig) getCtx(wrap func(context.Context) context.Context, target string) *httptest.ResponseRecorder {
	q := url.Values{"session_id": {proxySession}, "url": {target}}
	req := httptest.NewRequest(http.MethodGet, "/projects/p1/image-proxy?"+q.Encode(), nil).WithContext(wrap(context.Background()))
	// Credentials of the caller that must never reach the image host.
	req.Header.Set("Cookie", "huddle_session=SECRETCOOKIE")
	req.Header.Set("Authorization", "Bearer SECRETTOKEN")
	rec := httptest.NewRecorder()
	r.router.ServeHTTP(rec, req)
	return rec
}

func (r *proxyRig) audit() []map[string]any {
	var out []map[string]any
	for _, e := range r.logs.FilterMessage("image proxy fetch").All() {
		out = append(out, e.ContextMap())
	}
	return out
}

func TestImageProxyServesAnImageWithTheSafeHeaders(t *testing.T) {
	r := newProxyRig(t, nil)
	rec := r.get("alice", r.img("/cat.png?q=1"))
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), png1x1) {
		t.Fatalf("status %d, body %d bytes: %s", rec.Code, rec.Body.Len(), rec.Body.String())
	}
	for h, want := range map[string]string{
		"Content-Type":            "image/png",
		"Content-Security-Policy": "default-src 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "private, max-age=300",
	} {
		if got := rec.Header().Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	// What the image host saw: a generic client, none of the caller's credentials.
	got := r.last.Load()
	if got == nil || got.URL.RawQuery != "q=1" {
		t.Fatalf("the host did not get the query: %+v", got)
	}
	if ua := got.Header.Get("User-Agent"); ua != imageProxyUserAgent {
		t.Errorf("User-Agent = %q", ua)
	}
	for _, h := range []string{"Cookie", "Authorization", "Referer", "X-Forwarded-For"} {
		if v := got.Header.Get(h); v != "" {
			t.Errorf("%s was forwarded: %q", h, v)
		}
	}
}

func TestImageProxyRefusesEveryAddressClass(t *testing.T) {
	// Each class by the address a name resolves to and, for the ones that have a
	// literal form, by a literal in the url.
	classes := map[string]string{
		"loopback":           "127.0.0.1",
		"loopback other":     "127.8.9.10",
		"unspecified":        "0.0.0.0",
		"this network":       "0.1.2.3",
		"rfc1918 10":         "10.0.0.5",
		"rfc1918 172":        "172.16.4.4",
		"rfc1918 172 top":    "172.31.255.255",
		"rfc1918 192":        "192.168.50.5",
		"cluster service":    "10.96.0.10",
		"cluster pod":        "10.0.1.2",
		"link-local":         "169.254.1.1",
		"cloud metadata":     "169.254.169.254",
		"cgnat":              "100.64.0.1",
		"cgnat top":          "100.127.255.254",
		"multicast":          "224.0.0.1",
		"reserved":           "240.0.0.1",
		"broadcast":          "255.255.255.255",
		"benchmarking":       "198.18.0.1",
		"documentation":      "192.0.2.1",
		"ipv6 loopback":      "::1",
		"ipv6 unspecified":   "::",
		"ipv6 ula":           "fc00::1",
		"ipv6 ula fd":        "fd12:3456::1",
		"ipv6 link-local":    "fe80::1",
		"ipv6 multicast":     "ff02::1",
		"mapped loopback":    "::ffff:127.0.0.1",
		"mapped rfc1918":     "::ffff:10.0.0.1",
		"mapped metadata":    "::ffff:169.254.169.254",
		"mapped cgnat":       "::ffff:100.64.0.1",
		"nat64 loopback":     "64:ff9b::7f00:1",
		"nat64 metadata":     "64:ff9b::a9fe:a9fe",
		"6to4 private":       "2002:0a00:0001::1",
		"6to4 loopback":      "2002:7f00:0001::1",
		"teredo":             "2001:0:4136:e378:8000:63bf:3fff:fdd2",
		"ipv4 compatible":    "::7f00:1",
		"site-local":         "fec0::1",
		"ipv6 documentation": "2001:db8::1",
	}
	for name, addr := range classes {
		t.Run(name+"/by name", func(t *testing.T) {
			r := newProxyRig(t, func(o *ImageProxyOptions) { o.Check = nil }) // the real rule alone
			r.dns["evil.example"] = []netip.Addr{stand(addr)}
			rec := r.get("alice", "https://evil.example/x.png")
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("%s: status %d, want 502: %s", addr, rec.Code, rec.Body.String())
			}
			if r.hits.Load() != 0 {
				t.Fatal("the image host was contacted")
			}
			if a := r.audit(); len(a) != 1 || a[0]["outcome"] != "refused_address" {
				t.Fatalf("audit = %v", a)
			}
			if strings.Contains(rec.Body.String(), addr) {
				t.Errorf("the answer names the address: %s", rec.Body.String())
			}
		})
		t.Run(name+"/by literal", func(t *testing.T) {
			r := newProxyRig(t, func(o *ImageProxyOptions) { o.Check = nil })
			host := addr
			if strings.Contains(addr, ":") {
				host = "[" + addr + "]"
			}
			rec := r.get("alice", "https://"+host+"/x.png")
			if rec.Code != http.StatusBadGateway || r.hits.Load() != 0 {
				t.Fatalf("%s: status %d hits %d", addr, rec.Code, r.hits.Load())
			}
		})
	}
	// Positive controls: the rule is not simply refusing everything.
	for _, a := range []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111"} {
		if err := CheckMCPAddr(stand(a)); err != nil {
			t.Errorf("a public address %s is refused: %v", a, err)
		}
	}
}

func TestImageProxyRefusesAHostWithOneBadAnswer(t *testing.T) {
	r := newProxyRig(t, nil)
	r.dns["example.com"] = []netip.Addr{stand("127.0.0.1"), stand("10.0.0.5")}
	rec := r.get("alice", r.img("/x.png"))
	if rec.Code != http.StatusBadGateway || r.hits.Load() != 0 {
		t.Fatalf("status %d, hits %d: a public then a private answer must refuse the host", rec.Code, r.hits.Load())
	}
}

func TestImageProxyResolvesOnceSoARebindingNameCannotSwap(t *testing.T) {
	// The first answer is public, any later one private (DNS rebinding). The
	// fetch must dial the address it checked and never ask again.
	r := newProxyRig(t, nil)
	var n atomic.Int64
	r.api = NewImageProxyAPI(r.sessions, zap.NewNop(), ImageProxyOptions{
		Check: func(a netip.Addr) error {
			if a == stand("127.0.0.1") {
				return nil
			}
			return CheckMCPAddr(a)
		},
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			if n.Add(1) == 1 {
				return []netip.Addr{stand("127.0.0.1")}, nil
			}
			return []netip.Addr{stand("10.0.0.5")}, nil
		},
		TLS: r.srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone(), AnyPort: true,
	})
	mux := chi.NewMux()
	huma.Register(humachi.New(mux, huma.DefaultConfig("t", "1")), huma.Operation{OperationID: "p", Method: http.MethodGet, Path: "/projects/{projectID}/image-proxy"}, r.api.Fetch)
	r.router = mux
	if rec := r.get("alice", r.img("/x.png")); rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if n.Load() != 1 || r.hits.Load() != 1 {
		t.Fatalf("lookups %d, hits %d, want 1 and 1", n.Load(), r.hits.Load())
	}
}

func TestImageProxyRechecksEveryRedirectHop(t *testing.T) {
	t.Run("to a private address", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.dns["internal.example"] = []netip.Addr{stand("10.0.0.5")}
		r.handler = func(w http.ResponseWriter, q *http.Request) {
			http.Redirect(w, q, "https://internal.example/secret.png", http.StatusFound)
		}
		rec := r.get("alice", r.img("/x.png"))
		if rec.Code != http.StatusBadGateway || r.hits.Load() != 1 {
			t.Fatalf("status %d hits %d, want 502 and the one hop", rec.Code, r.hits.Load())
		}
		if a := r.audit(); len(a) != 1 || a[0]["outcome"] != "refused_address" {
			t.Fatalf("audit = %v", a)
		}
	})
	t.Run("to a literal metadata address", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.handler = func(w http.ResponseWriter, q *http.Request) {
			http.Redirect(w, q, "https://169.254.169.254/latest/meta-data/", http.StatusMovedPermanently)
		}
		if rec := r.get("alice", r.img("/x.png")); rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("to plain http", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.handler = func(w http.ResponseWriter, q *http.Request) {
			http.Redirect(w, q, "http://example.com/x.png", http.StatusFound)
		}
		rec := r.get("alice", r.img("/x.png"))
		if rec.Code != http.StatusBadGateway || r.hits.Load() != 1 {
			t.Fatalf("status %d hits %d", rec.Code, r.hits.Load())
		}
		if a := r.audit(); a[0]["outcome"] != "refused_redirect" {
			t.Fatalf("audit = %v", a)
		}
	})
	t.Run("three hops are followed, a fourth is not", func(t *testing.T) {
		r := newProxyRig(t, nil)
		hops := 3
		r.handler = func(w http.ResponseWriter, q *http.Request) {
			var n int
			fmt.Sscanf(q.URL.Path, "/hop%d", &n)
			if n < hops {
				http.Redirect(w, q, fmt.Sprintf("/hop%d", n+1), http.StatusFound) // relative
				return
			}
			w.Write(png1x1)
		}
		if rec := r.get("alice", r.img("/hop0")); rec.Code != 200 {
			t.Fatalf("3 redirects: status %d: %s", rec.Code, rec.Body.String())
		}
		hops = 4
		rec := r.get("alice", r.img("/hop0"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("4 redirects: status %d, want 502", rec.Code)
		}
		if a := r.audit(); a[len(a)-1]["outcome"] != "too_many_redirects" {
			t.Fatalf("audit = %v", a)
		}
	})
}

func TestImageProxyRefusesBadBodies(t *testing.T) {
	svg := `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>1</script></svg>`
	html := "<html><script>alert(1)</script></html>"
	avif := append([]byte{0, 0, 0, 0x1c}, []byte("ftypavif\x00\x00\x00\x00avifmif1miaf")...)
	gif := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	jpeg := []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xd9")
	webp := append([]byte("RIFF\x1a\x00\x00\x00WEBPVP8 "), make([]byte, 20)...)
	big := bytes.Repeat([]byte{0}, imageProxyMaxBytes+10)
	copy(big, png1x1)
	exact := make([]byte, imageProxyMaxBytes)
	copy(exact, png1x1)

	for _, c := range []struct {
		name    string
		ctype   string // declared; never trusted
		body    []byte
		chunked bool
		length  bool // declare the Content-Length
		want    int
		media   string
		outcome string
	}{
		{"png", "application/octet-stream", png1x1, false, false, 200, "image/png", "ok"},
		{"gif", "text/plain", gif, false, false, 200, "image/gif", "ok"},
		{"jpeg", "text/html", jpeg, false, false, 200, "image/jpeg", "ok"},
		{"webp", "", webp, false, false, 200, "image/webp", "ok"},
		{"avif", "", avif, false, false, 200, "image/avif", "ok"},
		{"mp4 is not avif", "image/avif", append([]byte{0, 0, 0, 0x18}, []byte("ftypmp42\x00\x00\x00\x00mp42isom")...), false, false, 415, "", "wrong_type"},
		{"svg declared as an image", "image/png", []byte(svg), false, false, 415, "", "wrong_type"},
		{"svg declared svg", "image/svg+xml", []byte(svg), false, false, 415, "", "wrong_type"},
		{"html declared as png", "image/png", []byte(html), false, false, 415, "", "wrong_type"},
		{"empty", "image/png", nil, false, false, 415, "", "wrong_type"},
		{"png magic then script is still a png", "image/png", append(append([]byte{}, png1x1...), html...), false, false, 200, "image/png", "ok"},
		{"over the cap, length declared", "image/png", big, false, true, 413, "", "too_large"},
		{"over the cap, chunked", "image/png", big, true, false, 413, "", "too_large"},
		{"exactly the cap", "image/png", exact, false, false, 200, "image/png", "ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newProxyRig(t, nil)
			r.handler = func(w http.ResponseWriter, _ *http.Request) {
				if c.ctype != "" {
					w.Header().Set("Content-Type", c.ctype)
				}
				if c.length {
					w.Header().Set("Content-Length", strconv.Itoa(len(c.body)))
				}
				if c.chunked {
					w.(http.Flusher).Flush()
				}
				w.Write(c.body)
			}
			rec := r.get("alice", r.img("/x"))
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d: %.200s", rec.Code, c.want, rec.Body.String())
			}
			if c.media != "" && rec.Header().Get("Content-Type") != c.media {
				t.Errorf("Content-Type %q, want %q", rec.Header().Get("Content-Type"), c.media)
			}
			if c.want != 200 && rec.Body.Len() > 1000 {
				t.Errorf("a refused fetch sent %d bytes", rec.Body.Len())
			}
			if a := r.audit(); len(a) != 1 || a[0]["outcome"] != c.outcome {
				t.Errorf("audit = %v, want outcome %s", a, c.outcome)
			}
		})
	}
	t.Run("host error status", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.handler = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", 404) }
		if rec := r.get("alice", r.img("/x")); rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d", rec.Code)
		}
	})
}

func TestImageProxyUnreachableHostsAreAllTheSame(t *testing.T) {
	t.Run("a redirect with no Location", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.handler = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusFound) }
		if rec := r.get("alice", r.img("/x")); rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("a name that does not resolve reads like a refused one", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.dns["evil.example"] = []netip.Addr{stand("10.9.9.9")}
		refused := r.get("alice", "https://evil.example/x")
		missing := r.get("alice", "https://nothing.example/x")
		if refused.Code != http.StatusBadGateway || refused.Body.String() != missing.Body.String() || refused.Code != missing.Code {
			t.Fatalf("refused %d %s, unresolvable %d %s", refused.Code, refused.Body.String(), missing.Code, missing.Body.String())
		}
		if a := r.audit(); a[0]["outcome"] != "refused_address" || a[1]["outcome"] != "unreachable" {
			t.Fatalf("audit = %v", a)
		}
	})
	t.Run("a closed port", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.srv.Close()
		if rec := r.get("alice", r.img("/x")); rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("a network timeout", func(t *testing.T) {
		r := newProxyRig(t, nil)
		if e := r.api.transportError(context.Background(), timeoutErr{}); e.status != http.StatusGatewayTimeout {
			t.Fatalf("status %d", e.status)
		}
	})
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return false }

func TestSessionAPIBuildsAnImageProxy(t *testing.T) {
	if (&SessionAPI{log: zap.NewNop()}).NewImageProxy() == nil {
		t.Fatal("no proxy")
	}
}

func TestImageProxyRefusesADeclaredSizeWithoutReadingIt(t *testing.T) {
	// A host that declares 10 MiB and then stalls: refused at once on the
	// declared length, not after waiting out the timeout for the body.
	r := newProxyRig(t, nil)
	r.api.timeout = 400 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(10<<20))
		w.Write(png1x1)
		w.(http.Flusher).Flush()
		<-release
	}
	rec := r.get("alice", r.img("/big"))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413: %s", rec.Code, rec.Body.String())
	}
}

func TestImageProxyTimesOut(t *testing.T) {
	r := newProxyRig(t, nil)
	r.api.timeout = 150 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Write(png1x1[:20])
		w.(http.Flusher).Flush()
		<-release // a body that never ends
	}
	start := time.Now()
	rec := r.get("alice", r.img("/slow"))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

func TestImageProxyRefusesBadAddresses(t *testing.T) {
	for name, target := range map[string]string{
		"http":            "http://example.com/x.png",
		"ftp":             "ftp://example.com/x.png",
		"file":            "file:///etc/passwd",
		"data":            "data:image/png;base64,AAAA",
		"javascript":      "javascript:alert(1)",
		"scheme relative": "//example.com/x.png",
		"relative":        "/x.png",
		"userinfo":        "https://user:pw@example.com/x.png",
		"user only":       "https://user@example.com/x.png",
		"no host":         "https:///x.png",
		"opaque":          "https:example.com/x.png",
		"backslash":       "https://example.com\\@evil.example/x.png",
		"control":         "https://example.com/x\x00.png",
		"space":           "https://example.com/x y.png",
		"unparsable":      "https://[::1/x.png",
		"too long":        "https://example.com/" + strings.Repeat("a", imageProxyMaxURL),
	} {
		t.Run(name, func(t *testing.T) {
			r := newProxyRig(t, nil)
			rec := r.get("alice", target)
			if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 422: %.200s", rec.Code, rec.Body.String())
			}
			if r.hits.Load() != 0 || r.lookups.Load() != 0 {
				t.Fatal("something was fetched or resolved")
			}
		})
	}
	t.Run("a port other than 443", func(t *testing.T) {
		r := newProxyRig(t, func(o *ImageProxyOptions) { o.AnyPort = false })
		if rec := r.get("alice", r.img("/x.png")); rec.Code != http.StatusUnprocessableEntity || r.hits.Load() != 0 {
			t.Fatalf("status %d hits %d", rec.Code, r.hits.Load())
		}
		if _, err := r.api.parse("https://example.com:443/x.png"); err != nil {
			t.Errorf("443 refused: %v", err)
		}
		if _, err := r.api.parse("https://example.com/x.png"); err != nil {
			t.Errorf("the default port refused: %v", err)
		}
	})
}

func TestImageProxyWhoMayCall(t *testing.T) {
	t.Run("nobody is signed in", func(t *testing.T) {
		r := newProxyRig(t, nil)
		if rec := r.get("", r.img("/x.png")); rec.Code != http.StatusUnauthorized || r.hits.Load() != 0 {
			t.Fatalf("status %d hits %d", rec.Code, r.hits.Load())
		}
	})
	t.Run("a project token", func(t *testing.T) {
		r := newProxyRig(t, nil)
		rec := r.getCtx(func(ctx context.Context) context.Context {
			return context.WithValue(ctx, tokenKey{}, &Token{ID: "t1", Name: "bot", ProjectID: "p1"})
		}, r.img("/x.png"))
		if rec.Code != http.StatusForbidden || r.hits.Load() != 0 || r.sessions.calls.Load() != 0 {
			t.Fatalf("status %d hits %d session checks %d", rec.Code, r.hits.Load(), r.sessions.calls.Load())
		}
	})
	t.Run("a session the caller cannot read", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.sessions.err = errNoSuchSession()
		rec := r.get("alice", r.img("/x.png"))
		if rec.Code != http.StatusNotFound || r.hits.Load() != 0 || r.lookups.Load() != 0 {
			t.Fatalf("status %d hits %d lookups %d, want 404 and nothing fetched", rec.Code, r.hits.Load(), r.lookups.Load())
		}
		if len(r.audit()) != 0 {
			t.Error("a refused caller was audited as a fetch")
		}
	})
	t.Run("the session is looked up", func(t *testing.T) {
		r := newProxyRig(t, nil)
		r.get("alice", r.img("/x.png"))
		if r.sessions.calls.Load() != 1 {
			t.Fatalf("session checks = %d", r.sessions.calls.Load())
		}
	})
}

func TestImageProxyAuditNamesWhoSessionAndHostNeverTheQuery(t *testing.T) {
	r := newProxyRig(t, nil)
	r.get("alice", r.img("/private/path/cat.png?token=SUPERSECRET&q=leak"))
	a := r.audit()
	if len(a) != 1 {
		t.Fatalf("audit = %v", a)
	}
	e := a[0]
	if e["user"] != "alice" || e["session"] != proxySession || e["host"] != "example.com" || e["outcome"] != "ok" {
		t.Errorf("audit = %v", e)
	}
	all := fmt.Sprint(r.logs.All())
	for _, leak := range []string{"SUPERSECRET", "leak", "private/path", "cat.png", "SECRETCOOKIE", "SECRETTOKEN"} {
		if strings.Contains(all, leak) {
			t.Errorf("the log holds %q: %s", leak, all)
		}
	}
	// A failed fetch is audited too, with the host and no address.
	r.dns["evil.example"] = []netip.Addr{stand("10.1.2.3")}
	r.get("alice", "https://evil.example/x?secret=1")
	a = r.audit()
	if len(a) != 2 || a[1]["host"] != "evil.example" || a[1]["outcome"] != "refused_address" {
		t.Fatalf("audit = %v", a)
	}
	if all := fmt.Sprint(r.logs.All()); strings.Contains(all, "10.1.2.3") || strings.Contains(all, "secret=1") {
		t.Errorf("the log holds the address or query: %s", all)
	}
}

func TestImageProxyRateLimitsPerUser(t *testing.T) {
	r := newProxyRig(t, nil)
	for i := 0; i < imageProxyBurst; i++ {
		if rec := r.get("alice", r.img("/x.png")); rec.Code != 200 {
			t.Fatalf("take %d: status %d", i, rec.Code)
		}
	}
	rec := r.get("alice", r.img("/x.png"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over the burst: status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	hits := r.hits.Load()
	if rec := r.get("bob", r.img("/x.png")); rec.Code != 200 {
		t.Fatalf("another person: status %d", rec.Code)
	}
	r.now = r.now.Add(imageProxyEvery)
	if rec := r.get("alice", r.img("/x.png")); rec.Code != 200 {
		t.Fatalf("after a refill: status %d", rec.Code)
	}
	if r.hits.Load() != hits+2 {
		t.Fatalf("hits %d, want %d: a limited call must not fetch", r.hits.Load(), hits+2)
	}
}

func TestTokenBuckets(t *testing.T) {
	now := time.Unix(0, 0)
	b := newTokenBuckets(2, time.Second, func() time.Time { return now })
	if b.take("a") != 0 || b.take("a") != 0 {
		t.Fatal("the burst is refused")
	}
	if w := b.take("a"); w != time.Second {
		t.Fatalf("wait = %v, want 1s", w)
	}
	now = now.Add(500 * time.Millisecond)
	if w := b.take("a"); w != 500*time.Millisecond {
		t.Fatalf("wait = %v, want 500ms", w)
	}
	now = now.Add(10 * time.Second) // refills to the cap, no more
	b.take("a")
	b.take("a")
	if b.take("a") == 0 {
		t.Fatal("a bucket refilled beyond its size")
	}
	// Idle full buckets are dropped by a later take.
	b.take("z")
	now = now.Add(time.Hour)
	b.take("y")
	if len(b.m) != 1 {
		t.Fatalf("%d buckets kept, want only the active one", len(b.m))
	}
}

func TestImageProxyDefaultsAreTheProductionRules(t *testing.T) {
	// With no options the proxy resolves with LookupMCPHost and refuses what
	// CheckMCPAddr refuses: a literal loopback needs no resolver at all.
	r := newProxyRig(t, nil)
	api := NewImageProxyAPI(r.sessions, nil, ImageProxyOptions{TLS: &tls.Config{MinVersion: tls.VersionTLS12}})
	if _, _, ferr := api.fetch(context.Background(), mustURL(t, "https://127.0.0.1/x.png")); ferr == nil || ferr.outcome != "refused_address" {
		t.Fatalf("fetch of a loopback literal = %+v", ferr)
	}
	if _, err := api.parse("http://example.com"); err == nil {
		t.Fatal("http parsed")
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// countingTransport counts the body bytes the proxy itself reads, so a test
// can assert what the proxy consumed rather than what the host managed to
// write (kernel and TLS buffers absorb a load-dependent amount of that).
type countingTransport struct {
	next http.RoundTripper
	read atomic.Int64
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

func (c *countingTransport) RoundTrip(q *http.Request) (*http.Response, error) {
	res, err := c.next.RoundTrip(q)
	if res != nil && res.Body != nil {
		res.Body = countingBody{res.Body, &c.read}
	}
	return res, err
}

func TestImageProxyStopsReadingAtTheCap(t *testing.T) {
	// 64 MiB streamed with no Content-Length: the proxy must read exactly the
	// cap plus one byte (the byte that proves it is over) and answer 413. The
	// measure is the proxy's own reads, which do not depend on how much the
	// host's socket buffers absorbed before the close.
	r := newProxyRig(t, nil)
	ct := &countingTransport{next: r.api.hc.Transport}
	r.api.hc.Transport = ct
	const total = 64 << 20
	var written atomic.Int64
	r.handler = func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 32<<10)
		copy(chunk, png1x1)
		for written.Load() < total {
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	}
	rec := r.get("alice", r.img("/stream"))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	if got := ct.read.Load(); got != imageProxyMaxBytes+1 {
		t.Fatalf("the proxy read %d body bytes, want exactly the cap plus one (%d)", got, imageProxyMaxBytes+1)
	}
}

// heldRig is a rig whose host holds every request until released.
func heldRig(t *testing.T) (*proxyRig, func()) {
	r := newProxyRig(t, nil)
	release := make(chan struct{})
	var once sync.Once
	rel := func() { once.Do(func() { close(release) }) }
	t.Cleanup(rel)
	r.handler = func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.Write(png1x1)
	}
	return r, rel
}

// startHeld starts n fetches as user and waits until the host holds them all.
func startHeld(t *testing.T, r *proxyRig, user string, n int, want int64) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.get(user, r.img("/held")) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.hits.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("only %d fetches reached the host, want %d", r.hits.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return &wg
}

func TestImageProxyBoundsFetchesInFlightPerUser(t *testing.T) {
	r, release := heldRig(t)
	wg := startHeld(t, r, "alice", imageProxyPerUser, imageProxyPerUser)
	rec := r.get("alice", r.img("/one-more"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over the per-person cap: status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if r.hits.Load() != imageProxyPerUser {
		t.Fatalf("hits %d: a refused call fetched", r.hits.Load())
	}
	// Another person is not held up by alice's.
	wg2 := startHeld(t, r, "bob", 1, imageProxyPerUser+1)
	release()
	wg.Wait()
	wg2.Wait()
	// The places are given back.
	if rec := r.get("alice", r.img("/after")); rec.Code != 200 {
		t.Fatalf("after release: status %d", rec.Code)
	}
}

func TestImageProxyBoundsFetchesInFlightInAll(t *testing.T) {
	r, release := heldRig(t)
	r.api.gate.global = 3
	var wgs []*sync.WaitGroup
	for i := 0; i < 3; i++ {
		wgs = append(wgs, startHeld(t, r, fmt.Sprintf("user%d", i), 1, int64(i+1)))
	}
	rec := r.get("someone-else", r.img("/one-more"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over the global cap: status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	release()
	for _, w := range wgs {
		w.Wait()
	}
	if rec := r.get("someone-else", r.img("/after")); rec.Code != 200 {
		t.Fatalf("after release: status %d", rec.Code)
	}
}
