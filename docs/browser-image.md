# The browser image

IMM-2923 (epic IMM-2919). The agent image `huddle-go-harness-browser` (`browser/` in [huddle-containers](https://github.com/andrewmyhre/huddle-containers), IMM-3091) lets an agent read websites the way a person does: Playwright with Chromium, Noto fonts, and a `browse` CLI. The agent drives it from the shell. There is no MCP server in the pod.

## 1. What it is and when to use it

Use it when a task needs a real web page: reading a product price, checking a status page, following a link on a site that does not offer an API. Do not use it for work that has an API or a feed; `curl` through an allowed host or an MCP server is simpler.

See the huddle-containers README for the image contract and the table of agent images.

## 2. How a project uses it

1. **The Admin adds the image to the catalog** with `POST /api/v1/admin/images`, `HarnessImages: Create`. Set `memory_limit` to about `3Gi`: Chromium is larger than the default 2Gi pod limit. The image is registry `192.168.77.10:30500` (the default), name `huddle-go-harness-browser` and tag `main` (IMM-3109, IMM-3113); leave the reference out to start at its current digest, or give the digest that huddle-containers' `build.sh browser` prints (`192.168.77.10:30500/huddle-go-harness-browser@sha256:<64 hex>`). See `docs/harness-images.md`.
2. **The project allows the image** with `POST /api/v1/projects/{projectID}/images` (`ProjectImages: Create`), then picks it as the default if sessions should use it.
3. **The project turns its internet switch on** with `POST /api/v1/projects/{projectID}/egress/internet` (`ProjectEgress: Create`), or on the Network tab. Without it the browser cannot reach any site. See `docs/roles.md` and `docs/harness-runtime-kubernetes.md`.

## 3. The verbs

Always call the CLI by its absolute path, `/opt/huddle-browser/browse`. A bare `browse` resolves through `PATH`, which starts with a directory the agent can write to, and the permission rules match only the absolute path.

| verb | prompts the owner | why |
| --- | --- | --- |
| `open <url>`, `back`, `scroll`, `snapshot`, `text`, `screenshot <path>` | no | reading and moving around |
| `go <ref>` | no | follows only a real `<a href>` (http or https) |
| `search <ref> <text...>` | no | fills only a real search box, and only in a plain GET form |
| `press <ref>` | yes | buttons: add to cart, sign in, submit, buy |
| `fill <ref> <text...>` | yes | other form fields |
| `select <ref> <option...>` | yes | other form fields |

The free verbs have install-tier allow rules (migration `000072_browse_install_rules.sql`, mirrored in `server/browserules.go`), so no project adds them by hand. `press`, `fill` and `select` have no rule, so each call asks the owner. The split exists because reading cannot change anything, while those verbs can place an order or submit a form. The skill also forbids checkout and payment.

## 4. Signing in

Passwords go through `fill` only, from a project secret the user named. The secret reaches the session as an environment variable, and the agent passes the variable, never the value: `/opt/huddle-browser/browse fill 7 "$SHOP_PASSWORD"`. The shell expands it, so the password never appears in the transcript or in the permission prompt, which shows the command as written. Because `fill` is a prompting verb, the owner is asked before each entry.

## 5. What it deliberately does not do

No stealth plugins, no fingerprint spoofing and no CAPTCHA solving. The browser uses a normal headless Chromium user agent, locale and timezone, a persistent profile under `/sessions/home/.browser`, and ordinary pacing. That is the whole of "like a person". Spoofing is not a feature we add, because it exists to get past a site's own decision that an automated client is not welcome. If a site challenges or blocks the agent, the agent stops and tells the user.

## 6. Residual risks

The free verbs carry risks that the prompt split does not remove, such as `go` following a link that adds to a cart and a URL carrying data out. See [the browser section of the huddle-containers README](https://github.com/andrewmyhre/huddle-containers#the-browser-image-what-the-free-verbs-can-still-do).

## 7. The skill

The skill is `browser/skills/web-browsing/SKILL.md` in huddle-containers. It is not on `main` yet, so this section describes the upload once it lands. Upload it the way `docs/issue-flow.md` describes the issue-flow skill: zip the folder, then send it as a multipart `bundle` field from a signed-in session (API tokens are refused).

```sh
cd browser/skills && zip -r /tmp/web-browsing.zip web-browsing   # in a huddle-containers checkout
curl -b <session cookie> -F bundle=@/tmp/web-browsing.zip https://<host>/api/v1/orgs/<orgID>/skills        # organization tier
curl -b <session cookie> -F bundle=@/tmp/web-browsing.zip https://<host>/api/v1/projects/<projectID>/skills # project tier
```

An organization upload needs Organization Admin, a project one Project Manager. See `docs/skills.md`.
