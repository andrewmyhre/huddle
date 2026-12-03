package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// The default permission mode at three tiers (IMM-2928): a new session starts
// in the nearest tier that is set, an explicit mode on create wins, and the
// default is read at create and nowhere else.

func tx(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// TestResolvePermissionDefault: the nearest set tier wins, a project's own
// ask beats an inherited auto, an unset or unreadable value is skipped, and
// nothing set is ask from no tier.
// Kills: reversing the order of two tiers, or treating a project ask as unset
// (the "project ask over org auto" row).
func TestResolvePermissionDefault(t *testing.T) {
	t.Parallel()
	none := pgtype.Text{}
	for _, c := range []struct {
		name                 string
		project, org, instal pgtype.Text
		mode, source         string
	}{
		{"nothing set", none, none, none, PermissionModeAsk, PermissionDefaultBuiltin},
		{"install only", none, none, tx("auto"), PermissionModeAuto, PermissionDefaultInstall},
		{"org over install", none, tx("accept_edits"), tx("auto"), PermissionModeAcceptEdits, PermissionDefaultOrganization},
		{"org auto over install ask", none, tx("auto"), tx("ask"), PermissionModeAuto, PermissionDefaultOrganization},
		{"project over org", tx("auto"), tx("ask"), tx("ask"), PermissionModeAuto, PermissionDefaultProject},
		{"project ask over org auto", tx("ask"), tx("auto"), tx("auto"), PermissionModeAsk, PermissionDefaultProject},
		{"a stored value that is no mode is unset", tx("yolo"), none, tx("auto"), PermissionModeAuto, PermissionDefaultInstall},
	} {
		if mode, source := resolvePermissionDefault(c.project, c.org, c.instal); mode != c.mode || source != c.source {
			t.Errorf("%s: got %s from %s, want %s from %s", c.name, mode, source, c.mode, c.source)
		}
	}
}

func (rig *convAPIRig) setTierDefaults(org, install string) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.orgDefaultMode, rig.db.installDefaultMode = pgtype.Text{}, pgtype.Text{}
	if org != "" {
		rig.db.orgDefaultMode = tx(org)
	}
	if install != "" {
		rig.db.installDefaultMode = tx(install)
	}
}

