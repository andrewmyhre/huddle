package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	"github.com/andrewmyhre/huddle/server"
)

// recWriter is a server.FilesWriter that records its calls.
type recWriter struct{ calls []string }

func (w *recWriter) Upload(_ context.Context, p, path string, body io.Reader, _ int64, o brokerclient.WriteOptions) (*broker.Entry, bool, error) {
	_, _ = io.Copy(io.Discard, body)
	w.calls = append(w.calls, "upload "+p+" "+path)
	return &broker.Entry{Name: path, Kind: broker.KindFile}, !o.Overwrite, nil
}
func (w *recWriter) Mkdir(_ context.Context, p, path string, _ bool) (*broker.Entry, error) {
	w.calls = append(w.calls, "mkdir "+p+" "+path)
	return &broker.Entry{Name: path, Kind: broker.KindDir}, nil
}
func (w *recWriter) Move(context.Context, string, string, string, bool) error {
	w.calls = append(w.calls, "move")
	return nil
}
func (w *recWriter) DeleteEntry(context.Context, string, string, bool) error {
	w.calls = append(w.calls, "delete")
	return nil
}
func (w *recWriter) Stat(context.Context, string, string) (*broker.Entry, error) {
	return &broker.Entry{Kind: broker.KindDir}, nil
}

// TestProjectFilesWriterTokenImportsAndNothingElse runs the real router over
// the real role definitions (in memory): a Project Files Writer token does
// every step cmd/huddle-import takes in its own project, by id and by slug,
// and is refused sessions, secrets, egress, tokens, delete, the project
// itself, and every route of another project (IMM-2457).
func TestProjectFilesWriterTokenImportsAndNothingElse(t *testing.T) {
	const projP, projQ = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	tokens := &tokenStore{rows: map[string]sqlc.ProjectToken{}}
	mint := func(project, name, role string) string {
		var id pgtype.UUID
		if err := id.Scan(project); err != nil {
			t.Fatal(err)
		}
		secret, _, err := db.MintProjectToken(context.Background(), tokens, id, name, role, "owner", time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	writer := mint(projP, "import", db.ProjectFilesWriterRole)
	writerQ := mint(projQ, "import-q", db.ProjectFilesWriterRole)
	agent := mint(projP, "agent", db.AgentClientRole)
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	w := &recWriter{}
	router, err := newRouter(deps{
		sessions:   sessionsOf{},
		authorizer: authz, tokens: tokens, tokenRoles: authz,
		slugs:          slugsOf{db.DefaultOrganizationID + "/media": projP, db.DefaultOrganizationID + "/other": projQ},
		projectFiles:   server.NewProjectFilesAPI(&filesReader{}, nil),
		filesWrite:     server.NewFilesWriteAPI(w, nil),
		projectSecrets: &server.ProjectSecretAPI{},
		projectEgress:  &server.ProjectEgressAPI{},
		projectTokens:  &server.ProjectTokenAPI{},
		projects:       &server.ProjectAPI{},
		sessionAPI:     &server.SessionAPI{},
	})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	do := func(secret, method, path string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.ContentLength = 2
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, ref := range []string{projP, "media"} {
		base := "/api/v1/projects/" + ref
		for _, s := range []struct{ name, method, path string }{
			{"list", http.MethodGet, "/files?path="},
			{"mkdir", http.MethodPost, "/files/mkdir?path=a&parents=true"},
			{"create file", http.MethodPost, "/files/content?path=a/b.txt&parents=true"},
			{"overwrite", http.MethodPut, "/files/content?path=a/b.txt&overwrite=true"},
		} {
			if got := do(writer, s.method, base+s.path); got != http.StatusOK && got != http.StatusCreated {
				t.Errorf("%s %s by %s = %d, want 200 or 201", s.name, s.method, ref, got)
			}
		}
	}
	if len(w.calls) != 6 {
		t.Errorf("broker calls = %v, want mkdir, upload and replace once per way of naming the project", w.calls)
	}
	for _, r := range []struct{ name, method, path string }{
		{"delete a file", http.MethodDelete, "/files/entry?path=a"},
		{"read the project", http.MethodGet, ""},
		{"rename the project", http.MethodPatch, ""},
		{"delete the project", http.MethodDelete, ""},
		{"list secrets", http.MethodGet, "/secrets"},
		{"set a secret", http.MethodPut, "/secrets/FOO"},
		{"list egress", http.MethodGet, "/egress"},
		{"add egress", http.MethodPost, "/egress"},
		{"list conversations", http.MethodGet, "/conversations"},
		{"start a conversation", http.MethodPost, "/conversations"},
		{"list tokens", http.MethodGet, "/tokens"},
		{"create a token", http.MethodPost, "/tokens"},
	} {
		for _, ref := range []string{projP, "media"} {
			if got := do(writer, r.method, "/api/v1/projects/"+ref+r.path); got != http.StatusForbidden {
				t.Errorf("%s by %s = %d, want 403", r.name, ref, got)
			}
		}
	}
	// ProjectFiles: Patch is the verb of both replace and move (a rename
	// inside the project's own files, nothing is lost), so the role has it
	// too: documented in docs/roles.md.
	if got := do(writer, http.MethodPost, "/api/v1/projects/media/files/move?from=a&to=b"); got != http.StatusNoContent {
		t.Errorf("move by the Patch verb = %d, want 204", got)
	}
	before := len(w.calls)
	for _, r := range []struct{ name, method, path string }{
		{"list", http.MethodGet, "/files?path="},
		{"mkdir", http.MethodPost, "/files/mkdir?path=a"},
		{"upload", http.MethodPost, "/files/content?path=a"},
		{"replace", http.MethodPut, "/files/content?path=a&overwrite=true"},
	} {
		for _, ref := range []string{projQ, "other"} {
			if got := do(writer, r.method, "/api/v1/projects/"+ref+r.path); got != http.StatusForbidden {
				t.Errorf("%s in another project (%s) = %d, want 403", r.name, ref, got)
			}
		}
	}
	// The other project's token reaches that project and not this one.
	if got := do(writerQ, http.MethodPost, "/api/v1/projects/"+projQ+"/files/mkdir?path=a"); got != http.StatusOK && got != http.StatusCreated {
		t.Errorf("the other project's own token = %d", got)
	}
	if got := do(writerQ, http.MethodPost, "/api/v1/projects/media/files/mkdir?path=a"); got != http.StatusForbidden {
		t.Errorf("the other project's token on this project = %d, want 403", got)
	}
	if n := len(w.calls) - before; n != 1 {
		t.Errorf("%d broker calls after the refused requests, want only the other token's own mkdir", n)
	}
	// An Agent Client token, the other role of this project, cannot import.
	if got := do(agent, http.MethodPost, "/api/v1/projects/media/files/mkdir?path=a"); got != http.StatusForbidden {
		t.Errorf("Agent Client mkdir = %d, want 403", got)
	}
}
