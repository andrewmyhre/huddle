# The harness as a self-contained CLI (IMM-3085)

Spike for epic IMM-3084. Status: measured on one machine (Debian glibc, x64, no Docker), no in-cluster turn was run (the turn below is simulated). Nothing here changes how production builds or runs the harness. **Update (IMM-3087):** the kube driver now injects the harness at launch for toolbox images, see *Injection (IMM-3087)* at the end.

## Goal

The harness stops being the base image of sandbox images. It is packaged as one directory, `/harness`, copied by an init container into a read-only `emptyDir`. Criterion 1 of the epic: it runs with its own `node` and the Agent SDK native binary, and uses nothing from the toolbox image but glibc.

**This conflicts with criterion 1 as written.** The recommended tarball (Node) also needs `libstdc++6` and `libgcc-s1` from the toolbox. Only the Bun variant meets the criterion literally. Proposed contract change: toolboxes must provide `libstdc++6` and `libgcc-s1`, which `debian:bookworm-slim` does (unconfirmed here, no Docker: check with `ldd` in the image).

## How the SDK finds its binary

`@anthropic-ai/claude-agent-sdk` 0.3.322 is JS (`sdk.mjs`) that spawns a native Claude Code binary (342 MiB, `2.1.322`). The binary ships in a per-platform package, `@anthropic-ai/claude-agent-sdk-linux-x64` (glibc) or `-linux-x64-musl`, which pnpm installs as dependencies of the SDK.

- If `Options.pathToClaudeCodeExecutable` is set, the SDK spawns that path and does no lookup.
- If not, it resolves the platform package from `import.meta.url` of `sdk.mjs` (glibc package first). That only works with a `node_modules` tree beside the code. A single-file build has none, and a bundler turns `import.meta.url` into a build-time path, so the lookup either fails or silently points at the build machine.
- The harness did not set the option. `loginMain.ts` `bundledCli()` resolved the same package for login mode.
- The native binary is itself a compiled executable: it needs only glibc (`ldd`: libc, libm, libdl, libpthread, librt) and no `node`. The SDK spawns it directly.

