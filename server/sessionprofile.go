package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Launch profiles (IMM-2883, IMM-2892, part of epic IMM-2889). A dispatch may
// name a profile (DispatchRequested.profile). The SERVER resolves the name
// through the project's effective profiles (docs/profiles.md: the nearest
// tier wins a name, a switched-off one does not count) to a provider, model,
// tool list and system prompt, and the child is launched with those. The
// calling session does not choose them. The harness applies what it is given
// (harnesses/claude/src/profile.ts).
//
// A profile only narrows a launch: a profiled child is offered no MCP server,
// no skill and no dispatch_agent, whatever the profile lists. That is also the
// answer to "may a profile let its child start sub-agents": it may not. The
// profile API refuses to list the SDK sub-agent tools (validateAlwaysAllow),
// and dispatchOne refuses a request from a profiled session, so the tree
// stops at the profile's child, which is what a coder or reviewer needs.
//
// What the child was launched with is stored with it (session_profiles, as
// resolved at dispatch: name, tier, tools, prompt; the provider and model are
// on its sessions row), and a resume reapplies exactly that. It does not
// re-resolve the name, so an edit, a switch-off or a deletion of the profile
// after the dispatch does not change a child already running or interrupted.

// ProfileEnv is the harness env var naming the launch profile.
const ProfileEnv = "HUDDLE_PROFILE"

// ProfileToolsEnv is the harness env var holding the profile's tool names,
// comma separated. Unset is the launch default; set and empty is no tools.
const ProfileToolsEnv = "HUDDLE_PROFILE_TOOLS"

// ProfilePromptEnv is the harness env var holding the profile's system
// prompt, which replaces the SDK's default prompt. Unset is the default.
const ProfilePromptEnv = "HUDDLE_PROFILE_PROMPT"

// launchProfile is a profile as a child was launched with it.
type launchProfile struct {
	Name string
	// Tier is the tier the name resolved at: "project", "organization" or
	// "install". Empty for a row stored before IMM-2892.
	Tier string
	// AllowedTools nil is the launch default; non-nil and empty is no tools.
	AllowedTools []string
	// SystemPrompt empty is the default prompt.
	SystemPrompt string
}

// set is whether the launch runs under a profile at all.
func (p launchProfile) set() bool { return p.Name != "" }

// resolveProfile finds name among project's effective profiles. It refuses an
// unknown or switched-off name with the names that are available, for the
// model.
func (a *SessionAPI) resolveProfile(ctx context.Context, project pgtype.UUID, name string) (sqlc.ListEffectiveProfilesRow, error) {
	rows, err := a.q.ListEffectiveProfiles(ctx, project)
	if err != nil {
		return sqlc.ListEffectiveProfilesRow{}, fmt.Errorf("read the project's profiles: %w", err)
	}
	var avail []string
	var found *sqlc.ListEffectiveProfilesRow
	for i, r := range rows {
		if !r.SwitchedOff {
			avail = append(avail, r.Name)
		}
		if r.Name == name {
			found = &rows[i]
		}
	}
	list := "none"
	if len(avail) > 0 {
		sort.Strings(avail)
		list = strings.Join(avail, ", ")
	}
	switch {
	case found == nil:
		return sqlc.ListEffectiveProfilesRow{}, fmt.Errorf("dispatch refused: unknown profile %q; the available profiles are %s", name, list)
	case found.SwitchedOff:
		return sqlc.ListEffectiveProfilesRow{}, fmt.Errorf("dispatch refused: profile %q is switched off for this project; the available profiles are %s", name, list)
	}
	return *found, nil
}

// profileLaunch is what a resolved profile launches a child with.
func profileLaunch(r sqlc.ListEffectiveProfilesRow) launchProfile {
	return launchProfile{Name: r.Name, Tier: r.Tier, AllowedTools: r.AllowedTools, SystemPrompt: r.SystemPrompt}
}

// storedProfile is the launch profile recorded for session id at its
// dispatch (CreateChildSession): the zero profile for a session with none.
// An error reading it is an error: a relaunch must never be wider than the
// first launch.
func (a *SessionAPI) storedProfile(ctx context.Context, id pgtype.UUID) (launchProfile, error) {
	row, err := a.q.GetSessionProfile(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return launchProfile{}, nil
	}
	if err != nil {
		return launchProfile{}, huma.Error503ServiceUnavailable("could not read the conversation's launch profile, so it cannot be resumed: " + err.Error())
	}
	return launchProfile{Name: row.Profile, Tier: row.Tier, AllowedTools: row.AllowedTools, SystemPrompt: row.SystemPrompt}, nil
}
