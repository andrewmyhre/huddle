# The app shell (IMM-2938, step A of IMM-2937)

The shell replaced the old sidebar (`AppMenu`, `menuPin`, `menuWidth`). It is two panes: a **left pane** (navigation, later the sessions list and the section menus, always the footer) and a **main pane** (the page), with a draggable divider between them. Steps B to F of IMM-2937 plug into it without editing it.

## Files

| file | job |
|---|---|
| `ui/src/lib/components/AppShell.svelte` | the layout: panes, divider, phone single-pane, the rail; mounted by `routes/+layout.svelte` |
| `ui/src/lib/shell.svelte.ts` | the layout state, `shell`: width, rail, phone pane, persistence |
| `ui/src/lib/leftPane.svelte.ts`, `components/LeftPane.svelte` | the left pane content registry |
| `ui/src/lib/goTo.ts` | the go-to registry (`openGoTo`, `registerGoTo`) |
| `components/ShellNav.svelte` | the default left content: organization switcher and a list of today's pages |
| `components/ShellFooter.svelte` | avatar popout, gear, magnifier |
| `components/AvatarPopout.svelte` | the avatar and its popout: name, email, theme, Account, Log out (IMM-2940) |
| `components/ShellRail.svelte` | the collapsed rail |
| `components/ShellServices.svelte` | non-visual services the old menu carried: `/me`, organizations, invitation toast, organization notice, the Go to palette and its Ctrl/Cmd-K key |

## Widths

| | |
|---|---|
| default | 420px |
| maximum | 560px, and never more than 60% of the window |
| snap | dragged below 240px, the pane becomes a rail of 52px (Sessions, Settings and Account glyphs and an expand chevron) |
| out of the rail | drag the divider out, the chevron, or the right arrow key; the pane returns at the width it had |

The width and the rail state are kept per browser in `localStorage` under `huddle.shell` (`{width, collapsed}`). The old keys `huddle.menu.width` and `huddle.menu.pinned` are deleted on load; the old width was the open width of a hover rail, so it is not migrated. The divider is a `separator` (`aria-valuenow` is the width on screen): arrows move it by 16px (48px with Shift), Home collapses, End goes to the maximum.

## Phone

