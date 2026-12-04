package server

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// User settings (IMM-2014): the signed-in user's own settings, stored on
// the server so they follow the user across devices. Both routes are under
// /api/v1/me and declared Authenticated, so the guard already refuses a
// project token there (a token is never a signed-in user, checkToken). The
// handlers also refuse any caller without a session, so that holds even if
// a route's permission changed. Nobody can read or change another user's
// settings: the row is always the caller's own subject, never a path or
// body value.
//
// The first settings are the session log's display filters, one
// boolean per content type (IMM-2013 filters by them). Each is a typed
// column in user_settings (migration 000013), so an unknown key is refused
// by the request schema and could not be stored anyway.

// DisplaySettings says which content types the user's session log
// shows. true shows the type. Messages, thoughts and tool uses default to
// true; Lifecycle (hooks) defaults to false (IMM-2702). The UI applies
// them (ui/src/lib/displayFilter.ts); which event kind answers to which
// field is in docs/user-settings.md.
type DisplaySettings struct {
	Messages bool `json:"messages" doc:"The agent's messages. The user's own sent messages always show: they carry the turn state."`
	Thoughts bool `json:"thoughts" doc:"The agent's thinking."`
	ToolUses bool `json:"tool_uses" doc:"Tool calls, their results and sub-agent progress."`
	Hooks    bool `json:"hooks" doc:"Lifecycle: raw SDK hooks and the agent, turn, state, compaction, workspace and usage events."`
	// Timestamps shows the time on each stream row (IMM-2927). Off by default, for every user.
	Timestamps bool `json:"timestamps" doc:"The time on each row of the session stream. Off by default."`
}

// Theme values (IMM-2710). ThemeSystem follows the device's own light or
// dark setting; the other two force one. The same three are the CHECK on
// user_settings.theme (migration 000036) and the enum in the OpenAPI schema.
const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"
)

// Palettes are the ids a user may choose (IMM-2802), the same as the enum in the
// OpenAPI schema and the ids in ui/src/lib/palettes.generated.ts (TestPaletteListsAgree
// pins them). The column (migration 000055) has no CHECK: this list and the
// request enum are the one place the ids are validated.
// DefaultPalette is what a user who never chose sees.
var Palettes = []string{"baseline", "paper", "slate-pro", "terminal", "high-contrast", "pastel-mint", "earth", "ink-mono", "nordic", "solar", "sunset", "ocean", "lavender", "newsprint", "vampire", "forest", "brutalist", "soft", "rose", "amber", "zinc"}

const DefaultPalette = "zinc"

// UserSettings is the signed-in user's settings as the API shows them.
type UserSettings struct {
	Display              DisplaySettings `json:"display"`
	Theme                string          `json:"theme" enum:"system,light,dark" doc:"The colour theme: system follows the device's light or dark setting, light and dark force one. The UI applies it (ui/src/lib/theme.svelte.ts)."`
	Palette              string          `json:"palette" enum:"baseline,paper,slate-pro,terminal,high-contrast,pastel-mint,earth,ink-mono,nordic,solar,sunset,ocean,lavender,newsprint,vampire,forest,brutalist,soft,rose,amber,zinc" doc:"The palette: colours, type, radius and shadow, one of the 21 in the theme gallery. Independent of theme, which picks the light or dark half. baseline is the app's palette from before the picker. The UI applies it (ui/src/lib/palette.svelte.ts)."`
	LaunchOnSubscription bool            `json:"launch_on_subscription" doc:"Launch my sessions on my Claude subscription by default (IMM-2959). Off by default. When on, and you have a default subscription (Account, Subscriptions) that is signed in and allowed in the project, a new session defaults to it ahead of the project, organization and install defaults, and GET .../providers reports default_source subscription. Otherwise the ordinary defaults decide."`
	UpdatedAt            *time.Time      `json:"updated_at" doc:"When the settings were last patched. Null if never: every setting is then its default."`
}

// DefaultUserSettings are the settings of a user who has never patched
// them. They match the column defaults (migration 000001, 000034 for
// hooks, 000036 for theme, 000055 for palette and 000075 for timestamps) and the COALESCE defaults in PatchUserSettings;
// TestUserSettingsDefaults pins all three together.
func DefaultUserSettings() UserSettings {
	return UserSettings{Display: DisplaySettings{Messages: true, Thoughts: true, ToolUses: true, Hooks: false, Timestamps: false}, Theme: ThemeSystem, Palette: DefaultPalette, LaunchOnSubscription: false}
}

// UserSettingsOutput is the response of GET and PATCH /api/v1/me/settings.
type UserSettingsOutput struct {
	Body UserSettings
}

// DisplaySettingsPatch is the display part of a PATCH: each field left out
// is kept, and none may be null.
type DisplaySettingsPatch struct {
	Messages   Omittable[bool] `json:"messages,omitempty" required:"false" doc:"Omit to keep. Not null."`
	Thoughts   Omittable[bool] `json:"thoughts,omitempty" required:"false" doc:"Omit to keep. Not null."`
	ToolUses   Omittable[bool] `json:"tool_uses,omitempty" required:"false" doc:"Omit to keep. Not null."`
	Hooks      Omittable[bool] `json:"hooks,omitempty" required:"false" doc:"Omit to keep. Not null."`
	Timestamps Omittable[bool] `json:"timestamps,omitempty" required:"false" doc:"Omit to keep. Not null."`
}

