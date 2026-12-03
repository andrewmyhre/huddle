# Public agent docs (IMM-2806)

`/docs/` on the front end is an anonymous, public set of pages for an agent on another project that is deciding whether to adopt Huddle: `/docs/llms.txt` (the index), an overview written for an outside reader, the Go client docs, the agent-side pages, and the OpenAPI JSON.

## Where it is served from, and why

The UI image's nginx (`deploy/ui-nginx.conf`), not the Go API. Three reasons:

- The ingress already sends everything but `/api`, `/auth`, `/health`, `/files/` and `/view/` to that nginx, so `/docs/` needs no ingress change.
- Nothing in that nginx asks for credentials, so the route is anonymous by construction. An API route would need `server.Public` and the guard; static files need nothing.
- The pages are copied into the image at build time, so they always match the deployed version, with no runtime read of the repository.

`/docs` is a reserved slug (`server/reserved_slugs.go`), so no organization or project can take it, and `TestReservedSlugsCoverTheTopLevelPaths` reads it from the nginx config.

## What is published

The set is `docs/public/manifest.json`: nothing else in the repository is published.

| slug | source |
|---|---|
| `overview` | `docs/public/overview.md` (written for an outside reader) |
| `client`, `client/*` | `client/README.md`, `client/docs/*.md` |
| `agent`, `agent/*` | `agentdocs/pages/llms.txt`, `agentdocs/pages/llms/*.md` |
| `openapi.json` | `ui/openapi.json`, the spec the API serves at `/api/v1/openapi.json` (kept current by `TestCommittedOpenAPISpecIsCurrent`) |

Each page is served as raw markdown (`/docs/<slug>.md`, `text/markdown`) and rendered (`/docs/<slug>.html`), with `/docs/` as the HTML index and `/docs/llms.txt` as the machine index. Links between published pages are rewritten to each other; a link to anything unpublished is reduced to its label.

`ui/scripts/build-docs.mjs` does this. `deploy/ui.Dockerfile` copies the sources into the build stage at the layout the script reads and runs it after `vite build`. Locally: `cd ui && pnpm build && node scripts/build-docs.mjs`. `.dockerignore` ignores `docs/` and `*.md`, so it re-includes `docs/public`.

Adding a client doc or an agent page means adding it to the manifest (`TestPublicDocsManifestIsTheCuratedSet` fails until you do, or say why not).

## Headers

`deploy/ui-docs-headers.conf`, included by the `/docs/` locations: `default-src 'none'; style-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, plus `nosniff` and `Referrer-Policy`. The pages hold no script and one same-origin stylesheet (`/docs/docs.css`), so it is stricter than the app's policy (`docs/ui-csp.md`) and needs no script hash. `Cache-Control: public, max-age=300, must-revalidate`: short, because the pages change with every deploy. `ui/static/robots.txt` allows `/docs/` and disallows the rest.

## The audit

`TestPublicDocsAudit` (`docs_public_test.go`) fails if any published file (the curated sources, the manifest, the OpenAPI JSON, `robots.txt`, and the built `ui/build/docs/` tree when it exists) holds a private IPv4 (10/8, 172.16/12, 192.168/16), a cluster-internal DNS name (`.svc`, `.cluster.local`), a token or key shape, or any of these read from `deploy/`: a Secret or SealedSecret name, a `huddle*` namespace, an ingress host, the `HUDDLE_ADMIN_SUB` value. `TestPublicDocsAuditFires` is its positive control. When it fails, fix the source page (use an example host and a documentation address such as `203.0.113.10`), not the test.

## The access gate (historical)

The dev and prod hosts used to sit behind a Cloudflare Access gate that answered 403 to anonymous requests; both are now a Bypass-everyone policy (IMM-2936), so `/docs/` is public with no extra rule. Should a gate return, the rule needed on each host is:

- Action: Bypass (no authentication), for everyone.
- Match: hostname is the Huddle host, and URI path starts with `/docs/` (the pattern `host/docs/*`).
- Optional: also bypass the exact path `/docs` (it redirects to `/docs/`) and `/robots.txt`.

Nothing under `/docs/` is dynamic or personal, so the rule needs no other path. It must not cover `/api/*`: the OpenAPI JSON is served at `/docs/openapi.json` precisely so that one prefix is enough.
