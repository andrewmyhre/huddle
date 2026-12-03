package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestAttachmentAllowedAddr (IMM-2220): every address range that is not
// public is refused after DNS, each IPv6 form that embeds an IPv4 address
// among them, a public address is allowed, and an allowed private network
// lets its addresses through whatever range they are in.
func TestAttachmentAllowedAddr(t *testing.T) {
	t.Parallel()
	refused := []string{
		"127.0.0.1", "::1", "0.0.0.0", "::", "169.254.169.254", "fe80::1",
		"10.0.0.1", "172.16.0.1", "192.168.78.1", "100.64.0.1", "fc00::1", "fd00:ec2::254",
		"198.18.0.1", "224.0.0.1", "255.255.255.255", "fec0::1", "192.0.0.1",
		// IPv4-mapped is unmapped and checked as the IPv4 address.
		"::ffff:169.254.169.254", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:100.64.0.1",
		// NAT64, IPv4-compatible, 6to4 and Teredo.
		"64:ff9b::a9fe:a9fe", "::127.0.0.1", "::8.8.8.8", "2002:7f00:1::1", "2002:808:808::1",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2",
	}
	allowed := []string{"8.8.8.8", "2606:4700::1111", "::ffff:8.8.8.8", "2001:db9::1", "2003::1"}
	p, err := NewAttachmentPolicy("https://files.example", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range refused {
		if p.allowedAddr(netip.MustParseAddr(a)) {
			t.Errorf("allowedAddr(%s) = true, want refused", a)
		}
	}
	for _, a := range allowed {
		if !p.allowedAddr(netip.MustParseAddr(a)) {
			t.Errorf("allowedAddr(%s) = false, want allowed", a)
		}
	}
	// Allow-listed: each range lets only its own addresses through.
	listed, err := NewAttachmentPolicy("https://files.example", "10.0.0.0/8,2002::/16,169.254.169.254/32")
	if err != nil {
		t.Fatal(err)
	}
	for a, want := range map[string]bool{
		"10.1.2.3": true, "::ffff:10.1.2.3": true, "2002:7f00:1::1": true, "169.254.169.254": true,
		"169.254.169.253": false, "192.168.78.1": false, "::127.0.0.1": false, "2001:0:4136:e378::1": false,
	} {
		if got := listed.allowedAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("with allowed private networks, allowedAddr(%s) = %v, want %v", a, got, want)
		}
	}
}

// createAttached is a create with attachments, unattended or not.
func (rig *convAPIRig) createAttached(t *testing.T, unattended bool, attachments any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "look", "title": "First", "attachments": attachments, "unattended": unattended})
	return rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
}

// storedAttachments is how many session_attachments rows the fake keeps.
func (rig *convAPIRig) storedAttachments() int {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return len(rig.db.images)
}

