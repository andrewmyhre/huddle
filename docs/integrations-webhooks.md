# Integration webhooks

The shared inbound route of the Integration framework (IMM-2997, ADR 0004
section 4). This page records how the route behaves and what Cloudflare does to
it.

## The route

`POST /api/v1/integrations/{kind}/events`, registered `Public` (GitHub and
Slack sign with their own scheme and hold no Huddle token). The handler is
`server.IntegrationEventsAPI`; everything the Guard would have done, it does in
this order:

1. Refuse a body over 1 MiB with 413 (`http.MaxBytesReader`, plus a check of a
   declared `Content-Length`). The body is read as raw bytes and not parsed.
2. `EventReceiver.Verify` checks the signature with no organization looked up.
   GitHub's webhook secret is install-level, so the receiver holds it and the
   core passes an empty `Config`. A bad or missing signature is 401.
3. A verified event is routed by the installation id (GitHub) or team id
   (Slack) it carries, through the partial unique indexes of migration 000086.
   An id nobody bound, or a disabled integration, is the same 401 with the same
   body as a bad signature, so the route does not say which installations
   exist.
4. The delivery is claimed in `integration_event_seen (kind, organization_id,
   delivery_key, claimed_at, done_at)`. The organization is in the key because
   Slack Connect can send one event id to several workspaces of the same app.
   - A new key is claimed and handled; on success `done_at` is set.
   - A key that exists and is `done` is a replay: 200, no work.
   - A key that exists, is not done and was claimed less than
     `IntegrationEventClaimStale` (2 minutes) ago is in flight: 200, no work.
   - A key that exists, is not done and was claimed longer ago is a handler
     that died (a pod killed mid-handle); the redelivery re-claims it
     (`UPDATE ... WHERE done_at IS NULL AND claimed_at < now() - window`, rows
     affected decides) and handles it.
   - If `Handle` returns an error the claim is deleted and the route answers
     500, so the provider's redelivery runs at once.

   **Delivery is therefore at-least-once, and `EventReceiver.Handle` must be
   idempotent.** Rows older than 7 days are deleted hourly
   (`IntegrationEventsAPI.Sweep`). Seven days deliberately deviates from the
   ADR's 24 hours: it covers GitHub's redelivery window, so a late manual
   redelivery is still recognised as a replay.

Open point for the Slack story: Slack's signing secret is per organization, so
it needs candidate rows found before verification. `EventReceiver.Verify`
takes one `Config` and this story passes an empty one, so that story must add
the smallest hook it needs (for example an optional method returning the team
id from the unparsed envelope). Nothing here blocks it.

## Cloudflare measurement (2026-12-04)

Question (ADR 0004 section 4.2, `docs/cutover.md`): does Cloudflare's bot check
challenge GitHub or Slack deliveries to the public host?

The route is not deployed before this merge, so the measurement uses an
equivalent request to the dev host, whose edge settings the framework route
will share. The origin has no such route yet (a 404 or 401 from origin would
also be fine); what matters is whether the request reaches the origin at all.

```sh
H=https://huddle-dev.immutablesoftware.dev/api/v1/integrations/github/events
for ua in "GitHub-Hookshot/abc123" "Slackbot 1.0 (+https://api.slack.com/robots)" "curl-baseline/1"; do
  curl -sS -o /dev/null -D - -X POST -H "User-Agent: $ua" -H 'Content-Type: application/json' \
    -H 'X-GitHub-Event: ping' -H 'X-GitHub-Delivery: 00000000-0000-0000-0000-000000000000' \
    -H 'X-Hub-Signature-256: sha256=00' -d '{"zen":"test"}' "$H"
done
curl -sS -o /dev/null -D - https://huddle-dev.immutablesoftware.dev/api/v1/health
```

Run from the build host at 2026-12-04 04:01 UTC (a residential egress address,
not a GitHub or Slack one).

| request | status | `cf-mitigated` | `server` | body |
|---|---|---|---|---|
| POST, `GitHub-Hookshot/abc123` | 403 | `challenge` | `cloudflare` | "Just a moment..." HTML |
| POST, Slackbot user agent | 403 | `challenge` | `cloudflare` | "Just a moment..." HTML |
| POST, `curl-baseline/1` | 403 | `challenge` | `cloudflare` | "Just a moment..." HTML |
| GET `/api/v1/health` | 403 | `challenge` | `cloudflare` | (headers only) |

**Result: from this IP, for these three user agents, the edge challenges
every request, including webhook-like ones.** Each response carries `cf-mitigated: challenge` and a `cf-ray`, so it
came from Cloudflare and never reached the origin. A webhook delivery
cannot solve a managed challenge, so as things stand **GitHub and Slack
deliveries to the public host would be refused at the edge**.

What this does and does not show:

- The user agent made no difference among the three tried. It also
  challenged `/api/v1/health`, so it is not specific to POST or to this path.
- The source address is not GitHub's or Slack's. Cloudflare treats some
  providers' published address ranges and "verified bots" differently, so a
  real GitHub redelivery may behave differently. That is unmeasured here; the
  ADR's "measure with a GitHub redelivery" is still open and is the decisive
  test once the route is deployed.
- No Cloudflare setting was changed. If the redelivery is challenged too, the
  owner's options are a WAF skip rule for `/api/v1/integrations/*/events`
  scoped to the provider's address ranges or to the signature header's
  presence, or Slack Socket Mode (ADR 4.3), which needs no public route; GitHub
  has no equivalent.
