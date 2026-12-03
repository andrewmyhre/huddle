package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// fakeAttachmentFiles is the files broker's read side: path to bytes, a path
// to the error to answer, and the (project, path) pairs asked for.
type fakeAttachmentFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	errs  map[string]error
	// size, when set for a path, is the Content-Length announced instead of
	// the body's length; -1 announces none.
	size map[string]int64
	// streams, when set for a path, is its body: a generator that counts
	// the bytes read from it.
	streams map[string]*zeroStream
	calls   []string
}

// zeroStream is total zero bytes, counting those read.
type zeroStream struct {
	total, read int64
}

func (z *zeroStream) Read(p []byte) (int, error) {
	if z.read >= z.total {
		return 0, io.EOF
	}
	n := int64(len(p))
	if rest := z.total - z.read; n > rest {
		n = rest
	}
	clear(p[:n])
	z.read += n
	return int(n), nil
}

func (f *fakeAttachmentFiles) List(context.Context, string, string) (*broker.ListResponse, error) {
	return nil, nil
}

func (f *fakeAttachmentFiles) Download(ctx context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return f.Content(ctx, project, path, opt)
}

func (f *fakeAttachmentFiles) Content(_ context.Context, project, path string, _ brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, project+"|"+path)
	if err := f.errs[path]; err != nil {
		return nil, err
	}
	if z, ok := f.streams[path]; ok {
		size := int64(-1)
		if s, ok := f.size[path]; ok {
			size = s
		}
		return &brokerclient.Content{Body: io.NopCloser(z), Status: 200, Size: size}, nil
	}
	data, ok := f.files[path]
	if !ok {
		return nil, &brokerclient.Error{Kind: brokerclient.ErrNotFound, Status: 404}
	}
	size := int64(len(data))
	if s, ok := f.size[path]; ok {
		size = s
	}
	return &brokerclient.Content{Body: io.NopCloser(bytes.NewReader(data)), Status: 200, Size: size, MediaType: "application/octet-stream"}, nil
}

func (f *fakeAttachmentFiles) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// pathAttachmentRig is an attachment rig whose project files are files, readable by
// the test session (ProjectFiles: Read granted in the rig's project) and,
// by the role table, by a token. No URL origin is allowed: an attachment by
// path needs none.
func pathAttachmentRig(t *testing.T, files *fakeAttachmentFiles) *convAPIRig {
	t.Helper()
	rig := attachmentRig(t, nil, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch, projectFilesReadPermission))
	rig.api.WithProjectFiles(files, ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}})
	return rig
}

func attachPathsBody(paths ...string) []map[string]string {
	out := []map[string]string{}
	for _, p := range paths {
		out = append(out, map[string]string{"project_path": p})
	}
	return out
}

