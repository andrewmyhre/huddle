#!/bin/bash
# cline-check.sh - model-free checks of the Cline delegation scripts (IMM-2856).
# Run from the repo root: bash docker/coding/cline-check.sh. CI's cline-scripts
# step runs it on a node image (bash, python3, node, git; no jq, no model, no
# network). Every check prints PASS or FAIL; the exit status is the number of
# failures, so a guard that is deleted turns the run red.
set -uo pipefail
cd "$(dirname "$0")"
D=$PWD/flow
FAILS=0
ok() { echo "PASS $1"; }
bad() { echo "FAIL $1"; FAILS=$((FAILS + 1)); }
check() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi; }
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT

# Which interpreter each file asks for.
BASHES=() PYS=() NODES=()
for f in "$D"/*; do
  case "$(head -1 "$f")" in
    *bash*) BASHES+=("$f") ;;
    *python3*) PYS+=("$f") ;;
    *node*) NODES+=("$f") ;;
    *) bad "$(basename "$f") has no known interpreter line" ;;
  esac
done
[ ${#BASHES[@]} -ge 10 ] && ok "found ${#BASHES[@]} bash scripts" || bad "expected at least 10 bash scripts, found ${#BASHES[@]}"

for f in "${BASHES[@]}"; do check "bash -n $(basename "$f")" bash -n "$f"; done
for f in "${PYS[@]}"; do check "py_compile $(basename "$f")" python3 -I -c 'import sys; compile(open(sys.argv[1]).read(), sys.argv[1], "exec")' "$f"; done
for f in "${NODES[@]}"; do check "node --check $(basename "$f")" bash -c 'cp "$1" "$2/t.mjs" && node --check "$2/t.mjs"' _ "$f" "$W"; done
for f in "$D"/*; do check "$(basename "$f") is executable" test -x "$f"; done

# No host path, host address or secret in the scripts. The repo is exportable
# (scrub_test.go), and these run in a pod that has none of the host's files.
# Positive control: the same grep must hit a planted line.
leak() { grep -nE '/home/[a-z]|\.agents/scripts|\bbun\b|192\.168\.|lin_api_[A-Za-z0-9]|gh[ps]_[A-Za-z0-9]{20}|BEGIN [A-Z ]*PRIVATE KEY|sk-[A-Za-z0-9]{20}' "$@"; }
printf 'x /home/bob/y\n' > "$W/plant"
leak "$W/plant" >/dev/null && ok "leak pattern fires on a planted host path (control)" || bad "leak pattern is blind (control)"
if leak "$D"/* ; then bad "a script names a host path, address or secret (above)"; else ok "no host path, address or secret in the scripts"; fi

# Every model invocation scrubs credentials from the model's own environment.
# The list is docker/coding/scrub-names (one name per line), which the docs Risks
# paragraph repeats and this check compares with it. Each model run is a
# `cline -P` line, preceded by one `env -u ...` line that must carry every name.
n_run=0
for f in "$D"/*; do
  runs=$(grep -c ' cline -P ' "$f"); envs=$(grep -c '^ *env -u LINEAR_API_KEY ' "$f")
  [ "$runs" = "$envs" ] || bad "$(basename "$f"): $runs model run(s) but $envs scrub line(s)"
  n_run=$((n_run + runs))
  while IFS= read -r text; do
    while read -r name; do
      [[ $text == *" -u $name "* ]] || bad "$(basename "$f") model run does not scrub $name"
    done < "$PWD/scrub-names"
  done < <(grep '^ *env -u LINEAR_API_KEY ' "$f")
done
[ "$n_run" -ge 5 ] && ok "checked $n_run model runs against scrub-names" || bad "found only $n_run model runs"
for name in $(cat "$PWD/scrub-names"); do grep -q "\`$name\`" "$PWD/../../docs/issue-flow.md" || bad "docs Risks does not name $name"; done

# Every git network operation goes through flow_git (flow-git-auth), which adds
# the GitHub App token for github.com: a pod has no host git credential, so a bare
# fetch of a private repo fails. A line is bare when it runs git fetch, pull,
# ls-remote, push or clone itself; the model's own instructions ("Do NOT run git
# push") are prose, not calls. Positive control: the pattern must hit planted lines.
bare() { grep -nE '(^|[^_A-Za-z])git( +-C +[^ ]+| +-c +[^ ]+)* +(fetch|pull|ls-remote|push|clone)([^A-Za-z]|$)' "$@" | grep -v 'Do NOT'; }
printf 'git -C "$R" fetch -q origin main\nx=$(git ls-remote u)\n  git push -q u\n' > "$W/plant-git"
[ "$(bare "$W/plant-git" | wc -l)" = 3 ] && ok "bare-git pattern fires on planted fetch, ls-remote and push (control)" || bad "bare-git pattern is blind (control)"
printf 'flow_git -C "$R" fetch -q origin main\nflow_git --always push -q u\n- Do NOT run git push\n' > "$W/plant-ok"
bare "$W/plant-ok" >/dev/null && bad "bare-git pattern flags flow_git or prose (control)" || ok "bare-git pattern ignores flow_git and prose (control)"
# Count every call, including ones inside $( ), and pin each kind exactly: 6 fetches
# (no --always), 4 pushes (flow-pr's is the fourth) and 2 ls-remotes (each must carry --always, or a host with a
# credential helper would send them unauthenticated). A new site changes a number here.
for f in "$D"/*; do
  [ "$(basename "$f")" = flow-git-auth ] && continue
  if bare "$f"; then bad "$(basename "$f") runs git over the network without flow_git (above)"; fi
  grep -q 'flow_git ' "$f" && { grep -q '^\. "\$SCRIPTS/flow-git-auth"$' "$f" || bad "$(basename "$f") calls flow_git without sourcing flow-git-auth"; }
done
calls=$(grep -hE '^[^#]*flow_git (--always|-C)' "$D"/* | grep -v '^flow_git()')
count() { grep -cE "$1" <<<"$calls" || true; }
n_all=$(grep -c . <<<"$calls"); n_fetch=$(count 'flow_git -C [^ ]+ fetch '); n_push=$(count 'flow_git --always push '); n_ls=$(count 'flow_git --always (-C [^ ]+ )?ls-remote ')
[ "$n_all" = 12 ] && [ "$n_fetch" = 6 ] && [ "$n_push" = 4 ] && [ "$n_ls" = 2 ] \
  && ok "12 flow_git calls: 6 fetch, 4 push and 2 ls-remote (push and ls-remote with --always)" \
  || bad "flow_git calls: all=$n_all fetch=$n_fetch push=$n_push ls-remote=$n_ls (want 12, 6, 4, 2)"
# corepack: the pod root is read-only, so flow_corepack_home must move COREPACK_HOME to a
# writable path and seed it, and the image must not point COREPACK_HOME at /opt.
DF=$PWD/Dockerfile
mkdir -p "$W/seed/v1"; echo seeded > "$W/seed/v1/x"; : > "$W/ro"  # a path under a file cannot be created, even by root
out=$(env -i PATH="$PATH" HOME="$W/home" SCRIPTS="$D" COREPACK_HOME="$W/ro/corepack" bash -c 'mkdir -p $HOME; . "$SCRIPTS/flow-git-auth"; flow_corepack_home; echo "CH:$COREPACK_HOME"; touch "$COREPACK_HOME/probe" && echo WRITABLE')
{ grep -q "^CH:$W/home/.cache/corepack$" <<<"$out" && grep -q '^WRITABLE$' <<<"$out"; } && ok "flow_corepack_home moves a read-only COREPACK_HOME to a writable one" || bad "flow_corepack_home read-only: ${out:0:200}"
out=$(env -i PATH="$PATH" HOME="$W/home2" SCRIPTS="$D" COREPACK_HOME="$W/seed" bash -c 'mkdir -p $HOME/.cache; . "$SCRIPTS/flow-git-auth"; COREPACK_HOME=$HOME/.cache/corepack; mkdir -p $COREPACK_HOME; flow_corepack_home; cat "$COREPACK_HOME/v1/x" 2>&1; echo "CH:$COREPACK_HOME"')
{ grep -q "^CH:$W/home2/.cache/corepack$" <<<"$out"; } && ok "flow_corepack_home keeps a writable COREPACK_HOME" || bad "flow_corepack_home writable: ${out:0:200}"
grep -q '^ *flow_corepack_home$' "$D/flow-issue" && ok "flow-issue sets up corepack before pnpm install" || bad "flow-issue does not call flow_corepack_home"
grep -qE '^ENV COREPACK_HOME=/opt' "$DF" && bad "Dockerfile points COREPACK_HOME at read-only /opt" || ok "Dockerfile COREPACK_HOME is not under /opt"
grep -q 'COREPACK_HOME=/opt/corepack-seed' "$DF" && ok "Dockerfile prepares pnpm into /opt/corepack-seed" || bad "Dockerfile does not seed /opt/corepack-seed"
want=$(sed -n 's/.*"packageManager": *"pnpm@\([0-9.]*\)".*/\1/p' "$PWD/../../ui/package.json")
have=$(sed -n 's/^ARG PNPM_REPO_VERSION=//p' "$DF")
{ [ -n "$want" ] && [ "$want" = "$have" ]; } && ok "Dockerfile PNPM_REPO_VERSION ($have) matches ui/package.json packageManager" || bad "PNPM_REPO_VERSION '$have' != ui/package.json packageManager '$want'"