// PatchUserSettingsInput is the request of PATCH /api/v1/me/settings.
type PatchUserSettingsInput struct {
	Body struct {
		Display              Omittable[DisplaySettingsPatch] `json:"display,omitempty" required:"false" doc:"Omit to keep every display setting. Not null."`
		Theme                Omittable[string]               `json:"theme,omitempty" required:"false" enum:"system,light,dark" doc:"Omit to keep. Not null."`
		LaunchOnSubscription Omittable[bool]                 `json:"launch_on_subscription,omitempty" required:"false" doc:"Omit to keep. Not null."`
		Palette              Omittable[string]               `json:"palette,omitempty" required:"false" enum:"baseline,paper,slate-pro,terminal,high-contrast,pastel-mint,earth,ink-mono,nordic,solar,sunset,ocean,lavender,newsprint,vampire,forest,brutalist,soft,rose,amber,zinc" doc:"Omit to keep. Not null."`
	}
}

// UserSettingsAPI serves the user settings routes over Postgres.
type UserSettingsAPI struct {
	pool *pgxpool.Pool
	log  *zap.Logger
}

// NewUserSettingsAPI returns the user settings handlers. pool is used only
// when a handler runs, so the OpenAPI command passes nil.
func NewUserSettingsAPI(pool *pgxpool.Pool, log *zap.Logger) *UserSettingsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &UserSettingsAPI{pool: pool, log: log}
}

// settingsOwner is the caller's subject, or 403 for a caller that is not a
// signed-in user. The guard answers 401 for no credentials and 403 for a
// project token before a handler runs; this is the second line of defence.
func settingsOwner(ctx context.Context) (string, error) {
	s, ok := SessionFromContext(ctx)
	if !ok || s.UserID == "" {
		return "", huma.Error403Forbidden("only a signed-in user has settings")
	}
	return s.UserID, nil
}

// Get is GET /api/v1/me/settings. A user who never patched gets the
// defaults with a null updated_at; nothing is written.
func (a *UserSettingsAPI) Get(ctx context.Context, _ *struct{}) (*UserSettingsOutput, error) {
	user, err := settingsOwner(ctx)
	if err != nil {
		return nil, err
	}
	row, err := sqlc.New(a.pool).GetUserSettings(ctx, user)
	if errors.Is(err, pgx.ErrNoRows) {
		return &UserSettingsOutput{Body: DefaultUserSettings()}, nil
	}
	if err != nil {
		return nil, a.internal(ctx, "read user settings", err)
	}
	return &UserSettingsOutput{Body: userSettingsOut(row)}, nil
}

// Patch is PATCH /api/v1/me/settings: it stores the fields sent and keeps
// every field left out (a user's first PATCH keeps the defaults for those),
// and answers the whole settings as stored. A null field is 422. Every
// PATCH, an empty one included, writes the row and sets updated_at.
func (a *UserSettingsAPI) Patch(ctx context.Context, in *PatchUserSettingsInput) (*UserSettingsOutput, error) {
	user, err := settingsOwner(ctx)
	if err != nil {
		return nil, err
	}
	params := sqlc.PatchUserSettingsParams{UserID: user}
	if in.Body.Display.Null {
		return nil, huma.Error422UnprocessableEntity("display may be left out but not null")
	}
	if in.Body.Theme.Null {
		return nil, huma.Error422UnprocessableEntity("theme may be left out but not null")
	}
	if in.Body.Theme.Sent {
		// The request schema's enum has refused any other value by now (422), and the
		// column's CHECK is behind it.
		params.Theme = pgtype.Text{String: in.Body.Theme.Value, Valid: true}
	}
	if in.Body.Palette.Null {
		return nil, huma.Error422UnprocessableEntity("palette may be left out but not null")
	}
	if in.Body.Palette.Sent {
		params.Palette = pgtype.Text{String: in.Body.Palette.Value, Valid: true}
	}
	if in.Body.LaunchOnSubscription.Null {
		return nil, huma.Error422UnprocessableEntity("launch_on_subscription may be left out but not null")
	}
	if in.Body.LaunchOnSubscription.Sent {
		params.LaunchOnSubscription = pgtype.Bool{Bool: in.Body.LaunchOnSubscription.Value, Valid: true}
	}
	if in.Body.Display.Sent {
		d := in.Body.Display.Value
		for _, f := range []struct {
			name string
			in   Omittable[bool]
			out  *pgtype.Bool
		}{
			{"display.messages", d.Messages, &params.ShowMessages},
			{"display.thoughts", d.Thoughts, &params.ShowThoughts},
			{"display.tool_uses", d.ToolUses, &params.ShowToolUses},
			{"display.hooks", d.Hooks, &params.ShowHooks},
			{"display.timestamps", d.Timestamps, &params.ShowTimestamps},
		} {
			if f.in.Null {
				return nil, huma.Error422UnprocessableEntity(f.name + " may be left out but not null")
			}
			if f.in.Sent {
				*f.out = pgtype.Bool{Bool: f.in.Value, Valid: true}
			}
		}
	}
	row, err := sqlc.New(a.pool).PatchUserSettings(ctx, params)
	if err != nil {
		return nil, a.internal(ctx, "patch user settings", err)
	}
	return &UserSettingsOutput{Body: userSettingsOut(row)}, nil
}

func userSettingsOut(r sqlc.UserSetting) UserSettings {
	return UserSettings{
		Display: DisplaySettings{
			Messages:   r.ShowMessages,
			Thoughts:   r.ShowThoughts,
			ToolUses:   r.ShowToolUses,
			Hooks:      r.ShowHooks,
			Timestamps: r.ShowTimestamps,
		},
		Theme:                r.Theme,
		Palette:              r.Palette,
		LaunchOnSubscription: r.LaunchOnSubscription,
		UpdatedAt:            timePtr(r.UpdatedAt),
	}
}

// internal logs err and returns a generic 500.
func (a *UserSettingsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the settings store failed; try again")
}