// createWithMode creates a session naming a permission mode and returns the
// status and the stored row.
func (rig *convAPIRig) createWithMode(t *testing.T, auth, mode string) (int, string) {
	t.Helper()
	body := map[string]string{"provider_id": rig.provider, "model": "claude-test", "message": "run ls", "title": "First"}
	if mode != "" {
		body["permission_mode"] = mode
	}
	b, _ := json.Marshal(body)
	var rec = rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
	if auth != "" {
		rec = rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
	}
	if rec.Code != http.StatusCreated {
		return rec.Code, rec.Body.String()
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return rec.Code, out.Body.Conversation.ID
}

func (rig *convAPIRig) sessionSetBy(t *testing.T, id string) string {
	t.Helper()
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.modes[mustUUID(t, id)].SetBy
}

// TestNewSessionTakesTheEffectiveDefault is the issue's own scenario: with
// the project unset, the organization on auto and the install on ask, a new
// session starts in auto; with the project set to ask, in ask; with the
// project cleared again, in auto. The install alone also reaches a session.
// Kills: reading only the project row (the first case stays ask); resolving
// install before organization (the first case reads ask); a project ask
// treated as unset (the second case reads auto); dropping the row copy (every
// auto case).
func TestNewSessionTakesTheEffectiveDefault(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	mode := func(id string) string { return rig.get(t, id).Body.Conversation.PermissionMode }
	create := func() string {
		t.Helper()
		code, id := rig.createWithMode(t, "", "")
		if code != http.StatusCreated {
			t.Fatalf("create = %d: %s", code, id)
		}
		return id
	}

	rig.setTierDefaults("auto", "ask")
	if id := create(); mode(id) != PermissionModeAuto || rig.sessionSetBy(t, id) != "organization default" {
		t.Fatalf("project unset, org auto, install ask: mode %q set by %q, want auto set by the organization default", mode(id), rig.sessionSetBy(t, id))
	}
	if code := rig.setProjectMode(t, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("set project ask = %d", code)
	}
	if id := create(); mode(id) != PermissionModeAsk {
		t.Fatalf("project ask under org auto: mode %q, want ask", mode(id))
	}
	if code := rig.clearProjectMode(t); code != http.StatusOK {
		t.Fatalf("clear = %d", code)
	}
	if id := create(); mode(id) != PermissionModeAuto {
		t.Fatalf("project cleared again: mode %q, want auto from the organization", mode(id))
	}
	rig.setTierDefaults("", "accept_edits")
	if id := create(); mode(id) != PermissionModeAcceptEdits || rig.sessionSetBy(t, id) != "install default" {
		t.Fatalf("install only: mode %q set by %q", mode(id), rig.sessionSetBy(t, id))
	}
	rig.setTierDefaults("", "")
	if id := create(); mode(id) != PermissionModeAsk {
		t.Fatalf("no default anywhere: mode %q, want ask", mode(id))
	}
}

func (rig *convAPIRig) clearProjectMode(t *testing.T) int {
	t.Helper()
	return rig.do(t, http.MethodDelete, convPath(ProjectPermissionModePath, rig.project, ""), "").Code
}

// TestExplicitModeOnCreateWinsOverTheDefault: permission_mode on the create
// request beats every default (ask over an inherited auto, auto over a
// default of ask), is audited as a change from ask, needs PermissionRules:
// Create for anything but ask, is refused when unknown, and is part of the
// idempotency digest.
// Kills: ignoring the field (the first two cases read the default); skipping
// the right check (the Answer-only case is 201); skipping the audit (the
// audit list is empty); leaving it out of the digest (the replay case answers
// the first create).
func TestExplicitModeOnCreateWinsOverTheDefault(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	mode := func(id string) string { return rig.get(t, id).Body.Conversation.PermissionMode }
	rig.setTierDefaults("auto", "")
	code, id := rig.createWithMode(t, "", PermissionModeAsk)
	if code != http.StatusCreated || mode(id) != PermissionModeAsk {
		t.Fatalf("explicit ask under an org auto: %d, mode %q, want 201 ask", code, mode(id))
	}
	rig.setTierDefaults("", "ask")
	code, id = rig.createWithMode(t, "", PermissionModeAuto)
	if code != http.StatusCreated || mode(id) != PermissionModeAuto {
		t.Fatalf("explicit auto under an install ask: %d, mode %q, want 201 auto", code, mode(id))
	}
	if got := rig.modeAudits(); len(got) != 1 || got[0] != testSub+"|permission_mode|set|conversation "+id+": ask -> auto" {
		t.Fatalf("audit rows = %v, want the explicit auto audited as a change from ask", got)
	}
	if code, body := rig.createWithMode(t, "", "yolo"); code != http.StatusUnprocessableEntity && code != http.StatusBadRequest {
		t.Fatalf("an unknown mode = %d %s, want 422", code, body)
	}

	// Answer-only grants may name ask, not auto.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code, body := rig.createWithMode(t, "", PermissionModeAuto); code != http.StatusForbidden || strings.Contains(body, "run") {
		t.Fatalf("explicit auto without Create = %d %s, want 403", code, body)
	}
	if code, _ := rig.createWithMode(t, "", PermissionModeAsk); code != http.StatusCreated {
		t.Fatalf("explicit ask without Create = %d, want 201", code)
	}
}

// TestExplicitModeIsPartOfTheIdempotencyDigest: the same key with another
// permission_mode is a different request.
func TestExplicitModeIsPartOfTheIdempotencyDigest(t *testing.T) {
	t.Parallel()
	mk := func(mode string) []byte {
		in := &CreateConversationInput{}
		in.Body.Message = "m"
		in.Body.PermissionMode = mode
		return createDigest("u", "claude-agent-sdk", in)
	}
	if string(mk("")) == string(mk("auto")) || string(mk("ask")) == string(mk("auto")) {
		t.Fatal("permission_mode does not change the create digest")
	}
	if string(mk("")) != string(mk("")) {
		t.Fatal("the digest is not stable")
	}
}

