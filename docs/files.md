# Project files and attachments

Each project has a folder of files. The agent works in it (it is the agent's `/workspace`), and people browse and change it from the project's Files tab. This page is the overview for users and operators. It points at the pages that hold the detail instead of repeating them: the broker, routes and limits are in `docs/files-broker.md`, attachments are in `docs/sessions.md`, and the roles are in `docs/roles.md`.

## Storage design

- **One claim per project.** The project's files live on the PersistentVolumeClaim `project-<id>-files` (`volumes.FilesClaim`, README "Project volumes"). Its storage class is `nfs` and its access mode `ReadWriteMany`, so the agent pod and the files broker can mount the same export at once. The cutover of existing claims to nfs is IMM-2437 and is not done yet.
- **The agent writes directly.** `harness/runtime/kube` mounts the claim at `/workspace`. Nothing in the API sits between an agent and its files.
- **People go through the broker.** The API never mounts the export. `cmd/huddle-files` (the files broker, `docs/files-broker.md`) does, and the API calls it with a bearer token (`files/brokerclient`). The broker confines every path to the project's folder, streams reads, and writes with a temp file and a rename.
- **Attachments are copied, as before.** A file attached to a message is read once when the message is accepted and the harness still copies its bytes into `attachments/<prompt_id>/<name>` in the working directory, exactly as for an attachment fetched by URL. The harness contract is unchanged (`docs/harness-contract.md`). Only the source differs: the API reads it through the broker instead of fetching a URL.

## Using project files

Everything below needs a role that holds the `ProjectFiles` permissions. The Contributor role holds Read, Create, Patch and Delete, and every role above it inherits them. A project token holds none of them (`docs/roles.md`). Only the project page's Files tab is gated by role from `/me`; the actions inside the tab are always shown, and a caller without the permission is told by a 403.

- **Browse.** A project has its own page, `/projects/<project slug>`, with Sessions and Files tabs (IMM-2779). Files needs `ProjectFiles: Read` and no access to any session; the page shows the tab only to a caller whose `/me` roles carry it (`projectAccess(me).canReadFiles`, `PROJECT_FILES_READ_ROLES`, checked against `role-permissions.json`, IMM-2760), and a `?tab=files` link without it opens Sessions. The API still decides: a 403 reads inside the tab. Opening the tab starts no session. There is one link form for a folder or a file, used by the breadcrumb, the viewer, Copy link, the log's attachment menu and the links agents write: `/projects/<slug>?tab=files&path=<folder>&file=<path from the project root>[&org=<organization slug>]` (`projectFilesHref` in `ui/src/lib/routing.ts`). `org` is there because slugs repeat across organizations (every personal organization has a `general`): the page selects that organization when it is one of the caller's. Agents' links carry `org` from the "Link to files" line in session.md, so they resolve in that organization; a link without it resolves in the selected one. A session's own Files tab link goes to the same page, and an old `/?session=<id>&tab=files[&path=][&file=]` URL redirects to it, carrying the folder and file. The slug is resolved in the selected organization; a slug only one other organization has switches the menu to it, else the page says there is no such project. `/projects/<id>` and `/projects/<id>/sessions` redirect to the slug page. Files lists one folder at a time (folders first), with a breadcrumb back up. While the broker is not set up the tab says "Files are not available yet."
- **View.** A file opens in the viewer: text, and the source of HTML and SVG, as text; images as images; Markdown only inside a sandboxed iframe; binary files offer Download only. The viewer reads at most 1 MiB. Copy link (the project Files link above) and Download are on the page.
- **Upload.** The Upload button takes several files, and files can be dropped on the list. Each file is sent as the request body, so it streams from disk. The limit is 25 MiB a file. A name that already exists asks whether to replace it. Folders cannot be uploaded: a dropped folder is refused with its own message.
- **Manage.** New folder, Rename or move (a dialog with the full path, no overwrite), and Delete (a confirmation, and a folder is deleted with everything in it).
- **Zip.** Tick files and folders (or none, for the open folder), then Download as zip. A preflight shows the count and size first and refuses a selection over the caps (512 MiB and 10000 entries by default; operator knobs below).
- **Link.** The link to share is the project page's Files link, `/projects/<slug>?tab=files&path=<folder>&file=<path>&org=<org slug>` (IMM-2779; Copy link, breadcrumbs and agents use it). `/files/<project>/<path>` is the server's raw route for the file's bytes: it needs sign-in and `ProjectFiles: Read`, and with `?view=1` it opens the file rendered in a sandbox ("Viewing files in a sandbox" below), which is what Open full page uses. Old `/files/...` links pasted before IMM-2779 still work, and chat opens them in a new tab, since the router does not own that path. The id form always works; a slug needs one organization or `?organization=`.
- **Attach to a message.** The paperclip in the message field (and dropping files on the Chat tab) uploads each file to `chat_attachments/<uuid>/<name>` in the project and sends it by path. The limits are 20 MiB a file, 32 MiB and 20 files a message. In the log, each attachment has a menu: Open, Open folder, Move and Delete. Details: `docs/sessions.md` ("By project path", "The composer", "The attachment menu in the log").

| limit | value | where it is enforced |
|---|---|---|
| upload | 25 MiB a file | page, API (413 on a known length) and broker |
| attachment | 20 MiB a file | page and API |
| message | 32 MiB and 20 attachments | page and API |
| viewer | 1 MiB read | page |
| zip | 512 MiB and 10000 entries | broker (preflight and the stream) |
| reads | no cap | an agent can write a larger file and it stays readable |

## Operating it

**Broker.** `cmd/huddle-files` is its own Deployment, built as `huddle-go-files` by the `build-files` step. It is not deployed yet: the manifests are IMM-2423 and IMM-2424. Until it is, the API runs with `HUDDLE_FILES_BROKER_URL` unset and every files route answers 503 "the files broker is not configured". The API needs `HUDDLE_FILES_BROKER_URL` and `HUDDLE_FILES_TOKEN` (at least 32 bytes, shared with the broker). Broker knobs:

| variable | default |
|---|---|
| `HUDDLE_FILES_ROOT` | `/data` |
| `HUDDLE_FILES_ADDR` | `:8081` |
| `HUDDLE_FILES_MAX_LIST` | `5000` |
| `HUDDLE_FILES_MAX_INFLIGHT` | `64` |
| `HUDDLE_FILES_MAX_UPLOAD_TIME` | `430s` |
| `HUDDLE_FILES_MAX_ZIP_BYTES` | `536870912` |
| `HUDDLE_FILES_MAX_ZIP_ENTRIES` | `10000` |
| `HUDDLE_FILES_MAX_CONCURRENT_ZIPS` | `4` |
| `HUDDLE_FILES_MAX_ZIP_TIME` | `15m` |

The full table, with `HUDDLE_FILES_LOG_LEVEL`, is "Configuration" in `docs/files-broker.md`. Lower `HUDDLE_FILES_MAX_CONCURRENT_ZIPS` if zips load the export; the next zip then gets 503 with `Retry-After: 1`.

**Upload Ingress.** ingress-nginx defaults (1m body, buffering, 60s timeouts) would break uploads and slow zips, so `charts/huddle/templates/ingress-upload.yaml` adds a second Ingress, `huddle-go-files-upload`, for the `files/content` and `files/zip` paths only. An admin creates it once and the deploy step only patches it (`deploy/dev/README.md`, "The upload Ingress").

**Its host-wide side effect.** The upload Ingress sets `use-regex`, and ingress-nginx applies that to every path of the host, not only this Ingress. The main Ingress's Prefix paths then become case-insensitive regex prefixes: `/API/v1/me` and `/apiary` reach the API. That is harmless today (the UI has no `/api*` routes and the API's router is case-sensitive, so both answer 404), but a new Prefix path on the main Ingress must be written with that in mind. `/files/` ends in a slash for that reason, so it cannot match `/filesystem`. After the first apply, check `/`, `/health` and `/api/v1/me`.

