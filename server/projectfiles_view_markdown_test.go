package server

import (
	"bytes"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark/ast"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// Server-side Markdown for the view route (IMM-2686).

var updateViewGolden = flag.Bool("update-view-golden", false, "rewrite server/testdata/view_markdown/*.html")

func mustRender(t *testing.T, src string) string {
	t.Helper()
	out, err := renderMarkdown([]byte(src), "f.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A page must carry none of these, whatever the source says.
func TestViewMarkdownSanitization(t *testing.T) {
	const hostile = "# Title\n\n" +
		"<script>alert(1)</script>\n\n" +
		"<img src=\"a.png\" onerror=\"alert(2)\" style=\"position:fixed\">\n\n" +
		"<a href=\"javascript:alert(3)\" onclick=\"x()\">js link</a>\n\n" +
		"<iframe src=\"https://evil.example\"></iframe>\n\n" +
		"<object data=\"x.swf\"></object><embed src=\"x.swf\">\n\n" +
		"<p style=\"color:red\" onmouseover=\"y()\">styled</p>\n\n" +
		"<form action=\"/api/v1/me\"><input name=\"q\"></form>\n\n" +
		"<base href=\"https://evil.example/\"><meta http-equiv=\"refresh\" content=\"0;url=https://evil.example\">\n\n" +
		"<svg onload=\"z()\"><script>1</script></svg>\n\n" +
		"[md js](javascript:alert(4)) [mixed case](JaVaScRiPt:alert(5)) [entity](&#106;avascript:alert(6))\n\n" +
		"[data](data:text/html;base64,PHNjcmlwdD4=)\n\n" +
		"after\n"
	out := mustRender(t, hostile)
	body := out[strings.Index(out, "<main>"):] // the stylesheet is ours
	for _, bad := range []string{
		"<script", "alert(", "onerror", "onclick", "onmouseover", "onload", "javascript:", "data:text",
		"<iframe", "<object", "<embed", "<form", "<meta", "<base", "<svg", "style=", "<input name", "evil.example\"",
	} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(bad)) {
			t.Errorf("rendered page still holds %q:\n%s", bad, body)
		}
	}
	// Control: the sanitizer keeps what is harmless, so the checks above
	// are not passing on an empty page.
	for _, want := range []string{"<h1", "Title", "js link", "styled", "after", `<img src="a.png"`} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered page lost %q:\n%s", want, body)
		}
	}
}

func TestViewMarkdownLinks(t *testing.T) {
	out := mustRenderAt(t, "docs/f.md", "[sib](other.md) [deep](sub/p.md#x) [up](../u.md) [frag](#h) ![img](img/d.png) [mail](mailto:a@b.example)")
	for _, want := range []string{
		`<a href="other.md">sib</a>`, `<a href="sub/p.md#x">deep</a>`, `<a href="../u.md">up</a>`,
		`<a href="#h">frag</a>`, `<img src="img/d.png" alt="img"/>`, `<a href="mailto:a@b.example">mail</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "target=") {
		t.Errorf("a relative link must not open a new tab:\n%s", out)
	}
}

// Nothing in a page may name the app's own origin or reach past the prefix.
func TestViewMarkdownAbsolutePathsCannotReachTheApp(t *testing.T) {
	for _, src := range []string{
		"[a](/api/v1/me)", "[a](//evil.example/x)", `[a](\\evil.example\x)`, "[a](/)", "![i](/api/v1/me)",
		"<a href=\"/api/v1/me\">a</a>", "<img src=\"//evil.example/p.png\">", "<a href=\" /api/v1/me\">a</a>",
		"<a href=\"\t/api\">a</a>", "<a href=\"\\/api/v1/me\">a</a>",
	} {
		out := mustRender(t, src)
		body := out[strings.Index(out, "<main>"):]
		for _, bad := range []string{`href="/`, `src="/`, `href="\`, `src="\`, `href=" `, `href="//`, `src="//`, `://evil`} {
			if strings.Contains(body, bad) {
				t.Errorf("%q rendered with %q:\n%s", src, bad, body)
			}
		}
	}
}

