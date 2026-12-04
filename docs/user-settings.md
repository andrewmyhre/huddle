# User settings

IMM-2014, part of Phase 4d (IMM-1992). A signed-in user's settings are stored on the server, so they follow the user across devices. The UI reads them from the API and never keeps them in browser storage.

## API

| Route | Permission | Does |
|---|---|---|
| `GET /api/v1/me/settings` | Authenticated | The caller's settings. A user who never patched gets the defaults and `updated_at: null`; the read writes nothing. |
| `PATCH /api/v1/me/settings` | Authenticated | Stores the fields sent, keeps every field left out, and answers the whole settings as stored. |

The answer of both:

```json
{
  "display": { "messages": true, "thoughts": true, "tool_uses": true, "hooks": false, "timestamps": false },
  "theme": "system",
  "palette": "zinc",
  "updated_at": "2026-11-13T00:00:00Z"
}
```

### Owner only

The row is always the caller's own OIDC subject, taken from the session. No path or body value names a user, so nobody can read or change another user's settings.

A project token cannot read or patch settings: they belong to a person, and a token is not one. Both routes are `Authenticated`, which the guard's `checkToken` refuses to every token with 403 (an Authenticated route is checked in the global domain, never a token's project). The handlers also refuse a caller without a session with 403, in case a route's permission is ever changed. A caller with no credentials gets 401.

### PATCH semantics

- A field left out is kept. On a user's first PATCH there is nothing stored yet, so a field left out keeps its default.
- `display` left out keeps every display setting; `{}` and `{"display":{}}` change nothing.
- `null` is refused with 422, for `display`, `theme` and every field in `display`. It is not a way to reset a field to its default.
- An unknown key, at the top level or in `display`, is 422, and so is a wrong type.
- Every accepted PATCH writes the row and sets `updated_at`, an empty one included.

Refused PATCHes change nothing.

## Settings

| Key | Default | Meaning |
|---|---|---|
| `display.messages` | true | Show the agent's messages (the switch is labelled "Agent messages"). The user's own sent messages always show. |
| `display.thoughts` | true | Show the agent's thinking (`Thought` events). |
| `display.tool_uses` | true | Show tool calls and their results (IMM-2864). Off, the stream shows one client-built line for each run of calls instead, "Running N tools" with a progress wheel while any call is still running and "Ran N tools" once all have finished (IMM-2948). |
| `display.hooks` | false | Show the lifecycle (the switch is labelled "Lifecycle"; off by default, IMM-2702): raw SDK hooks and the agent, turn, state, compaction, workspace, usage and context usage events. |
| `display.timestamps` | false | Show the time on each row of the session stream (the switch is labelled "Timestamps"; off by default, IMM-2927). It is not an event kind: it changes only how rows are drawn, so it hides no event. |

| `palette` | `zinc` | The palette (IMM-2802): one of the 21 ids `baseline`, `paper`, `slate-pro`, `terminal`, `high-contrast`, `pastel-mint`, `earth`, `ink-mono`, `nordic`, `solar`, `sunset`, `ocean`, `lavender`, `newsprint`, `vampire`, `forest`, `brutalist`, `soft`, `rose`, `amber`, `zinc` (`server.Palettes`, the request and response enum, and `ui/src/lib/palettes.generated.ts`; `TestPaletteListsAgree` pins them). Independent of `theme`. Any other value is 422. The column (`text NOT NULL DEFAULT 'soft'` from migration `000055`, `'zinc'` since `000106`, IMM-3064, which also moved every stored `soft` to `zinc`) has no CHECK on purpose: the API enum is the one validation, so adding or retiring a palette is not a migration; a UI that reads a stored id it does not know shows Zinc. Top level, like `theme`. `docs/theme.md`. |
| `theme` | `system` | The colour theme (IMM-2710): `system` follows the device's light or dark setting, `light` and `dark` force one. Any other value is 422 (the request schema's enum), and the column's CHECK is behind it. Top level, not under `display`: it is not a session log filter. The UI applies it live (`docs/theme.md`). |

