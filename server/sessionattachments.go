package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Attachments by reference (IMM-2220). A message may name files of any
// type by URL; Huddle fetches each when it accepts the message, sniffs its
// type, keeps the bytes in session_attachments until no queued message
// needs them, and sends them to the harness on the Prompt. The harness
// gives an inline one to the model as a content block (an image, a PDF)
// and writes any other into the working directory as a file named in the
// prompt. See docs/sessions.md, Attachments.

// The caps on a message's attachments. maxAttachmentBytes and
// maxMessageAttachmentBytes bound what one request makes the server hold
// in memory, store and send on one gRPC message. maxInlineBytes keeps an
// inline block's base64 form within the Messages API's 5 MiB per image; a
// larger image or PDF is delivered as a file instead. The model's own
// limits (pixels, pages, how many blocks a session may carry) are the
// provider's to enforce.
const (
	maxAttachmentsPerMessage  = 20
	maxAttachmentBytes        = 20 << 20
	maxMessageAttachmentBytes = 32 << 20
	maxInlineBytes            = 3_750_000
	// maxInlineMessageBytes bounds the bytes of one message's attachments
	// that would go inline, so that message's blocks, base64 encoded (4/3
	// larger, about 27 MB), stay well within the Messages API's 32 MB
	// request. A model call carries the whole history, so blocks from
	// earlier turns count toward that request too; a model call over it
	// fails with the provider's request-too-large error, and so does the
	// turn (docs/sessions.md, Attachments).
	maxInlineMessageBytes = 20 << 20
	// maxQueuedAttachmentBytes bounds the attachment bytes one session
	// keeps for its queued messages: a run holds each queued message's bytes
	// in memory until it sends it, and a resume reads them all at once.
	maxQueuedAttachmentBytes = 64 << 20
	// maxAttachmentURLBytes bounds a URL as given, query string included.
	maxAttachmentURLBytes = 4096
	// maxAttachmentNameBytes bounds a name as given.
	maxAttachmentNameBytes = 255
	// attachmentFetchTimeout bounds one attachment's fetch, connection to
	// last byte; attachmentFetchTotal bounds all of a message's, which run
	// one at a time.
	attachmentFetchTimeout = 30 * time.Second
	attachmentFetchTotal   = 90 * time.Second
	// maxAttachmentRedirects is how many redirects a fetch follows, each to
	// an allow-listed origin only.
	maxAttachmentRedirects = 3
)

// specialMediaTypes are the types Huddle treats specially, since they can
// go to the model as content blocks: for these the sniffed type is the
// truth, and one given that disagrees with the bytes is refused.
var specialMediaTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true, "application/pdf": true,
}

// imageMediaTypes are the image types of specialMediaTypes.
var imageMediaTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// octetStream is the type of bytes nothing recognises; given by a caller it
// claims nothing.
const octetStream = "application/octet-stream"

// magicTypes are signatures http.DetectContentType does not know, checked
// when it answers octetStream or text/plain.
var magicTypes = []struct {
	prefix    string
	mediaType string
}{
	{"7z\xbc\xaf\x27\x1c", "application/x-7z-compressed"},
	{"\xfd7zXZ\x00", "application/x-xz"},
	{"BZh", "application/x-bzip2"},
	{"\x28\xb5\x2f\xfd", "application/zstd"},
	{"SQLite format 3\x00", "application/vnd.sqlite3"},
}

// sniffMediaType is data's media type without parameters:
// http.DetectContentType's answer, or a magicTypes match where it knows
// none or takes the bytes for text.
func sniffMediaType(data []byte) string {
	t := http.DetectContentType(data)
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = t[:i]
	}
	// A bzip2 stream starts with ASCII, so text/plain is no answer either.
	if t == octetStream || t == "text/plain" {
		for _, m := range magicTypes {
			if strings.HasPrefix(string(data), m.prefix) {
				return m.mediaType
			}
		}
	}
	return t
}

