package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

func sig(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"a": 1}`)
	good := sig("s3cret-s3cret-s3cret", body)
	cases := []struct {
		name, secret, header string
		body                 []byte
		want                 bool
	}{
		{"good", "s3cret-s3cret-s3cret", good, body, true},
		{"wrong secret", "other-other-other-x", good, body, false},
		{"body changed", "s3cret-s3cret-s3cret", good, []byte(`{"a":1}`), false},
		{"empty header", "s3cret-s3cret-s3cret", "", body, false},
		{"empty secret", "", sig("", body), body, false},
		{"no prefix", "s3cret-s3cret-s3cret", strings.TrimPrefix(good, "sha256="), body, false},
		{"short", "s3cret-s3cret-s3cret", good[:len(good)-2], body, false},
		{"not hex", "s3cret-s3cret-s3cret", "sha256=" + strings.Repeat("g", 64), body, false},
	}
	for _, c := range cases {
		if got := VerifySignature(c.secret, c.body, c.header); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Verify refuses everything while the App is not configured, even a signature
// made with an empty secret.
func TestVerifyInertWithoutGlobalConfig(t *testing.T) {
	g := New()
	body := []byte(`{}`)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set(headerSignature, sig("", body))
	if _, err := g.Verify(r, body, integrations.Config{}); err == nil {
		t.Fatal("an inert integration verified a delivery")
	}
}

func TestNormalise(t *testing.T) {
	long := strings.Repeat("x", 400)
	cases := []struct {
		name, typ, body string
		want            []RepoEvent
	}{
		{"merged pr", "pull_request",
			`{"action":"closed","repository":{"full_name":"Acme/W"},"pull_request":{"number":3,"state":"closed","merged":true,"head":{"ref":"b","sha":"s"}}}`,
			[]RepoEvent{{Type: "pull_request", Action: "closed", Repository: "acme/w", PRNumber: 3, HeadBranch: "b", HeadSHA: "s", State: "merged"}}},
		{"suite two prs", "check_suite",
			`{"action":"completed","repository":{"full_name":"a/b"},"check_suite":{"head_branch":"b","head_sha":"s","status":"completed","conclusion":"success","pull_requests":[{"number":1},{"number":2}]}}`,
			[]RepoEvent{
				{Type: "check_suite", Action: "completed", Repository: "a/b", PRNumber: 1, HeadBranch: "b", HeadSHA: "s", State: "completed", Conclusion: "success"},
				{Type: "check_suite", Action: "completed", Repository: "a/b", PRNumber: 2, HeadBranch: "b", HeadSHA: "s", State: "completed", Conclusion: "success"}}},
		{"run no pr, branch from suite", "check_run",
			`{"action":"created","repository":{"full_name":"a/b"},"check_run":{"name":"ci","head_sha":"s","status":"queued","check_suite":{"head_branch":"main"},"pull_requests":[]}}`,
			[]RepoEvent{{Type: "check_run", Action: "created", Repository: "a/b", HeadBranch: "main", HeadSHA: "s", State: "queued", CheckName: "ci"}}},
		{"long fields clipped", "pull_request",
			`{"action":"opened","repository":{"full_name":"a/b"},"pull_request":{"number":1,"state":"open","head":{"ref":"` + long + `","sha":"s"}}}`,
			[]RepoEvent{{Type: "pull_request", Action: "opened", Repository: "a/b", PRNumber: 1, HeadBranch: long[:255], HeadSHA: "s", State: "open"}}},
	}
	for _, c := range cases {
		got, ok, _ := normalise(c.typ, []byte(c.body))
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ok=%v\n got %+v\nwant %+v", c.name, ok, got, c.want)
		}
	}
	for _, bad := range []string{`{`, `{"repository":{"full_name":"no-slash"}}`, `{"repository":{"full_name":"a/b/c"}}`, `{"repository":{"full_name":"a b/c"}}`, `{}`} {
		if _, ok, _ := normalise("pull_request", []byte(bad)); ok {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestNormaliseCapsCheckFanOut(t *testing.T) {
	var prs []string
	for i := 1; i <= 60; i++ {
		prs = append(prs, `{"number":`+strconv.Itoa(i)+`}`)
	}
	body := `{"action":"completed","repository":{"full_name":"a/b"},"check_suite":{"head_sha":"s","pull_requests":[` + strings.Join(prs, ",") + `]}}`
	got, ok, truncated := normalise("check_suite", []byte(body))
	if !ok || !truncated || len(got) != 50 || got[49].PRNumber != 50 {
		t.Fatalf("ok=%v truncated=%v len=%d, want 50 events ending at PR 50", ok, truncated, len(got))
	}
	exact := `{"repository":{"full_name":"a/b"},"check_suite":{"pull_requests":[` + strings.Join(prs[:50], ",") + `]}}`
	if got, _, tr := normalise("check_suite", []byte(exact)); len(got) != 50 || tr {
		t.Errorf("exactly 50: len=%d truncated=%v", len(got), tr)
	}
}
