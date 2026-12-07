# The harness as a self-contained CLI (IMM-3085)

Spike for epic IMM-3084. Status: measured on one machine (Debian glibc, x64, no Docker), the in-cluster turn is not run. Nothing here changes how production builds or runs the harness.

## Goal

The harness stops being the base image of sandbox images. It is packaged as one directory, `/harness`, copied by an init container into a read-only `emptyDir`. Criterion 1 of the epic: it runs with its own `node` and the Agent SDK native binary, and uses nothing from the toolbox image but glibc.

## How the SDK finds its binary

`@anthropic-ai/claude-agent-sdk` 0.3.322 is JS (`sdk.mjs`) that spawns a native Claude Code binary (342 MB, `2.1.322`). The binary ships in a per-platform package, `@anthropic-ai/claude-agent-sdk-linux-x64` (glibc) or `-linux-x64-musl`, which pnpm installs as dependencies of the SDK.

- If `Options.pathToClaudeCodeExecutable` is set, the SDK spawns that path and does no lookup.
- If not, it resolves the platform package from `import.meta.url` of `sdk.mjs` (glibc package first). That only works with a `node_modules` tree beside the code. A single-file build has none, and a bundler turns `import.meta.url` into a build-time path, so the lookup either fails or silently points at the build machine.
- The harness did not set the option. `loginMain.ts` `bundledCli()` resolved the same package for login mode.
- The binary is itself a compiled executable: it needs only glibc (`ldd`: libc, libm, libdl, libpthread, librt) and no `node`. The SDK spawns it directly.