// AttachmentInput is one attachment of a message, by reference. No field
// has a schema constraint on purpose: a schema violation's error echoes the
// value, and a presigned URL's query string is a credential, so all are
// checked in the handler, whose errors never quote a query string.
type AttachmentInput struct {
	URL         string `json:"url,omitempty" required:"false" doc:"Where to fetch the file: https, or http only on an origin the server allows it for. Fetched once, when the message is accepted, never again; a presigned URL need only be valid until then. Its query string is never stored, logged or shown. Exactly one of url and project_path is given."`
	ProjectPath string `json:"project_path,omitempty" required:"false" doc:"A file in the project's files (IMM-2432), such as one uploaded to chat_attachments/: a path relative to the project's folder, with no leading or trailing slash, no empty, . or .. segment and at most 4096 bytes. It is read through the files broker when the message is accepted, as the sender: the sender needs ProjectFiles: Read in the project (403 otherwise). A path that is missing, is a directory or is over the 20 MiB attachment cap is 422; a files service that is not configured is 503, and one that is busy or does not answer is 502. Exactly one of url and project_path is given."`
	MediaType   string `json:"media_type,omitempty" required:"false" doc:"The file's media type, if the caller knows it (parameters are dropped). The server sniffs the type from the bytes either way: for an image (PNG, JPEG, WebP, GIF) or a PDF the sniffed type wins, and a type given that disagrees with such bytes, or that names one of these types for other bytes, is refused. application/octet-stream claims nothing."`
	Name        string `json:"name,omitempty" required:"false" doc:"A file name for the attachment, at most 255 bytes with no control characters; the URL path's last segment when absent. A harness sanitises it before writing the file."`
}

// ConversationAttachment is an attachment as a message shows it: the
// reference it was fetched from without its query string or fragment, its
// name, its types and its size.
type ConversationAttachment struct {
	URL               string `json:"url,omitempty" required:"false" doc:"The URL the file was fetched from, without its query string or fragment, so a presigned URL's signature is never shown. Absent for an attachment taken from the project's files (see project_path)."`
	ProjectPath       string `json:"project_path,omitempty" required:"false" doc:"The project file the attachment was read from (IMM-2432), as sent; absent for an attachment fetched by URL. The log links the attachment to this path in the project's files. The message holds the bytes as read when it was accepted, so a file that is later moved, replaced or deleted still shows here by its old path."`
	Name              string `json:"name" doc:"The name given, or the URL path's last segment; may be empty."`
	MediaType         string `json:"media_type" doc:"The type Huddle settled on and delivers it as: the sniffed type for an image or a PDF, else the type given, else the sniffed type."`
	SniffedMediaType  string `json:"sniffed_media_type" doc:"The type sniffed from the bytes (application/octet-stream when nothing matched)."`
	DeclaredMediaType string `json:"declared_media_type,omitempty" required:"false" doc:"The type the caller gave; absent when none was."`
	SizeBytes         int    `json:"size_bytes" doc:"The file's size as fetched."`
	Width             int    `json:"width,omitempty" required:"false" doc:"The picture's width in pixels as it is drawn (IMM-2852), read from the image header when the message was accepted: a PNG, JPEG, GIF or WebP only, a JPEG's EXIF orientation applied (a photo turned a quarter has its sides swapped). Absent for any other file, for an image whose header does not read, and for a message accepted before this was recorded."`
	Height            int    `json:"height,omitempty" required:"false" doc:"The picture's height in pixels as it is drawn; absent exactly when width is."`
}

// storedAttachment is one entry of session_messages.attachments: the
// API's view plus the session_attachments row holding its bytes.
type storedAttachment struct {
	ID string `json:"id"`
	ConversationAttachment
}

// promptAttachment is one attachment of a message in flight: what the
// message shows (stored) and, until it is sent to the harness, its bytes.
type promptAttachment struct {
	stored storedAttachment
	data   []byte
}

// attachmentsJSON is ats as session_messages.attachments, nil for none.
func attachmentsJSON(ats []promptAttachment) []byte {
	if len(ats) == 0 {
		return nil
	}
	out := make([]storedAttachment, len(ats))
	for i, at := range ats {
		out[i] = at.stored
	}
	b, _ := json.Marshal(out)
	return b
}