// TestSessionAttachmentUnattendedFile (IMM-2220): an unattended
// session's agent has no tools, so an attachment that would be a file
// (a type the model does not take, or an image on a provider whose models
// take no blocks) is a 422 at send naming it, on a create and on a
// follow-up, and nothing is stored or launched; an image that goes inline
// is accepted.
func TestSessionAttachmentUnattendedFile(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.png": testPNG, "/b.zip": testZip, "/big.png": bigPNG(maxInlineBytes + 1)}, nil)
	for _, tc := range []struct {
		name     string
		path     string
		noInline bool
		want     int
	}{
		{name: "zip", path: "/b.zip", want: http.StatusUnprocessableEntity},
		{name: "png on a provider without inline blocks", path: "/a.png", noInline: true, want: http.StatusUnprocessableEntity},
		{name: "png too large to go inline", path: "/big.png", want: http.StatusUnprocessableEntity},
		{name: "png inline", path: "/a.png", want: http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
			rig.noInline.Store(tc.noInline)
			rec := rig.createAttached(t, true, []map[string]string{{"url": host.srv.URL + "/a.png"}, {"url": host.srv.URL + tc.path}})
			if rec.Code != tc.want {
				t.Fatalf("unattended create = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if tc.want != http.StatusUnprocessableEntity {
				return
			}
			body := rec.Body.String()
			// The png at 0 goes inline unless the provider takes no blocks.
			at := "body.attachments[1]"
			if tc.noInline {
				at = "body.attachments[0]"
			}
			if !strings.Contains(body, at) || !strings.Contains(body, "unattended") {
				t.Errorf("unattended create = %s, want a 422 naming %s and saying unattended", body, at)
			}
			if n := len(rig.launcher.all()); n != 0 || rig.storedAttachments() != 0 {
				t.Errorf("refused create launched %d sessions and kept %d attachments, want none", n, rig.storedAttachments())
			}
		})
	}
	t.Run("follow-up", func(t *testing.T) {
		rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
		rig.launcher.mu.Lock()
		rig.launcher.caps.Unattended = true
		rig.launcher.mu.Unlock()
		id := createdID(t, rig.createAttached(t, true, []map[string]string{}))
		rig.waitTurns(t, id, 1)
		rec := rig.sendWith(t, id, "and this", attachmentsBody(host.srv.URL+"/b.zip"))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.attachments[0]") {
			t.Errorf("unattended follow-up with a zip = %d %s, want a 422 naming body.attachments[0]", rec.Code, rec.Body)
		}
		if rig.storedAttachments() != 0 {
			t.Errorf("refused follow-up kept %d attachments, want none", rig.storedAttachments())
		}
		// A png goes inline, until the provider says its models take no
		// blocks: the follow-up reads the provider as it is now.
		if rec := rig.sendWith(t, id, "and this", attachmentsBody(host.srv.URL+"/a.png")); rec.Code != http.StatusAccepted {
			t.Errorf("unattended follow-up with a png = %d %s, want 202", rec.Code, rec.Body)
		}
		rig.waitTurns(t, id, 2)
		rig.noInline.Store(true)
		if rec := rig.sendWith(t, id, "and this", attachmentsBody(host.srv.URL+"/a.png")); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("unattended follow-up with a png on a provider without blocks = %d %s, want 422", rec.Code, rec.Body)
		}
		// Attended, the same zip is a file.
		rig2 := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
		if rec := rig2.createAttached(t, false, attachmentsBody(host.srv.URL+"/b.zip")); rec.Code != http.StatusCreated {
			t.Errorf("attended create with a zip = %d %s, want 201", rec.Code, rec.Body)
		}
	})
}

// bigPNG is a PNG header padded to n bytes: it sniffs as image/png.
func bigPNG(n int) []byte {
	b := make([]byte, n)
	copy(b, testPNG)
	return b
}

// TestSessionAttachmentInlineMessageCap (IMM-2220): a message whose
// inline attachments come to more than maxInlineMessageBytes is a 422
// naming the one that crossed it; the same bytes on a provider without
// inline blocks go as files and are accepted.
func TestSessionAttachmentInlineMessageCap(t *testing.T) {
	t.Parallel()
	const each = 3_600_000 // under maxInlineBytes, so each one goes inline
	n := maxInlineMessageBytes/each + 1
	files := map[string][]byte{"/p.png": bigPNG(each)}
	host := newFileHost(t, false, files, nil)
	var atts []map[string]string
	for range n {
		atts = append(atts, map[string]string{"url": host.srv.URL + "/p.png"})
	}
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	rec := rig.createWith(t, "look", atts)
	want := "body.attachments[" + strconv.Itoa(n-1) + "]"
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), want) || !strings.Contains(rec.Body.String(), "inline") {
		t.Errorf("create with %d inline PNGs = %d %s, want a 422 naming %s", n, rec.Code, rec.Body, want)
	}
	// One fewer fits.
	rig2 := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	if rec := rig2.createWith(t, "look", atts[:n-1]); rec.Code != http.StatusCreated {
		t.Errorf("create with %d inline PNGs = %d %s, want 201", n-1, rec.Code, rec.Body)
	}
	rig3 := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	rig3.noInline.Store(true)
	if rec := rig3.createWith(t, "look", atts); rec.Code != http.StatusCreated {
		t.Errorf("create with %d PNGs as files = %d %s, want 201", n, rec.Code, rec.Body)
	}
}