func TestViewMarkdownExternalLinksOpenInANewTab(t *testing.T) {
	out := mustRender(t, `[x](https://example.org/a?b=1&c=2) <a href="http://example.net" target="_self" rel="opener">raw</a> https://auto.example/z`)
	for _, want := range []string{
		`<a href="https://example.org/a?b=1&amp;c=2" target="_blank" rel="noopener noreferrer">x</a>`,
		`<a href="http://example.net" target="_blank" rel="noopener noreferrer">raw</a>`,
		`<a href="https://auto.example/z" target="_blank" rel="noopener noreferrer">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "_self") || strings.Contains(out, `rel="opener"`) {
		t.Errorf("author's target or rel survived:\n%s", out)
	}
}

// TestViewMarkdownFullWidth pins IMM-2826: the document spans the page width
// with a safe-area side gutter, and the page opts into viewport-fit=cover so
// env(safe-area-inset-*) is non-zero in landscape on notched phones.
func TestViewMarkdownFullWidth(t *testing.T) {
	out := mustRender(t, "# x\n")
	for _, want := range []string{
		"padding:1rem max(1rem,env(safe-area-inset-right,0px)) 3rem max(1rem,env(safe-area-inset-left,0px))",
		"viewport-fit=cover", "img{max-width:100%", "table{border-collapse:collapse;display:block;overflow:auto;max-width:100%}", "pre{background:var(--code);padding:.8rem 1rem;border-radius:6px;overflow:auto}",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "46rem") || strings.Contains(out, "margin:0 auto") {
		t.Error("the document width is capped or centred again")
	}
}

func TestViewMarkdownGFMAndTitle(t *testing.T) {
	out := mustRender(t, "# My *Doc*\n\n~~gone~~\n\n- [x] a\n- [ ] b\n\n| h |\n|---|\n| c |\n")
	for _, want := range []string{"<title>My Doc</title>", "<del>gone</del>", `type="checkbox"`, "checked", "<table>", `<h1 id="my-doc">`,
		"prefers-color-scheme:dark", `<meta name="viewport"`, `<meta charset="utf-8">`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(mustRender(t, "no heading"), "<title>f.md</title>") == false {
		t.Error("a document without a heading is titled by its file name")
	}
	if !strings.Contains(mustRender(t, "# <b>x</b> & y"), "<title>x &amp; y</title>") {
		t.Error("title is not escaped text")
	}
	if strings.Contains(out, "<script") {
		t.Error("the page needs no script")
	}
}

// Golden files keep the output stable: any change to goldmark, bluemonday,
// the policy or the stylesheet shows up as a diff to review. Regenerate with
// go test ./server -run Golden -update-view-golden.
func TestViewMarkdownGolden(t *testing.T) {
	srcs, err := filepath.Glob("testdata/view_markdown/*.md")
	if err != nil || len(srcs) == 0 {
		t.Fatalf("no golden sources: %v", err)
	}
	for _, src := range srcs {
		in, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		got, err := renderMarkdown(in, "docs/guide/"+filepath.Base(src))
		if err != nil {
			t.Fatal(err)
		}
		golden := strings.TrimSuffix(src, ".md") + ".html"
		if *updateViewGolden {
			if err := os.WriteFile(golden, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%v (run with -update-view-golden)", err)
		}
		if string(got) != string(want) {
			t.Errorf("%s differs from %s; review it and run with -update-view-golden:\n%s", src, golden, got)
		}
	}
}

func TestViewMarkdownServedRendered(t *testing.T) {
	rig := newViewRig(t)
	rig.bodies = map[string]string{"docs/read.md": "# Hi\n\n[next](n.md) ![i](a.png)\n"}
	tok := rig.mint(t, "docs")
	rec := rig.view(tok, "docs/read.md")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	assertViewHeaders(t, "markdown", rec)
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length %q, body %d", cl, rec.Body.Len())
	}
	for _, want := range []string{"<h1", `href="n.md"`, `src="a.png"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing %q in %s", want, rec.Body)
		}
	}
	// An uppercase extension and .markdown render too; a Range is not
	// forwarded, because the whole file is needed.
	rig.files["docs/R.MARKDOWN"] = "application/octet-stream"
	req := "/view/" + tok + "/docs/R.MARKDOWN"
	if r := rig.get(req, ""); !strings.HasPrefix(r.Header().Get("Content-Type"), "text/html") {
		t.Errorf("R.MARKDOWN: %q", r.Header().Get("Content-Type"))
	}
	if rig.reader.opts.Range != "" {
		t.Errorf("Range forwarded for a rendered file: %q", rig.reader.opts.Range)
	}
}