// attachmentsFromJSON decodes session_messages.attachments; nil for
// none or for a value that does not decode.
func attachmentsFromJSON(raw []byte) []storedAttachment {
	if len(raw) == 0 {
		return nil
	}
	var out []storedAttachment
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// apiAttachments is what a message shows of its attachments.
func apiAttachments(as []storedAttachment) []ConversationAttachment {
	if len(as) == 0 {
		return nil
	}
	out := make([]ConversationAttachment, len(as))
	for i, a := range as {
		out[i] = a.ConversationAttachment
	}
	return out
}

// attachmentDelivery is how a harness delivers attachments, from its
// Hello, and whether the session's provider takes inline blocks.
type attachmentDelivery struct {
	inline   map[string]bool
	files    bool
	provider inlineSupport
}

func deliveryFromHello(c *harnessv1.Capabilities, providerInline inlineSupport) attachmentDelivery {
	d := attachmentDelivery{inline: map[string]bool{}, files: c.GetAttachmentFiles(), provider: providerInline}
	for _, t := range c.GetInlineMediaTypes() {
		d.inline[t] = true
	}
	return d
}

// inline reports whether at goes to the model as a content block: a type
// the harness inlines, a provider whose models take blocks, and small
// enough.
func (d attachmentDelivery) inlines(at promptAttachment) bool {
	return d.provider.takes(at.stored.MediaType) && d.inline[at.stored.MediaType] && len(at.data) <= maxInlineBytes
}

// promptAttachmentsWire is ats for hub.WithAttachments, each marked inline
// or not by d, or the index of the first d cannot deliver at all.
func promptAttachmentsWire(ats []promptAttachment, d attachmentDelivery) ([]*harnessv1.PromptAttachment, int) {
	out := make([]*harnessv1.PromptAttachment, len(ats))
	for i, at := range ats {
		inline := d.inlines(at)
		if !inline && !d.files {
			return nil, i
		}
		out[i] = &harnessv1.PromptAttachment{MediaType: at.stored.MediaType, Data: at.data, Name: at.stored.Name, Inline: inline}
	}
	return out, -1
}

// AttachmentPolicy says where a message's attachments may be fetched from, and
// fetches them (IMM-2220). The zero policy (nil) allows nowhere, so a
// server without HUDDLE_ATTACHMENT_ORIGINS refuses every attachment.
type AttachmentPolicy struct {
	// origins are the allowed scheme://host:port, the port always given.
	origins map[string]bool
	// private are the networks a fetch may connect into although they are
	// loopback, private, link-local or otherwise not public.
	private []netip.Prefix
	client  *http.Client
}

// NewAttachmentPolicy builds a policy from HUDDLE_ATTACHMENT_ORIGINS, a comma
// separated list of origins (scheme://host[:port], https, or http for an
// in-cluster store), and HUDDLE_ATTACHMENT_PRIVATE_CIDRS, a comma separated list
// of networks a fetch may connect into although they are not public (an
// in-cluster store's service range). Both empty is a nil policy: no attachment
// is ever fetched.
func NewAttachmentPolicy(origins, privateCIDRs string) (*AttachmentPolicy, error) {
	p := &AttachmentPolicy{origins: map[string]bool{}}
	for _, raw := range strings.Split(origins, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("HUDDLE_ATTACHMENT_ORIGINS: %q is not an origin (scheme://host[:port], https or http)", raw)
		}
		key, ok := originKey(u)
		if !ok {
			return nil, fmt.Errorf("HUDDLE_ATTACHMENT_ORIGINS: %q has an invalid port", raw)
		}
		p.origins[key] = true
	}
	for _, raw := range strings.Split(privateCIDRs, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(raw)
		if err != nil {
			return nil, fmt.Errorf("HUDDLE_ATTACHMENT_PRIVATE_CIDRS: %q is not a CIDR", raw)
		}
		p.private = append(p.private, pfx.Masked())
	}
	if len(p.origins) == 0 {
		if len(p.private) > 0 {
			return nil, errors.New("HUDDLE_ATTACHMENT_PRIVATE_CIDRS is set but HUDDLE_ATTACHMENT_ORIGINS is empty")
		}
		return nil, nil
	}
	p.client = p.newClient(nil)
	return p, nil
}

// withTLS makes the policy trust cfg's roots (tests).
func (p *AttachmentPolicy) withTLS(cfg *tls.Config) *AttachmentPolicy {
	p.client = p.newClient(cfg)
	return p
}

// newClient is the fetch client: no proxy (one would connect where the
// address check cannot see), every connection checked after DNS
// resolution (allowedAddr), redirects only to allowed origins.
func (p *AttachmentPolicy) newClient(tlsCfg *tls.Config) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Control runs once the address is resolved, before the connection
		// is made, so a name that resolves somewhere not allowed is never
		// connected to, whichever of its addresses is tried.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return errAttachmentAddress
			}
			if !p.allowedAddr(ap.Addr()) {
				return errAttachmentAddress
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        tlsCfg,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  attachmentFetchTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		// The body is read raw and capped; a compressed body could expand
		// past the cap before it is counted.
		DisableCompression: true,
		ForceAttemptHTTP2:  true,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   attachmentFetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxAttachmentRedirects {
				return errAttachmentRedirects
			}
			if _, ok := p.allowedURL(req.URL); !ok {
				return errAttachmentRedirectOff
			}
			return nil
		},
	}
}

