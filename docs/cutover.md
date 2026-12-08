# Cutover runbook: dev rehearsal and prod

> Note (IMM-3126): historical. It names `deploy-dev`, `deploy-prod`, `deploy/<env>` manifests and the deployer accounts, all removed when Argo CD took over both environments (prod on 2026-12-08). Current deploy path: `deploy/README.md`, `docs/deploy-config.md`, `docs/install.md`.

> Note (IMM-2199): this runbook is a dated record. It says conversation and `/conversations` where the code now says session and `/sessions`; the old paths still work until IMM-2666. Current docs: `docs/sessions.md`.

IMM-2291 (dev rehearsal) and IMM-2292 (prod cutover), the last step of the
move onto go-web-base core (epic IMM-2080, ADR `docs/adr/0001-move-onto-go-web-base.md`,
section 6). This page makes section 6.3 and 6.4 concrete: the steps a person
runs, where each value comes from, what to record, who consumes the
production API, and how to roll back.

**Status of this page (2026-11-17).** Written from the repository, the ADR and
acme-app's `origin/main`, with nothing run live: no sign-in, no model call, no
`kubectl`, no request to dev or prod. Every command below is therefore
**unverified until someone runs it**, and the rehearsal on dev is how each one
gets verified. Where a value is a guess it says so.

Nobody but a human runs the live parts. Agents never run `kubectl` against
prod, never fire `deploy-prod`, and never read a Kubernetes Secret.

## What is being rehearsed

Dev has run the ported build since the IMM-2288 merge (#188, `877fd41`, which
adopts `app.NewRootCmd`). Its database was dropped and recreated empty at the
IMM-2281 deploy (#184), so every deploy since has migrated from empty through
core's ledger (`goose_db_version`) and the app's (`goose_app_version`). That
part is already exercised. What is not yet exercised on a real stack:

1. Sign-in and the first-Admin bootstrap on the ported auth.
2. Creating an organization, a provider, a project and a project token through
   the ported routes.
3. The Go client against the ported router: `SendMessage`, `WaitForReply`,
   `Watch`, with a real project token and a real (short) model turn.
4. A restart of the API pod while a turn is in flight.
5. Revoking a token and issuing a new one, which is what the prod cutover
   does to acme-app's.

`deploy-dev`'s own smoke (`/health` on the API and `/` on the UI, both 200,
after both rollouts) is the first gate. It runs on every push to `main`; read
its result for the `877fd41` pipeline in Woodpecker before you start. If it is
red, stop: nothing below means anything.

## Part 1: the dev rehearsal (what Andrew does)

About 15 minutes. Use a scratch terminal. Never paste a token into a chat, an
issue or a file.

### 0. Reach dev

Dev is `https://huddle-dev.immutablesoftware.dev`. acme-app's own note is that
the public host sits behind Cloudflare, which challenges API calls from a
script, so the client check goes in through the Service instead. The loop
re-attaches the forward after a pod restart (step 6 needs that):

```sh
while true; do kubectl -n huddle-go-dev port-forward svc/huddle-go-api 8080:80; sleep 1; done
```

Leave it running; `HUDDLE_URL` is then `http://127.0.0.1:8080`. Cloudflare Access no
longer gates dev (IMM-2936), so `HUDDLE_URL` can be the public host with no
service-token headers (unverified: Cloudflare's bot check may still challenge a
non-browser client).

Record the running image tag, which is the build under test:

```sh
kubectl -n huddle-go-dev get deploy huddle-go-api -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
```

It should end in the `877fd41...` commit sha (or a later one).

### 1. Sign in and become Admin

Open `https://huddle-dev.immutablesoftware.dev` and sign in with Google as
yourself.

- Dev sets `HUDDLE_ADMIN_SUB` (`deploy/dev/api.yaml`), and the database is
  empty, so you are bound global Admin by the startup bind or the first
  sign-in bootstrap, whichever comes first (`docs/self-service-organizations.md`
  2.3).
- Check: the UI shows the admin pages (for example Activity and the
  organizations list), and `GET /api/v1/me` in the browser (same origin,
  signed in) shows your Admin role (its exact field is not checked here).
- Record: pass or fail. If a different Google account signs in first, the
  bootstrap is only skipped when `HUDDLE_ADMIN_SUB` already bound you, which is
  the reason to sign in before anyone else does.

### 2. Create the organization, provider and project