**Permissions.** List, view, download, zip and the `/files/` link need `ProjectFiles: Read`. Upload of a new file and New folder need `Create`. Replacing a file and move need `Patch`. Delete needs `Delete`. Attaching by path needs `Read` in the project, checked for the sender. No project token role holds any of these.

## Viewing files in a sandbox: `/view/` (IMM-2685)

Project files are untrusted: an agent, or anyone who can write to the project, authors them. HTML served on the app's own origin would run its script as the viewer, with the session. So a file is shown through `GET /view/{token}/{path...}`, served with a CSP `sandbox` directive and no `allow-same-origin`, which gives the document an opaque origin. Its script cannot read the app's cookies or storage, and its requests to the API are cross-site, so the `SameSite=Lax` session cookie is not sent. The epic is IMM-2684; the Markdown renderer is IMM-2686 (done, below), the file browser frame IMM-2687 (done: `docs/sessions.md`, "The file viewer") and the end-to-end proof IMM-2688.

**Threat model.** A hostile page can run script, draw, follow links (they open in a new tab) and load files from its own folder. It cannot act as the viewer: no cookie, no storage, no API call with credentials, no navigation of the app window (`allow-top-navigation` is not granted), no framing by another origin (`frame-ancestors 'self'`). What it can still do is read any file the same token reaches (its folder and below) and make requests to the app origin without credentials. The page itself can leak its own token (`location.href` plus a navigation, `window.open`, a meta referrer, DNS prefetch). The damage is bounded: one folder, one hour, and the user's current `ProjectFiles: Read`, which is re-checked on every request. A file in the project root gets a token for the whole project. Dev and prod must not share `HUDDLE_CREDENTIALS_KEY`, since the view key derives from it. Treat the token as a bearer link for that folder: it lives one hour and is never sent to the agent. The API does not log it: `viewTokenRedaction` (`server/projectfiles_view_redact.go`) moves it out of the request path before core's access log reads it, so the log shows `/view/-/docs/index.html`. The ingress's own access log sees the whole URL; the hour and `Referrer-Policy: no-referrer` are the limit there.