func TestViewMarkdownRangeIsIgnored(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	rec := httptestGet(rig, "/view/"+tok+"/docs/read.md", map[string]string{"Range": "bytes=0-1", "If-Range": "x"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "BODY") || rec.Header().Get("Content-Range") != "" {
		t.Errorf("%d %q %v", rec.Code, rec.Body, rec.Header())
	}
	if rig.reader.opts != (brokerclient.ReadOptions{}) {
		t.Errorf("broker options %+v, want none", rig.reader.opts)
	}
}

func TestViewMarkdownRawIsText(t *testing.T) {
	rig := newViewRig(t)
	rig.bodies = map[string]string{"docs/read.md": "# Hi <script>x</script>\n"}
	tok := rig.mint(t, "docs")
	for _, q := range []string{"?raw=1", "?x=1&raw=1"} {
		rec := rig.view(tok, "docs/read.md"+q)
		assertViewHeaders(t, "raw", rec)
		if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Body.String() != "# Hi <script>x</script>\n" {
			t.Errorf("%s: %q %q", q, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	// Any other value renders.
	if rec := rig.view(tok, "docs/read.md?raw=0"); !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("raw=0: %q", rec.Header().Get("Content-Type"))
	}
}

func TestViewPlainTextIsTextPlain(t *testing.T) {
	rig := newViewRig(t)
	rig.bodies = map[string]string{"docs/n.txt": "<script>x</script>"}
	rec := rig.view(rig.mint(t, "docs"), "docs/n.txt")
	if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Body.String() != "<script>x</script>" {
		t.Errorf("%q %q", rec.Header().Get("Content-Type"), rec.Body)
	}
}

func TestViewMarkdownSizeCap(t *testing.T) {
	big := strings.Repeat("a", viewMarkdownMaxBytes) + "\n"
	atCap := strings.Repeat("a", viewMarkdownMaxBytes)
	for _, c := range []struct {
		name, body string
		unknown    bool
		rendered   bool
	}{
		{"at the cap, known length", atCap, false, true},
		{"at the cap, unknown length", atCap, true, true},
		{"over the cap, known length", big, false, false},
		{"over the cap, unknown length", big, true, false},
	} {
		rig := newViewRig(t)
		rig.reader.content = func(_, _ string, _ brokerclient.ReadOptions) (*brokerclient.Content, error) {
			ct := contentOf("text/markdown", c.body)
			if c.unknown {
				ct.Size = -1
			}
			return ct, nil
		}
		rec := rig.view(rig.mint(t, "docs"), "docs/read.md")
		assertViewHeaders(t, c.name, rec)
		ct := rec.Header().Get("Content-Type")
		if c.rendered {
			if !strings.HasPrefix(ct, "text/html") || rec.Header().Get(viewMarkdownNoteHeader) != "" {
				t.Errorf("%s: %q", c.name, ct)
			}
			continue
		}
		if ct != "text/plain; charset=utf-8" || rec.Header().Get(viewMarkdownNoteHeader) == "" {
			t.Errorf("%s: type %q note %q", c.name, ct, rec.Header().Get(viewMarkdownNoteHeader))
		}
		// The note first, then every byte of the source, once.
		if !strings.HasPrefix(rec.Body.String(), viewMarkdownNote(viewReasonTooBig)) || rec.Body.String() != viewMarkdownNote(viewReasonTooBig)+c.body {
			t.Errorf("%s: body is %d bytes, want note + %d", c.name, rec.Body.Len(), len(c.body))
		}
		if cl := rec.Header().Get("Content-Length"); !c.unknown && cl != strconv.Itoa(rec.Body.Len()) {
			t.Errorf("%s: Content-Length %q, body %d", c.name, cl, rec.Body.Len())
		}
	}
}

func TestViewMarkdownCSPAllowsItsStylesheetAndNoScript(t *testing.T) {
	if !strings.Contains(ViewCSP, "style-src 'self' 'unsafe-inline'") {
		t.Fatal("the rendered page's inline stylesheet needs style-src 'unsafe-inline'")
	}
	if strings.Contains(viewMarkdownCSS, "@import") || strings.Contains(viewMarkdownCSS, "url(") {
		t.Error("the stylesheet loads nothing")
	}
}

func TestIsViewMarkdown(t *testing.T) {
	for p, want := range map[string]bool{"a.md": true, "A.MD": true, "d/a.markdown": true, "a.mdx": false, "md": false, "a.md.txt": false, "a.html": false} {
		if isViewMarkdown(p) != want {
			t.Errorf("isViewMarkdown(%q) != %v", p, want)
		}
	}
}

func TestClassifyViewURL(t *testing.T) {
	for v, want := range map[string]urlKind{
		"a.md": urlRelative, "../a.md": urlDrop, "#x": urlRelative, "a:b/c": urlDrop, "mailto:a@b.example": urlRelative,
		"https://e.example": urlExternal, "HTTP://e.example": urlExternal, "/x": urlDrop, "//h/x": urlDrop,
		"javascript:1": urlDrop, "data:,1": urlDrop, "": urlDrop, `\\h\x`: urlDrop, "a\tb": urlDrop, "%zz": urlDrop,
	} {
		if got := classifyViewURL(v, 0); got != want {
			t.Errorf("classifyViewURL(%q) = %d, want %d", v, got, want)
		}
	}
}

// httptestGet sends a GET with extra headers through the rig's router.
func httptestGet(r *viewRig, target string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r.h.ServeHTTP(rec, req)
	return rec
}

// Relative URLs must not climb out of /view/{token}/. The file below sits two
// folders deep (docs/guide/f.md), so two ".." stay inside and a third leaves.
func TestViewMarkdownRelativeURLsCannotClimbOutOfTheToken(t *testing.T) {
	render := func(href string) string {
		out, err := renderMarkdown([]byte("[x]("+href+")\n\n![i]("+href+")\n"), "docs/guide/f.md")
		if err != nil {
			t.Fatal(err)
		}
		return string(out[strings.Index(string(out), "<main>"):])
	}
	for _, c := range []struct {
		href string
		keep bool
	}{
		{"a.md", true}, {"../a.md", true}, {"../../a.md", true}, {"./b/../a.md", true}, {"sub/../../a.md", true},
		{"../../../api/v1/me", false}, {"../../..", false}, {"../../../", false},
		{"%2e%2e/%2e%2e/%2e%2e/api/v1/me", false}, {"%2E%2E/../../x", false}, {"../%2e%2e/../x", false},
		{"a/../../../../x", false}, {"sub/%2e%2e/%2e%2e/%2e%2e/%2e%2e/x", false}, {"sub/%2e%2e/%2e%2e/%2e%2e/x", true},
		{"..%2f..%2f..%2fx", false}, {"..%5c..%5c..%5cx", false},
		{"../../../api/v1/me#frag", false}, {"../../../api/v1/me?q=1", false},
	} {
		out := render(c.href)
		kept := strings.Contains(out, "<a href=") && strings.Contains(out, "<img src=")
		if kept != c.keep {
			t.Errorf("%q: kept=%v, want %v:\n%s", c.href, kept, c.keep, out)
		}
		if !c.keep {
			// The cue: text stays, marked as removed, and no attribute is left to follow.
			for _, want := range []string{`<span class="removed" title="link removed">x (link removed)</span>`, `(image removed)`} {
				if !strings.Contains(out, want) {
					t.Errorf("%q: missing %q in\n%s", c.href, want, out)
				}
			}
			if strings.Contains(out, "href=") || strings.Contains(out, "src=") {
				t.Errorf("%q: a URL attribute survived:\n%s", c.href, out)
			}
		}
	}
}

// The scheme list is bluemonday's job and the golden file must not be the only
// thing pinning it: ask the policy directly.
func TestViewMarkdownPolicySchemesAndElements(t *testing.T) {
	pol := viewMarkdownPolicy()
	for _, scheme := range []string{"javascript", "JaVaScRiPt", "data", "vbscript", "file", "ftp", "blob", "tel"} {
		out := pol.Sanitize(`<a href="` + scheme + `:x">t</a><img src="` + scheme + `:x">`)
		if strings.Contains(out, "href=") || strings.Contains(out, "src=") {
			t.Errorf("%s: URL attribute survived the policy: %s", scheme, out)
		}
	}
	for _, scheme := range []string{"http", "https", "mailto"} {
		if out := pol.Sanitize(`<a href="` + scheme + `:x">t</a>`); !strings.Contains(out, `href="`+scheme+`:x"`) {
			t.Errorf("%s: dropped by the policy: %s", scheme, out)
		}
	}
	// Elements are asserted on the policy itself: the rest of the chain
	// (the HTML parser, the link pass) would also hide an allowed iframe, so
	// a test through renderMarkdown could not see a widened policy.
	for _, el := range []string{"script", "iframe", "object", "embed", "form", "style", "svg", "meta", "base", "link"} {
		if out := pol.Sanitize("<" + el + " src=\"x\">y</" + el + ">"); strings.Contains(strings.ToLower(out), "<"+el) {
			t.Errorf("<%s> survived the policy: %s", el, out)
		}
	}
	if out := pol.Sanitize(`<p onclick="x" style="y" onerror="z">k</p>`); strings.Contains(out, "on") && strings.Contains(out, "=") {
		t.Errorf("attributes survived the policy: %s", out)
	}
}

func TestViewMarkdownPathologicalScan(t *testing.T) {
	for name, c := range map[string]struct {
		src  string
		want bool
	}{
		"empty":                 {"", false},
		"ordinary":              {"# T\n\nsome *emph* and [a](b) and `c`.\n\n- a\n- b\n", false},
		"depth 32":              {strings.Repeat(">", 32) + " x\n", false},
		"depth 33":              {strings.Repeat(">", 33) + " x\n", true},
		"spaced depth 33":       {strings.Repeat("> ", 33) + "x\n", true},
		"indented depth 33":     {"   " + strings.Repeat("> ", 33) + "x\n", true},
		"delims at limit":       {strings.Repeat("*", viewMarkdownMaxDelims) + "\n", false},
		"delims over limit":     {strings.Repeat("*", viewMarkdownMaxDelims+1) + "\n", true},
		"split by blank lines":  {strings.Repeat(strings.Repeat("*a ", 1000)+"\n\n", 50), false},
		"over limit, 2 lines":   {strings.Repeat("*", 3000) + "\n" + strings.Repeat("_", 1001) + "\n", true},
		"fenced is not counted": {"```\n" + strings.Repeat("[", 20000) + "\n```\n", false},
		"tilde fence":           {"~~~\n" + strings.Repeat("[", 20000) + "\n~~~\n", false},
		"after the fence":       {"```\nx\n```\n" + strings.Repeat("[", 5000) + "\n", true},
		"deep indent":           {strings.Repeat(" ", viewMarkdownMaxIndent+1) + "- x\n", true},
		"indent at limit":       {strings.Repeat(" ", viewMarkdownMaxIndent) + "- x\n", false},
		"no trailing newline":   {strings.Repeat(">", 40), true},
	} {
		if got := viewMarkdownPathological([]byte(c.src)) != ""; got != c.want {
			t.Errorf("%s: pathological = %v, want %v", name, got, c.want)
		}
	}
}

// pathologicalSources are the shapes that took seconds at 128 KiB before the
// pre-scan, built to the cap.
func pathologicalSources(n int) map[string]string {
	return map[string]string{
		"nested >":    strings.Repeat(">", n),
		"nested > sp": strings.Repeat("> ", n/2),
		"*a":          strings.Repeat("*a", n/2),
		"_a":          strings.Repeat("_a", n/2),
		"[":           strings.Repeat("[", n),
		"![a](":       strings.Repeat("![a](", n/5),
		"`a":          strings.Repeat("`a", n/2),
		"refdefs":     strings.Repeat("[a]: /x\n", n/8),
		"deep list":   strings.Repeat("  - a\n", n/6),
		"<a ":         strings.Repeat("<a ", n/3),
	}
}

// Each pathological source at the cap answers promptly, and the ones the scan
// refuses fall back to text with the note.
func TestViewMarkdownPathologicalInputsFallBackQuickly(t *testing.T) {
	for name, src := range pathologicalSources(viewMarkdownMaxBytes) {
		rig := newViewRig(t)
		rig.bodies = map[string]string{"docs/read.md": src}
		tok := rig.mint(t, "docs")
		start := time.Now()
		rec := rig.view(tok, "docs/read.md")
		took := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", name, rec.Code)
			continue
		}
		if took > 2*time.Second {
			t.Errorf("%s: answered in %v", name, took)
		}
		t.Logf("%-12s %8v  %s", name, took.Round(time.Millisecond), rec.Header().Get("Content-Type"))
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") &&
			(rec.Header().Get(viewMarkdownNoteHeader) == "" || !strings.HasPrefix(rec.Body.String(), "[Huddle: ")) {
			t.Errorf("%s: text fallback without the note", name)
		}
	}
	// The ones the scan must refuse, by name.
	for _, name := range []string{"nested >", "nested > sp", "*a", "_a", "[", "![a](", "`a"} {
		if viewMarkdownPathological([]byte(pathologicalSources(viewMarkdownMaxBytes)[name])) == "" {
			t.Errorf("%s: the pre-scan let it through", name)
		}
	}
}

// childHookAtInit makes the re-executed test binary honour $HUDDLE_MD_TEST_MODE.
// It is a package-level initializer, not an init function, because it must run
// before the render child's own init (which exits) and file order decides
// the order of init functions.
var childHookAtInit = func() bool { viewChildHook = testChildHook; return true }()

// testChildHook is what a test asks the render child to do before it renders:
// "spin:<pidfile>" loops forever, "sleep" waits 600ms, "panic" panics.
func testChildHook(mode string) {
	kind, arg, _ := strings.Cut(mode, ":")
	switch kind {
	case "spin":
		if arg != "" {
			_ = os.WriteFile(arg, []byte(strconv.Itoa(os.Getpid())), 0o600)
		}
		// A child the parent fails to kill ends on its own, so a mutant
		// that removes the kill leaves no spinning process behind.
		time.AfterFunc(12*time.Second, func() { os.Exit(9) })
		for {
		}
	case "env":
		if os.Getenv("HUDDLE_CANARY") != "" {
			panic("the parent's environment reached the child")
		}
	case "partial":
		_, _ = os.Stdout.WriteString("<html>half a document")
		os.Exit(5)
	case "flood":
		_, _ = os.Stdout.Write(make([]byte, viewChildOutputMax+1))
	case "sleep":
		time.Sleep(600 * time.Millisecond)
	case "panic":
		panic("boom")
	}
}

func setRenderLimits(t *testing.T, wait, limit time.Duration, mode string) {
	t.Helper()
	ow, ol, oe := viewRenderWait, viewRenderTimeout, viewChildExtraEnv
	viewRenderWait, viewRenderTimeout = wait, limit
	viewChildExtraEnv = nil
	if mode != "" {
		viewChildExtraEnv = []string{"HUDDLE_MD_TEST_MODE=" + mode}
	}
	t.Cleanup(func() { viewRenderWait, viewRenderTimeout, viewChildExtraEnv = ow, ol, oe })
}

func TestViewMarkdownOverTheCapIsNotParsed(t *testing.T) {
	called := false
	viewParentHook = func() { called = true }
	defer func() { viewParentHook = nil }()
	if _, reason, _ := renderBounded(make([]byte, viewMarkdownMaxBytes+1), "a.md"); reason != viewReasonTooBig || called {
		t.Errorf("reason %q, child started %v", reason, called)
	}
	if _, reason, _ := renderBounded([]byte(strings.Repeat(">", 100)), "a.md"); reason != viewReasonComplex || called {
		t.Errorf("reason %q, child started %v", reason, called)
	}
	if _, reason, _ := renderBounded([]byte("# ok\n"), "a.md"); reason != "" || !called {
		t.Errorf("a plain file: reason %q, child started %v", reason, called)
	}
}

// The child renders exactly what the parent would have rendered in-process.
func TestViewMarkdownChildMatchesInProcess(t *testing.T) {
	src, err := os.ReadFile("testdata/view_markdown/readme.md")
	if err != nil {
		t.Fatal(err)
	}
	want, err := renderMarkdown(src, "docs/guide/readme.md")
	if err != nil {
		t.Fatal(err)
	}
	got, reason, err := renderBounded(src, "docs/guide/readme.md")
	if err != nil || reason != "" || !bytes.Equal(got, want) {
		t.Fatalf("child output differs (reason %q, err %v)", reason, err)
	}
}

// A child that never ends is killed: the request answers near the deadline,
// the slot frees at once, and the process is gone.
func TestViewMarkdownChildThatSpinsIsKilled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	setRenderLimits(t, time.Second, 400*time.Millisecond, "spin:"+pidFile)
	start := time.Now()
	doc, reason, err := renderBounded([]byte("# x\n"), "a.md")
	took := time.Since(start)
	if doc != nil || reason != viewReasonSlow || err != nil {
		t.Fatalf("doc %q reason %q err %v", doc, reason, err)
	}
	if took > 2*time.Second {
		t.Errorf("gave up after %v", took)
	}
	if got := len(viewRenderSlots); got != 0 {
		t.Errorf("slots held after the kill = %d", got)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the child never started: %v", err)
	}
	pid, _ := strconv.Atoi(string(raw))
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("child %d still exists (kill(0) = %v)", pid, err)
	}
}