The Admin "operates, it does not read" (IMM-2254): creating an organization
makes you its Owner, and the Owner holds what the next steps need. In the UI
that is Organizations, Providers and Projects. The API equivalents, for
reference (field names from `ui/openapi.json`):

| Step | Call | Body |
|---|---|---|
| Organization | `POST /api/v1/orgs` | `{"slug":"rehearsal","name":"Rehearsal"}` |
| Provider | `POST /api/v1/orgs/{orgID}/providers` | `{"name":"Llama.cpp","kind":"openai_compatible","base_url":"http://192.168.77.11:9100/v1","allowed_models":["qwen38-27b-general"]}` |
| Project | `POST /api/v1/orgs/{orgID}/projects` | `{"slug":"acme-app","name":"Acme-App"}` |

Where the values come from:

- The provider mirrors acme-app's production provider ("Llama.cpp", model
  `qwen38-27b-general`, `acme-app/docs/model-backends.md`). Dev's manifests
  already allow that egress (`HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS`
  and `HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS` name `192.168.77.11`; the cutover provider is an organization row, so the org list is the one that applies, IMM-2732), so a private
  llama-swap provider is reachable. The `base_url` path `/v1` and an empty
  credential are **unverified guesses**; use whatever provider you know
  answers on dev. Any provider works for the check, but a local model keeps
  the run free.
- The org and project slugs are free. `acme-app` as the project slug matches
  prod, which makes the later prod step a copy of this one.
- Record: the **organization id**, **provider id** and **project id** (the UI
  shows them in the page URL or the edit form).

### 3. Issue a project token

Projects, Edit, Tokens (or `POST /api/v1/projects/{projectID}/tokens` with
`{"name":"cutover-check"}`; the role defaults to `Agent Client`, which is what
acme-app holds). The secret (`hgo_...`, 47 characters) is shown once.

```sh
read -rs HUDDLE_TOKEN && export HUDDLE_TOKEN   # paste the secret, press Enter
```

### 4. Run the client check

From the repository root, on a checkout at or after this PR:

```sh
export HUDDLE_URL=http://127.0.0.1:8080
export HUDDLE_PROJECT=<project id from step 2>
export HUDDLE_PROVIDER=<provider id from step 2>
export HUDDLE_MODEL=qwen38-27b-general
go run ./cmd/huddle-client-check
```

It makes one real, short model call (about the word "ok") and prints one
PASS or FAIL line per step, then `RESULT: PASS` (exit 0) or `RESULT: FAIL`
(exit 1). A bad configuration is exit 2 with nothing sent. The steps, in acme-app's
call shapes (Part 3):

| Step | Call | PASS means |
|---|---|---|
| `providers` | `GET /api/v1/projects/{p}/providers` | the token authenticates and the project may use a provider |
| `send` | `POST /api/v1/projects/{p}/conversations` (single reply, unattended, structured output) | 201, a session id and a prompt id |
| `wait` | `GET .../conversations/{id}`, polled | the turn completed and succeeded |
| `structured` | (the stored message) | `structured_output.text` is a non-empty string; the reply text is not read, as in acme-app |
| `read-back` | `GET .../conversations/{id}` | the message is stored and completed |
| `watch` | `GET .../conversations/{id}/events`, polled | events arrive and include this message's turn completing |

Timeouts: `HUDDLE_WAIT_TIMEOUT` (default 3m) and `HUDDLE_WATCH_TIMEOUT`
(default 20s). The token is never printed.

- Record: the full output, `RESULT:` line included, in IMM-2291.
- A `FAIL  providers ... 401` means the token is wrong or for another
  environment. acme-app's production token is 401 on dev by design
  (`acme-app/k8s/huddle-token-sealed.yaml` header), so never point acme-app at dev.

### 5. Revoke and reissue, as the cutover will

In the project's Tokens section, issue `cutover-check-2`, then Revoke
`cutover-check`.

1. Run the check with the old token: expect `FAIL  providers` with a 401.
2. Export the new token the same way as step 3 and run it again: expect
   `RESULT: PASS`.

This is exactly what acme-app's token goes through at the prod cutover
(ADR section 5: all tokens are reissued).

### 6. Restart the API mid-run

Section 5 of the ADR says a restart drops live work. This step shows what a
caller sees. In terminal A:

```sh
go run ./cmd/huddle-client-check -restart
```

It sends a longer turn (about 300 words) and prints `NOTE  RESTART THE API
NOW`. In terminal B, immediately:

```sh
kubectl -n huddle-go-dev rollout restart deploy/huddle-go-api
```

Expected, and what each outcome means:

- `PASS  interrupted` with a **named** outcome: a `TurnFailedError` with failure
  `interrupted`, or a `SessionEndedError` with status `interrupted`. That is the
  documented behaviour for a single-reply session when the server restarts
  (`client/structured.go`, `FailureInterrupted`).
- Then `PASS` for `providers`, `send`, `wait`, `structured` on a second,
  short run: the new pod serves a fresh send. That is the recovery check.
- `PASS  interrupted` saying "the turn completed": the model finished before
  the restart landed. Rerun and restart sooner. It is a pass of the check but
  not a measurement of an interruption, so do not record it as one.
- `FAIL  interrupted ... no named outcome`: the wait ended on something that is
  not a named failure (a transport error that outlasted the client's 30
  seconds of retries, a hang to the timeout, a 4xx). Record the text; it is a
  finding. `WaitForReply` retries network errors and 502, 503, 504 for 30
  seconds, doubling from 0.5s to 5s (`client/wait.go`).

**Wait for the rollout before the recovery run.** The check goes straight on
to the recovery send once the first turn settles, which can be while the new
pod is not ready. In terminal B run
`kubectl -n huddle-go-dev rollout status deploy/huddle-go-api` and let it
finish. The recovery run's `providers` and `send` also retry for up to 60
seconds (every 3s), so a pod that is a few seconds late does not fail the
check; one that is later than that does, and that is a finding.

Record: which outcome, how long the wait took, and how long the pod took to
become ready (the `rollout status` run above).

### 7. Optional: rehearse the drop and recreate

The prod cutover drops the database and recreates Redis (Part 4, step 4).
Dev is already empty, but running the same commands on dev checks that they
work before prod needs them. After it, sign in again (step 1) and note that
your old session is gone.

```sh
kubectl -n huddle-go-dev scale deploy/huddle-go-api --replicas=0
kubectl -n huddle-go-dev exec deploy/postgres -- psql -U huddle -d postgres \
  -c 'DROP DATABASE huddle WITH (FORCE)' -c 'CREATE DATABASE huddle OWNER huddle'
kubectl -n huddle-go-dev rollout restart deploy/redis
kubectl -n huddle-go-dev scale deploy/huddle-go-api --replicas=1
```

This scales the API back up because dev's current build is the one under
test. **Prod's version of this differs and must not scale up** (Part 4, step 4).
The database is `huddle`, the user `huddle` (`deploy/dev/postgres.yaml`). That
the official image trusts the local socket for `psql` inside the container is
**unverified**; if it asks for a password, stop and report rather than reading
the Secret. Redis has no persistence, so restarting it clears every session
(ADR section 5).

### 8. Dev rehearsal: done when

- the `deploy-dev` pipeline for the build under test is green (its `/health`
  and `/` smoke passed);
- step 4 printed `RESULT: PASS`;
- step 5 showed the old token refused and the new one passing;
- step 6 showed a named outcome and a clean recovery send;
- the results are recorded in IMM-2291, and this page is the consumer list and
  rollback record the issue asks for.

## Part 2: consumers of the production API

Found by searching code and docs, not by asking the running system.

**Method.** Searched everything under `/path/to/projects` (skipping
`node_modules`, `.git`, other agent worktrees and logs) for `huddle-go-api`,
`huddle-go-prod`, `huddle.immutablesoftware.dev`,
`huddle-dev.immutablesoftware.dev`, `huddle-go/client`, `hgo_`-prefixed token
strings, `HUDDLE_TOKEN` and `MODEL_BACKEND_TOKEN_HUDDLE`. The search can find
a client that is written down; it cannot find a script on another machine or a
token pasted somewhere else. Outside this repository the only hit is
**acme-app**; the `homelab` matches are unrelated (Woodpecker settings that
mention the repository). Positive control: acme-app's files were found by the
same patterns.

### acme-app (IMM-2148)