// TestProjectTokenNeverTakesADefaultAndMayNameOnlyAsk: under an organization
// default of auto a token's session is in ask, a token naming auto is 403 (it
// holds no PermissionRules: Create), and naming ask is fine.
// Kills: gating inheritDefaultPermissionMode on the project tier only (the
// token's session reads auto).
func TestProjectTokenNeverTakesADefaultAndMayNameOnlyAsk(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.setTierDefaults("auto", "auto")
	auth := "Bearer " + rig.mint(t, rig.project, "ci-bot")
	code, id := rig.createWithMode(t, auth, "")
	if code != http.StatusCreated {
		t.Fatalf("token create = %d: %s", code, id)
	}
	if got := rig.get(t, id).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("a token's session under an org auto = %q, want ask", got)
	}
	if code, _ := rig.createWithMode(t, auth, PermissionModeAuto); code != http.StatusForbidden {
		t.Fatalf("a token naming auto = %d, want 403", code)
	}
	if code, _ := rig.createWithMode(t, auth, PermissionModeAsk); code != http.StatusCreated {
		t.Fatalf("a token naming ask = %d, want 201", code)
	}
}

// TestChangingTheDefaultNeverMovesARunningSession: a session that copied the
// organization's auto keeps it when the default changes to ask or is cleared,
// and the default is not read again by anything but the next create.
// Kills: making the copy a reference (the old session reads ask).
func TestChangingTheDefaultNeverMovesARunningSession(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.setTierDefaults("auto", "")
	_, id := rig.createWithMode(t, "", "")
	rig.setTierDefaults("ask", "ask")
	if code := rig.setProjectMode(t, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("set = %d", code)
	}
	if got := rig.get(t, id).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("an existing session's mode = %q after the defaults changed, want auto kept", got)
	}
}

// TestProjectModeRoutesShowTheTiers: GET names the effective mode and where
// it comes from, the project's own setting (null when unset) and what it
// would inherit; PUT and DELETE return the same and say what they replaced;
// DELETE of nothing changes and audits nothing, and DELETE needs
// PermissionRules: Create as well as Answer.
// Kills: reporting the own setting as the effective one (own_mode set when
// inheriting); auditing a clear of nothing; dropping the Create check on the
// clear.
func TestProjectModeRoutesShowTheTiers(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.setTierDefaults("auto", "ask")
	get := func() ProjectPermissionModeOutput {
		t.Helper()
		rec := rig.do(t, http.MethodGet, convPath(ProjectPermissionModePath, rig.project, ""), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("get = %d: %s", rec.Code, rec.Body)
		}
		var out ProjectPermissionModeOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out
	}
	b := get().Body
	if b.Mode != "auto" || b.Source != "organization" || b.OwnMode != nil || b.InheritedMode != "auto" || b.InheritedSource != "organization" {
		t.Fatalf("unset project under org auto = %+v", b.PermissionDefaultBody)
	}
	if code := rig.setProjectMode(t, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("set = %d", code)
	}
	b = get().Body
	if b.Mode != "ask" || b.Source != "project" || b.OwnMode == nil || *b.OwnMode != "ask" || b.InheritedMode != "auto" {
		t.Fatalf("project ask under org auto = %+v", b.PermissionDefaultBody)
	}

	rec := rig.do(t, http.MethodDelete, convPath(ProjectPermissionModePath, rig.project, ""), "")
	var cleared ProjectPermissionModeOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &cleared.Body)
	if rec.Code != http.StatusOK || cleared.Body.PreviousMode != "ask" || cleared.Body.Mode != "auto" || cleared.Body.OwnMode != nil {
		t.Fatalf("clear = %d %+v, want back to auto from the organization, previous ask", rec.Code, cleared.Body)
	}
	rec = rig.do(t, http.MethodDelete, convPath(ProjectPermissionModePath, rig.project, ""), "")
	cleared = ProjectPermissionModeOutput{}
	_ = json.Unmarshal(rec.Body.Bytes(), &cleared.Body)
	if rec.Code != http.StatusOK || cleared.Body.PreviousMode != "inherit" {
		t.Fatalf("a second clear = %d %+v, want previous inherit", rec.Code, cleared.Body)
	}
	want := testSub + "|permission_mode|set|project default: inherit -> ask"
	wantClear := testSub + "|permission_mode|delete|project default: ask -> inherit"
	if got := rig.modeAudits(); len(got) != 2 || got[0] != want || got[1] != wantClear {
		t.Fatalf("audit rows = %v, want the set and one clear", got)
	}

	// Inheriting can land on auto, so a clear needs the Create right too.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code := rig.clearProjectMode(t); code != http.StatusForbidden {
		t.Fatalf("clear with Answer only = %d, want 403", code)
	}
	if code := rig.setProjectMode(t, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("set ask with Answer only = %d, want 200", code)
	}
}