var (
	errAttachmentAddress     = errors.New("the attachment host resolves to an address that is not allowed")
	errAttachmentRedirects   = fmt.Errorf("the attachment host redirected more than %d times", maxAttachmentRedirects)
	errAttachmentRedirectOff = errors.New("the attachment host redirected to an origin that is not allowed")
)

// allowedAddr reports whether a fetch may connect to a: any public unicast
// address, and any other only inside an allowed private network.
// Loopback, private, link-local (the metadata address 169.254.169.254
// among them), CGNAT, unspecified, multicast, the IPv6 site and unique
// local ranges, and IPv6 forms that embed an IPv4 address (IPv4-mapped,
// which is unmapped and checked as IPv4, IPv4-compatible, NAT64, 6to4 and
// Teredo) are not public. The allowed private networks apply to every
// allowed origin, not to one each.
func (p *AttachmentPolicy) allowedAddr(a netip.Addr) bool {
	return addrAllowed(a, p.private)
}

// addrAllowed is the address rule allowedAddr states, shared with the
// provider client (IMM-2259): a is allowed when it is public or inside one
// of private.
func addrAllowed(a netip.Addr, private []netip.Prefix) bool {
	a = a.Unmap()
	for _, pfx := range private {
		if pfx.Contains(a) {
			return true
		}
	}
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, pfx := range nonPublicNets {
		if pfx.Contains(a) {
			return false
		}
	}
	return true
}

// nonPublicNets are the ranges the netip predicates do not cover.
var nonPublicNets = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("fec0::/10"),
	// IPv4-compatible (::a.b.c.d, deprecated, and :: and ::1 among it),
	// 6to4 and Teredo addresses embed an IPv4 address a relay may reach, so
	// they are refused like it, unless allow-listed.
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
}

// originKey is u's scheme://host:port, lower case, the port always given.
func originKey(u *url.URL) (string, bool) {
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || host == "" {
		return "", false
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), true
}

// allowedURL is u's reference (scheme, host and path, no user info, query
// or fragment) when u is on an allowed origin.
func (p *AttachmentPolicy) allowedURL(u *url.URL) (string, bool) {
	if p == nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", false
	}
	key, ok := originKey(u)
	if !ok || !p.origins[key] {
		return "", false
	}
	return attachmentRef(u), true
}

// attachmentRef is u without its user info, query string or fragment.
func attachmentRef(u *url.URL) string {
	r := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}
	return r.String()
}

// attachmentRequest is one attachment checked and ready to fetch.
type attachmentRequest struct {
	u   *url.URL
	ref string
	// projectPath is set instead of u and ref for a file of the project's
	// files (IMM-2432).
	projectPath string
	mediaType   string
	name        string
}

// attachmentError is a 422 naming the attachment at body.attachments[i].
// msg must never hold a query string.
func attachmentError(i int, msg string) error {
	return huma.Error422UnprocessableEntity("invalid attachments", &huma.ErrorDetail{
		Location: fmt.Sprintf("body.attachments[%d]", i), Message: msg,
	})
}

