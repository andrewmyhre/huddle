# Theme: light and dark palettes (IMM-2595, IMM-2710)

The user picks System, Light or Dark in Settings (`/settings`, the menu's Settings entry) and the choice is applied
live (IMM-2710). `ui/src/app.css` holds one token set: every colour token is ONE declaration,
`--page: light-dark(#ffffff, #121212)`, with the light value first. Which half applies is decided by `color-scheme`
alone: `:root` sets `light dark`, which follows the device, and `:root[data-theme='light']` or
`:root[data-theme='dark']` forces one. The forced rules hold nothing but `color-scheme`, so the palette is written
once and never copied for a forced theme. A token that reads the same in both modes (`--accent`, `--hover`) is a
plain value. `app.html` has two `theme-color` metas (light `#ffffff`, dark `#121212`, each the mode's `--page`),
each with a `prefers-color-scheme` media query, so the browser bar follows the device too.

## The user's choice (IMM-2710)

- **Stored on the server**, as the user setting `theme` (`system`, `light`, `dark`; default `system`; column
  `user_settings.theme`, migration `000036`, see `docs/user-settings.md`), so it follows the user across devices.
- **Applied by `ui/src/lib/theme.ts`**: `applyTheme` sets `data-theme` on `<html>` for light and dark and removes it for
  system. For a forced theme it also points both `theme-color` metas at that mode's colour; system puts each back (the
  original content is kept in `data-system-content`).
- **No flash.** An inline script in `app.html` (after the metas) reads the last applied value from `localStorage` key
  `huddle.theme` and does the same before first paint. The cache is only a cache: `themeStore.load()`
  (`ui/src/lib/theme.svelte.ts`, called from `+layout.svelte`) replaces it with the server's value on every load, and
  `set` applies at once, saves with a PATCH of the theme alone, and puts the previous theme back if the save fails.
  Every storage access is in a try/catch, so a blocked store leaves the page on the system setting. The CSP allows the
  inline script by hash like the bootstrap (`docs/ui-csp.md`).
- **The control** is a three-way radio group on `/settings`, each option a 44px target.
- `/settings` is a reserved slug (`server/reserved_slugs.go`).

## The palette picker (IMM-2802)

A second, independent choice: the **palette** (colours, type, radius, edge and shadow), one of the 21 in the theme gallery
(`docs/design/theme-mockups/index.html`, contrast checked by its `gen.js`). A person picks a palette AND a mode, and
every palette defines both halves of its colours with `light-dark()`, so System, Light and Dark work under each.

- **Stored on the server** as the user setting `palette` (default `zinc`; column `user_settings.palette`, migration
  `000055`, `docs/user-settings.md`). The mode keeps `theme`. The Settings page's radio group is now headed "Light or
  dark" so there is one thing called Theme, the picker in the avatar menu.
- **The data** is generated from the gallery: `ui/scripts/gen-palettes.mjs` (run from `ui/`) writes
  `ui/src/lib/palettes.css` (one `:root[data-palette='id'] { ... }` block per palette) and
  `ui/src/lib/palettes.generated.ts` (id, name, description, font families, four swatch colours). `palette.test.ts`
  fails if the checked-in files are stale. **Baseline** is the app's own palette from before the picker and has no
  block: it is `app.css` as it stands, so it cannot drift. **Zinc** is the default (IMM-3064; it was Soft until then) and its block also answers a page
  with no `data-palette` (`:root:not([data-palette])`), so an unset or unreadable cache is Zinc with no script at all.
  Migration `000106` moved the default and every stored `soft` to `zinc`: a stored `soft` cannot be told apart from
  never having chosen, so a person who picked Soft on purpose chooses it again. Its down migration restores only the
  column default, because it cannot know who was moved.
- **Applied by `ui/src/lib/palette.ts`** (`applyPalette`): sets `data-palette` on `<html>` and manages the one
  `<link id="palette-fonts">` to Google Fonts for that palette's families (replaced on change, removed for Baseline's
  system fonts; hosts in `docs/ui-csp.md`). Every font token ends in a system stack, so a blocked font falls back.
- **No flash.** The same inline script in `app.html` reads `localStorage` `huddle.palette` and sets `data-palette`
  before first paint (any id-shaped value; the palette store replaces a bad one once the settings load).
  `paletteStore` (`ui/src/lib/palette.svelte.ts`) mirrors `themeStore`: `load` (from `+layout.svelte`), and `set`
  (apply at once, save the palette alone, revert on failure). The first paint can use a fallback font until the
  stylesheet arrives (`display=swap`); the colours never flash.