# flow-issue's restart path: a stopped run leaves a LOCKED worktree and a branch with
# no commits, which `git worktree prune` skips. Run the script's own block (extracted,
# not copied) against a throwaway repo with a local bare origin: no network, no model.
sed -n '/^flow_clear_attempt()/,/^fi$/p' "$D/flow-issue" > "$W/restart.sh"
[ -s "$W/restart.sh" ] && ok "extracted flow-issue's restart block" || bad "flow-issue restart block not found"
G="git -c user.name=t -c user.email=t@t"
restart() {  # restart <name> <setup commands>; prints CLEARED or KEPT
  local R="$W/r-$1"; rm -rf "$R" "$R.o"; git init -q --bare "$R.o"; git init -q -b main "$R"
  git -C "$R" remote add origin "$R.o"; $G -C "$R" commit -q --allow-empty -m base; git -C "$R" push -q origin main; git -C "$R" fetch -q origin
  ( cd "$R"; REPO=$R BRANCH=fix/x WT=$W/wt-$1; eval "$2"
    flow_git() { [ "${1:-}" = --always ] && shift; git "$@"; }
    die() { echo "DIED"; exit 0; }
    . "$W/restart.sh"; echo CLEARED ) 2>&1 | tail -1
}
mk='git -C $REPO worktree add -q --lock -b $BRANCH $WT origin/main'
[ "$(restart locked "$mk")" = CLEARED ] && ok "restart clears a locked worktree whose branch has no commits" || bad "restart did not clear a locked empty worktree"
[ "$(restart gone "git -C \$REPO branch fix/x origin/main")" = CLEARED ] && ok "restart clears a leftover branch with no worktree" || bad "restart did not clear a bare leftover branch"
[ "$(restart none "true")" = CLEARED ] && ok "restart does nothing when nothing is left over" || bad "restart failed on a clean repo"
[ "$(restart commits "$mk; $G -C \$WT commit -q --allow-empty -m work")" = DIED ] && ok "restart leaves a branch with commits for a person" || bad "restart cleared a branch with commits"
[ "$(restart dirty "$mk; echo x > \$WT/f")" = DIED ] && ok "restart leaves a worktree with edits for a person" || bad "restart cleared a dirty worktree"
[ "$(restart remote "$mk; git -C \$REPO push -q origin fix/x")" = DIED ] && ok "restart leaves a branch that is already on the remote" || bad "restart cleared a pushed branch"
[ "$(restart noremote "$mk; git -C \$REPO remote set-url origin $W/does-not-exist")" = DIED ] && ok "restart stops when it cannot ask the remote" || bad "restart cleared a branch it could not check on the remote"
r="$W/r-locked"; { ! git -C "$r" show-ref --verify -q refs/heads/fix/x && git -C "$r" worktree add -q --lock -b fix/x "$W/wt-again" origin/main; } && ok "after a restart the branch and worktree can be created again" || bad "worktree add still fails after restart"

# A repo's own config must not see the token: a hook inherits GIT_CONFIG_VALUE_*, so a
# repo-controlled hook (via core.hooksPath and the default hooks dir) must not run.
H="$W/hookrepo"; git init -q -b main --bare "$H.o"; git init -q -b main "$H"; mkdir -p "$H/hk"
printf '#!/bin/sh\nenv > "%s/hook-ran"\n' "$W" | tee "$H/hk/reference-transaction" > "$H/.git/hooks/reference-transaction"; chmod +x "$H/hk/reference-transaction" "$H/.git/hooks/reference-transaction"
git -C "$H" config core.hooksPath "$H/hk"; git -C "$H" remote add origin "$H.o"
git -C "$H" -c core.hooksPath=/dev/null -c user.name=t -c user.email=t@t commit -q --allow-empty -m a; git -C "$H" -c core.hooksPath=/dev/null push -q origin main
other() { rm -rf "$W/hookother"; git clone -q "$H.o" "$W/hookother"; git -C "$W/hookother" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "$1"; git -C "$W/hookother" push -q origin main; }
other b; rm -f "$W/hook-ran"
env -i PATH="$PATH" HOME="$W" SCRIPTS="$D" GH_TOKEN_STATIC=tok123 bash -c '. "$SCRIPTS/flow-git-auth"; flow_git --always -C "$1" fetch -q origin main' _ "$H"
[ -e "$W/hook-ran" ] && bad "a repo hook ran under flow_git and saw the token env" || ok "flow_git does not run repo hooks (they would inherit the token)"
other c; git -C "$H" fetch -q origin main 2>/dev/null; [ -e "$W/hook-ran" ] && ok "control: the same hook does run under plain git" || bad "control: the planted hook never runs, so the hook check proves nothing"
rm -f "$W/hook-ran"