// checkAttachments checks a message's attachments without fetching
// anything: their count, each URL's form and origin, and any media type
// given. A URL on an origin not allowed is refused here, so it is never
// fetched.
func (p *AttachmentPolicy) checkAttachments(in []AttachmentInput) ([]attachmentRequest, error) {
	if len(in) == 0 {
		return nil, nil
	}
	for _, a := range in {
		if p == nil && strings.TrimSpace(a.URL) != "" && a.ProjectPath == "" {
			return nil, huma.Error422UnprocessableEntity("this server takes no attachments by URL: no attachment origin is allowed (HUDDLE_ATTACHMENT_ORIGINS)")
		}
	}
	if len(in) > maxAttachmentsPerMessage {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("at most %d attachments per message", maxAttachmentsPerMessage))
	}
	out := make([]attachmentRequest, len(in))
	for i, a := range in {
		raw := strings.TrimSpace(a.URL)
		switch {
		case raw != "" && a.ProjectPath != "":
			return nil, attachmentError(i, "give url or project_path, not both")
		case raw == "" && a.ProjectPath == "":
			return nil, attachmentError(i, "give url or project_path")
		case a.ProjectPath != "":
			if err := checkProjectPath(a.ProjectPath); err != nil {
				return nil, attachmentError(i, err.Error())
			}
			mt, err := declaredMediaType(a.MediaType)
			if err != nil {
				return nil, attachmentError(i, err.Error())
			}
			name, err := attachmentName(a.Name, path.Base(a.ProjectPath))
			if err != nil {
				return nil, attachmentError(i, err.Error())
			}
			out[i] = attachmentRequest{projectPath: a.ProjectPath, mediaType: mt, name: name}
			continue
		}
		if len(raw) > maxAttachmentURLBytes {
			return nil, attachmentError(i, fmt.Sprintf("url must be 1 to %d bytes", maxAttachmentURLBytes))
		}
		u, err := url.Parse(raw)
		if err != nil || !u.IsAbs() || u.Host == "" {
			return nil, attachmentError(i, "url is not an absolute http or https URL")
		}
		if u.User != nil {
			return nil, attachmentError(i, "url must not carry a user name or password")
		}
		ref, ok := p.allowedURL(u)
		if !ok {
			return nil, attachmentError(i, "url is not on an origin this server fetches attachments from: "+originOf(u))
		}
		mt, err := declaredMediaType(a.MediaType)
		if err != nil {
			return nil, attachmentError(i, err.Error())
		}
		name, err := attachmentName(a.Name, urlBase(u))
		if err != nil {
			return nil, attachmentError(i, err.Error())
		}
		out[i] = attachmentRequest{u: u, ref: ref, mediaType: mt, name: name}
	}
	return out, nil
}

// checkProjectPath refuses a project_path that is not a plain relative path
// (IMM-2432): empty segments, ".", "..", a leading or trailing slash, a
// backslash, a control character, or more than maxAttachmentURLBytes. The
// broker confines every path to the project's folder as well (os.Root);
// this keeps a bad path from costing a broker call, and from ever reaching
// one.
func checkProjectPath(p string) error {
	if len(p) > maxAttachmentURLBytes || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) || strings.Contains(p, "\\") {
		return fmt.Errorf("project_path must be at most %d bytes of UTF-8 with no control characters or backslashes", maxAttachmentURLBytes)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("project_path must be a path relative to the project's folder, with no leading or trailing slash and no empty, . or .. segment")
		}
	}
	return nil
}

// urlBase is u's last path segment, "" when it has none.
func urlBase(u *url.URL) string {
	name := path.Base(u.Path)
	if name == "/" || name == "." {
		return ""
	}
	return name
}

// declaredMediaType is a given media type without its parameters, lower
// case: "" for none, or for application/octet-stream, which claims nothing.
func declaredMediaType(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil || len(mt) > 127 || !strings.Contains(mt, "/") {
		return "", errors.New("media_type is not a media type (type/subtype)")
	}
	if mt == octetStream {
		return "", nil
	}
	return mt, nil
}

// attachmentName is the name given, or fallback (the URL's or the project
// path's last segment): at most maxAttachmentNameBytes, valid UTF-8, no
// control characters.
func attachmentName(raw, fallback string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = fallback
	}
	if len(name) > maxAttachmentNameBytes || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("name must be at most %d bytes of UTF-8 with no control characters", maxAttachmentNameBytes)
	}
	return name, nil
}