// The child gets nothing from the parent's environment, and its output is
// bounded.
func TestViewMarkdownChildEnvironmentAndOutput(t *testing.T) {
	t.Setenv("HUDDLE_CANARY", "secret")
	setRenderLimits(t, time.Second, 3*time.Second, "env")
	if doc, reason, _ := renderBounded([]byte("# x\n"), "a.md"); doc == nil {
		t.Errorf("the child saw the parent's environment: reason %q", reason)
	}
	setRenderLimits(t, time.Second, 3*time.Second, "partial")
	if doc, reason, _ := renderBounded([]byte("# x\n"), "a.md"); doc != nil || reason != viewReasonFailed {
		t.Errorf("the output of a child that failed was used: %q, reason %q", doc, reason)
	}
	setRenderLimits(t, time.Second, 3*time.Second, "flood")
	if doc, reason, _ := renderBounded([]byte("# x\n"), "a.md"); doc != nil || reason != viewReasonFailed {
		t.Errorf("an oversized child output was accepted: %d bytes, reason %q", len(doc), reason)
	}
}

// A child that panics, and a parent that panics, both end in the text fallback.
func TestViewMarkdownPanicsFallBackToText(t *testing.T) {
	setRenderLimits(t, time.Second, 3*time.Second, "panic")
	if doc, reason, _ := renderBounded([]byte("# x\n"), "a.md"); doc != nil || reason != viewReasonFailed {
		t.Errorf("child panic: %q %q", doc, reason)
	}
	if got := len(viewRenderSlots); got != 0 {
		t.Errorf("slots held = %d", got)
	}
	setRenderLimits(t, time.Second, 3*time.Second, "")
	viewParentHook = func() { panic("parent boom") }
	defer func() { viewParentHook = nil }()
	if doc, reason, err := renderBounded([]byte("# x\n"), "a.md"); doc != nil || reason != viewReasonFailed || err != nil {
		t.Errorf("parent panic: %q %q %v", doc, reason, err)
	}
	if got := len(viewRenderSlots); got != 0 {
		t.Errorf("slots held after a parent panic = %d", got)
	}
	// Through the handler.
	setRenderLimits(t, time.Second, 3*time.Second, "panic")
	viewParentHook = nil
	rig := newViewRig(t)
	rig.bodies = map[string]string{"docs/read.md": "# Hi\n"}
	rec := rig.view(rig.mint(t, "docs"), "docs/read.md")
	if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Body.String() != viewMarkdownNote(viewReasonFailed)+"# Hi\n" {
		t.Errorf("%q %q", rec.Header().Get("Content-Type"), rec.Body)
	}
}

