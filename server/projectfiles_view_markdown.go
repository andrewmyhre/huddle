package server

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"go.uber.org/zap"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Server-side Markdown for the view route (IMM-2686, epic IMM-2684).
//
// A .md or .markdown file is rendered to an HTML document on the server:
// goldmark (CommonMark plus GFM tables, strikethrough, task lists and
// autolinks), then bluemonday's UGC policy, then a pass over the sanitized
// tree that fixes up links. The page carries no script and its stylesheet is
// inline, which the view CSP already allows (style-src 'unsafe-inline'). The
// sandbox CSP of every /view/ response still applies, so even a hole in the
// sanitizer would give a script no cookie and no storage.
//
// Relative links and images stay relative: the browser resolves them against
// /view/{token}/{path}, so they land under the same token. An absolute path
// ("/api/v1/me") would resolve against the app's origin, so it is stripped.
// javascript:, data: and every other scheme but http, https and mailto is
// stripped. External http(s) links open in a new tab, which the sandbox's
// allow-popups permits.

// Goldmark's parse time is superlinear on some inputs (nested ">", unmatched
// emphasis or bracket runs, long reference-definition lists, and, until the
// id scheme below, a flood of headings) and cannot be cancelled in-process.
// Measured on the dev host (go test, loaded): `>` repeated took 1.7s at 64 KiB
// and 7.2s at 128 KiB; "*a" repeated 0.6s and 2.8s; "![a](" 1.0s and 4.4s;
// "# h" lines 116s at 128 KiB. A pre-scan can only chase the shapes already
// found, so the CPU bound is real, not heuristic: the render runs in a child
// process (this binary, re-executed in a hidden mode) that is killed when the
// deadline passes. In order, a Markdown file is shown as text, with a note,
// when:
//
//   - it is over viewMarkdownMaxBytes;
//   - viewMarkdownPathological (a cheap pre-scan, a first line of defence and
//     nothing more) refuses its shape;
//   - no render slot frees within viewRenderWait (viewRenderSlots, one, is
//     process-wide, and a slot frees when its child has exited);
//   - the child outlives viewRenderTimeout and is killed;
//   - the child fails or panics.
//
// A hostile file therefore costs at most viewRenderTimeout of one core, at
// niceness 19, and about 64 MiB, and only one render runs at a time. The child
// gets only the source on stdin (the file's path on the first line) and none
// of the parent's environment, so no credential reaches it through its
// environment. It is not sandboxed: it runs as the API's uid and shares its
// filesystem and network. The child is defence in depth for CPU and for
// panics, not a security boundary.
const (
	// viewMarkdownMaxBytes is the largest Markdown source that is rendered.
	viewMarkdownMaxBytes = 128 << 10
	// viewMarkdownMaxBlockquote is the deepest run of ">" markers on a line.
	viewMarkdownMaxBlockquote = 32
	// viewMarkdownMaxDelims is the most inline delimiters (* _ ` [ ! <) in one
	// blank-line-separated chunk outside a code fence. Inline parsing is
	// quadratic in this number; 4000 costs a few milliseconds.
	viewMarkdownMaxDelims = 4000
	// viewMarkdownMaxIndent is the most leading spaces on a line outside a
	// code fence, which bounds list nesting.
	viewMarkdownMaxIndent = 256
)

// Variables, so a test can shorten them.
var (
	viewRenderWait    = 2 * time.Second
	viewRenderTimeout = 2 * time.Second
	// viewRenderSlots holds one token per running render.
	viewRenderSlots = make(chan struct{}, 1)
	// viewChildExtraEnv is added to the child's environment. Only a test sets
	// it (see viewChildHook).
	viewChildExtraEnv []string
	// viewChildHook, when set, runs in the child before it renders and is
	// given $HUDDLE_MD_TEST_MODE. Only a test sets it, from a package-level
	// initializer, so the child (a re-executed test binary) has it too.
	viewChildHook func(mode string)
	// viewParentHook, when set, runs in the parent before the child starts. A
	// test sets it to make the parent panic.
	viewParentHook func()
)