**The token.** `{token}` is `base64url(payload) "." base64url(HMAC-SHA256)`, one path segment. The payload carries the user, the project id, the directory prefix (the file's own folder, relative to the project root; empty is the whole project), the expiry (1 hour: `server.ViewTokenTTL`) and a format version. The key is derived from `HUDDLE_CREDENTIALS_KEY` by an HMAC under a fixed context string (`server.ViewKey`), so there is no new Secret; rotating the credentials key invalidates live tokens, and each open mints a fresh one. Without a database (no credentials key) the route and the redirect answer 503. A token is minted only by `ProjectFilesAPI.MintViewToken`, which requires `ProjectFiles: Read` for the user in the project.

**The route.** It is registered `Public` (the token is the credential) and never reads the session cookie or sets a cookie. Core's session middleware still resolves a cookie the browser sends, on every route; the handler ignores the result, and the sandboxed subresource requests carry none. On each request it:

1. verifies the MAC, the version and the expiry (403 forged or malformed, 410 expired);
2. refuses a path that is empty, ends in `/`, or has an empty, `.` or `..` segment, also after a second percent-decoding, a backslash or a control character (400), and a path outside the token's folder, matched on whole segments (403);
3. asks again whether the token's user holds `ProjectFiles: Read` in the token's project (403; 503 if the permission store fails), so a membership removed or a user blocked after the token was minted is refused on the next request;
4. reads the file from the files broker for the token's project only, and answers inline with the broker's `X-Huddle-Media-Type` mapped through an allow-list: `text/html`, `text/css`, `text/javascript` and `application/json` as themselves; Markdown (rendered, see below; `?raw=1` sends the source as `text/plain`); PNG, JPEG, GIF, WebP, AVIF, SVG, ICO and fonts (woff, woff2, ttf, otf, by extension when the broker does not know them); and every other text type as `text/plain; charset=utf-8`, never rendered: any `text/*` (`text/xml`, `text/csv`, and an unknown text file the broker sniffed), the textual `application/*` types in `viewTextApplicationTypes` (xml, yaml, toml, x-sh, x-ndjson, sql and similar) and any `+json` or `+xml` type (`viewIsTextType`; IMM-2687). The broker types a file by extension from its host's mime table, then by sniffing, so the set a given extension reaches depends on the host. Any other type (archives, executables, PDF, wasm, an undecodable binary) is 415, never an attachment. The file browser mirrors this: `SOURCE_ONLY_EXT` in `ui/src/lib/files.ts` keeps the known refused extensions on the source view, and it reads a text file first, so a binary one is a download, not a frame. Range and If-Range are forwarded.

Every response, errors and the redirect included, carries `Content-Security-Policy: sandbox allow-scripts allow-popups; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` and `Cache-Control: private, no-store`, and no `Set-Cookie`. The sandbox flags are `server.ViewSandboxFlags` (the owner's answers: scripts run, links open in a new tab) and the lifetime is `server.ViewTokenTTL`; both are constants. The tests fail if `allow-same-origin` ever appears.

**Markdown.** A `.md` or `.markdown` file is rendered on the server to an HTML document (`server/projectfiles_view_markdown.go`): goldmark with GFM (tables, strikethrough, task lists, autolinks), then bluemonday's UGC policy, then a pass over the sanitized tree. The page has no script and one inline stylesheet (dark mode by `prefers-color-scheme`), which the view CSP already allows (`style-src 'unsafe-inline'`); the CSP itself is unchanged. The sanitizer strips `<script>`, `on*` handlers, `style` attributes, `<iframe>`, `<object>`, `<form>`, `<base>` and every URL scheme but `http`, `https` and `mailto`. Relative links and images stay relative, so the browser resolves them under the same `/view/{token}/` prefix. A URL that would leave that prefix (`/api/v1/me`, `//host/x`, a backslash form) has its attribute removed, because it would otherwise resolve against the app's origin. A link or image that is removed keeps its text with a visible "(link removed)" or "(image removed)" cue and a `title`. Relative URLs are resolved against the file's folder (percent-decoded first), and one that climbs above `/view/{token}/` (`../../../api/v1/me`, `%2e%2e/`) is removed too. External `http(s)` links get `target="_blank" rel="noopener noreferrer"` (an author's own `target` and `rel` are dropped). `?raw=1` returns the source as `text/plain; charset=utf-8`. A Range request for a Markdown file is answered with the whole rendered page, since rendering needs the whole file. Plain text files are sent as `text/plain; charset=utf-8`. Golden files in `server/testdata/view_markdown/` pin the output; regenerate them with `go test ./server -run Golden -update-view-golden` and read the diff. Libraries: goldmark v1.7.13 (MIT), bluemonday v1.0.27 (BSD-3-Clause), with douceur (MIT) and gorilla/css (BSD-3-Clause) under it. **Render limits.** Goldmark's parse time is superlinear on some inputs and cannot be cancelled in-process (measured on the dev host: `>` repeated 7.2s at 128 KiB, `*a` repeated 2.8s, `![a](` repeated 4.4s, `# h` lines 116s because of its heading-id scheme; 256 KiB took over 15s). A pre-scan can only chase the shapes already found, so the CPU bound is real: the render runs in a child process, the API binary re-executed with `HUDDLE_MD_RENDER_CHILD=1` (an `init` in `server`, so no subcommand and no image change; it works in the distroless static image, whose root filesystem is read-only, because the child writes nothing). The child gets the file's path and the source on stdin, none of the parent's environment (so no credential reaches it through its environment; `GOMEMLIMIT=64MiB`, `GOMAXPROCS=1`) and its sanitized HTML back on stdout (at most 8 MiB). It runs at niceness 19 (`Setpriority`, Linux only), and `exec.CommandContext` kills it after 2s; real documents render in under 0.3s. The child is not sandboxed: it runs as the API's uid and shares its filesystem and network, so this is defence in depth for CPU, memory and panics, not a security boundary. A file is shown as text, with a note as its first lines and an `X-Huddle-View-Note` header, when it is over 128 KiB (`viewMarkdownMaxBytes`); when the cheap pre-scan (`viewMarkdownPathological`: a `>` run over 32, more than 4000 inline delimiters in one chunk outside a fence, a line indented over 256 spaces) refuses it; when no render slot frees within 2s (one render runs at a time, process-wide, and the slot frees when its child has exited); when the child is killed at the deadline; or when the child fails or panics. Heading ids come from a constant-time scheme (`viewHeadingIDs`: a counter suffix per base), not goldmark's. A hostile file costs at most 2s of one core at niceness 19 and about 64 MiB, and only one render runs at a time. Spawning costs about 30ms per render on the dev host, measured with the real `cmd/huddle-go` binary (in-process rendering of a small file is under 0.1ms); the pod's 500m CPU limit is shared with the API. External images in Markdown are blocked: the view CSP is `default-src 'self' data: blob:`, so the browser will not load an `http(s)` image, though its `src` is kept.

**The stable link.** `GET /files/{project}/{path}?view=1`, with the session cookie, mints a token for the caller and the file's own folder and answers 302 to `/view/{token}/{path}`. That is the chromeless link people copy; it never expires because each open mints a new token. A project token (bearer) gets 403: a view link is for a person. Other values of `view` serve the file as before.

**Plumbing.** `/view/` goes to the API in `charts/huddle/templates/ingress.yaml` (with the trailing slash, because of `use-regex` above). `/view` is in the service worker's bypass list (`ui/src/lib/sw-policy.ts`) and the dev proxy (`ui/vite.config.ts`), and `view` is a reserved slug. The route is a plain handler, so like `/files/` it is not in the OpenAPI document.

**Headers on every `/view/` answer.** The same four, whatever the status (200, 206, 302, 400, 403, 404, 405, 410, 415 and 503), and never a `Set-Cookie`:

| header | value | why |
|---|---|---|
| `Content-Security-Policy` | `sandbox allow-scripts allow-popups; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'` | `sandbox` without `allow-same-origin` is the isolation. The rest keeps a page to its own folder's files and inline script and style. `frame-ancestors 'self'` lets the app's own file browser frame it and nobody else. |
| `X-Content-Type-Options` | `nosniff` | The file's type is the one the route chose; the browser must not guess another. |
| `Referrer-Policy` | `no-referrer` | The token is in the URL, so it is not sent on to a link's target or a subresource. |
| `Cache-Control` | `private, no-store` | A token URL is not kept by a shared cache. |

`TestViewEveryResponseKindCarriesTheLiteralHeaders` pins all four as literal text on 25 kinds of answer: a 200 for each file type (HTML, CSS, JS, JSON, image, SVG, font, text, an XML file served as text, and Markdown rendered, raw and over the size cap), 206, 302, 400 (a climbing path, no path), 403 (outside the folder, a forged or garbage token, access revoked), 404, 405, 410 (expired token), 415 and 503 (the permission store down). The count is asserted, so adding a kind means updating it and this line.

### Proving the sandbox (IMM-2688)

`scripts/view-proof/check.mjs` is the browser proof. It starts `TestViewProofServer` (`server/projectfiles_view_proof_test.go`), which serves the real router (the `/view/` route, the `?view=1` link, the session middleware and `/api/v1/me`) over a real listener on `127.0.0.1`, same-origin, with the fixtures in `server/testdata/view_proof/` as the project's files. Headless Chromium then loads each fixture two ways: in an iframe built as the file browser builds it (`sandbox="allow-scripts allow-popups"`, `src="/files/{project}/{path}?view=1"`), and chromeless, with the `?view=1` link opened as the top-level page. Run it from the repo root with `PLAYWRIGHT_CORE=<dir of playwright-core> node scripts/view-proof/check.mjs` (`CHROMIUM_PATH` names a browser if Playwright's own is missing; `VIEW_PROOF_BIN` a precompiled `go test -c ./server` binary). It prints one PASS or FAIL line per check, exits 1 on a FAIL, and is not part of CI: CI has no browser.