| | |
|---|---|
| What | The `huddle` model backend dialect (`internal/modelbackend/huddle.go`, migration `00046_model_backend_huddle.sql`) and the generic `huddle` pipeline step type (`internal/huddlestep`). Both use a vendored copy of this repo's `client/` (`internal/third_party/huddleclient`, tag v0.2.0, commit `545acad0`) |
| Endpoint | Prod's in-cluster Service, `http://huddle-go-api.huddle-go-prod.svc.cluster.local`, not the public host (Cloudflare challenges it) |
| Project | Acme-App, id `b15b55d1-a270-498f-999e-bb2edae43e23` |
| Provider | Llama.cpp, id `3b04a5e2-7440-4d63-97b5-a53ba44e4293`, model `qwen38-27b-general` |
| Where those are stored | A row of acme-app's own table `app.model_backend` (`endpoint`, `huddle_project`, `huddle_provider`, `credential_env`), assigned a model through `app.model_assignment` |
| Token | A project token of project Acme-App, role `Agent Client`. Named only: it lives in the SealedSecret `huddle-token` (namespace `acme-app`, key `MODEL_BACKEND_TOKEN_HUDDLE`), source `k8s/huddle-token-sealed.yaml` in the acme-app repo, injected into the API as env `ROLE_UP_MODEL_BACKEND_TOKEN_HUDDLE` by the chart (`huddle.tokenSecret`). Never read it |
| Calls | Part 3 |

### Any other token holder