# flow_git itself: no credential, no token (gh-app-token has no identity) means plain git, and
# the token reaches git only as env, never in the arguments or the remote.
mkdir -p "$W/bin"; printf '#!/bin/bash\n[[ " $* " == *" config "* ]] && exit 1\necho "ARGS:$*"\necho "COUNT:${GIT_CONFIG_COUNT:-}"\necho "VALUE:${GIT_CONFIG_VALUE_0:-}"\n' > "$W/bin/git"; chmod +x "$W/bin/git"
out=$(env -i PATH="$W/bin:$PATH" HOME="$W" SCRIPTS="$D" GH_TOKEN_STATIC=tok123 bash -c '. "$SCRIPTS/flow-git-auth"; flow_git -C /r fetch -q origin main; echo "AFTER:${GIT_CONFIG_COUNT:-}"')
{ grep -q 'ARGS:.*core.hooksPath=/dev/null.* -C /r fetch -q origin main' <<<"$out" && grep -q 'COUNT:1' <<<"$out" && grep -q "VALUE:AUTHORIZATION: basic $(printf 'x-access-token:tok123' | base64 -w0)" <<<"$out" \
  && grep -q '^AFTER:$' <<<"$out" && ! grep -q 'ARGS:.*tok123' <<<"$out"; } && ok "flow_git authenticates a fetch from env only and leaves the caller's env clean" || bad "flow_git with a token: ${out:0:200}"
out=$(env -i PATH="$W/bin:$PATH" HOME="$W" SCRIPTS="$D" bash -c '. "$SCRIPTS/flow-git-auth"; flow_git fetch origin')
{ grep -q 'ARGS:fetch origin' <<<"$out" && grep -q '^COUNT:$' <<<"$out"; } && ok "flow_git without an App identity runs plain git" || bad "flow_git without identity: ${out:0:200}"
out=$(env -i PATH="$W/bin:$PATH" HOME="$W" SCRIPTS="$D" GH_TOKEN_STATIC=tok123 GIT_ASKPASS=/bin/true bash -c '. "$SCRIPTS/flow-git-auth"; flow_git fetch origin')
grep -q '^COUNT:$' <<<"$out" && ok "flow_git leaves a fetch alone when another credential is configured" || bad "flow_git with GIT_ASKPASS: ${out:0:200}"
out=$(env -i PATH="$W/bin:$PATH" HOME="$W" SCRIPTS="$D" GH_TOKEN_STATIC=tok123 GIT_ASKPASS=/bin/true bash -c '. "$SCRIPTS/flow-git-auth"; flow_git --always push u')
grep -q '^COUNT:1$' <<<"$out" && ok "flow_git --always authenticates a push regardless" || bad "flow_git --always: ${out:0:200}"

# Scripts find their siblings by their own location and keep state under FLOW_HOME.
for f in "$D"/{issue-flow,flow-issue,flow-review,flow-fix,flow-ci,flow-merge,flow-split,flow-gate}; do
  grep -q 'SCRIPTS=${FLOW_SCRIPTS:-' "$f" && grep -q 'FLOW_HOME=${FLOW_HOME:-$HOME/.cline}' "$f" \
    && ok "$(basename "$f") reads FLOW_SCRIPTS and FLOW_HOME" || bad "$(basename "$f") hardcodes a host path"
done

# The old CLINE_* names (IMM-2884): an old name alone is copied to its FLOW_* name with one
# notice; a FLOW_* name that is set wins silently.
out=$(env -i PATH="$PATH" HOME="$W" CLINE_BASE_URL=http://old.invalid/v1 bash -c '. "$1/flow-env"; . "$1/flow-env"; echo "URL:$FLOW_MODEL_URL"' _ "$D" 2>&1)
{ grep -q '^URL:http://old.invalid/v1$' <<<"$out" && [ "$(grep -c 'CLINE_\* settings are deprecated' <<<"$out")" = 1 ]; } && ok "flow-env copies CLINE_BASE_URL to FLOW_MODEL_URL with one notice" || bad "flow-env old name: ${out:0:200}"
out=$(env -i PATH="$PATH" HOME="$W" CLINE_BASE_URL=http://old.invalid/v1 FLOW_MODEL_URL=http://new.invalid/v1 bash -c '. "$1/flow-env"; echo "URL:$FLOW_MODEL_URL"' _ "$D" 2>&1)
{ grep -q '^URL:http://new.invalid/v1$' <<<"$out" && ! grep -q 'deprecated' <<<"$out"; } && ok "flow-env prefers FLOW_MODEL_URL silently" || bad "flow-env new name wins: ${out:0:200}"
# Usage (no model, no network): each entry script refuses no arguments.
for s in issue-flow flow-issue flow-review flow-fix flow-ci flow-merge flow-split flow-check flow-pr flow-findings flow-ready flow-state flow-take; do
  out=$(HOME=$W FLOW_MODEL_URL=http://llama.invalid:9100/v1 timeout 30 "$D/$s" </dev/null 2>&1); rc=$?
  { [ "$rc" != 0 ] && grep -q "usage: $s" <<<"$out"; } && ok "$s with no arguments prints usage and fails" || bad "$s no-argument run: rc=$rc out=${out:0:100}"
done
# A missing llama-swap address is refused, not defaulted to a host.
out=$(env -u FLOW_MODEL_URL HOME=$W "$D/flow-issue" IMM-1 2>&1); rc=$?
{ [ "$rc" != 0 ] && grep -q 'set FLOW_MODEL_URL' <<<"$out"; } && ok "flow-issue without FLOW_MODEL_URL is refused" || bad "flow-issue without FLOW_MODEL_URL: rc=$rc ${out:0:100}"

# The provider config generator.
CFG() {
  local a=()
  while [[ ${1:-} != --* ]]; do a+=("$1"); shift; done
  env -i PATH="$PATH" HOME="$W" "${a[@]}" "$D/flow-config" "$@"
}
URL=http://llama.invalid:9100/v1
CFG FLOW_MODEL_URL=$URL FLOW_HOME="$W/h1" --ensure >/dev/null
F=$W/h1/data/settings/providers.json
python3 -I - "$F" "$URL" <<'PY' && ok "providers.json: version, model, baseUrl, contextWindow, no apiKey" || bad "providers.json content"
import json, sys
d = json.load(open(sys.argv[1])); s = d["providers"]["ollama"]["settings"]
assert d["version"] == 1 and s["model"] == "qwen38-27b-general" and s["baseUrl"] == sys.argv[2] and s["contextWindow"] == 64000
assert "apiKey" not in json.dumps(d) and "token" not in json.dumps(d).lower().replace("tokensource", "")
PY
[ "$(stat -c %a "$F")" = 600 ] && ok "providers.json is mode 600" || bad "providers.json mode $(stat -c %a "$F")"
CFG FLOW_MODEL_URL=$URL FLOW_HOME="$W/h1" FLOW_MODEL=other --ensure >/dev/null
grep -q qwen38-27b-general "$F" && ok "--ensure leaves an existing config alone" || bad "--ensure rewrote an existing config"
mkdir -p "$W/h2/data/settings"; echo '{"providers":{}}' > "$W/h2/data/settings/providers.json"
CFG FLOW_MODEL_URL=$URL FLOW_HOME="$W/h2" --ensure >/dev/null 2>&1; rc=$?
{ [ "$rc" = 2 ] && grep -q '"providers":{}' "$W/h2/data/settings/providers.json"; } && ok "--ensure refuses to overwrite a foreign file" || bad "--ensure overwrote a foreign file (rc=$rc)"
for v in 'http://x"y/v1' 'http://x/v1 ' 'ftp://x/v1' 'http://x/v1;id'; do
  CFG FLOW_MODEL_URL="$v" FLOW_HOME="$W/h3" --print >/dev/null 2>&1 && bad "FLOW_MODEL_URL=$v was accepted" || ok "FLOW_MODEL_URL=$v is refused"
done
CFG FLOW_MODEL_URL=$URL FLOW_MODEL='m"x' --print >/dev/null 2>&1 && bad "a quote in FLOW_MODEL was accepted" || ok "a quote in FLOW_MODEL is refused"
CFG FLOW_MODEL_URL=$URL FLOW_CONTEXT_WINDOW=abc --print >/dev/null 2>&1 && bad "a non-numeric context window was accepted" || ok "a non-numeric context window is refused"
CFG --print >/dev/null 2>&1 && bad "no FLOW_MODEL_URL was accepted" || ok "no FLOW_MODEL_URL is refused"

# Remote reads fail loudly (IMM-2856). A head re-read that returned text was reported as "PR
# moved to <empty>". Fake gh and curl, never the real ones. flow-ci's JSON test needs python3 only.
FB=$W/fakebin; mkdir -p "$FB"
cat > "$FB/gh" <<'EOS'
#!/bin/bash
echo "gh $*" >> "$FAKE_LOG"
case "$FAKE_GH" in
  text) echo "(node:42) ExperimentalWarning: fetch is an experimental feature"; exit 0 ;;
  warn) echo "(node:42) ExperimentalWarning: fetch is an experimental feature" >&2
        echo '{"headRefOid":"abc123def456","statusCheckRollup":[{"__typename":"StatusContext","state":"SUCCESS","context":"ci","targetUrl":""}]}' ;;
  fail) echo "gh: Bad credentials (HTTP 401)" >&2; exit 1 ;;