// At most cap(viewRenderSlots) children run at once; the next request waits a
// bounded time and falls back.
func TestViewMarkdownRenderSemaphore(t *testing.T) {
	setRenderLimits(t, 150*time.Millisecond, 5*time.Second, "sleep")
	const n = 5
	results := make(chan string, n)
	for i := 0; i < n; i++ {
		go func() {
			_, reason, _ := renderBounded([]byte("x\n"), "a.md")
			results <- reason
		}()
	}
	busy, ok := 0, 0
	for i := 0; i < n; i++ {
		select {
		case r := <-results:
			switch r {
			case viewReasonBusy:
				busy++
			case "":
				ok++
			default:
				t.Errorf("reason %q", r)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a render did not answer")
		}
	}
	if ok != cap(viewRenderSlots) || busy != n-cap(viewRenderSlots) {
		t.Errorf("rendered %d, busy %d; want %d and %d", ok, busy, cap(viewRenderSlots), n-cap(viewRenderSlots))
	}
}

// Through the handler: a child that spins answers 200 text with the note.
func TestViewMarkdownSlowRenderServedAsText(t *testing.T) {
	setRenderLimits(t, time.Second, 300*time.Millisecond, "spin")
	rig := newViewRig(t)
	rig.bodies = map[string]string{"docs/read.md": "# Hi\n"}
	start := time.Now()
	rec := rig.view(rig.mint(t, "docs"), "docs/read.md")
	if time.Since(start) > 2*time.Second {
		t.Errorf("answered after %v", time.Since(start))
	}
	if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Body.String() != viewMarkdownNote(viewReasonSlow)+"# Hi\n" {
		t.Errorf("%q %q", rec.Header().Get("Content-Type"), rec.Body)
	}
	assertViewHeaders(t, "slow", rec)
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length %q, body %d", cl, rec.Body.Len())
	}
}