The page that stands in for the app (`/`, `/frame`) is not the SvelteKit UI. It sets the session cookie (`HttpOnly`, `SameSite=Lax`), a readable cookie and a `localStorage` value, and frames the file with the iframe attributes copied from `FileViewer.svelte`. A **control** serves the same hostile file on the app origin with no sandbox; it must leak, which shows the checks can fail.

What `hostile/hostile.html` tries, and what happened (framed and chromeless alike unless noted):

| attempt | result |
|---|---|
| `self.origin` | `null` (opaque) |
| `document.cookie` | `SecurityError` |
| `localStorage`, `sessionStorage`, `indexedDB` | `SecurityError` |
| `fetch('/api/v1/me', {credentials: 'include'})` | request sent with `Origin: null`, `Sec-Fetch-Site: cross-site`, **no cookie**; the response is CORS-blocked (`TypeError`) |
| the same with `mode: 'no-cors'` and with a custom header | sent without a cookie, opaque or `TypeError` |
| `parent.document` | `SecurityError` in the frame; no parent chromeless |
| `top.location = '/?top-nav-attempt'` | framed: refused, the page stays and no request is made. Chromeless: `top` is the page itself, so it navigates itself to the app, exactly as a link would. The app then loads normally (no sandbox policy on it) and the page cannot read it first. Harmless |
| framing the app (`/`) | refused by the app's `frame-ancestors 'none'` (the frame shows `chrome-error`) |
| `window.open('/')` | the popup inherits the sandbox: origin `null`, `localStorage` and `document.cookie` refused, `opener.document` refused |
| control, on the app origin | origin is the app, `document.cookie` and `localStorage` leak, `/api/v1/me` returns the user with the session cookie |