// TestSessionAttachmentByProjectPath (IMM-2432): a message names files
// of its project; the API reads them through the files broker for the
// session's project, they reach the harness's Prompt like fetched ones
// (the PNG inline, the zip as a file named by the path's last segment), the
// message shows each with its project path and no URL, and a follow-up works
// the same, mixed with a URL attachment.
func TestSessionAttachmentByProjectPath(t *testing.T) {
	t.Parallel()
	files := &fakeAttachmentFiles{files: map[string][]byte{"chat_attachments/ab12-shot.png": testPNG, "chat_attachments/ab12-logs.zip": testZip}}
	rig := pathAttachmentRig(t, files)
	id := createdID(t, rig.createWith(t, "look", []map[string]string{
		{"project_path": "chat_attachments/ab12-shot.png"},
		{"project_path": "chat_attachments/ab12-logs.zip", "name": "logs.zip", "media_type": "application/zip"},
	}))
	got := rig.waitTurns(t, id, 1).Body.Messages
	if asked := files.asked(); len(asked) != 2 || asked[0] != rig.project+"|chat_attachments/ab12-shot.png" || asked[1] != rig.project+"|chat_attachments/ab12-logs.zip" {
		t.Errorf("broker reads = %v, want both paths for project %s", asked, rig.project)
	}
	ats := rig.launcher.all()[0].attachmentList()
	if len(ats) != 1 || len(ats[0]) != 2 {
		t.Fatalf("harness prompt attachments = %v", ats)
	}
	if a := ats[0][0]; a.GetMediaType() != "image/png" || !a.GetInline() || a.GetName() != "ab12-shot.png" || !bytes.Equal(a.GetData(), testPNG) {
		t.Errorf("attachment 0 = %s %q inline %v", a.GetMediaType(), a.GetName(), a.GetInline())
	}
	if a := ats[0][1]; a.GetMediaType() != "application/zip" || a.GetInline() || a.GetName() != "logs.zip" || !bytes.Equal(a.GetData(), testZip) {
		t.Errorf("attachment 1 = %s %q inline %v", a.GetMediaType(), a.GetName(), a.GetInline())
	}
	want := []ConversationAttachment{
		{ProjectPath: "chat_attachments/ab12-shot.png", Name: "ab12-shot.png", MediaType: "image/png", SniffedMediaType: "image/png", SizeBytes: len(testPNG), Width: 1, Height: 1},
		{ProjectPath: "chat_attachments/ab12-logs.zip", Name: "logs.zip", MediaType: "application/zip", SniffedMediaType: "application/zip", DeclaredMediaType: "application/zip", SizeBytes: len(testZip)},
	}
	if len(got) != 1 || len(got[0].Attachments) != 2 || got[0].Attachments[0] != want[0] || got[0].Attachments[1] != want[1] {
		t.Fatalf("message attachments = %+v, want %+v", got, want)
	}
	waitUntil(t, "the spent attachments deleted", func() bool { return rig.db.attachmentCount() == 0 })

	// A follow-up, mixed with a URL attachment.
	host := newFileHost(t, false, map[string][]byte{"/u.zip": testZip}, nil)
	rig.api.WithAttachmentPolicy(attachmentPolicyFor(t, "127.0.0.0/8", host))
	rec := rig.sendWith(t, id, "and these", []map[string]string{{"project_path": "chat_attachments/ab12-logs.zip"}, {"url": host.srv.URL + "/u.zip"}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("follow-up = %d: %s", rec.Code, rec.Body)
	}
	msgs := rig.waitTurns(t, id, 2).Body.Messages
	a := msgs[1].Attachments
	if len(a) != 2 || a[0].ProjectPath != "chat_attachments/ab12-logs.zip" || a[0].URL != "" || a[1].ProjectPath != "" || a[1].URL != host.srv.URL+"/u.zip" {
		t.Errorf("follow-up attachments = %+v", a)
	}
	if host.hits.Load() != 1 {
		t.Errorf("url host hits = %d, want 1", host.hits.Load())
	}
}

// TestSessionAttachmentProjectPathRefusals: a path the caller can fix
// is a 422 naming the attachment, and a syntactically bad path never costs a
// broker call; nothing is launched or kept.
func TestSessionAttachmentProjectPathRefusals(t *testing.T) {
	t.Parallel()
	big := make([]byte, maxAttachmentBytes+1)
	files := &fakeAttachmentFiles{
		files: map[string][]byte{"ok.zip": testZip, "big.zip": big, "unannounced.zip": big, "empty": {}, "pic.png": testPNG},
		errs: map[string]error{
			"dir":      &brokerclient.Error{Kind: brokerclient.ErrUnprocessable, Status: 422},
			"refused":  &brokerclient.Error{Kind: brokerclient.ErrBadRequest, Status: 400},
			"toolarge": &brokerclient.Error{Kind: brokerclient.ErrTooLarge, Status: 413},
		},
		size: map[string]int64{"unannounced.zip": -1},
	}
	for _, tc := range []struct {
		name string
		att  map[string]string
		want string
		// reads is the broker reads expected.
		reads int
	}{
		{name: "neither", att: map[string]string{}, want: "give url or project_path"},
		{name: "both", att: map[string]string{"url": "https://x.invalid/a", "project_path": "ok.zip"}, want: "not both"},
		{name: "dot dot", att: map[string]string{"project_path": "a/../../etc/passwd"}, want: "no leading or trailing slash"},
		{name: "leading dot dot", att: map[string]string{"project_path": "../x"}, want: "no leading or trailing slash"},
		{name: "absolute", att: map[string]string{"project_path": "/etc/passwd"}, want: "no leading or trailing slash"},
		{name: "trailing slash", att: map[string]string{"project_path": "chat_attachments/"}, want: "no leading or trailing slash"},
		{name: "empty segment", att: map[string]string{"project_path": "a//b"}, want: "no leading or trailing slash"},
		{name: "dot segment", att: map[string]string{"project_path": "a/./b"}, want: "no leading or trailing slash"},
		{name: "backslash", att: map[string]string{"project_path": `a\b`}, want: "backslashes"},
		{name: "control character", att: map[string]string{"project_path": "a\x00b"}, want: "control characters"},
		{name: "too long", att: map[string]string{"project_path": strings.Repeat("a", maxAttachmentURLBytes+1)}, want: "at most 4096 bytes"},
		{name: "path with a control character", att: map[string]string{"project_path": "a\x00b/c.zip"}, want: "control characters"},
		{name: "name with a control character", att: map[string]string{"project_path": "ok.zip", "name": "a\x00b"}, want: "no control characters"},
		{name: "media type malformed", att: map[string]string{"project_path": "ok.zip", "media_type": "nonsense"}, want: "not a media type"},
		{name: "missing", att: map[string]string{"project_path": "nope.zip"}, want: "no such file", reads: 1},
		{name: "directory", att: map[string]string{"project_path": "dir"}, want: "not a file", reads: 1},
		{name: "refused by the broker", att: map[string]string{"project_path": "refused"}, want: "cannot be read", reads: 1},
		{name: "broker says too large", att: map[string]string{"project_path": "toolarge"}, want: "larger than", reads: 1},
		{name: "announced too large", att: map[string]string{"project_path": "big.zip"}, want: "larger than", reads: 1},
		{name: "too large without a length", att: map[string]string{"project_path": "unannounced.zip"}, want: "larger than", reads: 1},
		{name: "empty file", att: map[string]string{"project_path": "empty"}, want: "empty", reads: 1},
		{name: "declared image, other bytes", att: map[string]string{"project_path": "ok.zip", "media_type": "image/png"}, want: "not the media_type given", reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files.calls = nil
			rig := pathAttachmentRig(t, files)
			rec := rig.createWith(t, "look", []map[string]string{tc.att})
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) || !strings.Contains(rec.Body.String(), "body.attachments[0]") {
				t.Errorf("create = %d %s, want 422 at body.attachments[0] saying %q", rec.Code, rec.Body, tc.want)
			}
			if n := len(files.asked()); n != tc.reads {
				t.Errorf("broker reads = %d, want %d", n, tc.reads)
			}
			if n := len(rig.launcher.all()); n != 0 || rig.db.attachmentCount() != 0 {
				t.Errorf("launched %d harnesses and kept %d attachments, want none", n, rig.db.attachmentCount())
			}
		})
	}
}

