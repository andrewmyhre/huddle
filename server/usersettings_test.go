package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests run the user settings API (IMM-2014) against the real test
// Postgres and the real Casbin enforcer, with project tokens switched on,
// so the guard decides every caller exactly as in production. The routes
// are registered as Authenticated, the permission cmd/huddle-go declares
// for them (its own test pins it).

const (
	setUserA = "300000000000000000001"
	setUserB = "300000000000000000002"
	// setProject is where the test's project token lives.
	setProject = "d4d4d4d4-0000-4000-8000-000000000004"
)

// freshUser is the i-th user who never patched, for one per display field.
func freshUser(i int) string { return "31000000000000000000" + string(rune('0'+i)) }

type settingsRig struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
	h    http.Handler
}

func newSettingsRig(t *testing.T) *settingsRig {
	t.Helper()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, subAdmin)
	if err != nil {
		t.Fatal(err)
	}
	q := sqlc.New(pool)
	store := newMemStore()
	for _, sub := range []string{setUserA, setUserB, freshUser(0), freshUser(1), freshUser(2), freshUser(3), freshUser(4), freshUser(5)} {
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	api := NewUserSettingsAPI(pool, nil)
	r := NewRouter("t", "0").WithAuth(store, authz).WithTokens(q, authz)
	for _, err := range []error{
		Register(r, op(http.MethodGet, MeSettingsPath, Authenticated), api.Get),
		Register(r, op(http.MethodPatch, MeSettingsPath, Authenticated), api.Patch),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return &settingsRig{pool: pool, q: q, h: mustBuild(t, r, zap.NewNop())}
}

// do sends a request as the signed-in user as, or, when as starts with
// "Bearer ", with that Authorization header and no cookie, or with no
// credentials at all when as is "".
func (rig *settingsRig) do(t *testing.T, as, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, MeSettingsPath, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case strings.HasPrefix(as, "Bearer "):
		req.Header.Set("Authorization", as)
	case as != "":
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *settingsRig) get(t *testing.T, as string) UserSettings {
	t.Helper()
	return rig.decode(t, rig.do(t, as, http.MethodGet, ""), "GET as "+as)
}

func (rig *settingsRig) patch(t *testing.T, as, body string) UserSettings {
	t.Helper()
	return rig.decode(t, rig.do(t, as, http.MethodPatch, body), "PATCH "+body+" as "+as)
}

func (rig *settingsRig) decode(t *testing.T, rec *httptest.ResponseRecorder, what string) UserSettings {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", what, rec.Code, rec.Body)
	}
	var out UserSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// stored is the user's row, or false if there is none.
func (rig *settingsRig) stored(t *testing.T, user string) (sqlc.UserSetting, bool) {
	t.Helper()
	row, err := rig.q.GetUserSettings(context.Background(), user)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

// defaultDisplay is a user who never saved a choice: every type shown
// except Lifecycle (hooks), which starts off (IMM-2702).
var defaultDisplay = DisplaySettings{Messages: true, Thoughts: true, ToolUses: true, Hooks: false}

// allShown is every display type shown, including Lifecycle: what a user
// who saved hooks true sees.
var allShown = DisplaySettings{Messages: true, Thoughts: true, ToolUses: true, Hooks: true}

// TestDefaultUserSettingsLifecycleOff pins the Go default without a
// database: Lifecycle is off, the other three types are on, and no
// updated_at. The DB-backed tests below pin the column and the insert.
func TestDefaultUserSettingsLifecycleOff(t *testing.T) {
	t.Parallel()
	d := DefaultUserSettings()
	if d.Display != defaultDisplay || d.UpdatedAt != nil || d.Theme != "system" || d.Palette != "zinc" {
		t.Fatalf("DefaultUserSettings = %+v, want %+v, theme system and a null updated_at", d, defaultDisplay)
	}
}

// TestUserSettingsDefaults: a user who never patched reads every type shown
// and a null updated_at, and the read writes nothing. The three places a
// default lives agree: DefaultUserSettings, the column defaults (a row
// inserted with only its key) and PatchUserSettings's insert (an empty
// PATCH).
func TestUserSettingsDefaults(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	if DefaultUserSettings().Display != defaultDisplay || DefaultUserSettings().UpdatedAt != nil {
		t.Fatalf("DefaultUserSettings = %+v, want %+v, never updated", DefaultUserSettings(), defaultDisplay)
	}
	got := rig.get(t, setUserA)
	if got.Display != defaultDisplay || got.UpdatedAt != nil {
		t.Errorf("GET with no row = %+v, want the defaults and a null updated_at", got)
	}
	if _, ok := rig.stored(t, setUserA); ok {
		t.Error("GET wrote a row; a read must write nothing")
	}

	// The column defaults.
	if _, err := rig.pool.Exec(context.Background(), `INSERT INTO user_settings (user_id) VALUES ($1)`, setUserB); err != nil {
		t.Fatal(err)
	}
	row, _ := rig.stored(t, setUserB)
	if d := userSettingsOut(row).Display; d != defaultDisplay {
		t.Errorf("column defaults = %+v, want %+v", d, defaultDisplay)
	}
	if th := userSettingsOut(row).Theme; th != "system" {
		t.Errorf("column default theme = %q, want system (IMM-2710)", th)
	}
	if userSettingsOut(row).LaunchOnSubscription || DefaultUserSettings().LaunchOnSubscription {
		t.Error("launch_on_subscription defaults to on: a session must never land on a plan unless asked (IMM-2959)")
	}
	if p := userSettingsOut(row).Palette; p != "zinc" {
		t.Errorf("column default palette = %q, want zinc (IMM-2802)", p)
	}

	// The insert's defaults: an empty PATCH writes the row with them.
	before := time.Now().Add(-time.Minute)
	for _, body := range []string{`{}`, `{"display":{}}`} {
		got = rig.patch(t, setUserA, body)
		if got.Display != defaultDisplay || got.UpdatedAt == nil || got.UpdatedAt.Before(before) {
			t.Errorf("PATCH %s on no row = %+v, want the defaults and updated_at set", body, got)
		}
	}
	if got.Theme != "system" || got.Palette != "zinc" {
		t.Errorf("an empty PATCH on no row stored theme %q palette %q, want system and zinc", got.Theme, got.Palette)
	}
	if row, ok := rig.stored(t, setUserA); !ok || userSettingsOut(row).Display != defaultDisplay {
		t.Errorf("after an empty PATCH the row is %+v (present %v), want the defaults", row, ok)
	}
}

// displayFields names each display setting by its JSON key, with a way to
// read it, so a test covers every one.
var displayFields = []struct {
	key string
	get func(DisplaySettings) bool
	def bool // the default of a user who never saved it
}{
	{"messages", func(d DisplaySettings) bool { return d.Messages }, true},
	{"thoughts", func(d DisplaySettings) bool { return d.Thoughts }, true},
	{"tool_uses", func(d DisplaySettings) bool { return d.ToolUses }, true},
	{"hooks", func(d DisplaySettings) bool { return d.Hooks }, false},
	{"timestamps", func(d DisplaySettings) bool { return d.Timestamps }, false},
}

// TestUserSettingsPatchKeepsOmittedFields pins PATCH semantics for every
// field on both paths of PatchUserSettings. The first PATCH of a user (the
// insert) stores the one field sent and the defaults for the rest. A later
// PATCH (the update) stores the field sent and keeps every field left out,
// including ones an earlier PATCH changed. The answer is the whole settings
// as stored, and GET then reads the same.
func TestUserSettingsPatchKeepsOmittedFields(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)

	// The insert path: a fresh user per field.
	for i, f := range displayFields {
		user := freshUser(i)
		got := rig.patch(t, user, `{"display":{"`+f.key+`":false}}`)
		for _, g := range displayFields {
			if want := g.def && g.key != f.key; g.get(got.Display) != want {
				t.Errorf("first PATCH of %s=false: %s = %v, want %v", f.key, g.key, g.get(got.Display), want)
			}
		}
	}

	// The update path: one user hides the types one at a time, so each
	// PATCH sets one field and must keep every earlier one hidden.
	rig.patch(t, setUserA, `{}`)
	var last *time.Time
	for i, f := range displayFields {
		got := rig.patch(t, setUserA, `{"display":{"`+f.key+`":false}}`)
		for j, g := range displayFields {
			if want := j > i && g.def; g.get(got.Display) != want {
				t.Errorf("after hiding %s: %s = %v, want %v", f.key, g.key, g.get(got.Display), want)
			}
		}
		if got.UpdatedAt == nil || (last != nil && got.UpdatedAt.Before(*last)) {
			t.Errorf("updated_at after hiding %s = %v, want set and not before %v", f.key, got.UpdatedAt, last)
		}
		last = got.UpdatedAt
		if read := rig.get(t, setUserA); read.Display != got.Display {
			t.Errorf("GET after hiding %s = %+v, want the PATCH's answer %+v", f.key, read.Display, got.Display)
		}
	}
	// And back: true is stored too, not only false.
	got := rig.patch(t, setUserA, `{"display":{"thoughts":true}}`)
	if want := (DisplaySettings{Thoughts: true}); got.Display != want {
		t.Errorf("after showing thoughts again = %+v, want %+v", got.Display, want)
	}
	// An empty PATCH keeps everything.
	if again := rig.patch(t, setUserA, `{}`); again.Display != got.Display {
		t.Errorf("empty PATCH changed the settings: %+v, want %+v", again.Display, got.Display)
	}
}

// TestUserSettingsAreTheCallersOwn: one user's PATCH never shows in
// another's settings, and each reads their own.
func TestUserSettingsAreTheCallersOwn(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	rig.patch(t, setUserA, `{"display":{"hooks":true}}`)
	if got := rig.get(t, setUserB); got.Display != defaultDisplay || got.UpdatedAt != nil {
		t.Errorf("user B after A's PATCH = %+v, want B's defaults", got)
	}
	rig.patch(t, setUserB, `{"display":{"messages":false}}`)
	if got := rig.get(t, setUserA); got.Display != allShown {
		t.Errorf("user A = %+v, want every type shown (its saved hooks true)", got.Display)
	}
	if got := rig.get(t, setUserB); got.Display != (DisplaySettings{Thoughts: true, ToolUses: true}) {
		t.Errorf("user B = %+v, want only messages hidden and Lifecycle at its default", got.Display)
	}
}

// TestUserSettingsSavedHooksWins: a user who saved Lifecycle on keeps it
// on, through the insert, a later PATCH of another type and a read. The
// default-off change does not reach a saved choice.
func TestUserSettingsSavedHooksWins(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	user := freshUser(0)
	got := rig.patch(t, user, `{"display":{"hooks":true}}`)
	if got.Display != allShown {
		t.Fatalf("first PATCH hooks true = %+v, want every type shown", got.Display)
	}
	got = rig.patch(t, user, `{"display":{"messages":false}}`)
	if want := (DisplaySettings{Thoughts: true, ToolUses: true, Hooks: true}); got.Display != want {
		t.Errorf("PATCH messages false = %+v, want %+v: the saved hooks true must stay", got.Display, want)
	}
	if read := rig.get(t, user); read.Display != got.Display {
		t.Errorf("GET = %+v, want the PATCH's answer %+v", read.Display, got.Display)
	}
}

// TestUserSettingsRefuseTokensAndAnonymous: settings belong to a person, so
// a project token (of either role) is 403 on both routes and stores
// nothing, and a caller without credentials is 401.
func TestUserSettingsRefuseTokensAndAnonymous(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	var project pgtype.UUID
	if err := project.Scan(setProject); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.q.CreateProject(context.Background(), sqlc.CreateProjectParams{ID: project, Slug: "settings", Name: "settings", CreatedBy: subAdmin, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		secret, tok, err := db.MintProjectToken(context.Background(), rig.q, project, strings.ToLower(strings.ReplaceAll(role, " ", "-")), role, subAdmin, time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPatch, `{"display":{"messages":false}}`}} {
			if rec := rig.do(t, "Bearer "+secret, c.method, c.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s token %s = %d, want 403: %s", role, c.method, rec.Code, rec.Body)
			}
		}
		if _, ok := rig.stored(t, "token:"+tok.Name); ok {
			t.Errorf("a %s token's PATCH stored a row", role)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		if rec := rig.do(t, "", method, `{}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s = %d, want 401: %s", method, rec.Code, rec.Body)
		}
	}
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM user_settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("user_settings has %d rows after only refused calls, want 0", n)
	}
}

// TestUserSettingsHandlersNeedASession: the handlers refuse a caller with
// no session themselves, with 403, so a route whose permission changed
// still never reads or writes anyone's settings.
func TestUserSettingsHandlersNeedASession(t *testing.T) {
	t.Parallel()
	api := NewUserSettingsAPI(nil, nil)
	ctx := context.Background()
	var se huma.StatusError
	if _, err := api.Get(ctx, &struct{}{}); !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden {
		t.Errorf("Get without a session = %v, want 403", err)
	}
	if _, err := api.Patch(ctx, &PatchUserSettingsInput{}); !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden {
		t.Errorf("Patch without a session = %v, want 403", err)
	}
}

// TestUserSettingsPatchRefusesBadBodies: a null, a wrong type or an unknown
// key is 422 and changes nothing.
func TestUserSettingsPatchRefusesBadBodies(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	want := rig.patch(t, setUserA, `{"display":{"thoughts":false}}`)
	for _, body := range []string{
		`{"display":null}`,
		`{"display":{"messages":null}}`,
		`{"display":{"thoughts":null}}`,
		`{"display":{"tool_uses":null}}`,
		`{"display":{"hooks":null}}`,
		`{"display":{"messages":"no"}}`,
		`{"display":{"messages":false,"bogus":true}}`,
		`{"theme":null}`,
		`{"theme":"sepia"}`,
		`{"theme":""}`,
		`{"theme":"Dark"}`,
		`{"theme":1}`,
		`{"palette":null}`,
		`{"launch_on_subscription":null}`,
		`{"launch_on_subscription":"yes"}`,
		`{"palette":"neon"}`,
		`{"palette":""}`,
		`{"palette":"Soft"}`,
		`{"palette":2}`,
		`{"colour":"dark"}`,
		`{"display":false}`,
	} {
		if rec := rig.do(t, setUserA, http.MethodPatch, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PATCH %s = %d, want 422: %s", body, rec.Code, rec.Body)
		}
	}
	if got := rig.get(t, setUserA); got.Display != want.Display || !got.UpdatedAt.Equal(*want.UpdatedAt) {
		t.Errorf("after refused PATCHes = %+v, want unchanged %+v", got, want)
	}
}

// TestUserSettingsTheme (IMM-2710): the theme is stored per user, on both
// paths of the upsert, kept when a PATCH leaves it out, and refused when it
// is not one of the three values. The CHECK on the column is the last line.
func TestUserSettingsTheme(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)

	// A user who never patched reads system.
	if got := rig.get(t, setUserA); got.Theme != "system" {
		t.Errorf("GET with no row: theme %q, want system", got.Theme)
	}

	// The insert path: the first PATCH stores the theme sent, and the
	// display defaults for the rest.
	got := rig.patch(t, setUserA, `{"theme":"dark"}`)
	if got.Theme != "dark" || got.Display != defaultDisplay {
		t.Errorf("first PATCH theme dark = %+v, want dark and the display defaults", got)
	}

	// The update path: each value is stored and read back, and a PATCH that
	// leaves the theme out keeps it, whichever other field it sets.
	for _, theme := range []string{"light", "system", "dark", "light"} {
		got = rig.patch(t, setUserA, `{"theme":"`+theme+`"}`)
		if got.Theme != theme {
			t.Errorf("PATCH theme %s answered %q", theme, got.Theme)
		}
		if read := rig.get(t, setUserA); read.Theme != theme {
			t.Errorf("GET after PATCH theme %s = %q", theme, read.Theme)
		}
	}
	for _, body := range []string{`{}`, `{"display":{"hooks":true}}`} {
		if got = rig.patch(t, setUserA, body); got.Theme != "light" {
			t.Errorf("PATCH %s changed the theme to %q, want light kept", body, got.Theme)
		}
	}
	// A theme PATCH keeps the display settings.
	if got = rig.patch(t, setUserA, `{"theme":"dark"}`); got.Display != allShown {
		t.Errorf("PATCH theme changed the display settings to %+v, want %+v", got.Display, allShown)
	}

	// It is the caller's own.
	if other := rig.get(t, setUserB); other.Theme != "system" {
		t.Errorf("user B's theme = %q after A's PATCH, want system", other.Theme)
	}

	// The database refuses a value the handler would not send.
	_, err := rig.pool.Exec(context.Background(), `UPDATE user_settings SET theme = 'sepia' WHERE user_id = $1`, setUserA)
	if err == nil {
		t.Error("the column accepted theme sepia; the CHECK must refuse it")
	}
}

// TestUserSettingsPalette (IMM-2802): the palette is stored per user on both
// paths of the upsert, defaults to zinc, is kept when a PATCH leaves it out,
// is independent of theme, and is refused when it is not one of the 21.
func TestUserSettingsPalette(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)

	if got := rig.get(t, setUserA); got.Palette != "zinc" {
		t.Errorf("GET with no row: palette %q, want zinc", got.Palette)
	}

	// The insert path stores the palette sent and leaves the mode at its default.
	got := rig.patch(t, setUserA, `{"palette":"terminal"}`)
	if got.Palette != "terminal" || got.Theme != "system" || got.Display != defaultDisplay {
		t.Errorf("first PATCH palette terminal = %+v, want terminal, system and the display defaults", got)
	}

	// The update path: every one of the 21 is stored and read back.
	for _, p := range Palettes {
		got = rig.patch(t, setUserA, `{"palette":"`+p+`"}`)
		if got.Palette != p {
			t.Errorf("PATCH palette %s answered %q", p, got.Palette)
		}
		if read := rig.get(t, setUserA); read.Palette != p {
			t.Errorf("GET after PATCH palette %s = %q", p, read.Palette)
		}
	}

	// A PATCH that leaves it out keeps it, and a palette PATCH keeps the mode.
	rig.patch(t, setUserA, `{"palette":"nordic","theme":"dark"}`)
	for _, body := range []string{`{}`, `{"display":{"hooks":true}}`, `{"theme":"light"}`} {
		if got = rig.patch(t, setUserA, body); got.Palette != "nordic" {
			t.Errorf("PATCH %s changed the palette to %q, want nordic kept", body, got.Palette)
		}
	}
	if got = rig.patch(t, setUserA, `{"palette":"rose"}`); got.Theme != "light" {
		t.Errorf("PATCH palette changed the theme to %q, want light kept", got.Theme)
	}

	// It is the caller's own.
	if other := rig.get(t, setUserB); other.Palette != "zinc" {
		t.Errorf("user B's palette = %q after A's PATCH, want zinc", other.Palette)
	}

	// An unknown id is refused by the request enum (422, in TestUserSettingsPatchRefusesBadBodies) and never reaches the column.
	before := rig.get(t, setUserA).Palette
	if rec := rig.do(t, setUserA, http.MethodPatch, `{"palette":"neon"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("PATCH palette neon = %d, want 422: %s", rec.Code, rec.Body)
	}
	if after := rig.get(t, setUserA).Palette; after != before {
		t.Errorf("a refused palette changed the stored one from %q to %q", before, after)
	}
}

// TestPaletteListsAgree (IMM-2802): the Go list, the OpenAPI enum and the UI's
// generated palette list name the same 21 ids in the same order, the default is
// one of them, and the migration adds the column with that default and no CHECK.
// No database needed.
func TestPaletteListsAgree(t *testing.T) {
	t.Parallel()
	if len(Palettes) != 21 {
		t.Fatalf("Palettes has %d ids, want the 21 of the theme gallery", len(Palettes))
	}
	found := false
	for _, p := range Palettes {
		found = found || p == DefaultPalette
	}
	if !found {
		t.Errorf("the default %q is not in Palettes", DefaultPalette)
	}

	mig, err := os.ReadFile("../db/migrations/000055_user_settings_palette.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The ids are validated by the API enum, not by the column: no CHECK. 000055 added the column with the original
	// default (Soft); 000106 (IMM-3064) moved the default to the current one, and the upsert's COALESCE agrees.
	stmt := string(mig)[strings.Index(string(mig), "ALTER TABLE"):strings.Index(string(mig), "-- +goose Down")]
	if !strings.Contains(stmt, "ADD COLUMN palette text NOT NULL DEFAULT 'soft'") || strings.Contains(strings.ToUpper(stmt), "CHECK") {
		t.Errorf("migration 000055 must add palette text NOT NULL DEFAULT 'soft' with no CHECK, got %q", stmt)
	}
	mig2, err := os.ReadFile("../db/migrations/000106_default_palette_zinc.sql")
	if err != nil {
		t.Fatal(err)
	}
	up2 := string(mig2)[:strings.Index(string(mig2), "-- +goose Down")]
	if !strings.Contains(up2, "ALTER COLUMN palette SET DEFAULT '"+DefaultPalette+"'") || !strings.Contains(up2, "SET palette = '"+DefaultPalette+"' WHERE palette = 'soft'") {
		t.Errorf("migration 000106 must set the column default to %q and move 'soft' rows, got %q", DefaultPalette, up2)
	}
	gensql, err := os.ReadFile("../db/sqlc/user_settings.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gensql), "COALESCE($9::text, '"+DefaultPalette+"')") {
		t.Errorf("the generated upsert's palette default is not %q", DefaultPalette)
	}

	gen, err := os.ReadFile("../ui/src/lib/palettes.generated.ts")
	if err != nil {
		t.Fatal(err)
	}
	var ui []string
	for _, m := range regexp.MustCompile(`"id": "([a-z-]+)"`).FindAllSubmatch(gen, -1) {
		ui = append(ui, string(m[1]))
	}
	if !slices.Equal(ui, Palettes) {
		t.Errorf("ui/src/lib/palettes.generated.ts ids = %v, want %v", ui, Palettes)
	}

	// The gallery is the source of palettes.css: every declaration of every .tN block but Baseline's (which is
	// app.css as it stands) is in the generated file, so editing the gallery or gen.js without regenerating fails
	// here. (ui/src/lib/palette.test.ts runs the generator itself, where the gallery is on disk.)
	gallery, err := os.ReadFile("../docs/design/theme-mockups/index.html")
	if err != nil {
		t.Fatal(err)
	}
	palettesCSS, err := os.ReadFile("../ui/src/lib/palettes.css")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile(`(?m)^\.t(\d+) \{\n((?:  .*\n)+)\}`).FindAllStringSubmatch(string(gallery), -1)
	if len(blocks) != 21 {
		t.Fatalf("the gallery has %d .tN blocks, want 21", len(blocks))
	}
	for _, b := range blocks {
		if b[1] == "1" {
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(b[2], "\n"), "\n") {
			want := "\t" + strings.TrimSpace(strings.Replace(line, "--shadow-card: none;", "--shadow-card: 0 0 0 transparent;", 1))
			if !strings.Contains(string(palettesCSS), want+"\n") {
				t.Errorf("gallery .t%s declares %q, which ui/src/lib/palettes.css lacks: run `node scripts/gen-palettes.mjs` in ui/", b[1], strings.TrimSpace(line))
			}
		}
	}

	typ := reflect.TypeOf(UserSettings{})
	f, _ := typ.FieldByName("Palette")
	if enum := f.Tag.Get("enum"); enum != strings.Join(Palettes, ",") {
		t.Errorf("UserSettings.Palette enum tag = %q, want the Palettes list", enum)
	}
}

// TestUserSettingsTimestampsRoundTrip (IMM-2927): a PATCH that turns the Timestamps switch on is stored, read back by
// GET, and kept by a later PATCH that leaves it out. The field table above only ever sends false, which is the
// default, so a dropped write would pass there.
func TestUserSettingsTimestampsRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	const user = "310000000000000000004"
	on := DisplaySettings{Messages: true, Thoughts: true, ToolUses: true, Hooks: false, Timestamps: true}
	if got := rig.patch(t, user, `{"display":{"timestamps":true}}`); got.Display != on {
		t.Fatalf("PATCH timestamps true = %+v, want %+v", got.Display, on)
	}
	if got := rig.get(t, user); got.Display != on {
		t.Errorf("GET after PATCH timestamps true = %+v, want %+v", got.Display, on)
	}
	if got := rig.patch(t, user, `{"display":{"hooks":true}}`); got.Display.Timestamps != true {
		t.Errorf("a PATCH that left timestamps out cleared it: %+v", got.Display)
	}
	if got := rig.patch(t, user, `{"display":{"timestamps":false}}`); got.Display.Timestamps {
		t.Errorf("PATCH timestamps false = %+v, want it off", got.Display)
	}
}

// TestUserSettingsLaunchOnSubscriptionRoundTrip (IMM-2959): the personal default
// is off for a user who never chose, a PATCH that turns it on is stored, read
// back, and kept by a later PATCH that leaves it out (both paths of the upsert),
// and it is the caller's own: another user still reads it off.
func TestUserSettingsLaunchOnSubscriptionRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newSettingsRig(t)
	user := freshUser(5)
	if rig.get(t, user).LaunchOnSubscription {
		t.Fatal("a user who never chose has it on")
	}
	if got := rig.patch(t, user, `{"launch_on_subscription":true}`); !got.LaunchOnSubscription || got.Display != defaultDisplay {
		t.Fatalf("PATCH true on no row = %+v, want it on and the display defaults", got)
	}
	if !rig.get(t, user).LaunchOnSubscription {
		t.Error("GET after PATCH true reads it off")
	}
	if got := rig.patch(t, user, `{"theme":"dark"}`); !got.LaunchOnSubscription {
		t.Errorf("a PATCH that left it out cleared it: %+v", got)
	}
	if row, ok := rig.stored(t, user); !ok || !row.LaunchOnSubscription {
		t.Errorf("stored row = %+v (present %v), want it on", row, ok)
	}
	if rig.get(t, setUserB).LaunchOnSubscription {
		t.Error("another user reads the caller's setting")
	}
	if got := rig.patch(t, user, `{"launch_on_subscription":false}`); got.LaunchOnSubscription {
		t.Errorf("PATCH false = %+v, want it off", got)
	}
	// The insert path of a user whose first PATCH sends something else.
	if got := rig.patch(t, setUserB, `{"palette":"rose"}`); got.LaunchOnSubscription {
		t.Errorf("first PATCH of another field turned it on: %+v", got)
	}
}