The spike adds `src/cliPath.ts`. `packagedCli()` returns `HUDDLE_CLAUDE_CLI` if set, else a file `claude` beside an executable named `huddle-harness`, else undefined (then nothing changes: the SDK resolves it as before). `runner.ts` passes it as `pathToClaudeCodeExecutable` and `bundledCli()` returns it first. Both are no-ops for the current image (its node is `/usr/local/bin/node`). Also added: `huddle-harness --version`, which needs no launch environment and prints the SDK version, node version and resolved CLI path (the SDK version reads `unknown` in bundles, except the SEA build, which found the build machine's path: do not trust that and embed the version at build time if it matters).

## Options compared

All sizes are MiB (1 MiB = 2^20 bytes); the original figures did not state a unit, and the totals here are recomputed from the component sizes. All three bundle `src/main.ts` with `bun build` (375 modules, 3.1 MiB). Bun 1.4.5, Node 22.23.4 (same as the current image).

| | Tarball (own node + bundle) | Node SEA | `bun build --compile` |
|---|---|---|---|
| Entry | `bin/node lib/main.mjs`, or a 3-line `sh` launcher named `huddle-harness` | one file `huddle-harness` | one file `huddle-harness` |
| Runtime | Node 22.23.4, same as production | Node 22.23.4, same | **Bun 1.4.5** (reports node v26.3.0 compat) |
| Harness binary size | node 125 MiB + 3 MiB JS = 128 MiB | 128 MiB | 112 MiB |
| Plus `claude` (all three) | 342 MiB | 342 MiB | 342 MiB |
| Total | 470 MiB | 470 MiB | 454 MiB |
| `--version` startup, mean of 10, `env -i` | 368 ms (through the `sh` launcher, not the recommended exec form; the exec form was not remeasured and should be slightly faster) | 349 ms (direct) | 301 ms (direct) |
| Needs besides glibc | `libstdc++.so.6`, `libgcc_s.so.1` | same | none (libc, libm, libdl, libpthread only) |
| Simulated turn (see below) | passed | passed | passed |
| Build tooling | bun (bundler only), node | bun, node, `postject` (npm) | bun |
| Main risk | the launcher needs `/bin/sh` (avoidable, below) | Node 22 SEA is "active development"; CJS only (ESM bundle converted); `import.meta.url` is rewritten to a build path | runtime is not the one the 1200 tests and production use; gRPC over `node:http2` runs on Bun's reimplementation |

Compressed sizes were not measured (no `zstd` here). The 342 MiB native binary is 73% of the node and SEA totals (75% of Bun's), so the choice moves the total by 16 MiB at most: choose on risk, not size.

## Recommendation: tarball layout, exec form

`/harness/bin/node`, `/harness/lib/main.mjs`, `/harness/claude`, run as `["/harness/bin/node", "/harness/lib/main.mjs"]` with `HUDDLE_CLAUDE_CLI=/harness/claude`. This needs no shell and no launcher, so the `sh` risk goes away; keep `/harness/huddle-harness` (the launcher) only as a convenience for a human. Reasons:

- The runtime is the Node the harness is tested on, with the tested dependencies. Bun is rejected for now: faster and with fewer library needs, but a different runtime under the gRPC stream, `AbortSignal`, `child_process` and `http2` code is a regression risk that a spike cannot clear.
- SEA gives a true single file at the same size and speed. It is the upgrade path if one file matters: it works today, but Node marks it experimental in 22, and the bundle must be CJS. If criterion 1 is read as "exactly one executable", take SEA, not Bun.

## Placement by the init container

`deploy/harness-cli.Dockerfile` builds `/harness` and ends in `busybox:1.37-glibc` (pinned by digest, as is the node build stage) so the init container has `cp` and `sh`. The glibc busybox is a dynamic ~4 MiB image with a real `/bin/cp`; scratch has no copy tool, and a static busybox would only add a second source to pin.

CI builds it (IMM-3086): the `build-harness-cli` step in `.woodpecker.yml` pushes `huddle-go-harness-cli:<commit>`, records its digest in `.harness-cli-image-digest`, and `deploy-dev` renders the digest into `HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE` in `charts/huddle/templates/api.yaml`, then records it as `cli` in the `huddle-go-image-digests` ConfigMap. `deploy-prod` reads `cli` from that record: a record without it is skipped (no CLI image is rendered or checked), and a present value is validated as a whole digest and checked in the registry, then `charts/huddle/templates/api.yaml` is rendered. The server does not read the setting yet: IMM-3087 consumes it (and adds it to `settings/settings.go`, which is why it is not there now).

Image layout, all root-owned and not writable by others: `/harness/huddle-harness` (entry, an `sh` launcher: `exec /harness/bin/node /harness/lib/main.mjs "$@"` with `HUDDLE_CLAUDE_CLI` defaulting to `/harness/claude`), `/harness/bin/node`, `/harness/lib/main.mjs`, `/harness/claude`, and `/harness/agent-docs/` (`agentdocs/pages`). The kube driver runs `/harness/huddle-harness`. The harness still reads the docs from `/usr/share/huddle/agent-docs` (`sessionContext.ts`, `agentdocs.Dir`), so IMM-3087 must symlink or bind that path to `/harness/agent-docs`, or change those constants. The bundler is Bun 1.4.5 with the release zip checked against a pinned sha256: esbuild is not in the harness lockfile (vitest brings rolldown), so it could not replace it without a new dependency. The image has not been built by a person (no Docker here): the first CI run is its first build. The pod spec:

```yaml
initContainers:
  - name: harness-cli
    image: <registry>/huddle-go-harness-cli:<tag>   # by digest
    command: ["cp", "-R", "/harness/.", "/mnt/harness/"]
    volumeMounts: [{ name: harness, mountPath: /mnt/harness }]
volumes: [{ name: harness, emptyDir: {} }]
containers:
  - volumeMounts: [{ name: harness, mountPath: /harness, readOnly: true }]
```

Notes: `cp -R` keeps the executable bits (`cp -a` would also try to keep root ownership, which busybox refuses as uid 10001). The copy is 470 MiB per pod start, to node disk (or `medium: Memory`, which would count against the pod's memory limit: do not). The sandbox runs as uid 10001; `cp` as root then leaves files `0755` root-owned, which is fine read-only. The pod admission policies in `charts/huddle-platform/templates/agents-policy.yaml` allow only `emptyDir`, `configMap`, `secret`, `projected` and `downwardAPI` besides claims, and a harness pod's images by repository, so the init container needed an admission change. That is done (IMM-3088), in the dev and prod renders of `charts/huddle-platform/templates/agents-policy.yaml`, `huddle-go-api-harness-pods`:

- at most one init container, named `harness-cli`, from a catalog image under `variables.prefix` by `@sha256:` digest (a tag is refused), mounting only the `harness` volume;
- init containers are held to the agent container's security context, cpu and memory limits and env rules (uid not 0, non-root, no privilege, no escalation, read-only root, all capabilities dropped);
- the `harness` volume must be an `emptyDir`, and every agent container must mount it `readOnly` (only the init container writes it);
- the agent `command` is allowed only as `/harness/bin/node` (any arguments), and only with the `harness-cli` init container and the read-only `harness` mount at `/harness`. Restricting it is safe: stock pods set no command, the driver is the only caller, and `/harness` is read-only and filled by a digest-pinned image, so the binary cannot be swapped. Any other command, such as a shell, is refused.

Stock pods (no init container, no `harness` volume, no command) are admitted as before. `TestAgentsPolicyInjectedHarness` covers it.

## What was verified here

Linux x64 glibc host, no Docker, so no `debian:bookworm-slim` test. Instead, in a clean directory, `env -i PATH=/usr/bin:/bin NODE_PATH=`, with the repository's `node_modules` moved away during the `--version` runs:

- `huddle-harness --version` exits 0 for all three, printing the CLI path beside the binary. The native binary runs (`claude --version` is `2.1.322 (Claude Code)`).
- With no launch environment each exits 1 naming the missing `HUDDLE_HUB_ADDR`, `HUDDLE_HUB_TOKEN`, `HUDDLE_LAUNCH_ID`.
- A simulated turn on each (a fake HarnessHub and a fake API, not in-cluster): a fake HarnessHub (connect over cleartext HTTP/2) sent `Attached`, took `Hello`, sent one `Prompt`, and got `TurnCompleted success=true`; the SDK spawned the packaged native binary, which talked to the repository's probe `fake-api.mjs`. Scripts are in the spike's working tree, not committed.
- `pnpm typecheck` passes. The full vitest run has 3 failures, in `fresh.test.ts`, which fail the same way on `main` without these changes.
- The build script ran for all three variants.

## Not verified

- Startup numbers for the exec form of the tarball.
- `debian:bookworm-slim` itself. The node and SEA builds need `libstdc++6` and `libgcc-s1`, which that image normally has as apt dependencies: confirm with `ldd` in the image. Bun needs only libc.
- A real HarnessHub (TLS, auth, long streams), a real model call, dev admission and the init container copy, and the cold start cost of copying 470 MiB.
- Behavior of the packaged harness for repo clone, worktrees and `git`/`curl`.
- The musl binary is dropped, so an Alpine toolbox is not supported.

## What the harness needs from the toolbox

Each is a follow-up for the injection issue IMM-3087, either as a toolbox contract item or by carrying it in `/harness`:

- `git` (repo clone and worktrees; per `deploy/harness-claude.Dockerfile`).
- `curl`.
- The agent docs, `agentdocs/pages`, which the current Dockerfile copies to `/usr/share/huddle/agent-docs`. They are not in the artifact yet.
- The system prompt path, which points at those docs and must change with them.

## CLI path validation

`HUDDLE_CLAUDE_CLI` names a binary that is spawned with the harness's credentials, so `packagedCli()` validates it and throws `CliPathError` (no silent fallback) unless the value is absolute, resolves with `realpath` under `/harness/` (`HARNESS_PREFIX`, the epic's read-only mount; injectable for tests), and is a regular file with an exec bit. The `claude` beside `huddle-harness` gets the same checks, with the executable's real directory as the prefix. With neither set, it returns undefined as before. `huddle-harness --version` uses the same resolution and exits 1 on a bad path.

## Risks

1. Pod start copies 470 MiB. Consider a node-local cache or a hostPath-free alternative (an image volume, `volumes[].image`, in newer Kubernetes) before this is a default.
2. libstdc++ for node variants on a minimal toolbox.
3. SDK and native binary versions must stay paired: the build takes the binary from the lockfile's SDK, never separately.
4. The SDK version reads `unknown` in bundles; embed it at build time.
5. `import.meta.url` in a bundle points at the build path. Nothing in the harness should resolve files through it; the packaged mode sets the CLI path explicitly for this reason.

## What the dev turn test needs

1. Take the image CI built and pushed (`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE`), and add the init container and volume to a dev launch (plus the admission changes above).
2. Start a sandbox on `debian:bookworm-slim` with `/harness` mounted read-only, command as in the recommendation, the usual launch environment.
3. Check it Attaches (Hello reaches HarnessHub), complete one turn, then a turn with a tool call, an interrupt, and a clone and a worktree.
4. Compare the first-turn latency with the current image, including the init copy.

## Files

- `harnesses/claude/scripts/package-cli.sh <bun|sea|tarball> <outdir>`: builds one variant.
- `harnesses/claude/src/cliPath.ts` (+ test), small edits in `runner.ts`, `loginMain.ts`, `main.ts`.
- `deploy/harness-cli.Dockerfile`, built by the `build-harness-cli` step (IMM-3086).

## Injection (IMM-3087)

Done: the kube driver injects the harness when the launch carries a harness CLI image (`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE`) and the session's catalog image is marked `toolbox`. Since IMM-3112 there is no marker: every catalog image but the stock one is injected, and the `toolbox` column is unused until a later release drops it. A catalog image must be glibc based (with `libstdc++6` and `libgcc-s1`), since the injected node and Claude binary are glibc-linked. The init container is named `harness-cli` (the agent container is `harness`, and names are unique across both kinds), runs `cp -R /harness/. /mnt/harness/` into an emptyDir, and the agent container mounts it read-only at `/harness` and runs the exec form of the recommendation, `/harness/bin/node /harness/lib/main.mjs`, with `HUDDLE_CLAUDE_CLI=/harness/claude`. The launch records the CLI image per session and a resume reuses it. Details: `docs/harness-images.md`, *The harness injected at launch*.

The init container copies as uid 10001 (the toolbox contract's security context), so it runs `cp -R`, not `cp -a`: `-a` tries to keep root ownership and fails as non-root. Open: the agent docs are not in `/harness` yet. Admission is IMM-3088.