// TestSessionAttachmentProjectPathNeedsFilesRead: the sender must hold
// ProjectFiles: Read in the session's project. Holding it in another
// project, or only the session permissions, is a 403 before the broker
// is asked; a token needs a role that grants it and its own project.
func TestSessionAttachmentProjectPathNeedsFilesRead(t *testing.T) {
	t.Parallel()
	files := &fakeAttachmentFiles{files: map[string][]byte{"a.zip": testZip}}
	att := attachPathsBody("a.zip")

	t.Run("session without the permission", func(t *testing.T) {
		rig := pathAttachmentRig(t, files)
		files.calls = nil
		rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))
		rec := rig.createWith(t, "look", att)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ProjectFiles: Read") {
			t.Errorf("create = %d %s, want 403 naming ProjectFiles: Read", rec.Code, rec.Body)
		}
		if len(files.asked()) != 0 || len(rig.launcher.all()) != 0 {
			t.Errorf("broker reads %v, harnesses %d, want none", files.asked(), len(rig.launcher.all()))
		}
	})
	t.Run("permission in another project only", func(t *testing.T) {
		rig := pathAttachmentRig(t, files)
		files.calls = nil
		g := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch)
		g[rig.other+"|ProjectFiles|Read"] = true
		rig.authz.set(g)
		if rec := rig.createWith(t, "look", att); rec.Code != http.StatusForbidden {
			t.Errorf("create = %d %s, want 403", rec.Code, rec.Body)
		}
		if len(files.asked()) != 0 {
			t.Errorf("broker reads %v, want none", files.asked())
		}
	})
	t.Run("follow-up without the permission", func(t *testing.T) {
		rig := pathAttachmentRig(t, files)
		files.calls = nil
		c := rig.create(t, "hello")
		rig.waitTurns(t, c.ID, 1)
		rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))
		if rec := rig.sendWith(t, c.ID, "more", att); rec.Code != http.StatusForbidden {
			t.Errorf("send = %d %s, want 403", rec.Code, rec.Body)
		}
		if len(files.asked()) != 0 {
			t.Errorf("broker reads %v, want none", files.asked())
		}
	})
	t.Run("no authorizer configured fails closed", func(t *testing.T) {
		rig := pathAttachmentRig(t, files)
		files.calls = nil
		rig.api.WithProjectFiles(files, ProjectFileAccess{})
		if rec := rig.createWith(t, "look", att); rec.Code != http.StatusForbidden {
			t.Errorf("create = %d %s, want 403", rec.Code, rec.Body)
		}
	})
	// Neither token role (Agent Client, Project Agent Client) holds
	// ProjectFiles: Read, so a token cannot attach a project file today.
	for _, role := range []string{"Agent Client", "Project Agent Client"} {
		t.Run("token whose role lacks it: "+role, func(t *testing.T) {
			rig := pathAttachmentRig(t, files)
			files.calls = nil
			auth := "Bearer " + rig.mintRole(t, rig.project, "agent", role)
			rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""),
				`{"provider_id":"`+rig.provider+`","model":"claude-test","message":"look","title":"T","attachments":[{"project_path":"a.zip"}]}`)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ProjectFiles: Read") {
				t.Errorf("create = %d %s, want 403 naming ProjectFiles: Read", rec.Code, rec.Body)
			}
			if len(files.asked()) != 0 {
				t.Errorf("broker reads %v, want none", files.asked())
			}
		})
	}
	t.Run("a message with only a URL attachment needs no files permission", func(t *testing.T) {
		rig := pathAttachmentRig(t, files)
		host := newFileHost(t, false, map[string][]byte{"/u.zip": testZip}, nil)
		rig.api.WithAttachmentPolicy(attachmentPolicyFor(t, "127.0.0.0/8", host))
		rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))
		if rec := rig.createWith(t, "look", attachmentsBody(host.srv.URL+"/u.zip")); rec.Code != http.StatusCreated {
			t.Errorf("create = %d %s, want 201", rec.Code, rec.Body)
		}
	})
}