// originOf is u's scheme://host[:port], for an error.
func originOf(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// attachmentFetchError is a fetch that failed: transient (the host did not
// answer, or answered 5xx), which is a 502, or not, a 422.
type attachmentFetchError struct {
	i         int
	msg       string
	transient bool
}

func (e *attachmentFetchError) Error() string { return e.msg }

// httpError is e as the API answers it.
func (e *attachmentFetchError) httpError() error {
	if e.transient {
		return huma.Error502BadGateway("attachment could not be fetched", &huma.ErrorDetail{
			Location: fmt.Sprintf("body.attachments[%d]", e.i), Message: e.msg,
		})
	}
	return attachmentError(e.i, e.msg)
}

// fetchAll fetches reqs in order, within attachmentFetchTotal, and checks each
// against the caps and its sniffed type. Each attachment's stored id is minted
// here. An error is an *attachmentFetchError, or ctx's error.
func (p *AttachmentPolicy) fetchAll(ctx context.Context, reqs []attachmentRequest, readPath pathReader) ([]promptAttachment, error) {
	ctx, cancel := context.WithTimeout(ctx, attachmentFetchTotal)
	defer cancel()
	out := make([]promptAttachment, 0, len(reqs))
	total := 0
	for i, r := range reqs {
		var data []byte
		var err error
		if r.projectPath != "" {
			data, err = readPath(ctx, i, r)
		} else {
			data, err = p.fetch(ctx, i, r)
		}
		if err != nil {
			return nil, err
		}
		total += len(data)
		if total > maxMessageAttachmentBytes {
			return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the message's attachments come to more than %d bytes", maxMessageAttachmentBytes)}
		}
		sniffed := sniffMediaType(data)
		settled := sniffed
		switch {
		case r.mediaType != "" && r.mediaType != sniffed && (specialMediaTypes[r.mediaType] || specialMediaTypes[sniffed]):
			return nil, &attachmentFetchError{i: i, msg: "the bytes are " + sniffed + ", not the media_type given (" + r.mediaType + ")"}
		case r.mediaType != "":
			settled = r.mediaType
		}
		id, err := newUUID()
		if err != nil {
			return nil, err
		}
		// The header only (imagedims.go): a decompression bomb costs nothing here.
		width, height, _ := imageDims(data)
		out = append(out, promptAttachment{
			stored: storedAttachment{ID: uuidString(id), ConversationAttachment: ConversationAttachment{
				URL: r.ref, ProjectPath: r.projectPath, Name: r.name, MediaType: settled, SniffedMediaType: sniffed, DeclaredMediaType: r.mediaType, SizeBytes: len(data),
				Width: width, Height: height,
			}},
			data: data,
		})
	}
	return out, nil
}

// fetch GETs one attachment, at most maxAttachmentBytes of it. Its errors name the
// attachment by index and never quote the URL: net/http's own errors carry
// the whole URL, query string included, so only their cause is kept.
func (p *AttachmentPolicy) fetch(ctx context.Context, i int, r attachmentRequest) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.u.String(), nil)
	if err != nil {
		return nil, &attachmentFetchError{i: i, msg: "url is not a valid request URL"}
	}
	req.Header.Set("User-Agent", "huddle-go")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fetchCause(ctx, i, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the attachment host answered %d", resp.StatusCode), transient: resp.StatusCode >= 500}
	}
	if resp.ContentLength > maxAttachmentBytes {
		return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the attachment is larger than %d bytes", maxAttachmentBytes)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, fetchCause(ctx, i, err)
	}
	if len(data) > maxAttachmentBytes {
		return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the attachment is larger than %d bytes", maxAttachmentBytes)}
	}
	if len(data) == 0 {
		return nil, &attachmentFetchError{i: i, msg: "the attachment is empty"}
	}
	return data, nil
}

// fetchCause is a failed fetch's error without its URL: the refusals this
// policy makes by name, a timeout, ctx ending, or a generic transient
// failure.
func fetchCause(ctx context.Context, i int, err error) error {
	switch {
	case errors.Is(err, errAttachmentAddress):
		return &attachmentFetchError{i: i, msg: errAttachmentAddress.Error()}
	case errors.Is(err, errAttachmentRedirectOff):
		return &attachmentFetchError{i: i, msg: errAttachmentRedirectOff.Error()}
	case errors.Is(err, errAttachmentRedirects):
		return &attachmentFetchError{i: i, msg: errAttachmentRedirects.Error()}
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &attachmentFetchError{i: i, msg: fmt.Sprintf("the message's attachments were not all fetched within %s", attachmentFetchTotal), transient: true}
	case ctx.Err() != nil:
		return ctx.Err()
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &attachmentFetchError{i: i, msg: fmt.Sprintf("the attachment host did not answer within %s", attachmentFetchTimeout), transient: true}
	}
	return &attachmentFetchError{i: i, msg: "the attachment host could not be reached", transient: true}
}

// dropAttachmentData is ims without their bytes, which the harness holds once
// the message is sent.
func dropAttachmentData(ims []promptAttachment) []promptAttachment {
	if len(ims) == 0 {
		return ims
	}
	out := make([]promptAttachment, len(ims))
	for i, im := range ims {
		out[i] = promptAttachment{stored: im.stored}
	}
	return out
}