// Why a Markdown file is shown as text and not rendered.
const (
	viewReasonTooBig  = "it is larger than 128 KiB"
	viewReasonComplex = "its structure is too deeply nested or too dense to render safely"
	viewReasonBusy    = "the server is busy rendering other files"
	viewReasonSlow    = "rendering it took too long"
	viewReasonFailed  = "rendering it failed"
)

// viewMarkdownNote opens the text a file is sent as when it is not rendered.
func viewMarkdownNote(reason string) string {
	return "[Huddle: this Markdown file is shown as text and not rendered, because " + reason + ". Add ?raw=1 or download it for the same text.]\n\n"
}

// viewMarkdownNoteHeader repeats the reason for a client that is not a person.
const viewMarkdownNoteHeader = "X-Huddle-View-Note"

// viewMarkdownPathological pre-scans src in one linear pass and returns a
// reason when its shape would make the parser slow. A false positive costs a
// readable page shown as text, so the limits are far above real documents.
func viewMarkdownPathological(src []byte) string {
	var fence fenceInfo
	delims := 0
	for len(src) > 0 {
		var line []byte
		if i := bytes.IndexByte(src, '\n'); i >= 0 {
			line, src = src[:i], src[i+1:]
		} else {
			line, src = src, nil
		}
		trim := bytes.TrimLeft(line, " ")
		if fence.open {
			if fence.closes(line) {
				fence = fenceInfo{}
			}
			continue
		}
		if len(line)-len(trim) > viewMarkdownMaxIndent {
			return viewReasonComplex
		}
		if f, ok := openFence(line); ok {
			fence = f
			continue
		}
		if len(bytes.TrimSpace(line)) == 0 {
			delims = 0
			continue
		}
		depth := 0
		for _, c := range trim {
			if c == '>' {
				depth++
			} else if c != ' ' {
				break
			}
		}
		if depth > viewMarkdownMaxBlockquote {
			return viewReasonComplex
		}
		for _, c := range line {
			switch c {
			case '*', '_', '`', '[', '!', '<':
				delims++
			}
		}
		if delims > viewMarkdownMaxDelims {
			return viewReasonComplex
		}
	}
	return ""
}

// fenceInfo is an open code fence: its character and length.
type fenceInfo struct {
	open bool
	ch   byte
	n    int
}

// openFence reports whether line opens a fenced code block, by CommonMark's
// rule: 0 to 3 leading spaces (four is indented code), a run of at least three
// backticks or tildes, and, for backticks, no backtick in the info string.
func openFence(line []byte) (fenceInfo, bool) {
	sp := 0
	for sp < len(line) && line[sp] == ' ' {
		sp++
	}
	if sp > 3 || sp >= len(line) || (line[sp] != '`' && line[sp] != '~') {
		return fenceInfo{}, false
	}
	ch := line[sp]
	n := 0
	for sp+n < len(line) && line[sp+n] == ch {
		n++
	}
	if n < 3 {
		return fenceInfo{}, false
	}
	if ch == '`' && bytes.IndexByte(line[sp+n:], '`') >= 0 {
		return fenceInfo{}, false
	}
	return fenceInfo{open: true, ch: ch, n: n}, true
}

// closes reports whether line closes the fence: 0 to 3 leading spaces, a run
// of the same character at least as long, and nothing but spaces after it.
func (f fenceInfo) closes(line []byte) bool {
	sp := 0
	for sp < len(line) && line[sp] == ' ' {
		sp++
	}
	if sp > 3 {
		return false
	}
	n := 0
	for sp+n < len(line) && line[sp+n] == f.ch {
		n++
	}
	return n >= f.n && len(bytes.Trim(line[sp+n:], " \t")) == 0
}