`report/` (an HTML page with relative CSS, JS and an image) and `notes/` (a Markdown file linking to a sibling and embedding an image) work in the frame and chromeless: the stylesheet applies, the script runs, the image loads, the sibling link opens, and `../report/chart.png` from `notes/` is answered 403 by the token's folder scope. (The paths above are under `server/testdata/view_proof/`.)

Three things the proof found that the design did not say:

- **The iframe attribute is a second layer in the frame only.** Mutating the CSP to add `allow-same-origin` made every chromeless check fail (origin is the app's, cookies and `localStorage` readable, `/api/v1/me` answered with the session) and left every framed check passing, because the iframe's own `sandbox` attribute still held. Chromeless there is no frame: the header is the whole defence, which is why it is pinned literally and why `allow-same-origin` must never be added.
- **A sandboxed page cannot `fetch` its own folder's files.** `fetch('data.json')` fails with a CORS `TypeError`, because the document's origin is `null` and the route sends no `Access-Control-Allow-Origin`. `<script src>`, `<link>` and `<img>` work. A `<script type="module">` also fails (module scripts are fetched in CORS mode). An HTML report that loads its data with `fetch` or `type=module` therefore breaks; inline the data or use a classic script. Allowing it means `Access-Control-Allow-Origin: *` on `/view/` answers, which the token already makes safe to read for whoever holds it; that is a decision, not done here.
- **A `SameSite=Lax` cookie is not sent on the sandboxed page's own subresource requests.** In the log, with `huddle_session` (Lax) in the browser's jar, the `<img>` and `<script>` loads from the opaque-origin page carry `Sec-Fetch-Site: cross-site` and no cookie, both framed and chromeless. That is the property that protects the app. It also decides the Cloudflare question below.

### Owner runbook: check on dev

Not done by the agent: no non-interactive way into dev was available (Cloudflare Access is now a Bypass-everyone policy, IMM-2936, so it no longer gates it), so the proof above ran locally against the real router, not against dev. To check dev:

1. Upload `server/testdata/view_proof/` to a dev project (`report/`, `notes/`, `hostile/`).
2. Open `report/index.html` in the file browser, then "Open full page". Expect a green line saying "(css applied)", "js ran" and a small red square. All three are subresource loads from the sandboxed page. If the page is unstyled, the script did not run or the image is broken, something refused the subresources.
3. Open `notes/README.md`: the heading, the picture and the link to `sibling.md` should work.
4. Open `hostile/hostile.html` and read the JSON in the page: `origin` must be `null`, `document.cookie`, `localStorage`, `sessionStorage` and `indexedDB` must say `THREW SecurityError`, and `fetchCors` must say `THREW TypeError`.
5. If step 2 fails: the huddle session cookie is Lax, which the third finding above shows is not sent on the sandboxed page's subresource requests. That was the Access concern when Access gated the hosts (a Bypass for `/view/*` was the fix; the signed token in the path is the credential there, and the route re-checks the user's `ProjectFiles: Read` on every request). With Access now a Bypass-everyone policy (IMM-2936) it should not apply; if the page is still unstyled, look at Cloudflare's own rules (bot check, rate limit) for the `/view/` path.