// queuedAttachments is a queued message's attachments with their bytes from kept,
// or false when one of them is no longer kept.
func queuedAttachments(m sqlc.SessionMessage, kept map[string][]byte) ([]promptAttachment, bool) {
	as := attachmentsFromJSON(m.Attachments)
	if len(m.Attachments) > 0 && as == nil {
		return nil, false
	}
	out := make([]promptAttachment, 0, len(as))
	for _, a := range as {
		data, ok := kept[a.ID]
		if !ok {
			return nil, false
		}
		out = append(out, promptAttachment{stored: a, data: data})
	}
	return out, true
}

// errAttachmentsGone is why a queued message whose attachments are no longer kept
// failed without being sent.
const errAttachmentsGone = "the message's attachments are no longer stored, so it was not sent; send it again"

// failQueuedWithoutAttachments completes queued message m as failed, never
// sent, and answers it as the message now reads. r.mu need not be held:
// the run has not started.
func (r *sessionRun) failQueuedWithoutAttachments(m sqlc.SessionMessage) ConversationMessage {
	now := pgtype.Timestamptz{Time: r.c.now(), Valid: true}
	r.log.Warn("session: a queued message's attachments are no longer stored; failing it unsent", zap.Int32("n", m.N))
	r.counter.addError(r.scrub.text(fmt.Sprintf("message %d: %s", m.N, errAttachmentsGone)))
	r.ops = append(r.ops, sessionOp{complete: &sqlc.CompleteSessionMessageParams{
		SessionID: r.id, Generation: r.gen, N: m.N, CompletedAt: now,
		Success: pgtype.Bool{Bool: false, Valid: true}, Error: errAttachmentsGone,
	}})
	m.Queued, m.CompletedAt, m.Success, m.Error = false, now, pgtype.Bool{Bool: false, Valid: true}, errAttachmentsGone
	return sessionMessageFromRow(m)
}

// deleteSpentAttachments deletes the session's attachments no queued message
// needs any more (IMM-2220). A failure is logged: the next run's or the
// next server start's sweep deletes them.
func (r *sessionRun) deleteSpentAttachments(ctx context.Context) {
	if _, err := r.c.store.DeleteSpentSessionAttachments(ctx, r.id); err != nil {
		r.log.Warn("session: delete spent attachments failed", zap.Error(err))
	}
}

// fetchAttachments fetches a message's checked attachments, answering a failed
// fetch as the API does: 422, or 502 for a host that did not answer.
func (a *SessionAPI) fetchAttachments(ctx context.Context, project pgtype.UUID, reqs []attachmentRequest) ([]promptAttachment, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	if err := a.checkProjectFileAccess(ctx, project, reqs); err != nil {
		return nil, err
	}
	ims, err := a.attachments.fetchAll(ctx, reqs, a.readProjectFile(uuidString(project)))
	var fe *attachmentFetchError
	switch {
	case errors.As(err, &fe):
		return nil, fe.httpError()
	case err != nil && ctx.Err() != nil:
		return nil, huma.Error503ServiceUnavailable("the request ended while its attachments were fetched")
	case err != nil:
		return nil, a.internal(ctx, "fetch attachments", err)
	}
	return ims, nil
}

// followUpAttachments fetches the attachments of a message to session
// row, checks them against how they will be delivered (checkDelivery) and
// what the session already keeps (maxQueuedAttachmentBytes), and
// stores them. providerInline is what the session's model takes
// (ProviderAPI.InlineSupport).
func (a *SessionAPI) followUpAttachments(ctx context.Context, row sqlc.Session, providerInline inlineSupport, reqs []attachmentRequest) ([]promptAttachment, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	ims, err := a.fetchAttachments(ctx, row.ProjectID, reqs)
	if err != nil {
		return nil, err
	}
	if err := checkDelivery(ims, providerInline, row.Unattended); err != nil {
		return nil, err
	}
	kept, err := a.q.SessionAttachmentBytes(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "read the session's attachment bytes", err)
	}
	if adding := attachmentBytes(ims); kept+adding > maxQueuedAttachmentBytes {
		return nil, huma.Error409Conflict(fmt.Sprintf(
			"the conversation already keeps %d bytes of attachments for its queued messages, and this message's %d would take it over %d; send it again once those have gone to the agent",
			kept, adding, maxQueuedAttachmentBytes))
	}
	if err := a.storeAttachments(ctx, row.ID, ims); err != nil {
		return nil, err
	}
	return ims, nil
}

