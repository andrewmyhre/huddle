package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// testPNG is a 1x1 PNG.
var testPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89" +
	"\x00\x00\x00\rIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")

// attachmentQuery is a query string a test URL carries: it must never be
// stored, logged or served.
const attachmentQuery = "X-Amz-Signature=ATTACHMENT-QUERY-SECRET"

// fileHost is an image server and how many requests it has had.
type fileHost struct {
	srv  *httptest.Server
	hits atomic.Int64
}

// newFileHost serves files (path to body) over TLS, or plain http.
func newFileHost(t *testing.T, tlsOn bool, files map[string][]byte, redirect map[string]string) *fileHost {
	t.Helper()
	h := &fileHost{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		if to, ok := redirect[r.URL.Path]; ok {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		if r.URL.Path == "/announced-big" {
			// Says it is too large, then sends nothing: only a check of the
			// length up front answers before the fetch times out.
			w.Header().Set("Content-Length", strconv.Itoa(maxAttachmentBytes+1))
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		// A path ending -chunked streams without a Content-Length, so only
		// the read limit can stop it; any other says its length up front.
		if strings.HasSuffix(r.URL.Path, "-chunked") {
			_, _ = w.Write(body[:1])
			w.(http.Flusher).Flush()
			_, _ = w.Write(body[1:])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	})
	if tlsOn {
		h.srv = httptest.NewTLSServer(handler)
	} else {
		h.srv = httptest.NewServer(handler)
	}
	t.Cleanup(h.srv.Close)
	return h
}

// attachmentPolicyFor allows hosts' origins, trusting their certificates, and
// loopback, where httptest listens, as an allowed private network.
func attachmentPolicyFor(t *testing.T, private string, hosts ...*fileHost) *AttachmentPolicy {
	t.Helper()
	var origins []string
	for _, h := range hosts {
		origins = append(origins, h.srv.URL)
	}
	p, err := NewAttachmentPolicy(strings.Join(origins, ","), private)
	if err != nil || p == nil {
		t.Fatalf("NewAttachmentPolicy = %v, %v", p, err)
	}
	for _, h := range hosts {
		if h.srv.TLS != nil {
			p.withTLS(h.srv.Client().Transport.(*http.Transport).TLSClientConfig)
		}
	}
	return p
}

// claudeCaps are the attachment capabilities the Claude harness says.
func claudeCaps() *harnessv1.Capabilities {
	return &harnessv1.Capabilities{
		InlineMediaTypes: []string{"image/png", "image/jpeg", "image/webp", "image/gif", "application/pdf"},
		AttachmentFiles:  true,
	}
}

// attachmentRig is a session API rig whose harness delivers
// attachments as the Claude harness does.
func attachmentRig(t *testing.T, plan *sessionPlan, policy *AttachmentPolicy) *convAPIRig {
	t.Helper()
	rig := newConvAPIRig(t, plan)
	rig.api.WithAttachmentPolicy(policy)
	rig.launcher.mu.Lock()
	rig.launcher.caps = claudeCaps()
	rig.launcher.mu.Unlock()
	return rig
}

func attachmentsBody(urls ...string) []map[string]string {
	out := []map[string]string{}
	for _, u := range urls {
		out = append(out, map[string]string{"url": u})
	}
	return out
}

func (rig *convAPIRig) createWith(t *testing.T, message string, attachments any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": message, "title": "First", "attachments": attachments})
	return rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
}

func (rig *convAPIRig) sendWith(t *testing.T, id, message string, attachments any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"message": message, "attachments": attachments})
	return rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), string(b))
}

// noQueryLeak fails if the test URLs' query string was served, stored or
// logged.
func (rig *convAPIRig) noQueryLeak(t *testing.T) {
	t.Helper()
	rig.bodiesMu.Lock()
	all := strings.Join(rig.bodies, "\n")
	rig.bodiesMu.Unlock()
	if strings.Contains(all+rig.db.everything()+rig.logs.String(), "ATTACHMENT-QUERY-SECRET") {
		t.Error("an image URL's query string was served, stored or logged")
	}
}