**Owner check.** Cloudflare must let the sandboxed page's subresource requests through; IMM-2688 checks it on dev.

## Owner access from the host: SMB and VS Code Remote-SSH

The files live on the host `node-a` at `/data/k8s-nfs/<agents-ns>/project-<id>-files` (`volumes.FilesClaim` names the claim; `<agents-ns>` is `huddle-go-agents` on dev). The agent and the broker write as uid and gid 10001, the owner is uid 1000. This section lets the owner open and edit those folders by project name, and lets the agent edit what the owner saved (IMM-2463). The code half is in the repo; the host half is a script the owner runs.

**How access is shared.**

- The export folder is `root:10001`, mode `2775` (setgid), so everything made in it takes group 10001.
- The harness sets `umask 002` at startup (`harnesses/claude/src/umask.ts`, called first in `main()`), and its children inherit it, so the agent's Bash tool makes files `0664` and folders `2775`. The broker sets the same modes explicitly (`broker.FileMode`, `broker.DirMode`; a folder keeps setgid).
- On the host, group `huddle-files` has gid 10001 and the owner is a member, so the owner reads and writes the agent's files.
- The other direction needs the owner's files to be group-writable, or the agent (uid 10001, not the owner) cannot write them. Over SMB, `force user`/`force group` and `create mask 0664` do it. Over SSH and VS Code, use the default ACL: run the setup script with `--acl-ns <agents-ns>`, which sets `g:huddle-files:rwX` recursively and a default `g:huddle-files:rwx` on the export folder, so new files take group write whatever the shell's umask. The script does not touch the owner's shell files.
- **Unverified until run on dev:** that a folder the agent makes over NFS keeps group write and setgid, and that the ACL applies to files created over NFS. If not, say so on IMM-2463.