esac
EOS
cat > "$FB/curl" <<'EOS'
#!/bin/bash
echo "curl $*" >> "$FAKE_LOG"
echo "<html>Cloudflare Access login</html>"
EOS
chmod +x "$FB/gh" "$FB/curl"
FR=$W/fakerepo; git init -q "$FR" && git -C "$FR" remote add origin https://github.com/o/r.git
FCI() { env -i PATH="$FB:$PATH" HOME="$W" GH_TOKEN_STATIC=tok123 FAKE_LOG="$W/fake.log" "$@" "$D/flow-ci" 7 --repo "$FR" --interval 1 --grace 1 --timeout 5 2>&1; }
out=$(FCI FAKE_GH=text); rc=$?
{ [ "$rc" = 2 ] && grep -q 'could not read PR #7 (gh pr view --repo o/r' <<<"$out" && grep -q 'did not return JSON' <<<"$out" \
  && ! grep -q 'moved from' <<<"$out" && ! grep -q 'tok123' <<<"$out"; } && ok "flow-ci stops as 'could not read' when gh answers with text, not 'moved'" || bad "flow-ci non-JSON head: rc=$rc ${out:0:300}"
out=$(FCI FAKE_GH=fail); rc=$?
{ [ "$rc" = 2 ] && grep -q 'Bad credentials' <<<"$out" && grep -q 'failed: ' <<<"$out" && ! grep -q 'moved from' <<<"$out"; } && ok "flow-ci prints gh's error and the command when gh fails" || bad "flow-ci gh failure: rc=$rc ${out:0:300}"
if command -v jq >/dev/null; then
  out=$(FCI FAKE_GH=warn); rc=$?
  { [ "$rc" = 0 ] && grep -q 'CI passed on PR #7 at abc123def' <<<"$out"; } && ok "flow-ci ignores a warning on gh's stderr" || bad "flow-ci stderr warning: rc=$rc ${out:0:300}"
else
  echo "SKIP flow-ci stderr-warning run (no jq here; CI image has none)"
fi
# Woodpecker answering with HTML is "could not read", and the token is not printed.
out=$(env -i PATH="$FB:$PATH" HOME="$W" WOODPECKER_URL=http://wp.invalid:1 WOODPECKER_TOKEN=wptok999 FAKE_LOG="$W/fake.log" bash -c '
  SCRIPTS=$1; export SCRIPTS; src=$(sed -n "/^is_json()/p;/^wpx()/,/^}/p" "$1/flow-ci"); WP=$WOODPECKER_URL; eval "$src"; wpx repos/6/pipelines/1; echo "rc=$?"' _ "$D" 2>&1)
{ grep -q 'Woodpecker api/repos/6/pipelines/1 did not return JSON' <<<"$out" && grep -q 'rc=1' <<<"$out" && ! grep -q wptok999 <<<"$out"; } && ok "flow-ci's Woodpecker read rejects a non-JSON answer without the token" || bad "wpx non-JSON: ${out:0:300}"
for f in flow-review flow-fix flow-merge; do
  grep -q 'could not read PR #$PR (gh pr view' "$D/$f" && ok "$f checks the PR read before using it" || bad "$f does not check the PR read"
done

# The issue-flow skill's gates (IMM-2885): each refuses until the step before it finished.
# A real git repo with a local bare origin, a fake gh, no network, no model. A gate
# refusing is exit 3; "no state" is checked through flow-state's own exit 1.
GATE_FB=$W/gatebin; mkdir -p "$GATE_FB" "$W/gfake"
cat > "$GATE_FB/gh" <<'EOS'
#!/bin/bash
echo "gh $*" >> "$FAKE_DIR/log"
case "$1 $2" in
  "pr create") for ((i = 1; i <= $#; i++)); do [ "${!i}" = --body-file ] && { j=$((i + 1)); cp "${!j}" "$FAKE_DIR/body"; }; done
               echo "https://github.com/o/r/pull/42" ;;
  "pr ready") touch "$FAKE_DIR/ready" ;;
  "pr view") head=$(git --git-dir="$FAKE_ORIGIN" rev-parse "refs/heads/$FAKE_BRANCH"); draft=true; [ -e "$FAKE_DIR/ready" ] && draft=false
             echo "{\"headRefOid\":\"$head\",\"isDraft\":$draft,\"statusCheckRollup\":[{\"__typename\":\"StatusContext\",\"state\":\"SUCCESS\",\"context\":\"ci\",\"targetUrl\":\"\"}]}" ;;
esac
EOS
chmod +x "$GATE_FB/gh"
GR=$W/gate-repo; GO=$W/gate.o
git init -q --bare "$GO"; git init -q -b main "$GR"; git -C "$GR" remote add origin https://github.com/o/r.git
$G -C "$GR" commit -q --allow-empty -m base; git -C "$GR" update-ref refs/remotes/origin/main HEAD; git -C "$GR" checkout -q -b huddle/abc
FL() { env -i PATH="$GATE_FB:$PATH" HOME="$W" FLOW_HOME="$W/gfh" GH_TOKEN_STATIC=tok123 FLOW_PUSH_URL="$GO" FAKE_ORIGIN="$GO" FAKE_BRANCH=fix/imm-9 FAKE_DIR="$W/gfake" "$@"; }
gate() {  # gate <name> <want exit> <want text> <cmd...>
  local name=$1 want=$2 text=$3; shift 3
  local out rc; out=$(FL "$@" 2>&1); rc=$?
  { [ "$rc" = "$want" ] && grep -qF -- "$text" <<<"$out"; } && ok "$name" || bad "$name: rc=$rc (want $want) ${out:0:200}"
}
nostate() { ! FL "$D/flow-state" get IMM-9 "$1" >/dev/null 2>&1; }
SG() { FL "$D/flow-state" get IMM-9 "$1" 2>/dev/null; }