// Test files: a PDF and a zip by their magic numbers, and plain bytes.
var (
	testPDF  = []byte("%PDF-1.4\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")
	testZip  = []byte("PK\x03\x04\x14\x00\x00\x00\x00\x00rest of a zip")
	testBlob = []byte{0x00, 0x01, 0x02, 0xfe, 0xff, 0x00, 0x13, 0x37}
)

// createdID is a 201 create's session id.
func createdID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Conversation.ID
}

// TestSessionAttachmentsReachTheHarness (IMM-2220): a PNG, a PDF, a zip
// and bytes of no known type on an allowed https origin are each fetched
// once when the message is accepted and reach the harness's Prompt in
// order: the PNG and the PDF inline (an image and a document block), the
// zip and the blob as files with their names. The message shows each
// without its query string, with its sniffed and declared types, and once
// its turn has completed the bytes are deleted.
func TestSessionAttachmentsReachTheHarness(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, true, map[string][]byte{"/shots/a.png": testPNG, "/doc.pdf": testPDF, "/logs.zip": testZip, "/blob": testBlob}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	q := "?" + attachmentQuery
	id := createdID(t, rig.createWith(t, "what is in these?", []map[string]string{
		{"url": host.srv.URL + "/shots/a.png" + q},
		{"url": host.srv.URL + "/doc.pdf" + q, "media_type": "application/pdf"},
		{"url": host.srv.URL + "/logs.zip" + q, "name": "../../x"},
		{"url": host.srv.URL + "/blob" + q, "media_type": "application/x-thing; v=1"},
		{"url": host.srv.URL + "/shots/a.png" + q, "media_type": "application/octet-stream"},
	}))
	got := rig.waitTurns(t, id, 1).Body.Messages
	if host.hits.Load() != 5 {
		t.Errorf("file host hits = %d, want 5", host.hits.Load())
	}
	ats := rig.launcher.all()[0].attachmentList()
	type wire struct {
		mt, name string
		inline   bool
		data     []byte
	}
	want := []wire{
		{"image/png", "a.png", true, testPNG},
		{"application/pdf", "doc.pdf", true, testPDF},
		{"application/zip", "../../x", false, testZip},
		{"application/x-thing", "blob", false, testBlob},
		{"image/png", "a.png", true, testPNG},
	}
	if len(ats) != 1 || len(ats[0]) != len(want) {
		t.Fatalf("harness prompt attachments = %v, want %d", ats, len(want))
	}
	for i, w := range want {
		a := ats[0][i]
		if a.GetMediaType() != w.mt || a.GetName() != w.name || a.GetInline() != w.inline || !bytes.Equal(a.GetData(), w.data) {
			t.Errorf("attachment %d = %s %q inline %v (%d bytes), want %+v", i, a.GetMediaType(), a.GetName(), a.GetInline(), len(a.GetData()), w)
		}
	}
	wantAPI := []ConversationAttachment{
		{URL: host.srv.URL + "/shots/a.png", Name: "a.png", MediaType: "image/png", SniffedMediaType: "image/png", SizeBytes: len(testPNG), Width: 1, Height: 1},
		{URL: host.srv.URL + "/doc.pdf", Name: "doc.pdf", MediaType: "application/pdf", SniffedMediaType: "application/pdf", DeclaredMediaType: "application/pdf", SizeBytes: len(testPDF)},
		{URL: host.srv.URL + "/logs.zip", Name: "../../x", MediaType: "application/zip", SniffedMediaType: "application/zip", SizeBytes: len(testZip)},
		{URL: host.srv.URL + "/blob", Name: "blob", MediaType: "application/x-thing", SniffedMediaType: "application/octet-stream", DeclaredMediaType: "application/x-thing", SizeBytes: len(testBlob)},
		// application/octet-stream given claims nothing.
		{URL: host.srv.URL + "/shots/a.png", Name: "a.png", MediaType: "image/png", SniffedMediaType: "image/png", SizeBytes: len(testPNG), Width: 1, Height: 1},
	}
	if len(got) != 1 || len(got[0].Attachments) != len(wantAPI) {
		t.Fatalf("message attachments = %+v", got)
	}
	for i := range wantAPI {
		if got[0].Attachments[i] != wantAPI[i] {
			t.Errorf("message attachment %d = %+v, want %+v", i, got[0].Attachments[i], wantAPI[i])
		}
	}
	waitUntil(t, "the spent attachments deleted", func() bool { return rig.db.attachmentCount() == 0 })
	rig.noQueryLeak(t)
}

