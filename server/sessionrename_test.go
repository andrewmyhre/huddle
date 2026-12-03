package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Renaming a session (IMM-2610), over memConvDB, which has the
// semantics of db/query/conversations.sql RenameSession: the title is
// replaced, updated_at stays, and an audit row is written only for a change.

func (m *memConvDB) RenameSession(_ context.Context, a sqlc.RenameSessionParams) (sqlc.RenameSessionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.ProjectID != a.ProjectID {
		return sqlc.RenameSessionRow{}, pgx.ErrNoRows
	}
	prev := c.Title
	c.Title = a.Title
	m.convs[a.ID] = c
	if prev != a.Title {
		m.titleAudits = append(m.titleAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: a.ProjectID, Actor: a.RenamedBy,
			Kind: "conversation_title", Action: "set", Subject: "conversation " + uuidString(a.ID) + ": renamed to " + a.Title})
	}
	return sqlc.RenameSessionRow{Title: a.Title, PreviousTitle: prev}, nil
}

func (rig *convAPIRig) rename(t *testing.T, id, body string) (int, string) {
	t.Helper()
	rec := rig.do(t, http.MethodPatch, convPath(ConversationPath, rig.project, id), body)
	var out RenameConversationOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return rec.Code, out.Body.Conversation.Title
}

func (rig *convAPIRig) titleAuditSubjects() []string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []string
	for _, a := range rig.db.titleAudits {
		out = append(out, a.Actor+"|"+a.Kind+"|"+a.Action+"|"+a.Subject)
	}
	return out
}

// storedTitle reads the stored row, not a response.
func (rig *convAPIRig) storedTitle(t *testing.T, id string) string {
	t.Helper()
	return rig.get(t, id).Body.Conversation.Title
}

func renameBody(title string) string {
	b, _ := json.Marshal(map[string]string{"title": title})
	return string(b)
}

func TestRenameStarterChangesTitleAndAudits(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	c := rig.create(t, "hello")
	// The run's own status writes bump updated_at after the first turn. Wait until the value has held still for
	// a while with the session idle, so only the rename can move it afterwards.
	rig.waitTurns(t, c.ID, 1)
	var before Conversation
	stable := 0
	for i := 0; i < 400 && stable < 10; i++ {
		cur := rig.get(t, c.ID).Body.Conversation
		if cur.Status == SessionIdle && cur.UpdatedAt.Equal(before.UpdatedAt) {
			stable++
		} else {
			stable = 0
		}
		before = cur
		time.Sleep(10 * time.Millisecond)
	}
	if stable < 10 {
		t.Fatalf("the session never settled idle: %+v", before)
	}

	code, got := rig.rename(t, c.ID, renameBody("  Fix the build  "))
	if code != http.StatusOK || got != "Fix the build" {
		t.Fatalf("rename = %d %q, want 200 with the trimmed title", code, got)
	}
	after := rig.get(t, c.ID).Body.Conversation
	if after.Title != "Fix the build" {
		t.Fatalf("stored title = %q", after.Title)
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("a rename moved updated_at from %v to %v", before.UpdatedAt, after.UpdatedAt)
	}
	audits := rig.titleAuditSubjects()
	want := fmt.Sprintf("%s|conversation_title|set|conversation %s: renamed to Fix the build", testSub, c.ID)
	if len(audits) != 1 || audits[0] != want {
		t.Fatalf("audit rows = %v, want [%s]", audits, want)
	}
	// A repeat changes nothing and is not audited again.
	if code, _ := rig.rename(t, c.ID, renameBody("Fix the build")); code != http.StatusOK {
		t.Fatalf("repeat = %d", code)
	}
	if got := rig.titleAuditSubjects(); len(got) != 1 {
		t.Fatalf("a repeat wrote an audit row: %v", got)
	}
}

func TestRenameRefusesBadTitles(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	c := rig.create(t, "hello")
	rig.rename(t, c.ID, renameBody("Original"))
	for name, title := range map[string]string{
		"empty":       "",
		"blank":       " \t ",
		"newline":     "two\nlines",
		"nul":         "a\x00b",
		"tab inside":  "a\tb",
		"too long":    strings.Repeat("x", 201),
		"long spaces": strings.Repeat("x", 201) + "   ",
	} {
		if code, _ := rig.rename(t, c.ID, renameBody(title)); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: rename = %d, want 422", name, code)
		}
	}
	if got := rig.storedTitle(t, c.ID); got != "Original" {
		t.Fatalf("a refused rename changed the title to %q", got)
	}
	if got := rig.titleAuditSubjects(); len(got) != 1 {
		t.Fatalf("refused renames wrote audit rows: %v", got)
	}
	// The edges are fine: 200 characters exactly, multibyte counted as characters.
	if code, _ := rig.rename(t, c.ID, renameBody(strings.Repeat("é", 200))); code != http.StatusOK {
		t.Errorf("200 characters = %d, want 200", code)
	}
	if code, _ := rig.rename(t, c.ID, renameBody("  "+strings.Repeat("x", 200)+"  ")); code != http.StatusOK {
		t.Errorf("200 characters plus padding = %d, want 200", code)
	}
}