# flow-state: atomic file, nested keys, numbers, refusals.
FL "$D/flow-state" set IMM-5 a.b=hi n=3 >/dev/null
{ [ "$(FL "$D/flow-state" get IMM-5 a.b)" = hi ] && [ "$(FL "$D/flow-state" get IMM-5 n)" = 3 ] && [ "$(python3 -I -c 'import json,sys; print(type(json.load(open(sys.argv[1]))["n"]).__name__)' "$W/gfh/state/IMM-5.json")" = int ]; } && ok "flow-state stores a nested key and a number" || bad "flow-state set/get"
FL "$D/flow-state" unset IMM-5 a >/dev/null; nostate x; nostate a.b && ok "flow-state unset removes a key and its children" || bad "flow-state unset"
FL "$D/flow-state" get IMM-5 missing >/dev/null 2>&1; [ $? = 1 ] && ok "flow-state get of an unset key exits 1" || bad "flow-state get unset exit"
FL "$D/flow-state" get "../x" a >/dev/null 2>&1; [ $? = 2 ] && ok "flow-state refuses an id that is not IMM-n" || bad "flow-state accepted a bad id"
[ -z "$(ls -A "$W/gfh/state" | grep '^\.tmp')" ] && ok "flow-state leaves no temp file behind" || bad "flow-state left a temp file"
echo '{' > "$W/gfh/state/IMM-6.json"; FL "$D/flow-state" get IMM-6 a >/dev/null 2>&1; [ $? = 2 ] && ok "flow-state refuses a corrupt file rather than starting over" || bad "flow-state corrupt file"

# Concurrent writers on one issue lose no key (flock around read, change and rename).
for i in $(seq 1 30); do FL "$D/flow-state" set IMM-4 "k$i=$i" >/dev/null & done; wait
[ "$(FL "$D/flow-state" show IMM-4 | python3 -I -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 30 ] && ok "30 concurrent flow-state sets all survive" || bad "concurrent flow-state sets lost a key"

# flow-take: the hand-off is the child's branch, in the repository every pod shares.
TR=$W/take-repo; git init -q -b main "$TR"; $G -C "$TR" commit -q --allow-empty -m base
child() {  # child <branch> <from> <file>: a child's branch with one commit, in its own worktree
  git -C "$TR" worktree add -q -b "$1" "$W/cw-${1//\//-}" "$2" && echo "$3" > "$W/cw-${1//\//-}/$3" && $G -C "$W/cw-${1//\//-}" add -A && $G -C "$W/cw-${1//\//-}" commit -q -m "$3"
}
child huddle/c1 main one.txt; C1=$(git -C "$TR" rev-parse huddle/c1)
gate "flow-take refuses a child that reported no branch or head" 3 "committed nothing" "$D/flow-take" IMM-7 --repo "$TR" --branch "" --head ""
gate "flow-take refuses a branch this repository does not have" 3 "no branch huddle/nope" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/nope --head "$C1"
gate "flow-take refuses a head that is not the branch tip" 3 "child reported" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/c1 --head 0000000
gate "flow-take makes the issue's worktree at the child's tip" 0 "on fix/imm-7" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/c1 --head "$C1" --worktree "$W/own7"
{ [ "$(git -C "$W/own7" rev-parse HEAD)" = "$C1" ] && [ "$(git -C "$W/own7" branch --show-current)" = fix/imm-7 ] && [ "$(FL "$D/flow-state" get IMM-7 take.worktree)" = "$W/own7" ]; } && ok "flow-take: branch fix/imm-7 at the tip, worktree recorded" || bad "flow-take first call"
gate "flow-take refuses a fix child that added no commit" 3 "adds no commit" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/c1 --head "$C1"
child huddle/c2 fix/imm-7 two.txt; C2=$(git -C "$TR" rev-parse huddle/c2)
gate "flow-take fast-forwards a fix child that built on the PR branch" 0 "on fix/imm-7" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/c2 --head "$C2"
[ "$(git -C "$W/own7" rev-parse HEAD)" = "$C2" ] && ok "flow-take moved the issue's worktree to the fix child's tip" || bad "flow-take did not fast-forward"
child huddle/c3 main three.txt; C3=$(git -C "$TR" rev-parse huddle/c3)
gate "flow-take refuses a fix child that did not start from the PR branch" 3 "did not start from the PR branch" "$D/flow-take" IMM-7 --repo "$TR" --branch huddle/c3 --head "$C3"
[ "$(git -C "$W/own7" rev-parse HEAD)" = "$C2" ] && ok "a refused flow-take leaves the worktree where it was" || bad "a refused flow-take moved the worktree"

# A child that worked in its own /repos pushed its branch to origin (IMM-3099): flow-take fetches it.
OR=$W/take-origin.git; git init -q --bare -b main "$OR"; git -C "$TR" remote add origin "$OR"; git -C "$TR" push -q origin main
CL=$W/take-clone; git clone -q "$OR" "$CL"; git -C "$CL" checkout -q -b huddle/r1; echo r > "$CL/r.txt"; $G -C "$CL" add -A; $G -C "$CL" commit -q -m r; R1=$(git -C "$CL" rev-parse HEAD); git -C "$CL" push -q origin huddle/r1
gate "flow-take says to push when the branch is on neither side" 3 "must push its branch" "$D/flow-take" IMM-10 --repo "$TR" --branch huddle/unpushed --head "$R1"
gate "flow-take fetches a pushed branch the repository lacks" 0 "on fix/imm-10" "$D/flow-take" IMM-10 --repo "$TR" --branch huddle/r1 --head "$R1" --worktree "$W/own10"
[ "$(git -C "$W/own10" rev-parse HEAD)" = "$R1" ] && ok "flow-take: worktree at the fetched tip" || bad "flow-take fetched tip"
gate "flow-take refuses a stale local tip and says to push" 3 "ask it to push" "$D/flow-take" IMM-11 --repo "$TR" --branch huddle/c1 --head 0000000 --worktree "$W/own11"

# --own names the PR branch (IMM-2888); --branch stays the child's.
child huddle/o1 main own.txt; O1=$(git -C "$TR" rev-parse huddle/o1)
gate "flow-take refuses --own main" 3 "will not use 'main'" "$D/flow-take" IMM-8 --repo "$TR" --branch huddle/o1 --head "$O1" --own main --worktree "$W/own8"
gate "flow-take refuses --own that is not a branch name" 3 "is not a branch name" "$D/flow-take" IMM-8 --repo "$TR" --branch huddle/o1 --head "$O1" --own 'a..b' --worktree "$W/own8"
gate "flow-take honours --own on the first take" 0 "on fix/imm-8-b" "$D/flow-take" IMM-8 --repo "$TR" --branch huddle/o1 --head "$O1" --own fix/imm-8-b --worktree "$W/own8"
{ [ "$(git -C "$W/own8" branch --show-current)" = fix/imm-8-b ] && [ "$(FL "$D/flow-state" get IMM-8 take.branch)" = fix/imm-8-b ]; } && ok "flow-take --own: worktree on fix/imm-8-b, recorded" || bad "flow-take --own branch"
child huddle/o2 fix/imm-8-b own2.txt; O2=$(git -C "$TR" rev-parse huddle/o2)
gate "flow-take refuses a later --own that differs" 3 "cannot change it" "$D/flow-take" IMM-8 --repo "$TR" --branch huddle/o2 --head "$O2" --own fix/imm-8-c
gate "flow-take keeps the recorded branch for a fix child with no --own" 0 "on fix/imm-8-b" "$D/flow-take" IMM-8 --repo "$TR" --branch huddle/o2 --head "$O2"
grep -q 'BRANCH=${BRANCH:-$(stget take.branch)}' "$D/flow-pr" && ok "flow-pr defaults its branch to the recorded take.branch" || bad "flow-pr ignores take.branch"

git -C "$TR" branch fix/imm-6 main
gate "flow-take refuses to reuse a leftover fix branch with no flow worktree" 3 "already exists" "$D/flow-take" IMM-6 --repo "$TR" --branch huddle/c1 --head "$C1" --worktree "$W/own6"

if command -v jq >/dev/null; then
# flow-take moves the issue to In Progress from Blocked, Todo or Backlog (IMM-2925).
# A fake Linear (curl on PATH, FLOW_LINEAR_URL unused by it): its state is a file, its
# mutations go to a log, and FAKE_LINEAR_DOWN makes every call fail. No network.
LFB=$W/linbin; mkdir -p "$LFB"
cat > "$LFB/curl" <<'EOS2'
#!/bin/bash
[ -n "${FAKE_LINEAR_DOWN:-}" ] && exit 7
body=$(cat)
case "$body" in
  *issueUpdate*) grep -o '"s": *"[^"]*"' <<<"$body" | sed 's/.*"id-//; s/"$//' > "$FAKE_LIN/state"; echo update >> "$FAKE_LIN/log" ;;
  *commentCreate*) echo comment >> "$FAKE_LIN/log"; grep -o '"body": *"[^"]*' <<<"$body" >> "$FAKE_LIN/comments"
                   echo '{"data":{"commentCreate":{"success":true}}}' ;;
  *) printf '{"data":{"issue":{"id":"uuid-1","state":{"name":"%s"},"team":{"states":{"nodes":[{"id":"id-Todo","name":"Todo"},{"id":"id-In Progress","name":"In Progress"},{"id":"id-Blocked","name":"Blocked"},{"id":"id-Backlog","name":"Backlog"},{"id":"id-In Review","name":"In Review"},{"id":"id-Done","name":"Done"},{"id":"id-Canceled","name":"Canceled"}]}}}}}\n' "$(cat "$FAKE_LIN/state")" ;;
