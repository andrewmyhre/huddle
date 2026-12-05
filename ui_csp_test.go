package huddle

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// wantCSP is the UI's Content-Security-Policy as deploy/ui-security-headers.conf
// must send it (IMM-2410), one directive per entry. docs/ui-csp.md says why
// each is there. The script hash placeholder is filled in at image build.
var wantCSP = []string{
	"default-src 'self'",
	"script-src 'self' @SCRIPT_HASHES@",
	"style-src 'self' https://fonts.googleapis.com",
	"img-src 'self' data: blob: https://lh3.googleusercontent.com",
	"connect-src 'self'",
	"font-src 'self' https://fonts.gstatic.com",
	"manifest-src 'self'",
	"worker-src 'self'",
	"object-src 'none'",
	"base-uri 'self'",
	"form-action 'self' https://github.com", // the GitHub App manifest form posts to github.com (IMM-3040, IMM-3076)
	"frame-ancestors 'none'",
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUICSP pins the policy exactly, directive by directive, so a loosened or
// dropped directive (an 'unsafe-inline', a wildcard, a missing frame-ancestors)
// fails here and not on a browser console.
func TestUICSP(t *testing.T) {
	conf := readFile(t, "deploy/ui-security-headers.conf")

	m := regexp.MustCompile(`(?m)^add_header Content-Security-Policy "([^"]*)" always;$`).FindStringSubmatch(conf)
	if m == nil {
		t.Fatal("deploy/ui-security-headers.conf has no `add_header Content-Security-Policy \"...\" always;` line")
	}
	if got, want := m[1], strings.Join(wantCSP, "; "); got != want {
		t.Errorf("CSP = %q\nwant  %q", got, want)
	}
	// The remote origins are the owner's Google avatar (IMM-2550), the palette web fonts, the Google Fonts
	// stylesheet host in style-src and the font file host in font-src (IMM-2802), and github.com in form-action for
	// the GitHub App manifest post (IMM-3076); any other scheme-bearing source is a loosening.
	if got := strings.Count(m[1], "https:"); got != 4 ||
		!strings.Contains(m[1], "img-src 'self' data: blob: https://lh3.googleusercontent.com") ||
		!strings.Contains(m[1], "style-src 'self' https://fonts.googleapis.com;") ||
		!strings.Contains(m[1], "font-src 'self' https://fonts.gstatic.com;") ||
		!strings.Contains(m[1], "form-action 'self' https://github.com;") {
		t.Errorf("CSP must name https: exactly four times (avatar in img-src, fonts.googleapis.com in style-src, fonts.gstatic.com in font-src, github.com in form-action); found %d", got)
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "http:"} {
		if strings.Contains(m[1], bad) {
			t.Errorf("CSP contains %q", bad)
		}
	}
	for _, h := range []string{
		`add_header X-Content-Type-Options "nosniff" always;`,
		`add_header Referrer-Policy "strict-origin-when-cross-origin" always;`,
	} {
		if !strings.Contains(conf, h) {
			t.Errorf("deploy/ui-security-headers.conf is missing %q", h)
		}
	}
}

// TestUINginxIncludesTheSecurityHeadersInEveryLocation pins the include in
// each location. nginx drops server-level add_header in a location that sets
// its own, and every location here sets Cache-Control, so a location without
// the include would silently send no CSP.
func TestUINginxIncludesTheSecurityHeadersInEveryLocation(t *testing.T) {
	conf := readFile(t, "deploy/ui-nginx.conf")

	locations := regexp.MustCompile(`(?m)^    location [^{]*\{`).FindAllString(conf, -1)
	if len(locations) < 4 {
		t.Fatalf("found %d locations in ui-nginx.conf, expected at least 4", len(locations))
	}
	// The public docs (IMM-2806) include their own, stricter header file.
	includes := strings.Count(conf, "include /etc/nginx/ui-security-headers.conf;") + strings.Count(conf, "include /etc/nginx/ui-docs-headers.conf;")
	if includes != len(locations) {
		t.Errorf("%d locations but %d security-header includes", len(locations), includes)
	}
	// Each location block must hold the include itself.
	for _, block := range strings.Split(conf, "    location ")[1:] {
		body, _, _ := strings.Cut(block, "\n    }")
		if !strings.Contains(body, "include /etc/nginx/ui-security-headers.conf;") && !strings.Contains(body, "include /etc/nginx/ui-docs-headers.conf;") {
			t.Errorf("location %q does not include the security headers", strings.SplitN(body, "\n", 2)[0])
		}
	}
}

// TestUIDockerfileFillsTheScriptHash pins the image build step that turns the
// placeholder into the built bootstrap script's hash, and ships the file where
// the nginx config includes it from.
func TestUIDockerfileFillsTheScriptHash(t *testing.T) {
	df := readFile(t, "deploy/ui.Dockerfile")
	for _, w := range []string{
		"node scripts/csp-hashes.mjs build/index.html",
		"s|@SCRIPT_HASHES@|",
		"! grep -q '@SCRIPT_HASHES@'",
		"/etc/nginx/ui-security-headers.conf",
	} {
		if !strings.Contains(df, w) {
			t.Errorf("deploy/ui.Dockerfile is missing %q", w)
		}
	}
}

// TestUICSPAllowsTheGoogleAvatar pins the cause of the broken avatar (IMM-2550):
// /api/v1/me returns the Google profile picture URL as-is, the UI's <img src>
// is that URL, and img-src 'self' data: refused it. The avatar's host must be
// an img-src source.
func TestUICSPAllowsTheGoogleAvatar(t *testing.T) {
	conf := readFile(t, "deploy/ui-security-headers.conf")
	m := regexp.MustCompile(`img-src ([^;"]*)`).FindStringSubmatch(conf)
	if m == nil {
		t.Fatal("no img-src directive")
	}
	if !slices.Contains(strings.Fields(m[1]), "https://lh3.googleusercontent.com") {
		t.Errorf("img-src %q does not allow https://lh3.googleusercontent.com, so the avatar renders broken", m[1])
	}
}

// TestUICSPAllowsBlobImages pins the cause of IMM-2848: the composer's attachment thumbnail is an <img> on a
// blob: object URL of the picked file, and img-src without blob: refused it, so every image thumbnail rendered
// as a broken image (only behind nginx, so no unit test or dev server showed it). The ui's AttachmentTray and
// Composer tests pin that the thumbnail is a blob: URL.
func TestUICSPAllowsBlobImages(t *testing.T) {
	conf := readFile(t, "deploy/ui-security-headers.conf")
	m := regexp.MustCompile(`img-src ([^;"]*)`).FindStringSubmatch(conf)
	if m == nil {
		t.Fatal("no img-src directive")
	}
	if !slices.Contains(strings.Fields(m[1]), "blob:") {
		t.Errorf("img-src %q does not allow blob:, so a picked image's thumbnail renders broken", m[1])
	}
}