// The inputs the second review found: each answers within about 3.5s through
// the handler. The heading floods and the fence closed by a shorter run render
// in about 0.3s when idle, but under CPU load they can hit the child kill, so
// for those the answer is either the rendered page or the timed-out text
// fallback. The fence bypasses must fall back, and stay strict.
func TestViewMarkdownFloodsAndFenceBypassesAnswerInTime(t *testing.T) {
	n := viewMarkdownMaxBytes
	flood := func(unit string) string { return strings.Repeat(unit, n/len(unit)) }
	slowNote := viewMarkdownNote(viewReasonSlow)
	for name, c := range map[string]struct {
		src      string
		wantText bool
		lenient  bool // rendered, or the timed-out text fallback
	}{
		"atx heading flood":           {src: flood("# h\n"), lenient: true},
		"setext heading flood":        {src: flood("h\n=\n"), lenient: true},
		"setext h2 flood":             {src: flood("h\n-\n"), lenient: true},
		"indented fence then >":       {src: "    ```\n" + strings.Repeat(">", n-20), wantText: true},
		"backtick info fence then >":  {src: "``` `x\n" + strings.Repeat(">", n-20), wantText: true},
		"fence closed by shorter run": {src: "````\n```\n" + strings.Repeat(">", n-20), lenient: true},
	} {
		rig := newViewRig(t)
		rig.bodies = map[string]string{"docs/read.md": c.src}
		start := time.Now()
		rec := rig.view(rig.mint(t, "docs"), "docs/read.md")
		took := time.Since(start)
		isText := strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain")
		t.Logf("%-30s %8v text=%v", name, took.Round(time.Millisecond), isText)
		if rec.Code != http.StatusOK || took > 3500*time.Millisecond {
			t.Errorf("%s: %d after %v", name, rec.Code, took)
		}
		if c.lenient {
			if isText && !strings.HasPrefix(rec.Body.String(), slowNote) {
				t.Errorf("%s: text without the timed-out note: %.120q", name, rec.Body.String())
			}
			continue
		}
		if c.wantText && !isText {
			t.Errorf("%s: rendered, want the text fallback", name)
		}
		if !c.wantText && isText {
			t.Errorf("%s: fell back to text, want it rendered (it is cheap once ids are O(1))", name)
		}
	}
}