| `launch_on_subscription` | false | Launch my sessions on my subscription by default (IMM-2959, migration `000085`). Top level, like `theme`; PATCH it as `{"launch_on_subscription": true}` (null is 422). Off by default for everyone, so no session lands on a person's plan unless they asked. With it on and a default subscription that is signed in and allowed in the project, a new session defaults to that subscription ahead of the project, organization and install defaults, and `default_source` on `GET .../providers` is `subscription`. Otherwise the ordinary defaults decide. The switch is under Account, Subscriptions. `docs/subscriptions.md`. |

The display settings are the per-type filters of the session log (IMM-2013, below).

## Storage

Table `user_settings` (created in migration `000001_baseline.sql`): one row per user, keyed by `user_id`, the OIDC subject. Each setting is its own typed `boolean NOT NULL` column (`DEFAULT true`, except `show_hooks`, which is `DEFAULT false` since migration `000034_user_settings_hooks_default.sql`, IMM-2702, and `show_timestamps`, which is `DEFAULT false` from migration `000075_user_settings_timestamps.sql`, IMM-2927; `launch_on_subscription`, `DEFAULT false` from migration `000085_user_settings_subscription_default.sql`, IMM-2959; and `theme`, a `text` column `DEFAULT 'system'` with a CHECK of the three values, migration `000036_user_settings_theme.sql`, IMM-2710) rather than a JSON blob, so the database itself refuses an unknown key or a wrong type, and a new setting is a migration that says what it is. There is no users table, so no foreign key.

`PatchUserSettings` (`db/query/user_settings.sql`) is one upsert: a NULL argument means "not sent" and `COALESCE` keeps the stored value, or the default when inserting. A default lives in three places that must agree: the column defaults, the `COALESCE` defaults of the insert, and `server.DefaultUserSettings` for a user with no row. `TestUserSettingsDefaults` pins all three.

## Adding a setting

1. A migration adding the column, with its default.
2. The column in both queries, with a `COALESCE` default in the insert and a keep in the update.
3. The field in `DisplaySettings` (or a new group), its `Omittable` field in the patch type, the loop in `UserSettingsAPI.Patch`, `userSettingsOut` and `DefaultUserSettings`.
4. A row in `displayFields` in `server/usersettings_test.go`, which then covers it on both paths of the upsert.
5. `pnpm run generate` in `ui`.

## Filtering the session log (IMM-2013)

Every event a harness sends is stored and served as it is; the events API takes no filter. Each user's own view hides what their settings hide, so two people reading the same session see it through their own settings, and hiding a type never changes what anyone else sees.

Which switch each stored event kind answers to (`KIND_FLAG` in `ui/src/lib/displayFilter.ts`):

| Switch | Kinds |
|---|---|
| `messages` ("Agent messages") | `message`, the agent's answer |
| `thoughts` | `thought` |
| `tool_uses` | `tool_started`, `tool_finished` (`progress`, the harness's running summary and last tool, sub-agents' included, is under `hooks`: its "progress Read" lines repeat the tool rows, IMM-2864) |
| `hooks` | `hook`, `progress`, `hello`, `agent_started`, `state_changed`, `turn_started`, `turn_completed`, `compaction`, `workspace_changed`, `usage`, `context_usage`, `prompt_consumed`, `agent_model_changed`, `background_tasks_changed`, `snapshot` |
| `tool_uses` as well, unless the prompt is still held (IMM-2592) | `permission_requested`, `permission_resolved`: a request the live view still holds always shows; every other permission event (a settled one, a stale one, a resolution) goes with its tool call when Tool uses is off |
| always shown | the user's own sent messages; `question_asked`, `question_answered`, `provider_error`, `agent_finished`, `task_updated` (`ALWAYS_SHOWN`); and any kind not named above |

Why the always-shown rows:

- **A waiting permission prompt is never hidden.** An unanswered prompt nobody can see holds the agent until it times out. The filter checks for permission events before any switch, by kind (anything starting `permission`) and by the event body (`permission_requested` or `permission_resolved`), so a prompt stays visible even if its stored kind changes. With **Tool uses** on every permission event shows. With it off (IMM-2592) a tool call is hidden whole: the folded row and all its parts, including settled and stale (IMM-2588) permission events, except a request the live view still holds (`heldPermissions`), which shows whatever the switches say. Questions are not affected.
- **Agent questions are never hidden either** (IMM-2015): a question nobody can see holds the agent, and its answer is the permanent record. The filter checks by kind (anything starting `question`) and by body (`question_asked` or `question_answered`), before any switch.
- **The user's own messages stay.** Each one carries its turn's state (queued, unsent, interrupted, in flight, failed, done), so hiding them would leave a stream with no turn boundaries. The `messages` switch hides only the agent's answers.
- **Errors and endings stay.** `provider_error` and `agent_finished` say why an agent stalled or stopped; hiding them would hide the reason for what the user sees next.
- **Tasks stay.** `task_updated` is the agent's own to-do list, which is about the work rather than the machinery.
- **One row per tool call (IMM-2571)** is always on (IMM-2592), with no switch and no stored preference: `foldToolCalls` (`ui/src/lib/foldToolCalls.ts`) turns a call's permission request, decision, start and result into one row (IMM-2681 widened it from settled calls to every call with a tool start). The row reads "Ran `<command>`" for Bash and a short summary of the same shape for other tools (`ui/src/lib/toolSummary.ts`: Read, Edited and Wrote the path, Grep and Glob the pattern, WebFetch the url, an MCP tool `mcp__server__tool` as "server: tool", any other tool its name and first string argument). The collapsed row shows its state: running, error, denied, or waiting for you. The arrow expands the output or the error (20 lines, then "Show more") and a "Show input" toggle for the whole input. A prompt waiting on a person keeps its whole card and buttons below the row until answered, then collapses into a note ("allowed by you", "denied"). An Auto-mode or rule decision shows no card and no note, only an "auto" tag when expanded. A prompt with no tool start in the list (Tool uses off) stays a card of its own. The old "One row per tool call" box and its `localStorage` key `huddle.foldToolCalls` are gone; the filters dialog removes a leftover key when it loads. Folding runs after the switches, on what they leave.
- **A new kind shows until it is mapped**, so adding an event never makes it silently invisible. Two tests keep the mapping honest: `TestLabEventKindIsTheProtoFieldName` (server) checks that every `AgentEvent` kind is stored under its proto field name, and `displayFilter.test.ts` (UI) reads the kinds from the `.proto` file and checks that each one is in `KIND_FLAG` or `ALWAYS_SHOWN`. Today `permission_requested` and `permission_resolved` are still stored as `unknown`; IMM-2011 names them, and both are shown either way.

The lifecycle events share `hooks` rather than a switch of their own: they are the agent machinery the plan calls "lifecycle hooks", a raw `Hook` is one of them, and a fifth switch would need a migration for no reader who wants one without the other.

`Thought` is new with IMM-2013: the Claude harness maps the SDK's `thinking` blocks to it (see `docs/harness-contract.md`). Before it, thinking was dropped.

## UI

`ui/src/lib/api/index.ts` has typed wrappers, `getMySettings` and `patchMySettings`. The session view shows the switches (`ui/src/lib/components/StreamFilters.svelte`) in a dialog the filter glyph in the status row under the message box opens (IMM-2490, `StreamFilterDialog.svelte`); they stay mounted while it is closed, so it reads the settings when a session opens, applies a change at once with no reload, and saves it with a PATCH of that one field. A failed save puts the switch back and says so. Until the settings arrive, or if they cannot be read, the defaults show: every type except Lifecycle, which is off (IMM-2702; `DEFAULT_DISPLAY` in `ui/src/lib/displayFilter.ts`). A user who saved a Lifecycle choice keeps it. Migration 000034 changed only the column default, so no stored row moved.