// TestSessionAttachmentQueuedCap (IMM-2220): a follow-up whose
// attachments would take what the session keeps over
// maxQueuedAttachmentBytes is a 409, and keeps nothing of its own; up to
// the cap exactly it is accepted.
func TestSessionAttachmentQueuedCap(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/b.zip": testZip}, nil)
	for _, tc := range []struct {
		name string
		kept int
		want int
	}{
		{name: "over", kept: maxQueuedAttachmentBytes - len(testZip) + 1, want: http.StatusConflict},
		{name: "at the cap", kept: maxQueuedAttachmentBytes - len(testZip), want: http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
			c := rig.create(t, "hello")
			rig.waitTurns(t, c.ID, 1)
			conv, err := parseUUID(c.ID)
			if err != nil {
				t.Fatal(err)
			}
			// What an earlier queued message keeps.
			rig.db.mu.Lock()
			rig.db.images[pgtype.UUID{Bytes: [16]byte{0xaa}, Valid: true}] = sqlc.SessionAttachment{SessionID: conv, Data: make([]byte, tc.kept)}
			rig.db.mu.Unlock()
			rec := rig.sendWith(t, c.ID, "look", attachmentsBody(host.srv.URL+"/b.zip"))
			if rec.Code != tc.want {
				t.Fatalf("send = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if tc.want == http.StatusConflict && rig.storedAttachments() != 1 {
				t.Errorf("refused send left %d attachments, want only the earlier one", rig.storedAttachments())
			}
		})
	}
}

// TestSessionAttachmentKeptWhenTheRequestGivesUp (IMM-2220): a send
// whose request ends after the run has taken the message, before the run
// answers, leaves the message's attachments stored: the run accepts the
// message and stores it after the request has gone, and a resume would
// read its bytes from the store.
func TestSessionAttachmentKeptWhenTheRequestGivesUp(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/b.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.1/32", host))
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	sess := rig.launcher.all()[0]

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inPrompt, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	// Registered after the rig's cleanups, so it runs before them: a
	// failed assertion must not leave the run stuck in Prompt.
	t.Cleanup(letGo)
	sess.mu.Lock()
	answer := sess.onPrompt
	sess.onPrompt = func(s *fakeLabSession, promptID string) {
		// The run has accepted the message and is sending it: the request
		// gives up now, before the run answers it.
		close(inPrompt)
		<-release
		if answer != nil {
			answer(s, promptID)
		}
	}
	sess.mu.Unlock()

	b, _ := json.Marshal(map[string]any{"message": "look", "attachments": attachmentsBody(host.srv.URL + "/b.zip")})
	req := httptest.NewRequest(http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), strings.NewReader(string(b))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.h.ServeHTTP(rec, req)
	}()
	<-inPrompt
	cancel()
	<-served
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "may have been accepted") {
		t.Fatalf("send = %d %s, want a 503 saying the message may have been accepted", rec.Code, rec.Body)
	}
	if n := rig.storedAttachments(); n != 1 {
		t.Errorf("after the request gave up, %d attachments are stored, want the message's 1", n)
	}
	letGo()
	out := rig.waitTurns(t, c.ID, 2)
	if len(out.Body.Messages) != 2 || len(out.Body.Messages[1].Attachments) != 1 {
		t.Fatalf("messages = %+v, want the follow-up stored with its attachment", out.Body.Messages)
	}
	ats := sess.attachmentList()
	if len(ats) != 2 || len(ats[1]) != 1 || !bytes.Equal(ats[1][0].GetData(), testZip) {
		t.Errorf("harness prompt attachments = %v, want the zip on the follow-up", ats)
	}
}