// The heading-id mutant is killed here in process, where the 2s child kill
// cannot hide its cost. Linear ids render 32 KiB of "# h" in milliseconds;
// goldmark's quadratic default ids take several seconds, so the bound is wide.
func TestViewMarkdownHeadingFloodInProcess(t *testing.T) {
	src := strings.Repeat("# h\n", 8000) // 32 KiB
	start := time.Now()
	if _, err := renderMarkdown([]byte(src), "a.md"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("32 KiB of heading lines took %v in process, want within 1.5s", took)
	}
}

func TestViewHeadingIDsAreUniqueAndCheap(t *testing.T) {
	ids := newViewHeadingIDs()
	seen := map[string]bool{}
	gen := func(v string) string {
		id := string(ids.Generate([]byte(v), ast.KindHeading))
		if seen[id] {
			t.Fatalf("duplicate id %q for %q", id, v)
		}
		seen[id] = true
		return id
	}
	for want, v := range map[string]string{"hello-world": "Hello, World!", "heading": "***", "a": "a"} {
		if got := gen(v); got != want {
			t.Errorf("id for %q = %q, want %q", v, got, want)
		}
	}
	if got := gen("a"); got != "a-1" {
		t.Errorf("second a = %q", got)
	}
	if got := gen("a-1"); got == "a-1" || got == "a" {
		t.Errorf("a literal a-1 reused an id: %q", got)
	}
	// Many equal headings stay unique and fast.
	start := time.Now()
	for i := 0; i < 50000; i++ {
		gen("h")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("50000 equal headings took %v", took)
	}
	if got := viewIDSlug([]byte(strings.Repeat("x", 500))); len(got) != 64 {
		t.Errorf("slug length %d, want 64", len(got))
	}
}

func TestViewMarkdownFenceRules(t *testing.T) {
	// Delimiters inside a real fence are not counted; the same text after a
	// non-fence is.
	body := strings.Repeat("[", viewMarkdownMaxDelims+10) + "\n"
	for name, c := range map[string]struct {
		src  string
		scan bool // the scan refuses it
	}{
		"backtick fence":                 {"```\n" + body + "```\n", false},
		"tilde fence":                    {"~~~\n" + body + "~~~\n", false},
		"three spaces still a fence":     {"   ```\n" + body + "```\n", false},
		"four spaces is not a fence":     {"    ```\n" + body + "```\n", true},
		"backtick in the info string":    {"``` a`b\n" + body + "```\n", true},
		"tilde info may hold one":        {"~~~ a`b\n" + body + "~~~\n", false},
		"short closer does not close":    {"````\n```\n" + body, false},
		"longer closer closes":           {"```\n```` \n" + body, true},
		"other char does not close":      {"```\n~~~\n" + body, false},
		"closer with text is no closer":  {"```\n``` x\n" + body, false},
		"indented closer does not close": {"```\n    ```\n" + body, false},
		"two backticks are no fence":     {"``\n" + body, true},
	} {
		if got := viewMarkdownPathological([]byte(c.src)) != ""; got != c.scan {
			t.Errorf("%s: scan refuses = %v, want %v", name, got, c.scan)
		}
	}
}

// worstUnderTheScan builds, to the byte cap, the sources that pass the
// pre-scan with the most inline or block work each: every limit used to its
// edge. Their render time is the bound the semaphore and deadline sit on top of.
func worstUnderTheScan(n int) map[string]string {
	repeat := func(unit string) string {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(unit)
		}
		return b.String()[:n]
	}
	return map[string]string{
		"*a x2000, blank-separated": repeat(strings.Repeat("*a", 2000) + "\n\n"),
		"*a x4000 one chunk":        strings.Repeat("*a", 2000) + "\n",
		"![a]( x800 chunks":         repeat(strings.Repeat("![a](", 800) + "\n\n"),
		"`a x2000 chunks":           repeat(strings.Repeat("`a", 2000) + "\n\n"),
		"refdefs x500 chunks":       repeat(strings.Repeat("[a]: /x\n", 500) + "\n"),
		"> depth 32, 1 line each":   repeat(strings.Repeat(">", 32) + " a\n"),
		"> depth 32 spaced":         repeat(strings.Repeat("> ", 32) + "a\n"),
		"list indent 256":           repeat(strings.Repeat(" ", 256) + "- a\n"),
		"list nest 1..40":           repeat(strings.Repeat("  - a\n", 1) + strings.Repeat(" ", 40) + "- b\n"),
		"one paragraph, no marks":   repeat("word "),
		"table 2 cols":              repeat("|a|b|\n|-|-|\n"),
		"inline html":               repeat("<span>a</span> "),
	}
}

