package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every HTTP client used to reach GitHub is the public-address client or one
// with a timeout the caller chose: never http.DefaultClient, never the
// package-level http.Get/Post/Head/PostForm (which use it), never a bare
// &http.Client{} (no timeout, default transport, follows redirects with the
// App's credentials), and never http.DefaultTransport. This reads the source of
// the GitHub integration and of the install flow, so a later change that adds
// one fails here (IMM-2981).
func TestGitHubCodeNeverUsesTheDefaultHTTPClient(t *testing.T) {
	t.Parallel()
	forbidden := regexp.MustCompile(`http\.DefaultClient|http\.DefaultTransport|http\.(Get|Post|Head|PostForm)\(|http\.Client\{\s*\}|new\(http\.Client\)`)
	files, err := filepath.Glob("../integrations/github/*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, "githubinstall.go")
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		checked++
		for i, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if forbidden.MatchString(line) {
				t.Errorf("%s:%d uses a default HTTP client: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
	if checked < 3 {
		t.Errorf("checked %d files, want the github package and githubinstall.go", checked)
	}
	// Positive control: the pattern fires on each shape it names.
	for _, bad := range []string{"c := http.DefaultClient", "http.Get(u)", "x := &http.Client{}", "http.DefaultTransport"} {
		if !forbidden.MatchString(bad) {
			t.Errorf("the pattern misses %q", bad)
		}
	}
}

// The client the install flow builds for itself carries a timeout, refuses
// redirects and uses a dialer that refuses private addresses.
func TestGitHubInstallDefaultClientHasTheDialerAndATimeout(t *testing.T) {
	t.Parallel()
	a := NewGitHubInstallAPI(nil, nil, nil, nil)
	if a.hc == nil || a.hc.Timeout <= 0 || a.hc.CheckRedirect == nil {
		t.Fatalf("default client = %+v", a.hc)
	}
	if _, err := a.hc.Get("http://127.0.0.1:1/"); err == nil || !strings.Contains(err.Error(), errProviderAddress.Error()) {
		t.Errorf("a loopback address through the default client = %v, want %q", err, errProviderAddress)
	}
}