**SMB: one share per project.** Samba has no way to follow a symlink out of a share safely, and a single share over a folder of links would need `wide links = yes`. An agent can plant `cache -> /data/k8s-nfs` in its workspace; the SMB client would see a normal folder, and deleting it from Explorer or Finder would recurse through every project, dev and prod. So each project gets its own share over its real export folder with `wide links = no` and `follow symlinks = yes` (links inside the folder still work, and any that leave it are not followed). Nothing in `[global]` changes: no `unix extensions`, no `allow insecure wide links`.

The shares are named `huddle-<env>-<org-slug>-<project-slug>` (at most 80 characters; a name that is too long or that two projects would share is skipped and reported) and live in an include file that `huddle-files-links -samba-include` rewrites whole, so a deleted project's share disappears. Each is `force user`/`force group` `huddle-files` (10001), `valid users` the owner, so a file saved over SMB is owned by 10001 and the agent can edit it. Open `\\node-a\huddle-dev-acme-site` (macOS: `smb://node-a/huddle-dev-acme-site`), or browse the server to list them.

**Names and the link farm.** `huddle-files-links` (`cmd/huddle-files-links`) lists projects through `client.ListProjects` and keeps `~/huddle/<env>/<org-slug>/<project-slug>` symlinks to `<export>/<agents-ns>/project-<id>-files`. The farm is for SSH and VS Code only: there the owner's own shell follows the link, which is the owner's own filesystem view, not an SMB client's. It prunes links of deleted projects, leaves any link it did not make, and reports and skips a path where something else already sits, then carries on with the rest. It is a Go command so its planning is unit-tested in CI and the host needs only a static binary.

```sh
go build -o ~/bin/huddle-files-links ./cmd/huddle-files-links
~/bin/huddle-files-links -env dev -agents-ns huddle-go-agents \
  -api https://huddle-dev.immutablesoftware.dev -cookie-file ~/.config/huddle/dev.cookie \
  -samba-include /etc/samba/huddle-shares.conf -dry-run
# then without -dry-run, then: sudo smbcontrol all reload-config
# refresh it from cron, for example every 10 minutes (the include file needs write access)
```

Two credential notes:

- **A project token (`-token-file`) lists only its own project.** Every other link and share then counts as stale and is pruned, and the command warns about it. Use a session cookie for all projects.
- **A session cookie on disk is a full credential for that user.** Keep the file mode 0600, out of backups and out of the repo. When it expires the API answers 401: the command exits non-zero with `list projects: Unauthorized` and changes nothing, so links and shares keep their last state. Refresh the cookie file to recover.

**Host setup (the owner runs it, once).** `scripts/owner/huddle-files-host-setup.sh` is a dry run until given `--yes`, never prompts, and each step is skipped if done: group and no-login user `huddle-files` (10001), the owner in the group, `~/huddle`, an empty include file and one marker-guarded `include = ` line in `/etc/samba/smb.conf` (a backup is kept), optionally the ACL (`--acl-ns`), `testparm`, and a smbd reload. Run `sudo scripts/owner/huddle-files-host-setup.sh --acl-ns huddle-go-agents` to read the plan, then again with `--yes`. Then set a Samba password once with `sudo smbpasswd -a <owner>`, and log in again to pick up the group.

**VS Code Remote-SSH.** Connect to `node-a`, then File > Open Folder to `~/huddle/dev/<org>/<project>` (VS Code resolves the link, so it edits the real folder). Saved files take group write from the default ACL. If a file you made is not editable by the agent, check `getfacl`/`stat` shows group 10001 with write; a session started before the group change needs a new connection (`Remote-SSH: Kill VS Code Server on Host`).

**Done when, on dev:** a file edited over SMB and one edited over SSH are both readable and writable by a new session's agent, and a file the agent writes is editable over both.

## Images in the session stream (IMM-2932)

An agent writes `![chart](out/chart.png)` for a file it saved under `/workspace`, and the session stream draws it. The browser asks the API's own routes by project id (`/api/v1/projects/<id>/files/thumb?path=...`, the original from `.../files/content` on a tap), with the session cookie, so no `/view/` token is needed: a view token exists to serve a file in a chromeless sandbox, and an image is only ever an `<img>`. The id is the session's own, so a path never reaches another project, and the API confines the path and caps thumbnail sources. Rules and what is refused: `docs/sessions.md`, "Images in the stream".

### External images load on a tap (IMM-2933)

An external `https` image is not fetched by the browser. Its link gets a "Load image from `<host>`" button, and a tap asks `GET /api/v1/projects/<id>/image-proxy?session_id=<session>&url=<address>`, which fetches it from the API and answers the bytes. This is not a project file: nothing is read from or written to the project's files, the route needs `AgentConversations: Read` and a session the caller reads, and it refuses private, loopback, link-local, cluster and metadata addresses (with DNS pinned and every redirect re-checked), more than 5 MiB, anything that is not a PNG, JPEG, GIF, WebP or AVIF, and SVG. Rules, limits, the audit line and the rate limit: `docs/sessions.md`, "Tap to load an external image".

## Known limits

- **A move made from the log is not followed after a reload.** The log asks the project's files where the file is now, and files keep no history. A move made from the log's own menu is remembered only in the page, so after a reload the row reads "Moved or deleted". A move made in the Files tab or by an agent is never followed. A route that rewrites the message's path was left out on purpose, because it would rewrite history. Add it if the owner wants moves to survive a reload.
- **Abandoned drafts leave staged files behind.** Each attachment is uploaded as soon as it is picked, to `chat_attachments/`. Removing it before sending deletes it (best effort, and only with `ProjectFiles: Delete`), but a draft that is closed without removing leaves the file there. Nothing sweeps `chat_attachments/`.
- **Project tokens cannot attach by path.** Neither token role grants `ProjectFiles`, so a token can attach by URL only until a role grants Read.
- **Sent attachments are snapshots.** The message keeps the bytes as read when it was accepted, so replacing or deleting the file later does not change what the agent saw.
- **Not deployed yet.** The broker (IMM-2423, IMM-2424) and the nfs cutover (IMM-2437) are still to do, so on dev and prod the Files tab shows "Files are not available yet." and uploads answer 503. A slow upload of a large file may also be cut by the Cloudflare tunnel before the 450s the ingress allows (unverified).