// renderBounded renders src, or says why it did not: the second result is a
// reason (one of the viewReason constants) and the document is then nil. It
// never panics: a panic in the parent's own code is a failed render.
func renderBounded(src []byte, filePath string) (doc []byte, reason string, err error) {
	defer func() {
		if r := recover(); r != nil {
			doc, reason, err = nil, viewReasonFailed, nil
		}
	}()
	if len(src) > viewMarkdownMaxBytes {
		return nil, viewReasonTooBig, nil
	}
	if r := viewMarkdownPathological(src); r != "" {
		return nil, r, nil
	}
	wait := time.NewTimer(viewRenderWait)
	defer wait.Stop()
	select {
	case viewRenderSlots <- struct{}{}:
	case <-wait.C:
		return nil, viewReasonBusy, nil
	}
	// The slot frees when the child has exited, killed or not.
	defer func() { <-viewRenderSlots }()
	if viewParentHook != nil {
		viewParentHook()
	}
	return renderInChild(src, filePath)
}

// viewMarkdownChildEnv is set, to "1", only in the render child's environment.
const viewMarkdownChildEnv = "HUDDLE_MD_RENDER_CHILD"

// viewChildOutputMax bounds what the parent will hold of a child's stdout.
const viewChildOutputMax = 8 << 20

// renderInChild runs renderMarkdown in a re-executed copy of this binary and
// kills it after viewRenderTimeout.
func renderInChild(src []byte, filePath string) ([]byte, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, viewReasonFailed, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), viewRenderTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	// None of the parent's environment (no credential, no config). This is
	// not a sandbox: the child shares the parent's uid, filesystem and network.
	cmd.Env = append([]string{viewMarkdownChildEnv + "=1", "GOMEMLIMIT=64MiB", "GOGC=50", "GOMAXPROCS=1"}, viewChildExtraEnv...)
	cmd.Stdin = io.MultiReader(strings.NewReader(filePath+"\n"), bytes.NewReader(src))
	var out limitedBuffer
	out.max = viewChildOutputMax
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 500 * time.Millisecond
	runErr := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, viewReasonSlow, nil
	}
	if runErr != nil || out.over || out.buf.Len() == 0 {
		return nil, viewReasonFailed, nil
	}
	return out.buf.Bytes(), "", nil
}

// limitedBuffer is a bytes.Buffer that stops accepting past max.
type limitedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		return 0, errors.New("render output too large")
	}
	return b.buf.Write(p)
}

// The server package doubles as the render child: when the parent re-executes
// the binary with viewMarkdownChildEnv set, nothing else of the program may
// start, so this runs from init and exits.
func init() {
	if os.Getenv(viewMarkdownChildEnv) == "1" {
		lowerChildPriority()
		os.Exit(runMarkdownChild(os.Stdin, os.Stdout))
	}
}

// runMarkdownChild reads the file path (one line) and the source from in,
// writes the rendered document to out and returns the exit code. A panic is a
// failure, not a crash with a stack on stdout.
func runMarkdownChild(in io.Reader, out io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			code = 3
		}
	}()
	data, err := io.ReadAll(io.LimitReader(in, viewMarkdownMaxBytes+8192))
	if err != nil {
		return 2
	}
	pathLine, src, ok := bytes.Cut(data, []byte("\n"))
	if !ok || len(src) > viewMarkdownMaxBytes {
		return 2
	}
	if viewChildHook != nil {
		viewChildHook(os.Getenv("HUDDLE_MD_TEST_MODE"))
	}
	doc, err := renderMarkdown(src, string(pathLine))
	if err != nil {
		return 2
	}
	if _, err := out.Write(doc); err != nil {
		return 2
	}
	return 0
}

// isViewMarkdown reports whether the file is Markdown by its extension.
func isViewMarkdown(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

var viewMarkdown = sync.OnceValue(func() goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		// Raw HTML in a README (<details>, <img>) is kept, then sanitized.
		// The sanitizer is the guard, not goldmark's omission of raw HTML.
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)
})