// TestSessionAttachmentProjectPathBrokerUnavailable: no broker is a 503
// and a broker that is busy or does not answer a 502, before any harness is
// launched.
func TestSessionAttachmentProjectPathBrokerUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("not configured", func(t *testing.T) {
		rig := pathAttachmentRig(t, &fakeAttachmentFiles{})
		rig.api.WithProjectFiles(nil, ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}})
		rec := rig.createWith(t, "look", attachPathsBody("a.zip"))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("create = %d %s, want 503", rec.Code, rec.Body)
		}
	})
	for name, kind := range map[string]*brokerclient.Kind{"busy": brokerclient.ErrBusy, "unreachable": brokerclient.ErrUnavailable, "internal": brokerclient.ErrInternal} {
		t.Run(name, func(t *testing.T) {
			files := &fakeAttachmentFiles{errs: map[string]error{"a.zip": &brokerclient.Error{Kind: kind, Status: 503}}}
			rig := pathAttachmentRig(t, files)
			rec := rig.createWith(t, "look", attachPathsBody("a.zip"))
			if rec.Code != http.StatusBadGateway {
				t.Errorf("create = %d %s, want 502", rec.Code, rec.Body)
			}
			if len(rig.launcher.all()) != 0 {
				t.Errorf("launched %d harnesses, want none", len(rig.launcher.all()))
			}
		})
	}
}

// TestIdempotentCreateProjectPath: a keyed create with a project path
// replays without reading the file again; another path is the 422.
func TestIdempotentCreateProjectPath(t *testing.T) {
	t.Parallel()
	files := &fakeAttachmentFiles{files: map[string][]byte{"a.zip": testZip, "b.zip": testZip}}
	rig := pathAttachmentRig(t, files)
	first := readCreate(t, rig.keyedCreate(t, "p", "look", map[string]any{"attachments": attachPathsBody("a.zip")}))
	if first.code != http.StatusCreated {
		t.Fatalf("keyed create = %d %s", first.code, first.body)
	}
	rig.waitTurns(t, first.out.Body.Conversation.ID, 1)
	reads := len(files.asked())
	again := readCreate(t, rig.keyedCreate(t, "p", "look", map[string]any{"attachments": attachPathsBody("a.zip")}))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || len(files.asked()) != reads {
		t.Errorf("repeat = %d %s after %d reads, want a replay with no read", again.code, again.body, len(files.asked())-reads)
	}
	if other := readCreate(t, rig.keyedCreate(t, "p", "look", map[string]any{"attachments": attachPathsBody("b.zip")})); other.code != http.StatusUnprocessableEntity || !strings.Contains(other.body, "body.idempotency_key") {
		t.Errorf("another path = %d %s, want 422 at body.idempotency_key", other.code, other.body)
	}
}