// TestDefaultIsCappedByWhatTheCreatorMayHold is the owner's rule (2026-12-01):
// with an organization default of auto, a creator without
// PermissionRules: Create starts in ask and the session says it was capped, a
// creator with it starts in auto, and the capped creator is still refused a
// switch to auto. No role that can start a session lacks the right (a
// Contributor holds it), so the limited creator is a grant fixture, as in
// TestPermissionModeRightsAreAnswerToTurnAutoOffAndBothToTurnItOn.
// Kills: dropping the mayHold cap (the limited creator reads auto); capping
// everyone (the creator with the right reads ask); not marking the cap (the
// capped flag is false and set_by is the plain default); a cap that also
// removed the switch refusal (the 403 reads 200); a locked flag that ignores
// the right (the locked flag reads the wrong way round).
func TestDefaultIsCappedByWhatTheCreatorMayHold(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	rig.setTierDefaults("auto", "")
	read := func(id string) Conversation { return rig.get(t, id).Body.Conversation }

	// With the right: auto, not capped, not locked.
	code, full := rig.createWithMode(t, "", "")
	if code != http.StatusCreated {
		t.Fatalf("create with the right = %d", code)
	}
	if c := read(full); c.PermissionMode != PermissionModeAuto || c.PermissionModeCapped || c.PermissionModeLocked || rig.sessionSetBy(t, full) != "organization default" {
		t.Fatalf("creator with the right: %+v set by %q, want auto, uncapped, unlocked", c, rig.sessionSetBy(t, full))
	}

	// Without it: ask, capped, locked, and the reason is on the row.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead))
	code, limited := rig.createWithMode(t, "", "")
	if code != http.StatusCreated {
		t.Fatalf("create without the right = %d", code)
	}
	c := read(limited)
	if c.PermissionMode != PermissionModeAsk || !c.PermissionModeCapped || !c.PermissionModeLocked {
		t.Fatalf("creator without the right: %+v, want ask, capped and locked", c)
	}
	if got := rig.sessionSetBy(t, limited); got != "organization default (capped: needs permission)" {
		t.Fatalf("set_by = %q, want the cap named", got)
	}
	// Still refused a switch to auto; ask stays allowed and clears the flag.
	if code, _ := rig.setMode(t, limited, PermissionModeAuto); code != http.StatusForbidden {
		t.Fatalf("capped creator switching to auto = %d, want 403", code)
	}
	if got := read(limited); got.PermissionMode != PermissionModeAsk || !got.PermissionModeCapped {
		t.Fatalf("a refused switch changed the session: %+v", got)
	}
	// The cap is at create only: the session of the creator with the right is
	// still auto after the same user loses the right.
	if got := read(full); got.PermissionMode != PermissionModeAuto {
		t.Fatalf("losing the right moved a running session: %+v", got)
	}
	if got := read(full); !got.PermissionModeLocked {
		t.Fatalf("locked = false for a caller without the right")
	}

	// A project's own auto default is capped the same way, and so is accept_edits.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate))
	if code := rig.setProjectMode(t, PermissionModeAcceptEdits); code != http.StatusOK {
		t.Fatalf("set project default = %d", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead))
	_, capped2 := rig.createWithMode(t, "", "")
	if c := read(capped2); c.PermissionMode != PermissionModeAsk || !c.PermissionModeCapped || rig.sessionSetBy(t, capped2) != "project default (capped: needs permission)" {
		t.Fatalf("project accept_edits default for a limited creator: %+v set by %q", c, rig.sessionSetBy(t, capped2))
	}
}