esac
EOS2
chmod +x "$LFB/curl"
# lin_issue <n> <state>: a fresh issue with that Linear state and a child commit ready to take.
lin_issue() {
  mkdir -p "$W/lin/$1"; printf '%s' "$2" > "$W/lin/$1/state"; : > "$W/lin/$1/log"; : > "$W/lin/$1/comments"
  $G -C "$TR" checkout -q -b "huddle/lin$1" main && $G -C "$TR" commit -q --allow-empty -m "child $1" && LSHA=$(git -C "$TR" rev-parse HEAD)
  $G -C "$TR" checkout -q main
}
# lin_take <n> [env assignments...]: run flow-take for issue n with fake Linear; sets LRC and LOUT.
lin_take() {
  local n=$1; shift
  LOUT=$(env -i PATH="$LFB:$PATH" HOME="$W" FLOW_HOME="$W/lfh" FAKE_LIN="$W/lin/$n" "$@" \
    "$D/flow-take" "IMM-$n" --repo "$TR" --branch "huddle/lin$n" --head "$LSHA" --worktree "$W/lin-wt$n" 2>&1); LRC=$?
}
lin_state() { cat "$W/lin/$1/state"; }
lin_updates() { grep -c '^update$' "$W/lin/$1/log"; }

k=60
for pair in "Blocked:In Progress" "Todo:In Progress" "Backlog:In Progress" "In Review:In Review" "In Progress:In Progress" "Done:Done" "Canceled:Canceled"; do
  k=$((k + 1)); from=${pair%%:*}; to=${pair#*:}
  lin_issue $k "$from"; lin_take $k LINEAR_API_KEY=lk
  if [ "$LRC" = 0 ] && [ "$(lin_state $k)" = "$to" ]; then ok "flow-take on $from issue leaves it $to"; else bad "flow-take on $from issue: rc=$LRC state=$(lin_state $k) (want $to) ${LOUT:0:200}"; fi
  if [ "$from" = Blocked ] && [ "$to" = "In Progress" ]; then
    grep -q 'work resumed' "$W/lin/$k/comments" && ok "flow-take comments that work resumed on a Blocked issue" || bad "flow-take did not comment on a Blocked issue"
  else
    [ ! -s "$W/lin/$k/comments" ] && ok "flow-take adds no comment on a $from issue" || bad "flow-take commented on a $from issue"
  fi
  if [ "$from" = "$to" ]; then
    [ "$(lin_updates $k)" = 0 ] && ok "flow-take sends no state write for a $from issue" || bad "flow-take wrote state for a $from issue"
  fi
done

lin_issue 70 Blocked; lin_take 70 LINEAR_API_KEY=lk FAKE_LINEAR_DOWN=1
{ [ "$LRC" = 0 ] && grep -q "WARNING: could not read IMM-70" <<<"$LOUT" && grep -q "$W/lin-wt70" <<<"$LOUT"; } && ok "flow-take warns and still takes when Linear is down" || bad "flow-take with Linear down: rc=$LRC ${LOUT:0:200}"
[ "$(lin_updates 70)" = 0 ] && ok "flow-take with Linear down writes nothing" || bad "flow-take with Linear down wrote state"

lin_issue 71 Todo; lin_take 71 LINEAR_API_KEY= 
{ [ "$LRC" = 0 ] && grep -q 'no Linear key' <<<"$LOUT"; } && ok "flow-take warns and still takes with no Linear key" || bad "flow-take with no key: rc=$LRC ${LOUT:0:200}"

lin_issue 72 Blocked; LSHA=0000000
lin_take 72 LINEAR_API_KEY=lk
[ "$LRC" = 3 ] && [ "$(lin_state 72)" = Blocked ] && [ "$(lin_updates 72)" = 0 ] && ok "a refused flow-take leaves a Blocked issue Blocked" || bad "refused flow-take moved state: rc=$LRC state=$(lin_state 72)"
else
  echo "SKIP flow-take Linear state cases (no jq here; CI image has none)"
fi

# flow-ci IMM-n runs against the repo flow-pr recorded.
FL "$D/flow-state" set IMM-3 pr.number=5 pr.head=abc123 pr.nwo=x/other >/dev/null
gate "flow-ci IMM-n refuses a --repo other than the recorded PR's" 3 "is in x/other but --repo is o/r" "$D/flow-ci" IMM-3 --repo "$GR"

# Every gate refuses with nothing recorded.
gate "flow-pr refuses before flow-check" 3 "flow-check has not passed" "$D/flow-pr" IMM-9 --title t --repo "$GR"
gate "flow-ci refuses with no PR recorded" 3 "no PR is recorded" "$D/flow-ci" IMM-9 --repo "$GR"
gate "flow-findings refuses with no PR recorded" 3 "no PR is recorded" "$D/flow-findings" IMM-9 --head abc --blocking 0
gate "flow-ready refuses with no PR recorded" 3 "no PR is recorded" "$D/flow-ready" IMM-9
gate "flow-check refuses a worktree that changes nothing" 3 "nothing in" "$D/flow-check" IMM-9 --repo "$GR" --check true

# flow-check: a failing check records nothing, a passing one records head and tree.
echo one > "$GR/f.txt"
gate "flow-check exits 1 on a failing check" 1 "nothing was recorded" "$D/flow-check" IMM-9 --repo "$GR" --check false
nostate check.result && ok "a failed flow-check leaves no pass" || bad "a failed flow-check recorded a pass"
FL "$D/flow-state" set IMM-9 check.result=pass check.tree=stale >/dev/null
FL "$D/flow-check" IMM-9 --repo "$GR" --check false >/dev/null 2>&1; nostate check.result && ok "a new flow-check clears the old pass before it runs" || bad "a failed rerun kept the old pass"
gate "flow-check passes and says so" 0 "passed at HEAD" "$D/flow-check" IMM-9 --repo "$GR" --check true
{ [ "$(SG check.result)" = pass ] && [ "$(SG check.head)" = "$(git -C "$GR" rev-parse HEAD)" ] && [ "$(SG check.tree)" = "$(git -C "$GR" write-tree)" ]; } && ok "flow-check records the pass, the head and the tree" || bad "flow-check record"

# flow-pr: an edit after the check is refused; the checked tree becomes a commit and a draft PR.
echo two >> "$GR/f.txt"
gate "flow-pr refuses a tree changed since flow-check" 3 "tree changed since flow-check" "$D/flow-pr" IMM-9 --title t --repo "$GR"
FL "$D/flow-check" IMM-9 --repo "$GR" --check true >/dev/null 2>&1
gate "flow-pr opens the draft PR" 0 "PR #42 is open as a draft" "$D/flow-pr" IMM-9 --title "do the thing" --repo "$GR"
HEAD1=$(git -C "$GR" rev-parse HEAD)
{ [ "$(git --git-dir="$GO" rev-parse refs/heads/fix/imm-9)" = "$HEAD1" ] && [ "$(SG pr.number)" = 42 ] && [ "$(SG pr.head)" = "$HEAD1" ]; } && ok "flow-pr pushes the head to fix/imm-9 and records the PR" || bad "flow-pr push or record"
{ [ "$(git -C "$GR" log -1 --format=%s)" = "IMM-9: do the thing" ] && [ "$(git -C "$GR" log -1 --format=%an)" = "kit-pai-app[bot]" ] \
  && grep -q '^gh pr create --draft ' "$W/gfake/log" && [ "$(head -1 "$W/gfake/body")" = "Fixes IMM-9." ]; } && ok "flow-pr commits as the bot, opens a draft, body starts Fixes IMM-9." || bad "flow-pr commit or PR text"

# flow-ready needs CI, a review of the same head and no blocking finding.
gate "flow-ready refuses without CI" 3 "CI has not passed" "$D/flow-ready" IMM-9
FL "$D/flow-state" set IMM-9 ci.result=pass ci.head=old >/dev/null
FL FAKE_BRANCH=nope "$D/flow-ci" IMM-9 --repo "$GR" --timeout 1 --interval 1 >/dev/null 2>&1; rc=$?
{ [ "$rc" = 2 ] && nostate ci.result; } && ok "flow-ci with no answer clears the old CI record and records none" || bad "flow-ci kept an old record after no answer (rc=$rc)"
if command -v jq >/dev/null; then
  gate "flow-ci IMM-n waits on the recorded head and records the verdict" 0 "CI passed on PR #42" "$D/flow-ci" IMM-9 --repo "$GR"
  { [ "$(SG ci.result)" = pass ] && [ "$(SG ci.head)" = "$HEAD1" ]; } && ok "flow-ci records ci.result and ci.head" || bad "flow-ci record"
else
  echo "SKIP flow-ci IMM-n happy path (no jq here; CI image has none)"
  FL "$D/flow-state" set IMM-9 ci.result=pass ci.head="$HEAD1" >/dev/null
fi
gate "flow-ready refuses without a review" 3 "no review is recorded" "$D/flow-ready" IMM-9
gate "flow-findings refuses a review of another head" 3 "review the current head" "$D/flow-findings" IMM-9 --head 0000000 --blocking 0
gate "flow-findings records blocking findings" 0 "1 blocking" "$D/flow-findings" IMM-9 --head "$HEAD1" --blocking 1
gate "flow-ready refuses while a blocking finding is unresolved" 3 "1 blocking finding" "$D/flow-ready" IMM-9
FL "$D/flow-state" set IMM-9 ci.head=deadbeef >/dev/null
FL "$D/flow-findings" IMM-9 --head "$HEAD1" --blocking 0 >/dev/null 2>&1
gate "flow-ready refuses a CI record for another head" 3 "CI record is for" "$D/flow-ready" IMM-9
FL "$D/flow-state" set IMM-9 ci.head="$HEAD1" review.head=deadbeef >/dev/null
gate "flow-ready refuses a review of another head" 3 "review is of" "$D/flow-ready" IMM-9
FL "$D/flow-state" set IMM-9 review.head="$HEAD1" pr.head=cafe1234 ci.head=cafe1234 review.head=cafe1234 >/dev/null
gate "flow-ready refuses when GitHub's PR head is not the recorded one" 3 "no longer at" "$D/flow-ready" IMM-9
FL "$D/flow-state" set IMM-9 pr.head="$HEAD1" ci.head="$HEAD1" review.head="$HEAD1" >/dev/null
[ ! -e "$W/gfake/ready" ] && ok "no refused flow-ready marked the PR ready" || bad "a refused flow-ready ran gh pr ready"
gate "flow-ready marks the PR ready when every gate is met" 0 "PR #42 is ready for review" "$D/flow-ready" IMM-9
{ [ -e "$W/gfake/ready" ] && [ "$(SG ready.head)" = "$HEAD1" ]; } && ok "flow-ready ran gh pr ready and recorded it" || bad "flow-ready did not mark ready"

# A fix: a new tree needs a new check; the push reuses the PR and clears the later records.
echo three >> "$GR/f.txt"
FL "$D/flow-check" IMM-9 --repo "$GR" --check true >/dev/null 2>&1
gate "flow-pr updates the open PR" 0 "PR #42 is open as a draft" "$D/flow-pr" IMM-9 --title "do the thing" --repo "$GR"
{ [ "$(grep -c '^gh pr create' "$W/gfake/log")" = 1 ] && [ "$(SG pr.head)" = "$(git -C "$GR" rev-parse HEAD)" ] && [ "$(SG pr.head)" != "$HEAD1" ]; } && ok "a second flow-pr pushes and opens no second PR" || bad "second flow-pr opened another PR or kept the old head"
{ nostate review.head && nostate ci.result && nostate ready.head; } && ok "a new push clears the review, CI and ready records" || bad "old records survived a push"
gate "flow-ready refuses after the new push" 3 "CI has not passed" "$D/flow-ready" IMM-9
gate "flow-pr refuses another branch for an open PR" 3 "already has PR #42" "$D/flow-pr" IMM-9 --title t --branch other --repo "$GR"
git -C "$GR" add -A; FL "$D/flow-state" set IMM-8 check.result=pass check.tree="$(git -C "$GR" write-tree)" >/dev/null
gate "flow-pr refuses to push to main" 3 "will not push to" "$D/flow-pr" IMM-8 --title t --branch main --repo "$GR"

# The skill bundle: agentskills.io frontmatter, and it names every gate it depends on.
SK=$PWD/skills/issue-flow/SKILL.md
python3 -I - "$SK" <<'PY' && ok "issue-flow SKILL.md: valid name and description, invoked for 'work issue IMM-n'" || bad "issue-flow SKILL.md frontmatter"
import re, sys
t = open(sys.argv[1]).read()
m = re.match(r"---\n(.*?)\n---\n", t, re.S)
assert m
fm = dict(l.split(": ", 1) for l in m.group(1).split("\n"))
assert fm["name"] == "issue-flow" and re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", fm["name"]) and len(fm["name"]) <= 64
assert 0 < len(fm["description"]) <= 1024 and "work issue IMM-n" in fm["description"]
PY
for g in flow-check flow-pr flow-findings flow-ci flow-ready; do grep -q "$g" "$SK" && ok "SKILL.md names $g" || bad "SKILL.md does not name $g"; done
grep -q 'profile: "coder"' "$SK" && ok "SKILL.md dispatches the coder profile" || bad "SKILL.md does not use the coder profile"
grep -q 'profile: "reviewer"' "$SK" && ok "SKILL.md dispatches the reviewer profile" || bad "SKILL.md does not use the reviewer profile"
grep -q 'do not run `pnpm install`' "$SK" && ok "SKILL.md tells the parent not to run the checks itself" || bad "SKILL.md lacks the do-not-run-checks rule"
grep -q 'never `cd` into or run `git checkout`' "$SK" && grep -q 'start with `huddle/`' "$SK" && ok "SKILL.md briefs the coder to stay in its own worktree" || bad "SKILL.md coder brief lacks the worktree rule"
grep -q -- '--own' "$SK" && grep -q "never the name you want for the PR" "$SK" && ok "SKILL.md explains flow-take --branch vs --own" || bad "SKILL.md lacks the --branch/--own note"
# flow-autocheck runs what CI runs for ui/ (IMM-2888): install is skipped here (node_modules present), then the
# three commands in order, the whole suite, no file filter.
AC=$W/ac; git init -q -b main "$AC"; mkdir -p "$AC/ui/node_modules" "$AC/fakebin"; echo '{"name":"ui"}' > "$AC/ui/package.json"
printf '#!/bin/bash\necho "PNPM $*" >> "$AC_LOG"\n[ "$*" = "${AC_FAIL:-none}" ] && exit 1\nexit 0\n' > "$AC/fakebin/pnpm"; chmod +x "$AC/fakebin/pnpm"
$G -C "$AC" add -A >/dev/null 2>&1; $G -C "$AC" commit -q --allow-empty -m base; git -C "$AC" update-ref refs/remotes/origin/main HEAD
echo x > "$AC/ui/a.ts"; git -C "$AC" add -A
out=$(cd "$AC" && AC_LOG="$W/ac.log" PATH="$AC/fakebin:$PATH" "$D/flow-autocheck" 2>&1); rc=$?
{ [ "$rc" = 0 ] && [ "$(tr '\n' ',' < "$W/ac.log")" = 'PNPM run check:client,PNPM check,PNPM run test,' ] && grep -q 'CI pins 22.23.4' <<<"$out"; } && ok "flow-autocheck runs ui check:client, check and the whole test suite" || bad "flow-autocheck ui: rc=$rc log=$(tr '\n' ',' < "$W/ac.log") ${out:0:200}"
: > "$W/ac.log"; out=$(cd "$AC" && AC_LOG="$W/ac.log" AC_FAIL="check" PATH="$AC/fakebin:$PATH" "$D/flow-autocheck" 2>&1); rc=$?
{ [ "$rc" = 1 ] && ! grep -q 'run test' "$W/ac.log"; } && ok "flow-autocheck stops at the first failing ui command" || bad "flow-autocheck ui failure: rc=$rc"
grep -q 'FLOW_CODER' "$SK" && bad "SKILL.md still reads a FLOW_CODER variable" || ok "SKILL.md reads no FLOW_CODER variable"

# gh-app-token: a ready-made token passes through; no identity is an error.
t=$(env -i PATH="$PATH" HOME="$W" GH_TOKEN_STATIC=tok123 node "$D/gh-app-token" 2>&1)
[ "$t" = tok123 ] && ok "gh-app-token prints GH_TOKEN_STATIC" || bad "gh-app-token static: $t"
out=$(env -i PATH="$PATH" HOME="$W" node "$D/gh-app-token" 2>&1); rc=$?
{ [ "$rc" = 1 ] && grep -q 'no App identity' <<<"$out"; } && ok "gh-app-token with no identity exits 1" || bad "gh-app-token no identity: rc=$rc ${out:0:100}"
out=$(env -i PATH="$PATH" HOME="$W" GITHUB_APP_CLIENT_ID=c GITHUB_APP_INSTALLATION_ID=1 GITHUB_APP_PRIVATE_KEY=notapem node "$D/gh-app-token" 2>&1); rc=$?
{ [ "$rc" = 1 ] && grep -q 'not a usable RSA PEM' <<<"$out"; } && ok "gh-app-token refuses a bad key before any request" || bad "gh-app-token bad key: rc=$rc ${out:0:100}"

# The image: cline pinned to an exact version, the scripts copied, the stage CI builds.
DF=$PWD/Dockerfile
T=$PWD/cline-tools
python3 -I - "$T" <<'PY' && ok "cline-tools: exact version in package.json, locked in package-lock.json" || bad "cline-tools pin"
import json, re, sys
p = json.load(open(sys.argv[1] + "/package.json")); l = json.load(open(sys.argv[1] + "/package-lock.json"))
v = p["dependencies"]["cline"]
assert re.fullmatch(r"\d+\.\d+\.\d+", v), v
assert l["packages"]["node_modules/cline"]["version"] == v
assert len(l["packages"]) > 20 and all("integrity" in x for k, x in l["packages"].items() if k)
PY
grep -q 'npm ci' "$DF" && ok "Dockerfile installs cline with npm ci" || bad "Dockerfile does not use npm ci"
grep -qE 'npm install .*cline' "$DF" && bad "Dockerfile installs cline unlocked" || ok "no unlocked cline install"
grep -q '^FROM ${HARNESS_IMAGE} AS cline-tools$' "$DF" && grep -q '^FROM cline-tools$' "$DF" && ok "Dockerfile keeps the harness base through the cline-tools stage" || bad "Dockerfile stage chain"
grep -qE '^(ENTRYPOINT|CMD)' "$DF" && bad "Dockerfile sets ENTRYPOINT or CMD" || ok "Dockerfile sets no ENTRYPOINT or CMD"
grep -qiE 'ENV .*(TOKEN|KEY|SECRET|PASSWORD)=' "$DF" && bad "Dockerfile bakes a credential into ENV" || ok "Dockerfile bakes no credential into ENV"

# The issue-flow skill keeps its end-turn-and-resume flow (IMM-3103): children
# are dispatched in the background, the wait is recorded, the turn ends, and
# the [Sub-agent finished] message resumes it.
SK=$PWD/skills/issue-flow/SKILL.md
for want in 'background: true' 'wait.step' 'wait.child' 'end your turn' '[Sub-agent finished]' 'background: false'; do
  grep -qF -- "$want" "$SK" && ok "issue-flow skill still says: $want" || bad "issue-flow skill lost: $want"
done

echo "cline-check: $FAILS failure(s)"
exit "$FAILS"