// attachmentBytes is the bytes of ims.
func attachmentBytes(ims []promptAttachment) int64 {
	var n int64
	for _, im := range ims {
		n += int64(len(im.data))
	}
	return n
}

// inlineCandidate reports whether at would go to the model inline: a type
// the Claude harness inlines (specialMediaTypes), on a provider whose models
// take blocks, and small enough. At send the harness has not said Hello, so
// this is what a harness that inlines those types does; dispatch decides
// from its Hello (attachmentDelivery.inlines), and only ever inlines fewer.
func inlineCandidate(at promptAttachment, providerInline inlineSupport) bool {
	return providerInline.takes(at.stored.MediaType) && specialMediaTypes[at.stored.MediaType] && len(at.data) <= maxInlineBytes
}

// checkDelivery refuses, with a 422 naming the attachment, a message whose
// attachments cannot be delivered usefully: on an unattended session
// any attachment that would be a file, since its agent has no tools to read
// one, and any message whose inline attachments come to more than
// maxInlineMessageBytes.
func checkDelivery(ims []promptAttachment, providerInline inlineSupport, unattended bool) error {
	var inline int
	for i, im := range ims {
		if !inlineCandidate(im, providerInline) {
			if unattended {
				return attachmentError(i, fmt.Sprintf(
					"this %s attachment would be delivered as a file, and an unattended conversation's agent has no tools to read one; only image/png, image/jpeg, image/webp, image/gif and application/pdf of at most %d bytes, on a model that takes them, go to the model directly",
					im.stored.MediaType, maxInlineBytes))
			}
			continue
		}
		inline += len(im.data)
		if inline > maxInlineMessageBytes {
			return attachmentError(i, fmt.Sprintf("the message's inline attachments (images and PDFs) come to more than %d bytes", maxInlineMessageBytes))
		}
	}
	return nil
}

// storeAttachments keeps ims' bytes for session id until no queued message
// needs them. A failure deletes what it stored and is a 503.
func (a *SessionAPI) storeAttachments(ctx context.Context, id pgtype.UUID, ims []promptAttachment) error {
	for i, im := range ims {
		imID, err := parseUUID(im.stored.ID)
		if err == nil {
			err = a.q.InsertSessionAttachment(ctx, sqlc.InsertSessionAttachmentParams{
				ID: imID, SessionID: id, MediaType: im.stored.MediaType, Data: im.data,
			})
		}
		if err != nil {
			a.log.Warn("session: store attachment failed", zap.Int("attachment", i), zap.Error(err))
			a.deleteAttachments(context.WithoutCancel(ctx), id, ims[:i])
			return huma.Error503ServiceUnavailable("the message's attachments could not be stored; try again")
		}
	}
	return nil
}

// deleteAttachments deletes ims of session id, except any a stored
// message names, best effort: what is left goes once it is an hour old, at
// the session's next run or the next server start
// (DeleteSpentSessionAttachments).
func (a *SessionAPI) deleteAttachments(ctx context.Context, id pgtype.UUID, ims []promptAttachment) {
	if len(ims) == 0 {
		return
	}
	ids := make([]pgtype.UUID, 0, len(ims))
	for _, im := range ims {
		if u, err := parseUUID(im.stored.ID); err == nil {
			ids = append(ids, u)
		}
	}
	if _, err := a.q.DeleteSessionAttachments(ctx, sqlc.DeleteSessionAttachmentsParams{SessionID: id, Ids: ids}); err != nil {
		a.log.Warn("session: delete refused message's attachments failed", zap.Error(err))
	}
}

// queuedAttachments reads the bytes of ms' queued messages' attachments, by id.
func (a *SessionAPI) queuedAttachments(ctx context.Context, id pgtype.UUID, ms []sqlc.SessionMessage) (map[string][]byte, error) {
	var ids []pgtype.UUID
	for _, m := range ms {
		if !m.Queued {
			continue
		}
		for _, at := range attachmentsFromJSON(m.Attachments) {
			if u, err := parseUUID(at.ID); err == nil {
				ids = append(ids, u)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := a.q.ListSessionAttachments(ctx, sqlc.ListSessionAttachmentsParams{SessionID: id, Ids: ids})
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(rows))
	for _, r := range rows {
		out[uuidString(r.ID)] = r.Data
	}
	return out, nil
}