var viewMarkdownPolicy = sync.OnceValue(func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	// Task lists: goldmark writes <input checked disabled type=checkbox>.
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.AllowAttrs("checked", "disabled").OnElements("input")
	// Heading ids, for #fragment links to a heading.
	p.AllowAttrs("id").Matching(regexp.MustCompile(`^[A-Za-z0-9_-]+$`)).OnElements("h1", "h2", "h3", "h4", "h5", "h6")
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[A-Za-z0-9_+-]+$`)).OnElements("code")
	// Only these schemes survive, on any attribute that takes a URL.
	p.AllowURLSchemes("http", "https", "mailto")
	p.AllowRelativeURLs(true)
	p.RequireParseableURLs(true)
	return p
})

// renderMarkdown returns the HTML document for src, the source of the file at
// filePath (relative to the token's root, as in the URL). The base name is the
// title when the text has no heading, and the directory is what relative links
// resolve against.
func renderMarkdown(src []byte, filePath string) ([]byte, error) {
	var body bytes.Buffer
	pc := parser.NewContext(parser.WithIDs(newViewHeadingIDs()))
	if err := viewMarkdown().Convert(src, &body, parser.WithContext(pc)); err != nil {
		return nil, err
	}
	clean := viewMarkdownPolicy().SanitizeBytes(body.Bytes())
	fixed, title, err := fixViewLinks(clean, viewDirDepth(filePath))
	if err != nil {
		return nil, err
	}
	if title == "" {
		title = path.Base(filePath)
	}
	var doc bytes.Buffer
	doc.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	doc.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1, viewport-fit=cover\">\n")
	doc.WriteString("<title>" + html.EscapeString(title) + "</title>\n<style>" + viewMarkdownCSS + "</style>\n</head>\n<body>\n<main>\n")
	doc.Write(fixed)
	doc.WriteString("\n</main>\n</body>\n</html>\n")
	return doc.Bytes(), nil
}

// viewDirDepth is how many folders deep the file is below the token's root:
// "a/b/c.md" is 2. That many ".." segments stay inside /view/{token}/.
func viewDirDepth(filePath string) int {
	return strings.Count(filePath, "/")
}

// viewURLAttrs are the attributes, after UGC sanitizing, that hold a URL.
var viewURLAttrs = map[string]bool{"href": true, "src": true, "cite": true}

// urlKind classifies a URL value found in sanitized HTML.
type urlKind int

const (
	urlRelative urlKind = iota // resolves under the document's own prefix: keep
	urlExternal                // http or https: keep
	urlDrop                    // would leave the prefix, or is not a link: strip
)

// classifyViewURL decides what to do with one URL value found on a page whose
// file sits depth folders below the token's root. The sanitizer has already
// limited schemes; this is the second look, and the only one that knows an
// absolute path would reach the app's origin and that "../" can climb out of
// /view/{token}/.
func classifyViewURL(v string, depth int) urlKind {
	v = strings.TrimSpace(v)
	if v == "" {
		return urlDrop
	}
	// A backslash is a slash to a browser: "\\evil.example" is protocol
	// relative. Control characters hide a scheme from a parser.
	if strings.ContainsAny(v, "\\\x00\t\r\n") {
		return urlDrop
	}
	u, err := url.Parse(v)
	if err != nil {
		return urlDrop
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return urlExternal
	case "mailto":
		return urlRelative // kept, but it is no page: no new tab
	case "":
	default:
		return urlDrop
	}
	if u.Host != "" || strings.HasPrefix(v, "/") {
		return urlDrop // "//host/x" and "/api/v1/me" both leave the prefix
	}
	// The browser decodes %2e%2e to ".." before it resolves the path, so walk
	// the decoded path (u.Path) and count how far it climbs. A decoded "/" or
	// "\\" inside a segment is a separator too.
	up := depth
	for _, seg := range strings.Split(strings.ReplaceAll(u.Path, "\\", "/"), "/") {
		switch seg {
		case "..":
			up--
			if up < 0 {
				return urlDrop
			}
		case ".", "":
		default:
			up++
		}
	}
	return urlRelative
}

func hasViewAttr(n *xhtml.Node, key string) (int, bool) {
	for i, a := range n.Attr {
		if a.Key == key {
			return i, true
		}
	}
	return 0, false
}

// fixViewLinks walks the sanitized fragment: it strips URL attributes that
// would leave the document's prefix, opens external links in a new tab, and
// returns the text of the first heading for the title.
func fixViewLinks(frag []byte, depth int) ([]byte, string, error) {
	ctx := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := xhtml.ParseFragment(bytes.NewReader(frag), ctx)
	if err != nil {
		return nil, "", err
	}
	root := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Body, Data: "body"}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	title := ""
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			external := false
			kept := n.Attr[:0]
			for _, a := range n.Attr {
				if viewURLAttrs[a.Key] {
					switch classifyViewURL(a.Val, depth) {
					case urlDrop:
						continue
					case urlExternal:
						if a.Key == "href" && n.Data == "a" {
							external = true
						}
					}
				}
				if n.Data == "a" && (a.Key == "target" || a.Key == "rel") {
					continue
				}
				kept = append(kept, a)
			}
			n.Attr = kept
			if external {
				n.Attr = append(n.Attr, xhtml.Attribute{Key: "target", Val: "_blank"}, xhtml.Attribute{Key: "rel", Val: "noopener noreferrer"})
			}
			if n.Data == "a" {
				if _, ok := hasViewAttr(n, "href"); !ok {
					// The sanitizer or this pass removed the link: keep its
					// text and say so, so the page does not read as if the
					// author had written plain text.
					n.Data, n.DataAtom = "span", atom.Span
					n.Attr = []xhtml.Attribute{{Key: "class", Val: "removed"}, {Key: "title", Val: "link removed"}}
					n.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: " (link removed)"})
				}
			}
			if title == "" && n.Data == "h1" {
				title = strings.TrimSpace(nodeText(n))
			}
		}
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			walk(c)
			if c.Type == xhtml.ElementNode && c.Data == "img" {
				if _, ok := hasViewAttr(c, "src"); !ok {
					alt := ""
					if i, ok := hasViewAttr(c, "alt"); ok {
						alt = c.Attr[i].Val
					}
					rep := &xhtml.Node{Type: xhtml.ElementNode, Data: "span", DataAtom: atom.Span,
						Attr: []xhtml.Attribute{{Key: "class", Val: "removed"}, {Key: "title", Val: "image removed"}}}
					rep.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: strings.TrimSpace(alt + " (image removed)")})
					n.InsertBefore(rep, c)
					n.RemoveChild(c)
					c = next
					continue
				}
			}
			c = next
		}
	}
	walk(root)
	var out bytes.Buffer
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if err := xhtml.Render(&out, c); err != nil {
			return nil, "", err
		}
	}
	return out.Bytes(), title, nil
}

func nodeText(n *xhtml.Node) string {
	if n.Type == xhtml.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(nodeText(c))
	}
	return b.String()
}

// serveMarkdown answers a view request for a Markdown file with the rendered
// document, or, when it cannot render it (renderBounded), with the source as
// text and a note. f is opened without a Range so the whole file is seen.
func (a *ProjectFilesAPI) serveMarkdown(ctx context.Context, w http.ResponseWriter, f *openedFile, p string) {
	h := w.Header()
	h.Set("Content-Disposition", "inline")
	var head []byte
	reason := viewReasonTooBig
	if f.c.Size <= viewMarkdownMaxBytes {
		var err error
		head, err = io.ReadAll(io.LimitReader(f.c.Body, viewMarkdownMaxBytes+1))
		if err != nil {
			a.log.Warn("view: read markdown failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			writeProblem(w, http.StatusBadGateway, "the file could not be read")
			return
		}
		var doc []byte
		doc, reason, err = renderBounded(head, p)
		if err != nil {
			a.log.Warn("view: render markdown failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			writeProblem(w, http.StatusInternalServerError, "the file could not be rendered")
			return
		}
		if reason == "" {
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Content-Length", strconv.Itoa(len(doc)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(doc)
			return
		}
	}
	// Not rendered: the source, as text, with the note first. head is the
	// start of the file when it was read, and the rest of the body follows.
	note := viewMarkdownNote(reason)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set(viewMarkdownNoteHeader, "markdown shown as text: "+reason)
	if f.c.Size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(int64(len(note))+f.c.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, note)
	_, _ = w.Write(head)
	a.copyBody(ctx, w, f)
}

const viewMarkdownCSS = `
:root{color-scheme:light dark;--fg:#1f2328;--bg:#fff;--muted:#59636e;--rule:#d1d9e0;--code:#f6f8fa;--link:#0969da}
@media (prefers-color-scheme:dark){:root{--fg:#e6edf3;--bg:#0d1117;--muted:#9198a1;--rule:#3d444d;--code:#151b23;--link:#4493f8}}
html{-webkit-text-size-adjust:100%}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.6 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{padding:1rem max(1rem,env(safe-area-inset-right,0px)) 3rem max(1rem,env(safe-area-inset-left,0px));overflow-wrap:anywhere}
h1,h2,h3,h4,h5,h6{line-height:1.25;margin:1.6em 0 .6em}
h1,h2{padding-bottom:.3em;border-bottom:1px solid var(--rule)}
a{color:var(--link)}
img{max-width:100%;height:auto}
pre,code{font:.875em ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
code{background:var(--code);padding:.15em .35em;border-radius:4px}
pre{background:var(--code);padding:.8rem 1rem;border-radius:6px;overflow:auto}
pre code{background:none;padding:0}
span.removed{color:var(--muted);font-style:italic}
blockquote{margin:1em 0;padding:0 1em;color:var(--muted);border-left:.25em solid var(--rule)}
table{border-collapse:collapse;display:block;overflow:auto;max-width:100%}
th,td{border:1px solid var(--rule);padding:.35em .7em}
hr{border:0;border-top:1px solid var(--rule)}
ul.contains-task-list,li.task-list-item{list-style:none}
input[type=checkbox]{margin-right:.4em}
`

// viewHeadingIDs makes heading ids in constant time per heading. Goldmark's own
// scheme probes "h", "h-1", "h-2" and so on until a free one, which is
// quadratic over a document of identical headings (116s for 128 KiB of
// "# h"). This one keeps the next suffix per base, so each call does O(1)
// probes: a probe can only collide with an id some earlier heading took, and
// the counter moves past it for good.
type viewHeadingIDs struct {
	used map[string]struct{}
	next map[string]int
}

func newViewHeadingIDs() *viewHeadingIDs {
	return &viewHeadingIDs{used: map[string]struct{}{}, next: map[string]int{}}
}

// viewIDSlug lowercases value to letters, digits and "-", at most 64 bytes.
func viewIDSlug(value []byte) string {
	var b strings.Builder
	dash := false
	for _, r := range string(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 32)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "heading"
	}
	return slug
}

func (h *viewHeadingIDs) Generate(value []byte, _ ast.NodeKind) []byte {
	base := viewIDSlug(value)
	id := base
	for {
		if _, taken := h.used[id]; !taken {
			break
		}
		h.next[base]++
		id = base + "-" + strconv.Itoa(h.next[base])
	}
	h.used[id] = struct{}{}
	return []byte(id)
}

func (h *viewHeadingIDs) Put(value []byte) { h.used[string(value)] = struct{}{} }