// grantAll is a role table granting every permission.
type grantAll struct{}

func (grantAll) AuthorizeRole(string, string, string) (bool, error) { return true, nil }

// TestMayReadProjectFilesToken: a token holds the permission only in its own
// project and only through its role; no role table fails closed.
func TestMayReadProjectFilesToken(t *testing.T) {
	t.Parallel()
	rig := pathAttachmentRig(t, &fakeAttachmentFiles{})
	project, other := mustParseUUID(t, rig.project), mustParseUUID(t, rig.other)
	ctx := noteRequestToken(context.Background(), &Token{ID: "t", Scope: db.TokenScopeProject, ProjectID: rig.project, Name: "t", Role: "Agent Client"})
	for _, tc := range []struct {
		name   string
		roles  RoleAuthorizer
		access pgtype.UUID
		want   bool
	}{
		{"own project, role grants", grantAll{}, project, true},
		{"other project, role grants", grantAll{}, other, false},
		{"own project, role does not", roleTable{}, project, false},
		{"no role table", nil, project, false},
	} {
		rig.api.WithProjectFiles(nil, ProjectFileAccess{Authorizer: rig.authz, Roles: tc.roles})
		if got := rig.api.mayReadProjectFiles(ctx, tc.access); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func mustParseUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := parseUUID(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// scopeRecorder is an Authorizer that records the scope it is asked about
// and grants everything.
type scopeRecorder struct {
	mu     sync.Mutex
	scopes []db.Scope
	object []string
}

func (r *scopeRecorder) Authorize(_ string, scope db.Scope, object, action string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scopes = append(r.scopes, scope)
	r.object = append(r.object, object+": "+action)
	return true, nil
}

// TestMayReadProjectFilesAsksTheProjectAndItsOrganization: the check names
// ProjectFiles: Read in the project's domain and its organization's, so an
// organization-level binding of Contributor counts, as it does at the guard.
func TestMayReadProjectFilesAsksTheProjectAndItsOrganization(t *testing.T) {
	t.Parallel()
	files := &fakeAttachmentFiles{files: map[string][]byte{"a.zip": testZip}}
	rig := pathAttachmentRig(t, files)
	project := mustParseUUID(t, rig.project)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := rig.db.projects[project]
	p.OrganizationID = org
	rig.db.projects[project] = p
	rec := &scopeRecorder{}
	rig.api.WithProjectFiles(files, ProjectFileAccess{Authorizer: rec})
	if r := rig.createWith(t, "look", attachPathsBody("a.zip")); r.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", r.Code, r.Body)
	}
	want := db.Scope{Project: rig.project, Organization: organizationDomainOf(uuidString(org))}
	if len(rec.scopes) != 1 || rec.scopes[0] != want || rec.object[0] != "ProjectFiles: Read" {
		t.Errorf("asked %+v %v, want %+v for ProjectFiles: Read", rec.scopes, rec.object, want)
	}
}

// TestProjectFileAttachmentReadIsBounded: an oversize file is refused from
// its announced length without reading a byte, and an unannounced one is
// read no further than the cap plus one byte (the broker caps at 25 MiB, the
// attachment cap is 20 MiB), whatever the stream holds.
func TestProjectFileAttachmentReadIsBounded(t *testing.T) {
	t.Parallel()
	announced := &zeroStream{total: 4 * maxAttachmentBytes}
	unannounced := &zeroStream{total: 4 * maxAttachmentBytes}
	files := &fakeAttachmentFiles{
		streams: map[string]*zeroStream{"announced.bin": announced, "unannounced.bin": unannounced},
		size:    map[string]int64{"announced.bin": 4 * maxAttachmentBytes},
	}
	rig := pathAttachmentRig(t, files)
	for _, name := range []string{"announced.bin", "unannounced.bin"} {
		if rec := rig.createWith(t, "look", attachPathsBody(name)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "larger than") {
			t.Errorf("%s: create = %d %s, want 422 larger than", name, rec.Code, rec.Body)
		}
	}
	if announced.read != 0 {
		t.Errorf("announced: %d bytes read, want none", announced.read)
	}
	if unannounced.read != maxAttachmentBytes+1 {
		t.Errorf("unannounced: %d bytes read, want %d", unannounced.read, maxAttachmentBytes+1)
	}
}
