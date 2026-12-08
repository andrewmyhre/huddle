# UI Content-Security-Policy (IMM-2410)

The UI is a SvelteKit static build served by nginx (`deploy/ui.Dockerfile`, `deploy/ui-nginx.conf`). It renders model-written markdown, sanitised with DOMPurify, and the policy is the backstop for a sanitiser gap: injected script or an off-origin request is refused by the browser.

## Where it is sent

- `deploy/ui-security-headers.conf` holds the headers. Each `location` in `deploy/ui-nginx.conf` includes it, because nginx drops server-level `add_header` in a location that sets its own (every one sets `Cache-Control`). So it covers the HTML (the SPA fallback), `/_app/immutable/`, `/service-worker.js` and `/manifest.webmanifest`.
- The API is not touched. The ingress (`charts/huddle/templates/ingress.yaml`, `charts/huddle/templates/ingress.yaml`) sends `/api`, `/auth` and `/health` to the API and everything else to this nginx, so the policy reaches only UI responses. The API's JSON needs no CSP.
- Also sent: `X-Content-Type-Options: nosniff` and `Referrer-Policy: strict-origin-when-cross-origin`.

## The inline script hash

`index.html` has two inline `<script>`s. The theme script from `ui/src/app.html` (IMM-2710, `docs/theme.md`) is the same bytes every build; its hash is computed with the rest, so editing it needs no config change. SvelteKit's bootstrap is an inline `<script>`, and its text changes every build (it names the hashed entry files), so its hash cannot be written by hand. The config carries the placeholder `@SCRIPT_HASHES@`; the image build runs `node scripts/csp-hashes.mjs build/index.html` (in `ui/`), substitutes the `'sha256-...'` it prints, and fails if the placeholder survives or no hash was found. SvelteKit's own `kit.csp` is not used: it would only add a `<meta>` copy of a policy the header already carries. Nothing is prerendered, so `index.html` is the only page with inline scripts.

## Directives

| directive | value | why |
|---|---|---|
| `default-src` | `'self'` | Everything not named below is same-origin only. |
| `script-src` | `'self'` + the inline scripts' sha256 hashes (the bootstrap and the theme script) | Built JS is same-origin; the two inline scripts are allowed by hash. No `unsafe-inline`, no `unsafe-eval`. |
| `style-src` | `'self' https://fonts.googleapis.com` | The second host is the Google Fonts stylesheet a palette's `<link>` loads (IMM-2802, below). Svelte emits component styles as CSS files. The only inline style was `<div style="display: contents">` in `ui/src/app.html`; it is now the class `.app-root` in `app.css`, so no inline style is allowed. `style:--top` in `ActivityFullView.svelte` sets a property through the CSSOM, which CSP permits. |
| `img-src` | `'self' data: https://lh3.googleusercontent.com` | Icons and the favicon are same-origin; `data:` for inline images; `blob:` for the composer's attachment thumbnails, which are object URLs of the picked file (IMM-2848: without it every image thumbnail rendered broken). The one remote host is Google's profile-picture CDN: `/api/v1/me` returns the Google avatar URL as stored and the account menu's `<img>` loads it directly, so without the host the avatar rendered broken (IMM-2550). |
| `connect-src` | `'self'` | fetch and EventSource go to `/api` on the same origin. |
| `font-src` | `'self' https://fonts.gstatic.com` | The font files that stylesheet names (IMM-2802, below). Nothing else loads web fonts. |
| `manifest-src` | `'self'` | `/manifest.webmanifest`. |
| `worker-src` | `'self'` | The service worker, `/service-worker.js`. |
| `object-src` | `'none'` | No plugins. |
| `base-uri` | `'self'` | An injected `<base>` cannot redirect relative URLs. |
| `form-action` | `'self' https://github.com` | `https://github.com` because *Create GitHub App* (IMM-3040) must post the App manifest to GitHub as a real form submission, which `'self'` alone blocked with no visible error (IMM-3076); github.com is the only host it posts to, for an account or an organization owner. Otherwise the UI's forms are handled in JS. Google sign-in is a navigation to `/auth/google` (then a redirect to Google), and navigations and redirects are not governed by `form-action` or `connect-src`. |
| `frame-ancestors` | `'none'` | The UI cannot be framed (clickjacking). |

Not set: `upgrade-insecure-requests` (TLS ends at Cloudflare) and `X-Frame-Options` (`frame-ancestors` covers it).

## Palette web fonts (IMM-2802)

The user's palette (`ui/src/lib/palette.ts`, `docs/theme.md`) names Google Fonts families. `applyPalette` adds one `<link rel="stylesheet" href="https://fonts.googleapis.com/css2?...&display=swap">`, only for the palette in use, and replaces it when the palette changes; Baseline uses system fonts and has no link. The stylesheet comes from `fonts.googleapis.com` (`style-src`) and names files on `fonts.gstatic.com` (`font-src`), so those are the two hosts added, and the only ones. `connect-src` is untouched: a stylesheet and a font are not fetch or XHR. No inline style is added (the picker's swatches set custom properties through the CSSOM with `style:`, which CSP permits). If either host is blocked the font tokens fall back to a system stack in every palette, so the page still renders.

## The public docs have their own policy

`/docs/` (IMM-2806) is static pages with no script, so it gets a stricter policy from `deploy/ui-docs-headers.conf`, not the one above. See `docs/public-docs.md`.

## The file view is not covered by this policy

Project files are shown at `/view/{token}/...`, which the ingress sends to the API, not to this nginx (IMM-2685). Those responses carry their own policy, and the UI frames them in an iframe: this policy has no `frame-src`, so framing falls back to `default-src 'self'`, which allows the same-host `/view/` URL. Do not add `allow-same-origin` to that sandbox, in the header or in the iframe's attribute (`FRAME_SANDBOX` in `ui/src/lib/files.ts`).

| header on every `/view/` answer | value |
|---|---|
| `Content-Security-Policy` | `sandbox allow-scripts allow-popups; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'` |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `no-referrer` |
| `Cache-Control` | `private, no-store` |

The two policies are opposites on purpose. The UI's keeps script to the build's own files and cannot be framed (`frame-ancestors 'none'`); the view's lets a file run its own inline script, in an opaque origin, and can be framed by the app only. The threat model, the proof (a hostile page tried in the frame and chromeless, `scripts/view-proof/check.mjs`) and the Cloudflare Access runbook are in `docs/files.md`, "Viewing files in a sandbox". The UI's `frame-ancestors 'none'` is what stops a hostile page framing the app: the proof checks it from inside the sandbox.

## Adding something that needs more

A new inline script, an external image or a cross-origin API call fails the browser console with a "Refused to ..." CSP message. Widen the narrowest directive, update `wantCSP` in `ui_csp_test.go` and the table above. Do not add `unsafe-inline` to `script-src`.

## Tests

- `ui_csp_test.go`: `TestUICSP` pins every directive exactly and the two other headers; `TestUINginxIncludesTheSecurityHeadersInEveryLocation` pins the include in each location; `TestUIDockerfileFillsTheScriptHash` pins the image step.
- `server/projectfiles_view_headers_test.go`: the `/view/` headers above, as literal text, on every kind of answer the route gives.
- `ui/src/lib/cspHashes.test.ts`: the hash script hashes exact bytes, skips `src` scripts, de-duplicates, and finds exactly two inline scripts (the bootstrap and the theme script) in `build/` when it exists.