None found in code or docs. The authoritative list is the tokens themselves:
`GET /api/v1/projects/{projectID}/tokens` (or each project's Tokens section)
lists every token with `name`, `role`, `status` and `last_used_at`, secret
never included. **Before the prod database is dropped (Part 4, step 3), list
the tokens of every prod project and record them.** A token with a recent
`last_used_at` that is not acme-app's is a consumer this search missed; reissue
it too, and add it here.

### Not API consumers

Browser sessions (everyone signs in again), and the harness pods, which dial
the API's hub on `HUDDLE_HUB_*` with a per-launch token and are recreated per
launch. Neither holds a project token.

## Part 3: acme-app's call shapes against current `main`

Compared on 2026-11-17 by reading code and `ui/openapi.json` at `877fd41`, not
by calling anything. **Result: the routes, the request bodies and the response
fields acme-app reads are all present and unchanged.**

How it was compared:

- acme-app's vendored client was diffed against `client/` on `main`
  (`git show origin/main:internal/third_party/huddleclient/<file>` against
  `client/<file>`, package clause aside). `async.go`, `events.go` and `log.go`
  are byte-identical. The other seven files differ in comments, new id checks
  (`ErrMissingID`, a client-side refusal of an empty id before anything is
  sent) and one new field, `View.Stopping` (IMM-2263). No path, query
  parameter, request field or JSON tag changed.
- The request bodies the client builds were checked field by field against
  `ui/openapi.json`: create has 11 properties and the client sends exactly
  those 11 (`attachments, harness, idempotency_key, message, model,
  output_schema, provider_id, single_reply, temperature, title, unattended`);
  a follow-up has 6 and the client sends exactly those 6.
- The response fields the client decodes were checked against the schemas:
  `ConversationMessage` has the same 17 properties the client's `SessionMessage`
  decodes; `Conversation` is a superset of `Session` (it adds
  `model`, `provider_id`, `provider_name`); `ProjectProviderChoice` and the
  events page match.

| acme-app calls (client method) | Route | Request body | Response fields read | On `main` |
|---|---|---|---|---|
| `SendMessage`, new session (every model call, and each `huddle` step) | `POST /api/v1/projects/{projectID}/conversations`, 201 | `message`, `output_schema`, `provider_id`, `model`, `single_reply: true`, `unattended: true`; the step type adds `idempotency_key` and optionally `temperature` | `conversation.id`, `message.prompt_id`, `message.queued`, `replayed` | present, same fields |
| `WaitForReply` | `GET /api/v1/projects/{projectID}/conversations/{conversationID}`, polled every 1s | none | `conversation.status`; per message `prompt_id`, `completed_at`, `success`, `failure`, `error`, `queued`, `structured_output` | present, same fields |
| `StopSession` (best effort, on an abandoned call) | `POST .../conversations/{conversationID}/stop` | none | `conversation.status` | present, same fields |
| Seal-time check (not at runtime) | `GET /api/v1/projects/{projectID}/providers` | none | `providers[].id/name/models`, `default` | present, same fields |

Error handling acme-app depends on, all still the server's behaviour per
`docs/sessions.md` and `client/docs/errors.md`: 408, 409, 429 and 5xx are
retryable; 401, 403, 404, 422 are not; `structured_output_invalid` and
`interrupted` turns are retryable; `unattended_tool` is not.

Things that changed on the server since v0.2.0 and are **not** wire changes,
listed so a surprise is traceable:

- A project named by slug resolves in one organization (the token's own for a
  project token, the `Huddle-Organization` header otherwise, and a caller with
  no single organization gets 400). acme-app names its project by id, which
  works anywhere, so it is unaffected.
- Idempotency keys are unique per sender (IMM-2218 follow-up), which only
  matters if two tokens send the same key.
- A temperature is refused with 422 on an Anthropic provider; acme-app's backend
  never sends one.
- `GET /api/v1/activity` now lists only what the caller reads (IMM-2251). acme-app
  does not call it, and a project token is refused 403 either way.

### Two things the ADR does not say, found while reading acme-app

1. **The ids in acme-app's `app.model_backend` row die with the database.**
   Section 5 says to reissue the token. But the row holds the **project id and
   provider id** (`huddle_project`, `huddle_provider`), and recreating the
   organization, project and provider in an empty database generates new ids. A
   reissued token alone would authenticate and then 404 on the project. Part 4,
   step 7 therefore updates the row too. The client accepts a project slug and a
   provider name as well as ids (`provider_id` "takes the name or the id",
   `docs/sessions.md`), so setting the row to the slug and the name makes
   the next recreate a token-only change.
2. **acme-app's token is 401 on dev.** Its header says so. That is correct
   isolation, and it means no dev run proves acme-app's own deployment: only this
   check does, with a token issued on dev.

## Part 4: the prod cutover (IMM-2292, what a human does)

Do this only after the dev rehearsal passed and the D3 soak is done (ADR
section 7, D3: three days on dev, with at least one real day of use). Choose a
moment with nothing running.

1. **Confirm the target and record the rollback target, before any drop.**
   - Target: the final `main` commit. Its `push` pipeline in Woodpecker must be
     green, which is what pushed `huddle-go-api`, `huddle-go-ui` and
     `huddle-go-harness-claude` at that sha. If the images are missing,
     `deploy-prod` refuses after the database is already gone, so check now.
   - Rollback: the image tag now serving prod,
     ```sh
     kubectl -n huddle-go-prod get deploy huddle-go-api -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
     ```
     whose tag is the previous commit sha. Write both shas in IMM-2292, and
     check the previous sha's images are still in the registry.
2. **Nothing in flight.** Check Activity (admin) shows no running turn, and tell
   acme-app's operator that model calls will fail with 401 or 404 until step 7.
3. **List what holds tokens.** For every prod project, list its tokens (name,
   role, `last_used_at`) and record them in IMM-2292: this is the consumer list
   of Part 2 as the database knows it.
4. **Drop and recreate. Do not scale the API back up.**
   ```sh
   kubectl -n huddle-go-prod scale deploy/huddle-go-api --replicas=0
   kubectl -n huddle-go-prod exec deploy/postgres -- psql -U huddle -d postgres \
     -c 'DROP DATABASE huddle WITH (FORCE)' -c 'CREATE DATABASE huddle OWNER huddle'
   kubectl -n huddle-go-prod rollout restart deploy/redis
   ```
   Redis is recreated so no old session resolves (ADR section 5). Stop there.
   Scaling the API back to 1 here would start the OLD build on the empty
   database, and it would migrate it with the old ledger before `deploy-prod`
   runs. Step 5's apply starts the API, because `api.yaml` says `replicas: 1`.
   **Prod is down from the scale to 0 until step 8 passes, and it has no
   backup** (accepted in the ADR: prod holds nothing to keep). Do not start
   this step until step 1 is complete.
5. **Fire `deploy-prod`** from the Woodpecker UI, a manual event on `main`,
   once the final commit's main push pipeline has finished deploying to dev,
   with the variable `DEPLOY_COMMIT=<final sha>` set in the "Run pipeline"
   dialog. It deploys the latest build that reached dev (IMM-2827), and
   `DEPLOY_COMMIT` makes it refuse before touching anything unless that build
   is the final commit. It refuses unless that commit's images exist, applies the
   manifests, and passes only when `/health` and `/` answer 200. The image
   migrates from empty through core and the app.
6. **Sign in** as yourself at `https://huddle.immutablesoftware.dev` (Admin by
   `HUDDLE_ADMIN_SUB` or the bootstrap). Recreate the organization, the provider
   (Llama.cpp, as acme-app uses it) and project **Acme-App** as in Part 1, step 2,
   and record the new ids.
7. **Issue and deliver acme-app's token.** Issue a token on the Acme-App project
   (role `Agent Client`). Then, in acme-app (its maintainer, outside this
   repository):
   - update its `app.model_backend` row to the new ids, or better to the
     project slug and provider name:
     ```sql
     UPDATE app.model_backend
        SET huddle_project = '<project id or slug>', huddle_provider = '<provider id or name>'
      WHERE name = 'huddle';
     ```
   - reseal `huddle-token` with the new secret and apply it, using
     `read -rs` for the value so it never lands in shell history, and commit
     the new `k8s/huddle-token-sealed.yaml` with its header comment updated;
   - restart acme-app's API so it reads the new variable (env is read at start;
     whether acme-app caches its backend rows is unverified, so restart anyway).
