package mail

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// A fake SES endpoint: an httptest server that checks the AWS Signature
// Version 4 of every request against the secret it expects, by recomputing
// it independently of the SDK, and answers like SESv2's SendEmail.

const (
	testAccessKey = "AKIAFAKEFAKEFAKE0001"
	testSecretKey = "fake/secret+key/for/tests/only/0001"
)

type fakeSES struct {
	srv *httptest.Server
	// secret is what the endpoint verifies signatures with.
	secret string
	// status makes it answer with this status and an error body instead.
	status int

	mu       sync.Mutex
	requests []sesRequest
}

type sesRequest struct {
	Path, Auth string
	Body       map[string]any
	SigOK      bool
	SigWhy     string
	Raw        string
}

func newFakeSES(t *testing.T) *fakeSES {
	t.Helper()
	f := &fakeSES{secret: testSecretKey}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func hmacSHA(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

func (f *fakeSES) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rec := sesRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Raw: string(body)}
	_ = json.Unmarshal(body, &rec.Body)
	rec.SigOK, rec.SigWhy = f.verify(r, body)
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()
	if !rec.SigOK {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"The request signature we calculated does not match the signature you provided."}`)
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, `{"message":"internal failure, key `+testSecretKey+`"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"MessageId":"0100-fake-message-id"}`)
}

// verify recomputes the Signature Version 4 signature of r.
func (f *fakeSES) verify(r *http.Request, body []byte) (bool, string) {
	auth := r.Header.Get("Authorization")
	const prefix = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(auth, prefix) {
		return false, "no AWS4-HMAC-SHA256 authorization"
	}
	fields := map[string]string{}
	for _, p := range strings.Split(auth[len(prefix):], ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		fields[k] = v
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 || cred[0] != testAccessKey || cred[3] != "ses" || cred[4] != "aws4_request" {
		return false, "credential scope " + fields["Credential"]
	}
	date, region := cred[1], cred[2]
	signed := strings.Split(fields["SignedHeaders"], ";")
	sort.Strings(signed)
	var canonHeaders strings.Builder
	for _, name := range signed {
		var v string
		switch name {
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		default:
			v = strings.TrimSpace(r.Header.Get(name))
		}
		canonHeaders.WriteString(name + ":" + v + "\n")
	}
	sum := sha256.Sum256(body)
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, canonHeaders.String(), strings.Join(signed, ";"), hex.EncodeToString(sum[:])}, "\n")
	scope := strings.Join(cred[1:], "/")
	csum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + r.Header.Get("X-Amz-Date") + "\n" + scope + "\n" + hex.EncodeToString(csum[:])
	k := hmacSHA([]byte("AWS4"+f.secret), date)
	k = hmacSHA(k, region)
	k = hmacSHA(k, "ses")
	k = hmacSHA(k, "aws4_request")
	want := hex.EncodeToString(hmacSHA(k, toSign))
	if want != fields["Signature"] {
		return false, "signature mismatch"
	}
	return true, ""
}

func (f *fakeSES) got() []sesRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sesRequest(nil), f.requests...)
}

func (f *fakeSES) config() SESConfig {
	return SESConfig{Region: "eu-west-2", AccessKeyID: testAccessKey, SecretAccessKey: testSecretKey, Endpoint: f.srv.URL}
}

// TestSESSignsAndSends: the SendEmail request is signed for service ses in
// the configured region with the configured keys (the fake recomputes the
// signature from the secret it expects), carries the message in SESv2's
// shape, and the answer's message id comes back.
func TestSESSignsAndSends(t *testing.T) {
	t.Parallel()
	f := newFakeSES(t)
	s, err := New(Config{Kind: KindSES, SES: f.config()})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Send(context.Background(), goodMessage())
	if err != nil {
		t.Fatal(err)
	}
	if id != "0100-fake-message-id" {
		t.Errorf("message id = %q", id)
	}
	reqs := f.got()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if !r.SigOK {
		t.Fatalf("signature rejected: %s", r.SigWhy)
	}
	if r.Path != "/v2/email/outbound-emails" {
		t.Errorf("path = %q", r.Path)
	}
	if !strings.Contains(r.Auth, "/eu-west-2/ses/aws4_request") {
		t.Errorf("authorization %q is not scoped to eu-west-2 and ses", r.Auth)
	}
	if strings.Contains(r.Auth, testSecretKey) || strings.Contains(r.Raw, testSecretKey) {
		t.Error("the secret key is in the request")
	}
	if r.Body["FromEmailAddress"] != "\"Planner (Acme)\" <planner.acme@mail.acme.test>" {
		t.Errorf("from = %v", r.Body["FromEmailAddress"])
	}
	dest, _ := r.Body["Destination"].(map[string]any)
	if j, _ := json.Marshal(dest); string(j) != `{"CcAddresses":["cy@acme.test"],"ToAddresses":["bob@acme.test"]}` {
		t.Errorf("destination = %s", j)
	}
	if j, _ := json.Marshal(r.Body["ReplyToAddresses"]); string(j) != `["ada@acme.test"]` {
		t.Errorf("reply-to = %s", j)
	}
	simple := r.Body["Content"].(map[string]any)["Simple"].(map[string]any)
	if simple["Subject"].(map[string]any)["Data"] != "Weekly plan" {
		t.Errorf("subject = %v", simple["Subject"])
	}
	b := simple["Body"].(map[string]any)
	if b["Text"].(map[string]any)["Data"] != "Hello Bob.\nSecond line." || b["Html"].(map[string]any)["Data"] != "<p>Hello Bob.</p>" {
		t.Errorf("body = %v", b)
	}
}

// TestSESWrongSecretFails: a secret the endpoint does not hold is refused,
// which also proves the fake really verifies signatures; the error does not
// carry the secret.
func TestSESWrongSecretFails(t *testing.T) {
	t.Parallel()
	f := newFakeSES(t)
	cfg := f.config()
	cfg.SecretAccessKey = "a-different-secret-key-value-0002"
	s, _ := New(Config{Kind: KindSES, SES: cfg})
	_, err := s.Send(context.Background(), goodMessage())
	if err == nil {
		t.Fatal("a request signed with the wrong secret was accepted")
	}
	if reqs := f.got(); len(reqs) != 1 || reqs[0].SigOK {
		t.Errorf("requests = %+v, want one with a bad signature", reqs)
	}
	if strings.Contains(err.Error(), cfg.SecretAccessKey) {
		t.Errorf("the error carries the secret: %v", err)
	}
}

// TestSESIsNotRetried: SendEmail is not idempotent, so a server error is one
// request, not three.
func TestSESIsNotRetried(t *testing.T) {
	t.Parallel()
	f := newFakeSES(t)
	f.status = http.StatusInternalServerError
	s, _ := New(Config{Kind: KindSES, SES: f.config()})
	_, err := s.Send(context.Background(), goodMessage())
	if err == nil {
		t.Fatal("a 500 was not an error")
	}
	if n := len(f.got()); n != 1 {
		t.Errorf("%d requests for one send, want exactly 1 (no retry)", n)
	}
	// The fake echoed the secret into its error body: Redact removes it.
	if !strings.Contains(err.Error(), testSecretKey) {
		t.Fatal("the fake did not echo the secret, so the redaction check below proves nothing")
	}
	if got := Redact(err, testSecretKey); strings.Contains(got, testSecretKey) {
		t.Errorf("Redact left the secret: %q", got)
	}
}

func TestSESConfigRefusals(t *testing.T) {
	t.Parallel()
	ok := SESConfig{Region: "us-east-1", AccessKeyID: "AK", SecretAccessKey: "SK"}
	if _, err := New(Config{Kind: KindSES, SES: ok}); err != nil {
		t.Fatalf("control: %v", err)
	}
	for name, mod := range map[string]func(*SESConfig){
		"no region":        func(c *SESConfig) { c.Region = "" },
		"not a region":     func(c *SESConfig) { c.Region = "evil.example.com/" },
		"region with host": func(c *SESConfig) { c.Region = "us-east-1.evil.test" },
		"no access key id": func(c *SESConfig) { c.AccessKeyID = "" },
		"no secret":        func(c *SESConfig) { c.SecretAccessKey = "" },
	} {
		c := ok
		mod(&c)
		if _, err := New(Config{Kind: KindSES, SES: c}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, r := range []string{"us-east-1", "eu-central-1", "ap-southeast-2", "us-gov-west-1", "il-central-1"} {
		if !ValidRegion(r) {
			t.Errorf("region %s refused", r)
		}
	}
	for _, r := range []string{"", "us", "us-east", "US-EAST-1", "us-east-1a", "-east-1", "us-east-1/x", strings.Repeat("a", 30) + "-east-1"} {
		if ValidRegion(r) {
			t.Errorf("region %q accepted", r)
		}
	}
}