At 760px and under (`narrow.svelte.ts`, the app's existing phone width: pages and the Sessions page already switch there, and a 420px pane leaves a main pane of 340px or less below it) one pane shows at a time. `shell.showPane('left' | 'main')` chooses. Both panes stay mounted, the other is `hidden`, so a page keeps its state while the list is open. The main pane has a bar with an `Open menu` button (to the left pane); the left pane has a `Close menu` button at its top right and Escape returns to the page. The first pane is the left one at the bare `/`, and the main one at any other address. Following a link in the left pane shows the main pane, and so does a change of the **path** or of the **`session` query parameter**; any other query change (a filter kept in the URL by the list in the left pane, step F) leaves the pane alone. `showPane` has precedence: the shell's own flip waits a microtask and yields if anything called `showPane` meanwhile, so a page that redirects and then calls `showPane('left')` keeps the left pane.

### The phone bar and the side-menu control (IMM-3065)

Both controls draw the same side-menu glyph (`SideMenuIcon.svelte`: a window with a panel divider, `currentColor`), not a hamburger. The opener is `aria-expanded` with the pane; the closer is the first thing in the left pane, at its right edge, always `aria-expanded="true"`. Opening moves focus to the closer, closing (the closer or Escape) returns it to the opener; the shell's own pane flips (first paint, a followed link, `showPane` from a page) move no focus.

A page's title shares the bar's row with the button: a page renders `<BarTitle>...</BarTitle>` (`lib/barTitle.svelte.ts`, like `<LeftPane>`: drawn inside the shell, so it reaches the page by closure, and the newest wins) and the shell draws it beside the button in `.phone-title`, which takes the rest of the row (`min-width: 0`, so a long name is cut). The open session registers one on a phone; its page bar below holds the tabs alone. So do a project page (`routes/projects/[slug]/+page.svelte`, the project name) and the organization layout (`routes/orgs/[org]/(tabs)/+layout.svelte`, once for every tab page below it, the organization name), IMM-3066: on a phone `<BarTitle>` registers the name and the in-page `h1` gets `visually-hidden` (gone from sight, kept for screen readers); wider, nothing registers and the `h1` shows as before. The account, settings and admin pages keep the bar with the button alone: their `h1`s differ page by page (several Account pages say "Account", Appearance says "Appearance") so there is no one obvious title for a layout to register; the list pages (Projects, Organizations, Providers) were not asked for. Tests read the bar through `lib/testing/PaneOutlet.svelte`, which draws the registered title in a `phone-title` element. Wider than a phone there is no bar and the session's title stays in the page bar. **The Edit project button (IMM-3067)** moves with the name on a phone: the project page and the open session each draw it (a 44px `flex: none` glyph link, shown only to a caller who may edit) right after the name in the shell's bar, inside a `.bar-row` where the name takes the rest of the width and keeps its ellipsis, and leave it out of the page (the project page's `Edit project` text link, the session page bar's glyph). Wider, nothing changes.

**The bare `/` redirects** (`routes/+page.svelte` opens the last session or goes to `/sessions`), and that is an address change, so a phone that lands on `/` ends on the main pane unless step B calls `showPane('left')` after the redirect. The shell does not handle it. Step B does: see Sessions below.

## The left pane API (for steps B and D)

```svelte
<LeftPane label="Sessions">
	<SessionsList ... />
</LeftPane>
```

`<LeftPane>` draws nothing where it sits. While it is mounted the shell draws its children in the left pane above the footer, in place of the default navigation. `label` is the pane's accessible name. **Which one wins:** `level` is `'page'` (the default) or `'section'`. A page's registration beats a section's wherever both exist, whatever order their effects ran in, so a section layout's `<LeftPane level="section">` shows only on the pages under it that register none; among the same level the newest wins, and the older returns when it unmounts.

**Context is not visible.** The snippet is drawn inside `AppShell`, not under the page, so page-level `getContext` (`orgContext.ts` for one) returns nothing in it. Pass values through closures: the snippet reaches the variables of the component that wrote it. A section layout can mount one `<LeftPane>` for every page below it. Without a route's help the pane shows the default list.

The first plug-in is the sessions list (`routes/+page.svelte`, IMM-2939: see Sessions below). `ui/src/lib/testing/LeftPaneHost.svelte` is a test plug-in for the registry.

## Go to

The footer magnifier and Ctrl/Cmd-K both call `openGoTo()` (the key handler lives in `ShellServices` and keeps the signed-in guard). `ShellServices` registers `CommandPalette` as the handler.

### The quick switcher (IMM-2942, step E)

The existing `CommandPalette` already was the switcher (a search box over sessions, projects, organizations and pages; arrows move, Enter opens, Escape closes; a full-width sheet at 760px and under; projects fetched when it opens), so step E extended it and wrote no second one. What it added: **one page list**, `ui/src/lib/goToPages.ts` (`GO_TO_PAGES`), for the switcher only (the default navigation still reads `lib/menu.ts` `menuItems`, which step D retires with that navigation). It holds the sections and their items (`group` names the section, shown beside the row and matched by the filter, so "providers settings" finds Providers) and each row's `show` gate. Step D adds a row there when it moves or folds a route. No server route was added.

**Bounds.** The switcher draws at most 50 rows (`MAX_ROWS` in `commandPalette.ts`); past that the status line says "Showing the first 50 of N results. Keep typing to narrow them." `GET /projects` has no limit parameter, so projects are fetched whole when it opens and capped on screen. **Session scope:** sessions come from the shell's live list (running, queued, idle and failed, each capped at `SESSIONS_CAP`), so stopped sessions are not searchable. `goToPages.test.ts` checks that every page href is a real route directory; it goes red when a route moves, which is the cue to update `GO_TO_PAGES`.

## The Sessions badge

`shell.invitations` holds the selected organization's open invitation count (`ShellServices` sets it). The default navigation's Sessions link and the rail's Sessions glyph draw a badge and name it `Sessions, N invitations`. The sort and New session of the old accordion are in the sessions pane header (below).

## Dragging

Pointer down calls `preventDefault` (no native drag of a link, no selection) and captures the pointer; `.shell.dragging` sets `user-select: none`. A `pointercancel` is an abort that puts the pane back as it was, not a drop at x=0 (which used to snap the pane to the rail on the first drag).

## The avatar popout

This is the app's only avatar menu. The home page's top-right avatar menu (`AccountMenu`) was removed in IMM-3063.

The footer avatar is a button named `Account menu` (it was a link to `/account`). It opens a small popout above the footer, which holds the user's name and email, a Light / Dark / Auto choice, a **Theme** item (closes the popout and opens the palette picker, IMM-3063; closing the picker returns focus to the avatar), an **Account** link to `/account`, and **Log out**.

- **Theme:** the choices call `themeStore.set` (`light`, `dark`, or `system` for Auto), so the choice is server-backed and applied at once. The current one is `aria-pressed`. A failed save shows an alert and the store puts back the last saved theme.
- **Log out:** `signOut()` (`POST /api/v1/auth/logout`), then a full load of `/`, which shows the "not signed in" page with its Sign in button (the same as `routes/+page.svelte`). Not `/auth/google`: the server's sign-in sets `prompt=select_account` and would sign the user straight back in. A failed sign-out stays on the page with an alert.
- **Closing:** Escape (captured on the window, so the phone's Escape to the page does not also fire), a pointer down outside the avatar and panel, and the go-to switcher opening (`onGoToOpening` in `goTo.ts`), so its own Escape is not swallowed. Focus moves to the current theme on open. Escape returns focus to the avatar. An outside tap does not move focus, so the tap's own target keeps it.
- **Size:** 44px targets. The panel is `min(18rem, 100vw - 2rem)` wide, so it fits at 390px.

The popout's tests are in `ui/src/lib/components/AvatarPopout.test.ts`. The footer's own test is in `AppShell.test.ts`.

## The gear

The footer gear and the rail's Settings glyph open `/settings` (the Settings section, below) for a global Admin, the only person it admits, and `/account/appearance` for everyone else, whose settings are their own theme and palette. The rail marks Settings only under `/settings`, so a non-Admin on Account > Appearance sees Account marked.

## Section menus (IMM-2941, step D)

Off the Sessions page a section's menu replaces the default list. `ui/src/lib/components/SectionMenu.svelte` draws `<- Back` (to `/`) with an `Esc` badge, the section's title, then the entries as links, the open one `aria-current="page"` and marked by an inset bar as well as a tint. `Esc` does the same as Back unless `escMeansBack` (`ui/src/lib/sectionMenu.ts`) says no: the key was already handled (`defaultPrevented`), the target is in an input, textarea, select or editable region, a modifier is held, text is being composed, or a dialog (`dialog[open]`, `role=dialog`, `role=alertdialog`, `aria-modal`) is on the page. Each section's layout mounts its menu with `<LeftPane level="section">`, so a page that registers its own list still wins.

| section | layout | entries |
|---|---|---|
| Settings (was Admin) | `routes/settings/+layout.svelte`, page `routes/settings/[[tab=settingsTab]]/+page.svelte` | `/settings` (Organizations), `/settings/users`, `images`, `mcp-servers`, `skills`, `providers`, `tokens` (only where `canManageInstallTokens`), then the other Admin tabs kept: `profiles`, `permissions`, `directory`, `protected-namespaces`. `lib/settingsTabs.ts` is the list; `src/params/settingsTab.ts` makes any other segment the not-found page. |
| Organizations | `routes/orgs/[org]/(tabs)/+layout.svelte` via `OrgMenuPane.svelte` | `orgTabs()` as before (Details, Projects, Providers, Instructions, Email, MCP servers, Skills, Profiles, Permissions, Tokens, Roles and Access, Invitations), each gated as before. The project pages (`/projects`, `/projects/<slug>`) mount the same menu for the selected organization through `ProjectsMenuPane.svelte`, Projects open. |
| Account | `routes/account/+layout.svelte`, `lib/accountMenu.ts` | Connections (`/account`), Tokens (`/account/tokens`), Appearance (`/account/appearance`, the old personal `/settings`), Activity (a link to `/sessions`, which is where the Activity page went in IMM-2847). |

**Redirects.** `/admin` is a 308 (`routes/admin/+page.ts`) to `/settings/<section>`, `?tab=mcp` becoming `/settings/mcp-servers` and the rest of the query (the MCP sign-in outcome the server sends back to `/admin?tab=mcp...`) kept. `/settings` used to be the personal theme page: it is the Admin's Settings now, so a signed-in user who is not the global Admin who opens it is sent on to `/account/appearance` (`replaceState`). `/activity` still redirects to `/sessions`. `/projects` keeps its address.

## Tests

`ui/src/lib/shell.test.ts` (the state), `ui/src/lib/components/AppShell.test.ts` (panes, divider, rail, phone, footer, registries, every page route in the shell).

## Sessions (IMM-2939, step B)

The Sessions page and the Session page are one page at `/` (`routes/+page.svelte`). It registers `<LeftPane label="Sessions">` with `SessionsPaneHeader` above `SessionsList` (the shared list: rows are anchors to `/?session=<id>`, line 1 the name, the time since the last update and the state pip, line 2 the organization, project and model, each of which the view options can turn off). The main pane is the open session with no close button.

### The pane header (IMM-2943, step F)

`SessionsPaneHeader` holds `Search...`, the filter button, the view options and the `+` New session link. Every control is a 44px target and the row fits at 390px.

- **Search** matches the name and the details (organization, project, model) as you type, every word in any order, whether or not the row shows that detail. It is the URL's `q`, and a keystroke replaces the history entry instead of adding one.
- **The filter button** shows a funnel glyph and how many filters are in force (the search is not one), with an `x` that clears them. The glyph or the count toggles the panel, which is the old Sessions page's smart filter (`TupleFilter`: state, organization, project, model, updated), reused unchanged. Organization is offered only where the caller is in several. Each change is one history entry. A project filter is cleared when the organization changes to another one.
- **View options** (the down arrow) is a menu: Sort by (Auto, Last update, Name), Show on each row (Organization, Project, Model), and Select items. Sort is in the URL (`sort=`) and is also remembered per user as the default (`sessionSort`); a `sort=` in the URL wins. The row fields are the viewer's own, remembered per user (`huddle.sessions.fields.<user>`, `sessionViewOptions.svelte.ts`).
- **Select items** puts a checkbox on each row (a click on the row ticks it and does not open it) and shows a bar with select all, the count, `Actions` and `Done`. The actions are the existing per-session ones in `lib/bulkActions.ts` (Stop, Cancel turn, Delete), run through `BulkActions.svelte`, each row through its own project and permission. A row the caller cannot act on has its box off with the reason. Select all and the actions reach only the rows the search and filters let through, and a pick that a filter hides is dropped.

The URL keeps the view: `q`, `state`, `organization`, `in` (the project: `project` is the New session form's preselect on `/`), `model`, `updated`, `sort`, `scope`. A session link from the list, the auto-selection and the tab links keep these parameters (`withFilterParams`), so choosing a session does not reset the list. The shell flips a phone to the main pane only on a path or `session` change, so a filter change leaves the list showing. The organization and project values may be an id or a slug (a link carries a slug; the panel shows the name, and writes ids).

**Where each filter is applied (IMM-2947, step H).** The sessions pane has its own list, `SessionsPaneList` (`ui/src/lib/sessionsPaneList.svelte.ts`), separate from the shared `sessionsController` that feeds the badges, the palette and the tab title (that one stays the caller's own open sessions). The pane's list asks the server for what its filters name, on each listing signal, and holds the answer:

- **Scope** is the first control in the filter panel: `Mine` (the default, not in the address) or `Everyone I can see` (`scope=all`, the old page's team view, back). Mine sends `mine=true` on every read; Everyone sends none, so the server's readable set (`AgentConversations: Read`, docs/activity.md) is the only limit. The scope counts as one filter when it is Everyone, and the x clears it back to Mine.
- **State** includes the stopped history. The default (no `state`) is the open sessions plus the failed and interrupted ones of the last 24 hours that nobody moved to History, as before. A `state` asks for exactly the stored statuses its states need (`statusesFor`): the open ones in one read of up to 200, the ended ones (failed, interrupted, stopped) in pages of 50, **Show more** at the foot of the list reading the next page (`limit` and `offset`, pieces of at most 200). An ended read made for a named state has no 24 hour cut and no `dismissed` filter. The states only the live view knows (waiting, lost, stopping) are stored as running or idle, so a filter on one reads every open status and the page filters what comes back.
- **Updated** is `updated_since` on every read. A row that ages out of the window (or a failed one out of the day) triggers one read at its edge.
- **Organization, project and model** are sent too (`organization_id`, `project_id`, `model`). A link may carry an organization or project **slug**: `resolveListRefs` looks it up in the organizations and projects the page loaded (the ones the caller may read), the pane **holds** until they are in rather than reading every project's sessions, and a slug nothing is called is dropped from the address with a note above the list ("There is no organization "x" you can see, so that filter was dropped."), shown only until the filters change.
- **The per-state counts** in the state menu are the server's (`GET /api/v1/activity?counts=true`, docs/activity.md), under every other filter, so Stopped shows how much history there is without holding it. They are read only while the filter panel is open.
- **Search** and the rows' own filters stay the browser's, over the rows read.

**Delete queued** (IMM-2449) is offered above the list, once per project that has a queued session among the rows, to a caller who may delete there (`canDeleteSession`); it reads both lists again when it finishes. **Sub-agent rows:** the old page's chip that expanded sub-agent rows is not carried over: the session's Agents dialog (`AgentsDialog`, opened from the status row) shows the same tree with each agent's state, model and activity, which is more than the chip did. Not carried over either: the list/grid layout toggle (the pane is one list) and the side panel (the main pane shows the session). `ActivityList` was removed (IMM-2947), and `ActivityCounts` is Settings > Activity (IMM-2946), whose links open an organization in Everyone scope; `TupleFilter` stays, as the filter panel.

| address | what happens |
|---|---|
| `/?session=<id>` (and `&tab=participants`) | opens that session; selection lives in the URL |
| bare `/`, desktop | once the list has loaded, a `replaceState` goto to the first row of the sorted list (not the remembered session); with no sessions the New session form is the empty state |
| bare `/`, phone (760px and under) | no auto-open: the list shows (`shell.showPane('left')` is called in a microtask, after the shell's own URL rule, which would otherwise flip to the main pane) |
| `/?new=1` | the New session form, whatever is listed |
| `/sessions`, `/activity` | 308 to `/`, keeping a valid `?session=<id>` and its tab and the old list filters (`mergedSessionsTarget`; the old `project` becomes `in`). The admin's "Sessions of <organization>" link is `/?organization=<slug>&scope=all` |

On a phone a tap opens the session full screen (the shell's rule for a changed `session` parameter), and the Menu button, Escape or Back returns to the list. Escape is handled by the page, only on a phone with a session open, and not when the key came from an input, a textarea, a select or a dialog. The old `/sessions` dashboard (activity list, filters, side panel; `routes/sessions/+page.svelte`) was removed, and its list component (`ActivityList`) with it (IMM-2947); `lib/activity*.ts` and `ActivityPanel` remain.

The invitation toast's View (`ShellServices`) calls `shell.showPane('left')` on the home page, so the open session stays selected and a phone shows the list (invitations sit at its top); from any other page it goes to `/`.