8. **Smoke.** `/health` and `/` (the step did them). Then, from a pod or
   port-forward that reaches prod, the client check with the new token:
   ```sh
   # terminal A: keep this running
   while true; do kubectl -n huddle-go-prod port-forward svc/huddle-go-api 8080:80; sleep 1; done
   # terminal B, from the repository root
   read -rs HUDDLE_TOKEN && export HUDDLE_TOKEN   # paste the new secret, Enter
   HUDDLE_URL=http://127.0.0.1:8080 HUDDLE_PROJECT=<id> HUDDLE_PROVIDER=<id> \
   HUDDLE_MODEL=qwen38-27b-general go run ./cmd/huddle-client-check
   ```
   Then one real acme-app model call (any pipeline step that uses the `huddle`
   backend). Both must succeed before the cutover is called done.

9. **Leftover volumes and pods.** The dropped database no longer references the
   old projects' `project-<uuid>-files` and `project-<uuid>-sessions` claims, or
   any harness pods, in `huddle-go-prod-agents`. They are harmless but orphaned,
   and a new project gets fresh claims. List them, then delete by hand or leave
   them:
   ```sh
   kubectl -n huddle-go-prod-agents get pvc,pods
   kubectl -n huddle-go-prod-agents delete pod <name>   # then, once nothing mounts it
   kubectl -n huddle-go-prod-agents delete pvc <name>
   ```
   The same applies to `huddle-go-agents` on dev after the Part 1 step 7
   rehearsal. Claims are not data anyone needs once the database is gone, but
   look at what each holds before deleting, since a delete cannot be undone.

Say which environment each claim reached: "merged, on dev" is not "live in
prod".

## Part 5: rollback

Nothing is kept across the cutover, so there is no restore. Rolling back is
the cutover again with the old build (ADR section 6.4):

1. Re-run the **previous sha**'s `main` push pipeline (recorded in Part 4,
   step 1) and wait until its `deploy-dev` is green: that rebuilds its images
   if they are gone and makes it the recorded build. It also puts dev back on
   the old build, and migrations only go forward, so check `db/migrations`
   between the two commits first. **Then** scale the API to 0, drop and
   recreate the database and restart Redis (Part 4, step 4, same commands),
   **without scaling back up**, and fire `deploy-prod` with
   `DEPLOY_COMMIT=<previous sha>` (IMM-2827). It refuses unless the recorded
   build is that sha, and `DEPLOY_COMMIT` is what lets it move prod backwards;
   the log says `rolling prod back`. If dev must not go back, use the hand
   path in `deploy/prod/README.md`, "Rolling back" instead. Its apply starts the
   API. Scaling up first would start the NEW build on the empty
   database and migrate it with the new ledger. Prod is down from the scale
   to 0 until the smoke passes, with no backup.
2. Sign in, recreate the organization, provider and project, and **reissue
   acme-app's token a second time**: tokens issued by the new build do not
   exist in the recreated database.
3. Update acme-app's row and secret again (Part 4, step 7). The ids changed
   again unless the row uses the slug and name.
4. Run the client check and one acme-app call, as in step 8.

Rolling forward after a failed first attempt is the same procedure with the
newer sha. A rollback signs everyone out, and model calls from acme-app fail
(401 or 404) from step 4 until step 3 is finished, so keep that window short.

## What is not verified

- Everything in Parts 1, 4 and 5 has not been run.
- The provider `base_url` and credential in Part 1, step 2.
- That `psql` over the container's local socket needs no password.
- Whether Cloudflare's bot check challenges a direct call to the public host (Access itself no longer does, IMM-2936).
- Whether acme-app caches `app.model_backend` rows between restarts.
- The Part 3 comparison is by reading. The client check run in Part 1 is the
  test of it.
