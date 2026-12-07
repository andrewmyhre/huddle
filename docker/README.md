# Agent images

Each folder here is one agent image type: a Dockerfile layered on the stock Claude harness image, which adds the tools a kind of task needs. You build and push them; the image catalog (IMM-2481) lets a project allow them and a session pick one.

| folder | image | for |
|---|---|---|
| `coding/` | `huddle-go-harness-coding` | writing code and running tests: git, Go, Python with uv, Node with pnpm, yarn and TypeScript, build tools, AWS CLI, kubectl, helm, gh, database clients, and the issue-flow scripts (IMM-2856, renamed IMM-2884; `docs/issue-flow.md`) |
| `media/` | `huddle-go-harness-media` | audio, video and images: ffmpeg, sox, ImageMagick, mediainfo, exiftool, flac, lame, opus, mkvtoolnix, chromaprint, beets, yt-dlp, mutagen |
| `browser/` | `huddle-go-harness-browser` | reading websites like a person: Playwright (Node and Python) with Chromium and Noto fonts (CJK, emoji), and the `browse` CLI (`open`, `back`, `scroll`, `snapshot`, `text`, `screenshot`, `go`, `search`, `press`, `fill`, `select`). `go` follows only a real http(s) link and `search` fills only a search box; `press`, `fill` and `select` are the verbs that should prompt. No stealth, fingerprinting or CAPTCHA solving. `docker/browser/smoke/smoke.sh` is the offline smoke test |
| `ops/` | `huddle-go-harness-ops` | cluster and infrastructure: kubectl, helm, kustomize, k9s, argocd, flux, sops, age, kubeseal, terraform, AWS CLI, gh, yq |

## Build and push

```sh
docker/build.sh coding                      # on the stock image prod runs
docker/build.sh coding 192.168.77.10:30500/huddle-go-harness-claude:<sha>
```

The script builds `docker/<type>/Dockerfile` with `HARNESS_IMAGE` set to the stock image, pushes `192.168.77.10:30500/huddle-go-harness-<type>:<UTC timestamp>`, and prints the digest-pinned reference (`...@sha256:...`) to add to the catalog. A custom image is built `FROM` a pinned stock image and keeps that harness for its life: a session on it, and every resume of one (IMM-2483), runs that harness even after a deploy moves the stock image on. So after a prod deploy that changes the harness, rebuild each type with `docker/build.sh`, add the new digest (or point the catalog row at it), and let new sessions pick it up; existing sessions keep the digest they started on. The stock image itself follows every deploy.

CI rebuilds every folder here on each push to `main` (IMM-3053), on that commit's stock harness, and pushes `huddle-go-harness-<type>:<commit>` and the floating `huddle-go-harness-<type>:main` (IMM-3109). A catalog entry is named for the tag (`<registry>/huddle-go-harness-<type>:main`) and stays on its digest until an Admin presses Update to latest; `docker/build.sh` is for a one-off build. Adding a folder with a `Dockerfile` adds a type on the next push, and a folder name must be lowercase letters, digits and single hyphens. See `docs/harness-images.md`.

## The harness contract

A Dockerfile here must keep these, or sessions on the image fail to start or misbehave:

- `FROM` the stock harness image (the `HARNESS_IMAGE` build argument), never another base. The harness code and its entrypoint come from it.
- No `ENTRYPOINT` or `CMD`.
- End with `USER 10001:10001` and `WORKDIR /workspace`. Install as root before that.
- The pod's root filesystem is read-only. Only `/workspace` (the project's files), `/sessions` (persistent per project, and `HOME` is `/sessions/home`) and `/tmp` are writable, so caches and user installs belong under `HOME`, and anything a tool downloads on first use should be fetched at build time instead.
- No credentials in the image. AWS keys, a kubeconfig or a GitHub token go in the project's secrets, which reach the agent as environment variables and are redacted in output.

At runtime an agent reaches only the model API and the cluster Services on its project's allow-list (the Network tab). Public hosts are not reachable yet (ADR 0002, D2), so `pip install`, `go get`, `npm install` or `aws` calls from a session fail until they are. Bake what a task always needs into the image.

## Adding a type

Copy `coding/` to a new folder, trim or extend it, and add a row to the table above. The folder name becomes the image name `huddle-go-harness-<type>`, which keeps it under the catalog's allowed prefix.

## The browser image: what the free verbs can still do

`browse` is at `/opt/huddle-browser/browse` (root-owned, not writable by uid 10001); the permission rules for its safe verbs match that absolute path only, because `/sessions/home/.local/bin` comes first on PATH and an agent can write there. The `/usr/local/bin/browse` link is for convenience and its calls prompt. Residual risks of the verbs that need no prompt, stated plainly:

- `go` follows any plain GET link. On some sites that link can add to a cart, log out or confirm something.
- `open` and `go` reach whatever the pod's egress allows, including cluster Services on the allow-list.
- A URL can carry data out: the agent can put text it has read in a query string and `open` it.
- `search` sends Enter to a search box. With an enclosing form it must be a GET form with no other editable field; with no form, what Enter does is up to the page's own script.
- Chromium runs with `--no-sandbox` (a non-root pod has no user namespaces); the pod is the isolation boundary.