- **The control** is the **Theme** item in the avatar menu in the side menu footer (`ui/src/lib/components/AvatarPopout.svelte`,
  the app's only avatar menu since IMM-3063), which closes the popout and opens `PalettePicker.svelte`: a modal
  radio group, name, description and a four-colour swatch for each of the 21, 44px rows.
- **What the app uses:** `--font-body` on `body`, `--font-head` on `h1`-`h6`, `--font-mono` on `code`, `pre`, `kbd`
  and `samp` and everywhere a rule already read it, and the colour tokens above. The shape tokens are in every rule
  that draws a box, so a palette's corners, edges and lift show on the main screens as in the gallery:
  - `--edge-width` is the border of a **surface** (a card, a row, a dialog, a popout, a panel): Soft and Slate Pro
    draw none, Brutalist and High Contrast draw 2px. `--edge-control` is `max(1px, var(--edge-width))` and is the
    border of a **control** (a button, an input, a select, a chip), which never goes below 1px so a field is still
    findable (the 3:1 control edge) under a borderless palette. Hairline dividers between rows stay 1px.
  - `--radius-s/m/l` are the corners. `--radius-xs` (0.75 of `--radius-s`, 6px at Baseline) and `--radius-xxs` (0.5,
    4px) replace the literal 6px and 4px radii, so they follow the palette. Pills and circles (999px, 50%) stay round.
  - `--shadow-card` is on surfaces and on the primary button, and is appended to a floating surface's own shadow. It
    is never `none` (that is invalid inside a comma list): a flat palette is `0 0 0 transparent`, and so is Baseline.
  - **Baseline** is unchanged by all of it: 1px edges, the same radii, no shadow. Measured by comparing Baseline's
    computed edges and radii across the main pages before and after, and by full-page screenshot hashes at 390px.
- The `theme-color` metas follow the palette: each takes the palette's page colour for its mode (a forced mode
  points both at its own), set by the app.html script before paint and by `applyPalette` after.
- **Contrast:** `ui/src/lib/palette.contrast.test.ts` recomputes WCAG ratios for every palette in both modes from
  `palettes.css` (text on accent and on accent-hover, ink, ink-dim, accent-text, border, focus-ring, red and the tones
  on the page, surface and raised surface), and `docs/design/theme-mockups/gen.js` checks the same set when it
  generates them. Hover moves toward the side that keeps the label readable: a dark label on a light accent hovers
  lighter, not darker.

## The token set

| token | use |
|---|---|
| `--page` | the page background (explicit in both modes, not the browser Canvas) |
| `--surface` | a card, field or row painted on the page |
| `--surface-raised` | a menu, popout or dialog floating above the page |
| `--ink`, `--ink-dim` | body text and secondary text |
| `--border` | a control's edge (input, button): 3:1 against the page and every surface |
| `--divider` | a decorative rule or card edge: no contrast requirement |
| `--hover`, `--selected` | translucent washes for hover and the current item |
| `--accent`, `--accent-hover`, `--text-on-accent` | the filled primary action and its label |
| `--accent-text` | the accent as text, an icon or an outline on a surface (lighter in dark) |
| `--focus-ring` | the keyboard focus outline; `:focus-visible` paints it globally |
| `--red` | danger as text or an edge; `--red-solid` with `--text-on-red` is a filled danger badge |
| `--tone-*` | colour-coded labels (stream types, agent states), readable as text in both modes |
| `--scrim`, `--shadow` | the modal backdrop and a floating surface's shadow |

## Rules

- Every colour token is declared once in `:root`, as `light-dark(light, dark)` or one plain value that reads the same
  in both modes. `ui/src/lib/theme.test.ts` fails on a token declared twice and on an `@media (prefers-color-scheme)`
  palette: a second source drifts.
- Components and routes use tokens only. A literal hex, `rgb()`, `hsl()`, `Canvas` or named white/black in a
  `.svelte` or `.css` file under `ui/src` (other than `app.css`) fails the same test. The allowlist
  (`COMPONENT_ALLOWLIST`) is empty. Do not write `var(--x, #fff)` fallbacks: the token always exists.
- Control borders use `var(--border)`, not `color-mix(currentColor 30%)`, which measured under 2:1.
- Every text and control pair is computed by the test against WCAG AA (4.5:1 text, 3:1 controls) in both modes.
  `THEME_TABLE=1 pnpm exec vitest run src/lib/theme.test.ts` prints the table.
- Known gaps: `static/manifest.webmanifest` still has one `theme_color` and `background_color` (`#0b1020`). A manifest cannot follow the system setting, so an installed app's splash stays dark in daytime. The dark accent button
  (`--accent`) is 2.74:1 against `--surface` and 3.38:1 against `--page`; its label is 5.54:1 and identifies it.