// TestSessionAttachmentInlineFallsBackToAFile: an image goes as a file
// when the provider's models take no blocks, or when it is larger than an
// inline block may be.
func TestSessionAttachmentInlineFallsBackToAFile(t *testing.T) {
	t.Parallel()
	big := append(append([]byte(nil), testPNG...), make([]byte, maxInlineBytes)...)
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG, "/big.png": big}, nil)
	for _, tc := range []struct {
		name     string
		path     string
		noInline bool
	}{
		{"provider without inline blocks", "/a.png", true},
		{"too large to inline", "/big.png", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
			rig.noInline.Store(tc.noInline)
			id := createdID(t, rig.createWith(t, "look", attachmentsBody(host.srv.URL+tc.path)))
			rig.waitTurns(t, id, 1)
			ats := rig.launcher.all()[0].attachmentList()
			if len(ats) != 1 || len(ats[0]) != 1 || ats[0][0].GetInline() || ats[0][0].GetMediaType() != "image/png" {
				t.Errorf("attachments = %v, want the PNG as a file", ats)
			}
		})
	}
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	id := createdID(t, rig.createWith(t, "look", attachmentsBody(host.srv.URL+"/a.png")))
	rig.waitTurns(t, id, 1)
	if ats := rig.launcher.all()[0].attachmentList(); len(ats) != 1 || len(ats[0]) != 1 || !ats[0][0].GetInline() {
		t.Errorf("control: attachments = %v, want the PNG inline", ats)
	}
}

// TestSessionAttachmentFollowUp: a follow-up's attachment reaches the
// harness on a plain http in-cluster origin allowed with its private
// network, and a follow-up without one sends none.
func TestSessionAttachmentFollowUp(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/b.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if rec := rig.sendWith(t, c.ID, "look", attachmentsBody(host.srv.URL+"/b.zip")); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	ats := rig.launcher.all()[0].attachmentList()
	if len(ats) != 2 || len(ats[0]) != 0 || len(ats[1]) != 1 || !bytes.Equal(ats[1][0].GetData(), testZip) {
		t.Errorf("harness prompt attachments = %v, want none then the zip", ats)
	}
}

