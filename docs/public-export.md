# Exporting huddle-go as a public repository

The owner's procedure for IMM-2819 step 2. This repository stays private with
its full history. The public repository is a new one that starts from a
single commit of the cleaned tree. Nothing here rewrites history or pushes
anything: it builds the tree and the commit on disk and checks them. Creating
the public repository, pushing, pointing Woodpecker at it, branch protection,
secret scanning, push protection and Dependabot are separate owner steps
after the checks pass.

## Before you start

- The scrub PR (IMM-2819 step 1) is merged, and IMM-2818 (fork pull request
  safety in `.woodpecker.yml`) is done.
- Work from a clean checkout of `main`, fetched first. A stale
  remote-tracking ref passes a naive "is it up to date" check, so compare
  against the remote itself:

```sh
SRC=/path/to/huddle-go
git -C "$SRC" fetch origin
test "$(git -C "$SRC" rev-parse HEAD)" = "$(git -C "$SRC" ls-remote origin refs/heads/main | cut -f1)" && echo up to date
git -C "$SRC" status --porcelain   # must print nothing
(cd "$SRC" && go test . -run 'TestScrub' -count=1)   # must pass
```

## Paths to exclude

Exclude these from the export. Only tracked files are exported (the tree is
made with `git archive`), so untracked scratch never travels.

| path | why |
|---|---|
| `private/` | the maintainers' private notes (`private/README.md`); the first and essential exclusion |
| `.git` | history stays private; `git archive` never includes it |
| `.cline-review/`, `.idea/`, `tmp/` | local tooling, normally untracked; exclude if present |
| `ui/node_modules/`, `ui/.svelte-kit/`, `ui/build/` | build output, untracked |