func TestViewMarkdownWorstCaseTimings(t *testing.T) {
	for name, src := range worstUnderTheScan(viewMarkdownMaxBytes) {
		if reason := viewMarkdownPathological([]byte(src)); reason != "" {
			t.Logf("%-28s refused by the scan (%s)", name, reason)
			continue
		}
		start := time.Now()
		doc, reason, err := renderBounded([]byte(src), "a.md")
		took := time.Since(start)
		t.Logf("%-28s %8v rendered=%v reason=%q", name, took.Round(time.Millisecond), doc != nil, reason)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if took > viewRenderTimeout+time.Second {
			t.Errorf("%s: %v is past the deadline", name, took)
		}
	}
}

// The cap is a number the docs and the note quote, so pin the literal: the
// size tests use the constant and would follow it anywhere.
func TestViewMarkdownLimitsAreTheDocumentedNumbers(t *testing.T) {
	if viewMarkdownMaxBytes != 128*1024 || viewMarkdownMaxBlockquote != 32 || viewMarkdownMaxDelims != 4000 || viewMarkdownMaxIndent != 256 {
		t.Errorf("limits changed: %d %d %d %d; update docs/files.md and viewReasonTooBig", viewMarkdownMaxBytes, viewMarkdownMaxBlockquote, viewMarkdownMaxDelims, viewMarkdownMaxIndent)
	}
	if !strings.Contains(viewReasonTooBig, "128 KiB") {
		t.Error("viewReasonTooBig names a different cap")
	}
	if cap(viewRenderSlots) != 1 || viewRenderWait != 2*time.Second || viewRenderTimeout != 2*time.Second {
		t.Errorf("render bounds changed: %d slots, wait %v, timeout %v", cap(viewRenderSlots), viewRenderWait, viewRenderTimeout)
	}
}

// Allowing iframe, object, script or embed in the policy changes nothing:
// bluemonday drops them whatever the policy says, so a mutant that widens our
// policy to include them is equivalent, and the guard against them is the
// library's. This pins that library behaviour, so an upgrade that changed it
// shows up here and not in production.
func TestBluemondayNeverEmitsActiveElements(t *testing.T) {
	p := bluemonday.UGCPolicy()
	p.AllowElements("iframe", "object", "script", "embed")
	out := strings.ToLower(p.Sanitize(`<iframe src="x">a</iframe><object data="x">b</object><script>c</script><embed src="x">`))
	for _, el := range []string{"<iframe", "<object", "<script", "<embed"} {
		if strings.Contains(out, el) {
			t.Errorf("bluemonday emitted %s: %s", el, out)
		}
	}
}

func mustRenderAt(t *testing.T, filePath, src string) string {
	t.Helper()
	out, err := renderMarkdown([]byte(src), filePath)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// The cost of the child per render, for the PR: a small file in-process and
// through renderBounded, and the test binary's size, which is far larger than
// the API's (so this overstates the real overhead).
func TestViewMarkdownSpawnOverhead(t *testing.T) {
	src := []byte("# Title\n\nsome *text* and a [link](a.md).\n")
	const runs = 30
	start := time.Now()
	for i := 0; i < runs; i++ {
		if _, err := renderMarkdown(src, "a.md"); err != nil {
			t.Fatal(err)
		}
	}
	inProc := time.Since(start) / runs
	start = time.Now()
	for i := 0; i < runs; i++ {
		if doc, reason, err := renderBounded(src, "a.md"); doc == nil {
			t.Fatalf("%q %v", reason, err)
		}
	}
	child := time.Since(start) / runs
	exe, _ := os.Executable()
	fi, _ := os.Stat(exe)
	t.Logf("per render: in-process %v, through the child %v (binary %d MiB)", inProc.Round(10*time.Microsecond), child.Round(100*time.Microsecond), fi.Size()>>20)
	if child > time.Second {
		t.Errorf("a child render took %v", child)
	}
}

// The child's own input checks, called directly: the parent checks first, so
// these are the second line.
func TestRunMarkdownChildInput(t *testing.T) {
	run := func(in string) (int, string) {
		var out bytes.Buffer
		code := runMarkdownChild(strings.NewReader(in), &out)
		return code, out.String()
	}
	if code, out := run("docs/a.md\n# Hi\n"); code != 0 || !strings.Contains(out, "<h1") || !strings.Contains(out, "<title>Hi</title>") {
		t.Errorf("valid: %d %q", code, out)
	}
	if code, _ := run("no newline at all"); code != 2 {
		t.Errorf("no path line: %d", code)
	}
	if code, _ := run("a.md\n" + strings.Repeat("a", viewMarkdownMaxBytes+1)); code != 2 {
		t.Errorf("source over the cap: %d", code)
	}
	if code, out := run("a/b/c.md\n[x](../../../u)\n"); code != 0 || !strings.Contains(out, "(link removed)") {
		t.Errorf("the path line sets the folder depth: %d %q", code, out)
	}
	if code, out := run("docs/plain.md\nno heading\n"); code != 0 || !strings.Contains(out, "<title>plain.md</title>") {
		t.Errorf("the path line names the title: %d %q", code, out)
	}
}
