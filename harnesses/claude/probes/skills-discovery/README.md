# skills-discovery probe (IMM-2879)

Where does the real bundled Claude CLI find a skill when the harness runs it
with `settingSources: []`? Measured against the CLI the harness pins
(`@anthropic-ai/claude-agent-sdk` 0.3.322), never against a real API: `run.sh`
starts the loopback fake API of `../structured-output-unattended/fake-api.mjs`,
runs the probe under `env -i` with a fake key, and kills the run at the first
`connect()` that is not to `127.0.0.1` (strace).

```sh
NODE_BIN=<a node >= 22 bin dir> ./run.sh <scratch-dir outside the repo> setup
./run.sh <scratch-dir> <case>
```

A skill `probe-skill` is placed in `$CLAUDE_CONFIG_DIR/skills/` (cases without
`plugin`) or as a local plugin `probeplug`. "In the request" means the fake API
saw the skill's description in the first model request (the `Skill` tool's
listing), which is what the model would see.

| case | settingSources | `skills` | where | in the request |
|---|---|---|---|---|
| `omitted`, `all`, `named`, `none` | `[]` | omitted, `'all'`, `['probe-skill']`, `[]` | config dir `skills/` | no |
| `user` | `['user']` | omitted | config dir `skills/` | yes |
| `usernamed` | `['user']` | `['probe-skill']` | config dir `skills/` | yes |
| `plugin` | `[]` | `'all'` | local plugin | yes (as `probeplug:probe-skill`) |
| `pluginomit` | `[]` | omitted | local plugin | yes |
| `pluginnamed` | `[]` | `['probeplug:probe-skill']` | local plugin | yes |
| `pluginnone` | `[]` | `[]` | local plugin | no |

Measured 2026-11-28. Reading: `settingSources: []` finds nothing under the
config dir, and `['user']` would also read the user `settings.json` (hooks,
`apiKeyHelper`), which is why the runner uses `[]`. A local plugin is found
either way, and `skills: []` (the unattended and `coder` setting) hides it. The
harness therefore places the session's skills as a plugin
(`harnesses/claude/src/skills.ts`). The `init` message's `skills` list is not a
filter's result (it is the same with `skills: []`); the request body is.