// TestSessionAttachmentRefusals: each refusal is a 422 at send,
// fetches nothing it should not, launches nothing and keeps nothing.
func TestSessionAttachmentRefusals(t *testing.T) {
	t.Parallel()
	big := append(append([]byte(nil), testZip...), make([]byte, maxAttachmentBytes)...)
	files := map[string][]byte{"/a.png": testPNG, "/big.zip": big, "/big.zip-chunked": big, "/a.zip": testZip}
	for _, tc := range []struct {
		name string
		// url is the attachment URL, given the allowed host and another.
		url func(allowed, other *fileHost) string
		// mediaType and fileName, when set, are given.
		mediaType, fileName string
		// private is the policy's private networks ("" refuses loopback).
		private string
		// nilPolicy allows no origin at all.
		nilPolicy bool
		// allowedHits and otherHits are the fetches each host should see.
		allowedHits, otherHits int64
		want                   string
	}{
		{name: "origin not allowed", url: func(_, o *fileHost) string { return o.srv.URL + "/a.png" }, private: "127.0.0.0/8", want: "not on an origin"},
		{name: "no policy", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.png" }, nilPolicy: true, want: "takes no attachments"},
		{name: "address refused after DNS", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.png" }, want: "address that is not allowed"},
		{name: "oversize", url: func(a, _ *fileHost) string { return a.srv.URL + "/big.zip" }, private: "127.0.0.0/8", allowedHits: 1, want: "larger than"},
		{name: "oversize announced", url: func(a, _ *fileHost) string { return a.srv.URL + "/announced-big" }, private: "127.0.0.0/8", allowedHits: 1, want: "larger than"},
		{name: "oversize without a length", url: func(a, _ *fileHost) string { return a.srv.URL + "/big.zip-chunked" }, private: "127.0.0.0/8", allowedHits: 1, want: "larger than"},
		{name: "redirect loop", url: func(a, _ *fileHost) string { return a.srv.URL + "/loop" }, private: "127.0.0.0/8", allowedHits: maxAttachmentRedirects + 1, want: "redirected more than"},
		{name: "declared image, other bytes", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.zip" }, mediaType: "image/png", private: "127.0.0.0/8", allowedHits: 1, want: "not the media_type given"},
		{name: "image bytes, other type declared", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.png" }, mediaType: "application/zip", private: "127.0.0.0/8", allowedHits: 1, want: "not the media_type given"},
		{name: "media type malformed", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.png" }, mediaType: "nonsense", private: "127.0.0.0/8", want: "not a media type"},
		{name: "name with a control character", url: func(a, _ *fileHost) string { return a.srv.URL + "/a.png" }, fileName: "a\x00b", private: "127.0.0.0/8", want: "no control characters"},
		{name: "user info", url: func(a, _ *fileHost) string { return strings.Replace(a.srv.URL, "://", "://u:p@", 1) + "/a.png" }, private: "127.0.0.0/8", want: "user name or password"},
		{name: "redirect off the list", url: func(a, _ *fileHost) string { return a.srv.URL + "/away" }, private: "127.0.0.0/8", allowedHits: 1, want: "redirected to an origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := newFileHost(t, false, files, nil)
			allowed := newFileHost(t, false, files, map[string]string{"/away": other.srv.URL + "/a.png?" + attachmentQuery, "/loop": "/loop?" + attachmentQuery})
			var policy *AttachmentPolicy
			if !tc.nilPolicy {
				policy = attachmentPolicyFor(t, tc.private, allowed)
			}
			rig := attachmentRig(t, nil, policy)
			att := []map[string]string{{"url": tc.url(allowed, other) + "?" + attachmentQuery, "media_type": tc.mediaType, "name": tc.fileName}}
			rec := rig.createWith(t, "look", att)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("create = %d %s, want 422 saying %q", rec.Code, rec.Body, tc.want)
			}
			if a, o := allowed.hits.Load(), other.hits.Load(); a != tc.allowedHits || o != tc.otherHits {
				t.Errorf("hits = allowed %d other %d, want %d and %d", a, o, tc.allowedHits, tc.otherHits)
			}
			if n := len(rig.launcher.all()); n != 0 || rig.db.attachmentCount() != 0 {
				t.Errorf("launched %d harnesses and kept %d attachments, want none", n, rig.db.attachmentCount())
			}
			rig.noQueryLeak(t)
		})
	}
}

// TestSniffMediaType: http.DetectContentType's answer without parameters,
// and the magic numbers it does not know.
func TestSniffMediaType(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		string(testPNG): "image/png", string(testPDF): "application/pdf", string(testZip): "application/zip",
		"plain words": "text/plain", "7z\xbc\xaf\x27\x1c\x00\x04": "application/x-7z-compressed",
		"\xfd7zXZ\x00\x00": "application/x-xz", "BZh91AY": "application/x-bzip2", "\x28\xb5\x2f\xfd\x00": "application/zstd",
		"SQLite format 3\x00\x10": "application/vnd.sqlite3", string(testBlob): "application/octet-stream",
	} {
		if got := sniffMediaType([]byte(in)); got != want {
			t.Errorf("sniffMediaType(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSessionAttachmentCountCap: more than maxAttachmentsPerMessage attachments
// is a 422 before anything is fetched.
func TestSessionAttachmentCountCap(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	urls := make([]string, maxAttachmentsPerMessage+1)
	for i := range urls {
		urls[i] = host.srv.URL + "/a.png"
	}
	if rec := rig.createWith(t, "look", attachmentsBody(urls...)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with %d attachments = %d, want 422", len(urls), rec.Code)
	}
	if host.hits.Load() != 0 {
		t.Errorf("hits = %d, want 0", host.hits.Load())
	}
}

// TestSessionAttachmentMessageWaitsForItsOwnTurn: a follow-up with an attachment
// sent while a turn runs is not sent to the harness until that turn
// completes, and then starts its own turn with its image; a text follow-up
// is sent at once.
func TestSessionAttachmentMessageWaitsForItsOwnTurn(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	caps := claudeCaps()
	caps.PromptConsumed = true
	rig.launcher.caps = caps
	rig.launcher.mu.Unlock()
	c := rig.create(t, "hello")
	waitUntil(t, "first prompt", func() bool {
		ss := rig.launcher.all()
		return len(ss) == 1 && len(ss[0].promptList()) == 1
	})
	s := rig.launcher.all()[0]
	if rec := rig.sendWith(t, c.ID, "look", attachmentsBody(host.srv.URL+"/a.png")); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if p := s.promptList(); len(p) != 1 {
		t.Fatalf("prompts mid-turn = %v, want the attachment message held", p)
	}
	h.complete(s)
	waitUntil(t, "the attachment message sent", func() bool { return len(s.promptList()) == 2 })
	if ats := s.attachmentList(); len(ats[1]) != 1 {
		t.Errorf("second prompt's attachments = %v, want one", ats[1])
	}
	rig.waitTurns(t, c.ID, 2)
}

// TestSessionAttachmentNeedsDelivery: a harness that can deliver an
// attachment neither inline nor as a file (one without attachment_files,
// given a zip; an older one that says nothing, given a PNG) is never sent
// the message: the session fails instead. A PNG to a harness that
// inlines images but writes no files is sent.
func TestSessionAttachmentNeedsDelivery(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG, "/a.zip": testZip}, nil)
	inlineOnly := func() *harnessv1.Capabilities { c := claudeCaps(); c.AttachmentFiles = false; return c }
	for _, tc := range []struct {
		name   string
		caps   *harnessv1.Capabilities
		path   string
		failed bool
	}{
		{"zip to a harness without files", inlineOnly(), "/a.zip", true},
		{"png to a harness that says nothing", &harnessv1.Capabilities{}, "/a.png", true},
		{"png to a harness that inlines it", inlineOnly(), "/a.png", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
			rig.launcher.mu.Lock()
			rig.launcher.caps = tc.caps
			rig.launcher.mu.Unlock()
			id := createdID(t, rig.createWith(t, "look", attachmentsBody(host.srv.URL+tc.path)))
			if !tc.failed {
				rig.waitTurns(t, id, 1)
				return
			}
			waitUntil(t, "the session failed", func() bool {
				return rig.get(t, id).Body.Conversation.Status == SessionFailed
			})
			for _, s := range rig.launcher.all() {
				if p := s.promptList(); len(p) != 0 {
					t.Errorf("prompts = %v, want none sent", p)
				}
			}
		})
	}
}

// TestSessionResumeResendsQueuedAttachments: a resume sends a queued
// message with its stored images, and fails unsent one whose images are no
// longer stored.
func TestSessionResumeResendsQueuedAttachments(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.caps = claudeCaps()
	at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	idStr := uuidString(id)
	kept := storedAttachment{ID: "11111111-1111-4111-8111-111111111111", ConversationAttachment: ConversationAttachment{URL: "https://img.example/a.png", MediaType: "image/png", SizeBytes: len(testPNG)}}
	gone := storedAttachment{ID: "22222222-2222-4222-8222-222222222222", ConversationAttachment: kept.ConversationAttachment}
	stored := []sqlc.SessionMessage{
		{SessionID: id, N: 1, PromptID: "conv-" + idStr + "-1", Prompt: "with image", SentAt: at, Queued: true,
			Attachments: attachmentsJSON([]promptAttachment{{stored: kept}})},
		{SessionID: id, N: 2, PromptID: "conv-" + idStr + "-2", Prompt: "image gone", SentAt: at, Queued: true,
			Attachments: attachmentsJSON([]promptAttachment{{stored: gone}})},
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
	r, _, err := rig.runner.resumeSession(row, p, "", nil, sessionResume{
		from: SessionInterrupted, messages: stored, attachments: map[string][]byte{kept.ID: testPNG},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 1 completed", func() bool { return liveMessage(t, r, 1).CompletedAt != nil })
	s := rig.launcher.all()[0]
	if p := s.promptList(); len(p) != 1 || p[0] != "conv-"+idStr+"-1|with image" {
		t.Errorf("prompts = %v, want message 1 only", p)
	}
	if ats := s.attachmentList(); len(ats) != 1 || len(ats[0]) != 1 || !bytes.Equal(ats[0][0].GetData(), testPNG) {
		t.Errorf("attachments = %v, want message 1's PNG", ats)
	}
	m2 := liveMessage(t, r, 2)
	if m2.CompletedAt == nil || m2.Success == nil || *m2.Success || m2.Error != errAttachmentsGone || m2.Queued {
		t.Errorf("message 2 = %+v, want failed unsent: %s", m2, errAttachmentsGone)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionAttachmentStoreFailure: when the fetched bytes cannot be
// stored the create is a 503, the session is marked failed and no
// harness is launched.
func TestSessionAttachmentStoreFailure(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	rig.db.mu.Lock()
	rig.db.failAttachmentInsert = true
	rig.db.mu.Unlock()
	rec := rig.createWith(t, "look", attachmentsBody(host.srv.URL+"/a.zip"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create = %d %s, want 503", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses, want none", n)
	}
	rec = rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, ""), "")
	if !strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Errorf("list = %s, want the session failed", rec.Body)
	}
}

// TestSessionAttachmentMessageCap: attachments within the per-file cap
// that together pass the per-message cap are a 422.
func TestSessionAttachmentMessageCap(t *testing.T) {
	t.Parallel()
	part := append(append([]byte(nil), testZip...), make([]byte, maxMessageAttachmentBytes/2)...)
	host := newFileHost(t, false, map[string][]byte{"/a.zip": part}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	rec := rig.createWith(t, "look", attachmentsBody(host.srv.URL+"/a.zip", host.srv.URL+"/a.zip"))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "come to more than") {
		t.Errorf("create = %d %s, want 422 over the message cap", rec.Code, rec.Body)
	}
	if rig.db.attachmentCount() != 0 || len(rig.launcher.all()) != 0 {
		t.Error("kept attachments or launched a harness")
	}
}

// TestSessionSweepDeletesSpentAttachments: the startup sweep deletes
// every session's spent attachments (an invalid id is all of them).
func TestSessionSweepDeletesSpentAttachments(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.spentSweeps) == 0 || rig.store.spentSweeps[0].Valid {
		t.Errorf("spent sweeps = %v, want one over every session at start", rig.store.spentSweeps)
	}
}