func TestRenameWhoMay(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	// The manager check asks the authorizer, as the permission routes do.
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz})
	c := rig.create(t, "hello")

	// Without AgentConversations: Patch the route refuses, starter or not.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	if code, _ := rig.rename(t, c.ID, renameBody("x")); code != http.StatusForbidden {
		t.Fatalf("without Patch = %d, want 403", code)
	}

	// Patch alone: the starter may.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	if code, _ := rig.rename(t, c.ID, renameBody("mine")); code != http.StatusOK {
		t.Fatalf("starter = %d, want 200", code)
	}

	// Another person's session: refused without the manager right.
	other := rig.create(t, "theirs")
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, other.ID)]
	row.CreatedBy = "someone-else"
	rig.db.convs[mustUUID(t, other.ID)] = row
	rig.db.mu.Unlock()
	if code, _ := rig.rename(t, other.ID, renameBody("hijack")); code != http.StatusForbidden {
		t.Fatalf("non-starter without Delete = %d, want 403", code)
	}
	if got := rig.storedTitle(t, other.ID); got == "hijack" {
		t.Fatal("a refused rename changed the title")
	}
	// A manager (AgentConversations: Delete) may.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch, convDelete))
	if code, got := rig.rename(t, other.ID, renameBody("managed")); code != http.StatusOK || got != "managed" {
		t.Fatalf("manager = %d %q, want 200", code, got)
	}
	// Delete without Patch is still refused at the route.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convDelete))
	if code, _ := rig.rename(t, other.ID, renameBody("nope")); code != http.StatusForbidden {
		t.Fatalf("Delete without Patch = %d, want 403", code)
	}
	// An unknown session is 404.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	if code, _ := rig.rename(t, "00000000-0000-4000-8000-000000000000", renameBody("x")); code != http.StatusNotFound {
		t.Fatalf("unknown = %d, want 404", code)
	}
}

func TestRenameProjectTokensAreRefused(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	path := convPath(ConversationPath, rig.project, c.ID)
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		auth := "Bearer " + rig.mintRole(t, rig.project, fmt.Sprintf("rename-tok-%d", i), role)
		if rec := rig.doBearer(t, auth, false, http.MethodPatch, path, renameBody("x")); rec.Code != http.StatusForbidden {
			t.Errorf("%s token = %d, want 403", role, rec.Code)
		}
	}
}

// createExtra posts a create whose body is the message and provider plus
// extra, so a test can send a title or leave the key out.
func (rig *convAPIRig) createExtra(t *testing.T, extra map[string]any) Conversation {
	t.Helper()
	body := map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "hello"}
	for k, v := range extra {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Conversation
}

// TestDefaultSessionTitleRules is the helper alone: what a project name
// becomes, and that every result passes the rename rules.
func TestDefaultSessionTitleRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, want string
	}{
		{"Acme", "Acme"},
		{"  Acme  ", "Acme"},
		{"", ""},
		{" \t\n ", ""},
		{"Acme\nBoard", "Acme Board"},
		{"Acme \n\t  Board", "Acme Board"},
		{"A\x00B", "A B"},
		{"a\tb", "a b"},
		{strings.Repeat("x", 200), strings.Repeat("x", 200)},
		{strings.Repeat("x", 300), strings.Repeat("x", 200)},
		{strings.Repeat("é", 250), strings.Repeat("é", 200)},
		{strings.Repeat("x", 199) + " yy", strings.Repeat("x", 199)},
	}
	for _, c := range cases {
		got := defaultSessionTitle(c.name)
		if got != c.want {
			t.Errorf("defaultSessionTitle(%q) = %q, want %q", c.name, got, c.want)
		}
		if got != "" {
			if v, why := validSessionTitle(got); why != "" || v != got {
				t.Errorf("defaultSessionTitle(%q) = %q does not pass a rename: %q", c.name, got, why)
			}
		}
	}
}

// TestCreateTitlesAnUntitledSessionWithItsProject: a create with no title,
// or a blank one, is titled with the project's name (IMM-2712); a given
// title is kept, trimmed as before; the stored title is what a read shows.
func TestCreateTitlesAnUntitledSessionWithItsProject(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"absent", nil, "P0"},
		{"empty", map[string]any{"title": ""}, "P0"},
		{"blank", map[string]any{"title": " \t "}, "P0"},
		{"given", map[string]any{"title": "First"}, "First"},
		{"given padded", map[string]any{"title": "  First  "}, "First"},
	}
	for _, c := range cases {
		created := rig.createExtra(t, c.extra)
		if created.Title != c.want {
			t.Errorf("%s: create answered title %q, want %q", c.name, created.Title, c.want)
		}
		if got := rig.storedTitle(t, created.ID); got != c.want {
			t.Errorf("%s: stored title %q, want %q", c.name, got, c.want)
		}
	}
	// A rename starts from the project name and changes the stored title.
	untitled := rig.createExtra(t, nil)
	if code, got := rig.rename(t, untitled.ID, renameBody("Renamed")); code != http.StatusOK || got != "Renamed" {
		t.Fatalf("rename of a defaulted session = %d %q", code, got)
	}
}

// TestCreateDefaultTitleIsCleanAndCut: a project name with a newline and a
// long tail gives a title with the newline made a space and cut to 200 characters,
// counted as characters, so no multibyte character is split.
func TestCreateDefaultTitleIsCleanAndCut(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	rig.editProject(t, func(p *sqlc.Project, _ *[]sqlc.ProjectProvider) {
		p.Name = "Acme\nBoard " + strings.Repeat("é", 250)
	})
	want := "Acme Board " + strings.Repeat("é", 189)
	created := rig.createExtra(t, nil)
	if got := rig.storedTitle(t, created.ID); got != want {
		t.Fatalf("stored title = %q (%d characters), want %q (200 characters)", got, utf8.RuneCountInString(got), want)
	}
}