Not excluded on purpose, and why (the audit's accepted items, `IMM-2817`):
`deploy/` (config with no credentials, SealedSecrets hold ciphertext only; the
registry, node addresses, admin subject and namespaces in it are deploy-time
placeholders since IMM-2829, `docs/deploy-config.md`). `docs/mockups/` was
removed from the repository (IMM-2829), so there is nothing to exclude.

## Build the single-commit tree

```sh
SRC=/path/to/huddle-go
OUT=$(mktemp -d)/huddle-go
mkdir -p "$OUT"
git -C "$SRC" archive --format=tar HEAD -- . ':(exclude)private' | tar -x -C "$OUT"
test ! -e "$OUT/private" && echo "private/ excluded"
git -C "$SRC" ls-tree -r --name-only HEAD | grep -v '^private/' | wc -l   # file count expected
find "$OUT" -type f | wc -l                                                # must be the same number

cd "$OUT"
git init -q -b main
git add -A
git -c user.name="<public author name>" -c user.email="<public author email>" \
    commit -q -m "huddle-go: initial public commit"
git log --format='%H %an <%ae>'   # exactly one line, with the identity you chose
```

Set the author explicitly with `-c`, so your local git config (and so a
personal email) never lands in the one public commit. Do not pass `--amend`
later to "fix" it; start again from `git init` instead.

## Checks on the exported tree

Run everything from `$OUT`. Each scan needs a positive control: a scan that
cannot fail proves nothing. Where a command prints matches, read the match
list against the "expected" notes, do not just look at the count.

### 1. Secret scan

`gitleaks` and `trufflehog` are not installed on the dev host. Prefer one if
you have it (`gitleaks detect --no-git --source .`). The grep below is the
fallback and covers the key shapes the audit swept for:

```sh
PAT='sk-ant-[A-Za-z0-9_-]{10,}|ghp_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|AKIA[0-9A-Z]{8,}|AIza[0-9A-Za-z_-]{20,}|GOCSPX-[A-Za-z0-9_-]+|xox[abprs]-[A-Za-z0-9-]{10,}|lin_api_[A-Za-z0-9]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|https://hooks\.slack\.com/services/[A-Za-z0-9/]+|eyJ[A-Za-z0-9_-]{20,}\.eyJ[A-Za-z0-9_-]{20,}\.'
# positive control: every shape must hit a synthetic file
CTRL=$(mktemp)
printf '%s\n' 'sk-ant-api03-AAAAAAAAAAAA' 'ghp_AAAAAAAAAAAA' 'github_pat_AAAAAAAAAAAA' 'AKIAAAAAAAAAAA' \
  'AIzaAAAAAAAAAAAAAAAAAAAAAAAA' 'GOCSPX-AAAAAA' 'xoxb-AAAAAAAAAAAA' 'lin_api_AAAAAAAAAAAA' \
  '-----BEGIN RSA PRIVATE KEY-----' 'https://hooks.slack.com/services/T0/B0/XX' \
  'eyJhbGciOiJIUzI1NiIsInR5.eyJzdWIiOiIxMjM0NTY3ODkw.' > "$CTRL"
test "$(grep -cE "$PAT" "$CTRL")" = 11 && echo "control ok: 11 of 11 shapes fire"
# the scan, over the tree, binary files skipped
grep -rInE "$PAT" . --exclude-dir=.git --exclude-dir=node_modules | cut -c1-160
```

Expected: 37 matching lines at the time of writing (re-measure, do not quote
this), all fake fixtures the audit accepted (A1), plus this file's own control
strings (4 lines): short `sk-ant-`
literals in `*_test.go`, `*.test.ts` and the probe files, `AKIAFAKE...` in
`mail/ses_test.go`, `ghp_abcd...` in `docs_public_test.go`, and dummy PEM
blocks in tests (the `BEGIN ... PRIVATE KEY` lines). Anything else, or any
`sk-ant-` literal of 80 or more characters, stops the export. SealedSecret
`encryptedData` blobs are not matched by these shapes and are accepted
(ciphertext only): confirm with
`grep -L 'kind: SealedSecret' $(grep -rl 'encryptedData' deploy)` printing
nothing, and `grep -rn 'stringData:' deploy` printing nothing.

### 2. Internal addresses, names and paths

```sh
# the scrub test is the authority; it also runs on the exported tree
go test . -run 'TestScrub' -count=1
# the same patterns by hand, with a control that must hit
# The patterns are assembled from fragments, so this file does not hold the
# values it scans for. In words: the home LAN subnets (192.168.0.x and
# 192.168.1.x), the owner's home directory path, the owner's personal email,
# the owner's Google subject id, the private hostname domain, the two home
# media service names, the private project and node names.
f() { printf '%s' "$1$2$3"; }
PATS="$(f '192\.168\.' '[01]' '\.[0-9]+')|$(f 'home.' and rew)|$(f and 'rew\.myh' 're@')|$(f 11578 78139 3394515032)|$(f prim 'era\.ro' deo)|$(f '[Ss]on' arr)|$(f '[Rr]ad' arr)|$(f ro 'le-up')|$(f sleep 'er-service')"
# a control that must hit (a sample built the same way)
printf '%s\n' "$(f 192.168. 0. 10) $(f /ho 'me/and' rew)" | grep -cE "$PATS"   # 1
grep -rInE "$PATS" . --exclude-dir=.git --exclude-dir=node_modules | cut -d: -f1 | sort | uniq -c
```

Expected residue since IMM-2829: only the generic `192.168.0.0/16` private
block (it matches the first pattern), named in a few docs, in the manifests'
floor lists and in `egress/internet.go`. Nothing else, and no file is exempt:
`scrub_test.go` and this file build their patterns from fragments. The
registry, the node and provider addresses, the admin subject, the attachment
origin and the project namespaces are `${HUDDLE_...}` placeholders in
`deploy/*/*.yaml` and `docker/buildkitd.toml`, filled at deploy time by
`scripts/render-deploy.sh` from Woodpecker repo secrets
(`docs/deploy-config.md`); the deploy tests read the manifests through that
script with made-up fixture values. A match anywhere else stops the export.
The scrub test flags the owner's email, home paths, private hostname, home
service names, `192.168.0.x` (except the `/16` block), `192.168.1.x`, the
owner's subject and the private project and node names in every file.

The test cannot catch prose. Read once, as a stranger, for sentences that
describe how to attack the deployment (what an unauthenticated service lets a
pipeline do, which accounts hold which rights). `grep -rniE
'unauthenticated|cluster-admin|any pipeline can|residual' . --exclude-dir=.git`
lists the candidates; what remains should be design notes, not a map. Known
remaining mentions (accepted, reword if you disagree): comments in
`.woodpecker.yml` and the manifests, `docs/adr/0003-*.md` (O7), and the
`deploy/dev/README.md` section on pinning images.

Also check the domains and the private repository names, which are accepted
but should be a conscious choice:

```sh
grep -rIl 'immutablesoftware\.dev' . --exclude-dir=.git | head      # O6: the prod and dev hostnames
grep -rInE 'andrewmyhre/(homelab|huddle)([^-]|$)' . --exclude-dir=.git   # O7: links that will 404
grep -rIn "$(f prim 'era\.ro' deo)" . --exclude-dir=.git                       # expect nothing
```

### 3. Identity and size

```sh
git log --all --format='%an <%ae>%n%cn <%ce>' | sort -u   # one identity, yours
git count-objects -vH                                      # no 100 MB object
git rev-list --objects --all | git cat-file --batch-check='%(objecttype) %(objectsize) %(rest)' | sort -k2 -n | tail -3
git rev-list --all | wc -l                                 # 1
```

### 4. Owner checks the scripts cannot do

- Create the Woodpecker secrets `docs/deploy-config.md` lists before the
  first push to the public repository: with them unset, the deploy steps fail
  on purpose (an empty registry or admin subject is never applied).
- O5 (licence) is decided: AGPL-3.0-only with a CLA to Immutable Software
  (owner, 2026-12-03, IMM-2829). `LICENSE`, `CLA.md` and `CONTRIBUTING.md` are
  in the tree. Install CLA Assistant on the new repository, pointing at
  `CLA.md`, so the first pull request from each contributor asks for a
  signature.
- Read `deploy/prod/README.md` once as a stranger would. The section that
  described known weaknesses is gone and the pointer says the notes are kept
  privately.
- If you want the `llms.txt` line for this document gone from the public
  repository, delete it before the commit. It does not reference `private/`.

## After the checks pass

Create the public repository, add it as a remote of `$OUT` and push `main`
once. Then, in order: point Woodpecker at it with fork pull request approval
on, set branch protection on `main`, enable secret scanning, push protection
and Dependabot alerts, and read the first secret-scanning results. Keep the
private repository as it is.
