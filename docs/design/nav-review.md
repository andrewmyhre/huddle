# huddle-go UI navigation review (org / project / session)

Base: origin/main of huddle-go (fetched 2026-11-26), read with `git show`. No worktree made, nothing edited.
Method: code reading only. I did not run the UI or the Playwright harness, so tap counts below are derived from the handlers, not measured, and behaviours marked (unverified) need a quick headless check before anyone builds on them.

> Snapshot note: sections 1 and 2 describe the navigation as it was at origin/main 673434ee, before R9 (IMM-2799). The popout headings and toggle named "Needs you and running" and "History" there are now "Active" and "Closed". The review is kept as written.

## 1. The navigation model as built

> **IMM-2938:** this review describes the sidebar before the redesign (IMM-2937). `AppMenu`, `menuPin` and `menuWidth` are gone; see `docs/app-shell.md`.

Shell: `routes/+layout.svelte` renders `AppMenu` plus page content. Width switch at 760px (`narrow.svelte.ts`).

| Piece | Where | Behaviour |
|---|---|---|
| Org switcher | `OrgSwitcher.svelte`, first item of the nav | Button with initial + name, popover `menuitemradio` list, "Create organization" link. Selection is global, stored per user in localStorage (`orgSelection.svelte.ts`). |
| Main menu | `menu.ts` `menuItems`, `AppMenu.svelte` | Sessions, Projects, Organizations, Settings, Account, then an Admin group (Queue, Activity, Admin). Sessions and Projects appear only when an org is selected. |
| Sessions entry | `AppMenu` `popoutButton` | Not a link. Opens `SessionsPopout` (list of the org's sessions, New session, History, invitations, own org filter). |
| Projects entry | same | Not a link. Opens `ProjectsPopout` (create, project rows, Edit, "All projects" link to `/projects`). |
| Phone | `AppMenu` `.phone` | Pinned top bar: hamburger + org switcher. Hamburger opens a sheet with the full menu. Choosing Sessions/Projects closes the sheet and opens the popout under the bar. |
| Session page | `routes/+page.svelte` | `/` is both "New session form" and "open session" (`/?session=<id>&tab=...`). A second sticky bar holds session title, edit-project glyph, Chat/Files/Participants tabs, avatar. |
| Project page | `routes/projects/[slug]/+page.svelte` | `/projects/<slug>?org=<slug>`; Sessions and Files tabs; "Back to projects" link. |
| Projects list | `routes/projects/+page.svelte` | All orgs grouped, own local `<select>` org filter. |
| Org pages | `routes/orgs/...`, `orgTabs.ts` | Own tab set, "Organizations" crumb. |
| Canonical project URLs | `routing.ts` | Three forms coexist: `/projects/<slug>?org=`, `/{org}/{project}/activity/{id}`, `/?session=<id>`. |

## 2. Findings

### 2.1 Consistency

1. Four different org pickers for one concept.
   - `OrgSwitcher` (popover menu, global, persisted).
   - `OrgFilter` in the Sessions popout (inline link that turns into a combobox, has "All Organizations", persisted per device but voided when the global org changes: `orgFilter.svelte.ts`).
   - `OrgFilter allowAll={false}` in `NewSessionPane` (a local pick, not the global org).
   - A plain `<select id="org-filter">` on `/projects` (`orgFilter` local `$state('')`, resets on every visit, unrelated to the global selection).
   They look, open and persist differently, and the same word "Organization" means a global context in one place and a view filter in another. On /projects the global org is "Acme" yet the list shows all orgs, so the switcher in the bar appears to be ignored.
2. Sessions and Projects look like links but are popout buttons; every other entry is a page link (`AppMenu` sectionList). So there is no page called Sessions: `/` is the menu item's `href`, but tapping never navigates. Projects does have a page, reachable only via the popout's "All projects" footer link. "Current page" marking is also inconsistent: `current(i)` is `pathname === href`, so Projects is never current on `/projects/foo`, and Sessions is current on `/` even when that is only the New session form.
3. Two meanings of "back". The project page has "Back to projects" (text link in the header lede). `ProjectTabs` has a `back` arrow to `/projects`, but the session bar passes `back={false}`. A session has no back at all; the only way out is the menu. The org page uses a crumb ("Organizations") instead. Three patterns.
4. Naming drift: the nav says Sessions, the popout says "Needs you and running", the page title is "Sessions", the empty-state form says "New session"; projects "Sessions" tab vs "History"/"Closed" (ProjectSessions title text "Move to Closed" vs popout "Move to History").
5. Same destination, three URL shapes (`routing.ts` header comment): `/projects/<slug>?org=`, `/{org}/{project}/...`, `/?session=`. Fine for deep links but it means breadcrumbs cannot be derived from the URL, which is why none exist.

### 2.2 Discoverability and "where am I"

6. The open session does not say which project (or org) it belongs to. `SessionTitle` shows the project name only as a stand-in for an untitled session (`shownTitle`); `SessionView` never renders `projectName` (grep: no use). The org shows in the switcher only. On a phone the session bar is title + 3 glyph tabs + avatar, so the project is the one piece of context a person looking at a session cannot see, and there is no tap target from the session to its project (the edit pencil goes to the edit form, not the project page).
7. The org switcher on a phone is the only place the current org is visible, and its collapsed form is an initial plus name inside a 44px bar; with long names it truncates. Acceptable, but the same bar has no session/project context, so two stacked bars (menu bar then session bar, ~90px) carry little information.
8. Sessions are the unit people actually jump between, but they live two levels deep (hamburger, then Sessions, then a popout that closes the sheet). The popout is excellent content (state glyphs, "Needs you and running", grouped by project, invitations) yet hidden behind a menu entry that does not look like it opens a list.
9. `/` doubling as "new session" and "open session" means tapping the Sessions entry while a session is open does not go to a list page; Back in the browser is the only "return" and it works only because the URL carries `?session=`.

### 2.3 State persistence

10. Selected org: persisted (localStorage keyed by user id) and restored. Good. A path or session of another org switches it silently (`orgFromPath`, `selectBySlug` in `AppMenu` and `+page.svelte`), which is right for deep links, but nothing tells the user the org changed.
11. Selected project: not persisted and not a concept. There is no "current project"; project is derived per session. So "New session" always starts with a project picker (`NewSessionForm`) rather than defaulting to the project you were just in.
12. Last session: not remembered (grep for last-session state finds nothing). Opening the app, or tapping Sessions then dismissing the popout, lands on `/` = the New session form (`+page.svelte`, "No session selected (IMM-2594): the New session form, inline"). So returning to the session you were in is "hamburger, Sessions, find it in the list" every time.
13. Org switch while a session is open: `OrgSwitcher.choose` does `goto('/')` (drops the session), which discards place and lands on a New session form for the new org. While on `/projects/<slug>` for an org (the `orgFromPath` PAGES set excludes `projects`, so `scoped` is null and no redirect happens) the page reloads against the new org; `resolveProjectSlug` returns a "switch" result when only the other org has that slug, which would flip the selection back (unverified, worth a headless check). Either the page contradicts the switcher or the switcher is overruled.
14. The Sessions popout's "All Organizations" scope is voided whenever the global org changes (by design, IMM-2715), so the cross-org view the filter offers cannot survive the very act it is meant to help with.

### 2.4 Tap counts (derived from the code, 390px)

| Journey | Taps now | Notes |
|---|---|---|
| Open a session in the current org | 3 | hamburger, Sessions, row |
| Switch org | 2 | org button, org item; but see 13 for side effects |
| Open a session in another org | 5 | switch org (2) + 3, or hamburger, Sessions, OrgFilter link, "All Organizations", row (5). Selecting the row then switches the global org implicitly. |
| Open a project's page | 3 | hamburger, Projects, row |
| Open a session of another project in same org | 3 | same as first row; but the popout groups by project so it is findable |
| Return to the session you were just in, after visiting Projects | 3 + scanning | no memory; browser Back is 1 tap but not discoverable |
| Return after app reload | 3 + scanning | lands on New session form |
| Start a session | 3 to 5 | hamburger, Sessions, New session (3), then project picker, then message; or tap Sessions entry never goes to the form directly |
| Start a session in the project you are viewing | 4+ | the project page offers no New session button (`ProjectSessions` has Open/Dismiss/Load more only), so you go via the popout and re-pick the project |
| Go from a session to its project page | 4+ | not linked; hamburger, Projects, find the row |

### 2.5 Phone ergonomics (390px)

- Everything primary is behind one hamburger (top-left, the far corner from a thumb on a large phone) and the popout opens under the top bar, so the list the user wants is at the top of the screen, again beyond comfortable thumb reach. A bottom bar or bottom sheet would sit where the thumb is.
- The hamburger sheet is a detour: it exists only to host entries that close it. For Sessions and Projects (the high-traffic ones) that is a wasted tap.
- `OrgFilter`'s link-to-combobox swap inside an already scrolling popout puts a keyboard-raising text input inside a popover; on iOS the keyboard shrinks the visual viewport and the list. Voice-first users also get no benefit from a type-to-filter on 2-3 orgs.
- Positive: 44px targets throughout (`--touch`), session bar glyph tabs, ProjectTabs scroll inside themselves, popouts are popovers (no clipping). Accessibility semantics are careful.

## 3. Recommendations (ranked)

Size is Fibonacci (1,2,3,5,8).

### R1. Show the session's project (and org) in the session bar and make it a link. Size 2
![R1 before: session bar shows only the (truncated) title](nav-review-images/r1-before.png) ![R1 after: unchanged session bar, with an Acme / Web link line directly below it above the first message](nav-review-images/r1-after.png)
*Before (left) and after (right): The bar stays 44px with the full title; a 44px `Acme / Web` link line is the first line of the page body, links to the project, and scrolls away.*

Problem: finding 6; `SessionTitle` only uses `projectName` for untitled sessions, `SessionView` never renders it.
Change: under or beside the title, a muted "Project name" chip (and org name when `isMultiOrg`), tapping it goes to `projectPageHref`. On phone put it as a second line inside the existing 44px bar's title block, or abbreviate to the project name only.
Gain: answers "where am I" with zero taps; session to project goes from 4+ taps to 1.

### R2. Remember the last open session and make the Sessions entry a destination, not a mystery. Size 3
![R2 before: bare / shows the empty New session form](nav-review-images/r2-before.png) ![R2 after: a Resume card for the last session above the form](nav-review-images/r2-after.png)
*Before (left) and after (right): Today a reload lands on a blank form; the change offers the last session first.*

Problem: findings 8, 9, 12; `+page.svelte` falls through to the New session form.
Change: store last `?session=` id per user/org in localStorage (same pattern as `STORAGE_PREFIX`); on bare `/`, if one exists and still loads, open it with a "New session" button in the bar instead of the inline form (or show a "Resume `<title>`" card on the form). Keep the popout.
Gain: return to previous session: 3 taps plus scanning becomes 0 to 1 after reload.

### R3. Put one org picker everywhere: remove the `/projects` select, and unify OrgFilter with the switcher's visual and persistence. Size 3
![R3 before: three different org pickers: switcher, native select, link filter](nav-review-images/r3-before.png) ![R3 after: one picker style: Working in, Show all organizations, Showing](nav-review-images/r3-after.png)
*Before (left) and after (right): Today the switcher, the /projects select and the popout filter look and behave differently; the change uses one component and two named scopes.*

Problem: finding 1; `routes/projects/+page.svelte` `orgFilter = $state('')`, `OrgFilter.svelte`, `OrgSwitcher.svelte`.
Change: `/projects` defaults to the global org (with an "All organizations" toggle that is explicitly a view filter, using the same `OrgFilter` component and the same persistence), `NewSessionPane` keeps `allowAll={false}`. Rename the two scopes in copy: "Working in: Acme" (global) vs "Showing: All organizations" (view).
Gain: one mental model; the switcher stops being ignored on /projects.

### R4. Make Sessions and Projects first-class on a phone: a bottom tab bar (Sessions, Projects, New, More). Size 5
![R4 before: hamburger sheet open on a phone, entries at the top of the screen](nav-review-images/r4-before.png) ![R4 after: bottom tab bar with Sessions open as a bottom sheet](nav-review-images/r4-after.png)
*Before (left) and after (right): Today Sessions and Projects sit behind the hamburger; the change puts them in a thumb-reach bar.*

Problem: finding 2, 8 and the phone section; hamburger plus sheet plus popout.
Change: at <=760px replace the hamburger-first model with a bottom bar. Sessions opens the same `SessionsPopout` content as a bottom sheet (reachable by thumb); Projects likewise; More opens the existing sheet with Organizations, Settings, Account, Admin. Org switcher stays in the top bar.
Gain: open a session 3 taps becomes 2; start a session 3 to 5 becomes 2 to 3 (New is a bottom-bar action). Trade-off: new chrome to test (the layout tests that pin `--menu-bar` and `--rail-open-w` change); the desktop rail is untouched.

### R5. A "New session" in the current project, and default the project in the form. Size 2
![R5 before: project page has no way to start a session](nav-review-images/r5-before.png) ![R5 after: project page with a New session button](nav-review-images/r5-after.png)
*Before (left) and after (right): The project page gains a New session action that opens the form with the project preselected.*

Problem: finding 11 and the tap table; `ProjectSessions.svelte` has no create action; `NewSessionForm` always starts at a project choice.
Change: add New session to the project page that opens `/` with the project preselected (query param consumed once by `NewSessionForm`), and default the form to the most recent project of the last session (R2's memory).
Gain: start a session from a project goes from 4+ taps to 2.

### R6. Org switch behaves predictably and says so. Size 3
![R6 before: session of another org opened, org switches with no notice](nav-review-images/r6-before.png) ![R6 after: same switch with a toast naming the new org](nav-review-images/r6-after.png)
*Before (left) and after (right): The implicit org change stays, but now says so (with Undo).*

Problem: finding 13 and 10; `OrgSwitcher.choose`, `orgFromPath` `PAGES` set, `[slug]/+page.svelte` "switch" branch.
Change: after a switch, always land somewhere defined for that context (session or project path goes to the new org's Sessions view; `/projects/<slug>` goes to `/projects`), and show a brief toast when the org changes implicitly (deep link, or opening another org's session). Add a headless test that `/projects/<slug>` plus switch to an org without that slug does not flip back.
Gain: removes a silent state change and a possible ping-pong.

### R7. One "back" pattern. Size 2
![R7 before: Back to projects and Edit project as ad hoc links](nav-review-images/r7-before.png) ![R7 after: one breadcrumb line, Acme / Web, with a back arrow](nav-review-images/r7-after.png)
*Before (left) and after (right): Three ad hoc backs become one breadcrumb that collapses to a back arrow plus parent name.*

Problem: finding 3; `ProjectTabs back`, "Back to projects" links, org crumb.
Change: a single breadcrumb line component (Org / Project / Session where relevant) used on org, project and session pages; on a phone it collapses to a back arrow plus parent name. Replaces the three ad hoc backs.
Gain: consistent exit from every page; with R1 it is the same piece of UI.

### R8. Visible current state for popout entries. Size 1
![R8 before: main menu on a project page, Projects not marked current](nav-review-images/r8-before.png) ![R8 after: same menu with Projects marked current](nav-review-images/r8-after.png)
*Before (left) and after (right): The entry for the current area gets the same current marker Sessions already has.*

Problem: finding 2; `current()` is exact path equality.
Change: Sessions is current on `/` and under `?session=`; Projects is current on `/projects*`. Mark the entry while its popout is open (already `aria-expanded`, add visual state).
Gain: small clarity gain, near zero cost.

### R9. Rename for one vocabulary. Size 1
![R9 before: Sessions popout headings: Needs you and running, History](nav-review-images/r9-before.png) ![R9 after: same popout using Active and Closed](nav-review-images/r9-after.png)
*Before (left) and after (right): The popout adopts the words the project page already uses.*

Align "Closed" vs "History", "Needs you and running" vs the menu's Sessions, and "Organization" copy per R3.

## 4. Bolder options

### B1. Command/switcher palette ("Go to...") with voice. Size 8
![B1 before: org switcher open, the first step of reaching another org's session](nav-review-images/b1-before.png) ![B1 after: Go to palette listing sessions, projects, orgs and pages](nav-review-images/b1-after.png)
*Before (left) and after (right): One filtered list across all orgs replaces switch org first, then find the session.*

A single sheet (button in the top bar on a phone, Cmd/Ctrl-K on desktop) listing, in one filtered list: sessions (all orgs, recent first, state glyph), projects, organizations, pages. Type or dictate to filter; choosing sets the org implicitly and navigates. This removes the "switch org first" step: open a session in another org goes 5 taps to 2 (open palette, tap row); return to last session is the first item. Voice-first fits: the phone keyboard's dictation key fills the filter.
Trade-offs: another surface to build and keep in sync with `menuItems`; org becomes implicit state (needs R6's toast); the existing popouts either remain (two ways to do the same thing) or are folded in. Best done after R1-R3 so the data model is clean.

### B2. Breadcrumb switcher in the top bar: `Org > Project > Session`, each segment a tappable dropdown. Size 8
![B2 before: top bar with the hamburger and org switcher only](nav-review-images/b2-before.png) ![B2 after: breadcrumb switcher with the project segment open](nav-review-images/b2-after.png)
*Before (left) and after (right): Each segment becomes a dropdown of siblings; on 390px only the last segments show, the rest collapse to an ellipsis.*

Replaces `OrgSwitcher` and the project/session context with one line (the Slack/GitHub/Vercel pattern). Each segment opens a list of siblings (orgs; projects of this org; sessions of this project). It makes the hierarchy and the current position explicit and gives "up" for free (tap the parent). Org switch drops to 2 taps with context preserved (the project segment shows projects of the new org).
Trade-offs: on 390px three segments do not fit, so it needs truncation or showing only the last two with the rest in a tap; sessions are many (needs filter, grouping by state as the popout does); big change to `AppMenu`, `OrgSwitcher`, the page bars and their pinned-height CSS tests. It also keeps the session list one level deeper than B1.

My preference: ship R1, R2, R3, R5, R6, R8 (about 14 points, mostly independent), then decide between R4 (bottom bar) and B1 (palette). B1 gives the largest tap-count win for cross-org and return journeys; R4 gives the most for ordinary thumb use.

## 5. Caveats
- Not run: all tap counts and the unverified claims (13, popover positions at 390px, keyboard behaviour of `OrgFilter`) come from reading handlers. A 20-minute Playwright pass at 390px using the m2570-tools harness with a mocked `/api/v1/me`, `/orgs`, `/projects` and sessions would confirm them.
- Files read: `ui/src/lib/menu.ts`, `orgSelection.svelte.ts`, `orgFilter.svelte.ts`, `routing.ts`, `components/AppMenu.svelte`, `OrgSwitcher.svelte`, `OrgFilter.svelte`, `SessionsPopout.svelte`, `ProjectsPopout.svelte`, `ProjectTabs.svelte`, `NewSessionPane.svelte`, `sessions/SessionTitle.svelte`, `routes/+page.svelte`, `routes/projects/+page.svelte`, `routes/projects/[slug]/+page.svelte`, `routes/orgs/...`.