The spike adds `src/cliPath.ts`. `packagedCli()` returns `HUDDLE_CLAUDE_CLI` if set, else a file `claude` beside an executable named `huddle-harness`, else undefined (then nothing changes: the SDK resolves it as before). `runner.ts` passes it as `pathToClaudeCodeExecutable` and `bundledCli()` returns it first. Both are no-ops for the current image (its node is `/usr/local/bin/node`). Also added: `huddle-harness --version`, which needs no launch environment and prints the SDK version, node version and resolved CLI path (the SDK version reads `unknown` in bundles, except the SEA build, which found the build machine's path: do not trust that and embed the version at build time if it matters).

## Options compared

All three bundle `src/main.ts` with `bun build` (375 modules, 3.1 MB). Bun 1.4.5, Node 22.23.4 (same as the current image).

| | Tarball (own node + bundle) | Node SEA | `bun build --compile` |
|---|---|---|---|
| Entry | `bin/node lib/main.mjs`, or a 3-line `sh` launcher named `huddle-harness` | one file `huddle-harness` | one file `huddle-harness` |
| Runtime | Node 22.23.4, same as production | Node 22.23.4, same | **Bun 1.4.5** (reports node v26.3.0 compat) |
| Harness binary size | node 125 MB + 3 MB JS | 128 MB | 112 MB |
| Plus `claude` (all three) | 342 MB | 342 MB | 342 MB |
| Total | 449 MB | 449 MB | 434 MB |
| `--version` startup, mean of 10, `env -i` | 368 ms (through `sh`) | 349 ms | 301 ms |
| Needs besides glibc | `libstdc++.so.6`, `libgcc_s.so.1` | same | none (libc, libm, libdl, libpthread only) |
| Fake turn (see below) | passed | passed | passed |
| Build tooling | bun (bundler only), node | bun, node, `postject` (npm) | bun |
| Main risk | the launcher needs `/bin/sh` (avoidable, below) | Node 22 SEA is "active development"; CJS only (ESM bundle converted); `import.meta.url` is rewritten to a build path | runtime is not the one the 1200 tests and production use; gRPC over `node:http2` runs on Bun's reimplementation |

Compressed sizes were not measured (no `zstd` here). The 342 MB native binary is 76% of every option, so the choice moves the total by under 15 MB: choose on risk, not size.

## Recommendation: tarball layout, exec form

`/harness/bin/node`, `/harness/lib/main.mjs`, `/harness/claude`, run as `["/harness/bin/node", "/harness/lib/main.mjs"]` with `HUDDLE_CLAUDE_CLI=/harness/claude`. This needs no shell and no launcher, so the `sh` risk goes away; keep `/harness/huddle-harness` (the launcher) only as a convenience for a human. Reasons:

- The runtime is the Node the harness is tested on, with the tested dependencies. Bun is rejected for now: faster and with fewer library needs, but a different runtime under the gRPC stream, `AbortSignal`, `child_process` and `http2` code is a regression risk that a spike cannot clear.
- SEA gives a true single file at the same size and speed. It is the upgrade path if one file matters: it works today, but Node marks it experimental in 22, and the bundle must be CJS. If criterion 1 is read as "exactly one executable", take SEA, not Bun.

## Placement by the init container

`deploy/harness-cli.Dockerfile` (draft) builds `/harness` and ends in `busybox:glibc` so the init container has `cp`. The pod spec:

```yaml
initContainers:
  - name: harness-cli
    image: <registry>/huddle-go-harness-cli:<tag>   # by digest
    command: ["cp", "-a", "/harness/.", "/mnt/harness/"]
    volumeMounts: [{ name: harness, mountPath: /mnt/harness }]
volumes: [{ name: harness, emptyDir: {} }]
containers:
  - volumeMounts: [{ name: harness, mountPath: /harness, readOnly: true }]
```

Notes: `cp -a` keeps the executable bits. The copy is 449 MB per pod start, to node disk (or `medium: Memory`, which would count against the pod's memory limit: do not). The sandbox runs as uid 10001; `cp` as root then leaves files `0755` root-owned, which is fine read-only. The pod admission policies in `deploy/dev/agents-policy.yaml` allow only `emptyDir`, `configMap`, `secret`, `projected` and `downwardAPI` besides claims, and a harness pod's images by repository, so the new init container image's repository and `volumes` need an admission change.

## What was verified here

Linux x64 glibc host, no Docker, so no `debian:bookworm-slim` test. Instead, in a clean directory, `env -i PATH=/usr/bin:/bin NODE_PATH=`, with the repository's `node_modules` moved away during the `--version` runs:

- `huddle-harness --version` exits 0 for all three, printing the CLI path beside the binary. The native binary runs (`claude --version` is `2.1.322 (Claude Code)`).
- With no launch environment each exits 1 naming the missing `HUDDLE_HUB_ADDR`, `HUDDLE_HUB_TOKEN`, `HUDDLE_LAUNCH_ID`.
- A full turn on each: a fake HarnessHub (connect over cleartext HTTP/2) sent `Attached`, took `Hello`, sent one `Prompt`, and got `TurnCompleted success=true`; the SDK spawned the packaged native binary, which talked to the repository's probe `fake-api.mjs`. Scripts are in the spike's working tree, not committed.
- `pnpm typecheck` passes. The full vitest run has 3 failures, in `fresh.test.ts`, which fail the same way on `main` without these changes.
- The build script ran for all three variants.

## Not verified

- `debian:bookworm-slim` itself. The node and SEA builds need `libstdc++6` and `libgcc-s1`, which that image normally has as apt dependencies: confirm with `ldd` in the image. Bun needs only libc.
- A real HarnessHub (TLS, auth, long streams), a real model call, dev admission and the init container copy, and the cold start cost of copying 449 MB.
- Behavior of the packaged harness for repo clone, worktrees and `git`/`curl`: those come from the toolbox image and the harness shells out to them (`git`, per `deploy/harness-claude.Dockerfile`), which is not "nothing from the toolbox", so the toolbox must keep `git` and `curl`, or the harness must carry them.
- The agent docs (`agentdocs/pages`, the Dockerfile copies them to `/usr/share/huddle/agent-docs`) are not in the artifact yet. They must be added to `/harness`, and the system prompt's path changed with them.
- The musl binary is dropped, so an Alpine toolbox is not supported.

## Risks

1. Pod start copies 449 MB. Consider a node-local cache or a hostPath-free alternative (an image volume, `volumes[].image`, in newer Kubernetes) before this is a default.
2. libstdc++ for node variants on a minimal toolbox.
3. SDK and native binary versions must stay paired: the build takes the binary from the lockfile's SDK, never separately.
4. The SDK version reads `unknown` in bundles; embed it at build time.
5. `import.meta.url` in a bundle points at the build path. Nothing in the harness should resolve files through it; the packaged mode sets the CLI path explicitly for this reason.

## What the dev turn test needs

1. Build the draft image, push it, and add the init container and volume to a dev launch (plus the admission changes above).
2. Start a sandbox on `debian:bookworm-slim` with `/harness` mounted read-only, command as in the recommendation, the usual launch environment.
3. Check it Attaches (Hello reaches HarnessHub), complete one turn, then a turn with a tool call, an interrupt, and a clone and a worktree.
4. Compare the first-turn latency with the current image, including the init copy.

## Files

- `harnesses/claude/scripts/package-cli.sh <bun|sea|tarball> <outdir>`: builds one variant.
- `harnesses/claude/src/cliPath.ts` (+ test), small edits in `runner.ts`, `loginMain.ts`, `main.ts`.
- `deploy/harness-cli.Dockerfile` (draft).
