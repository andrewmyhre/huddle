#!/usr/bin/env bash
# Smoke test for the browse CLI: a local HTML fixture, no network, no model.
# Runs in the image build, and again in the built image under the runtime
# constraints (uid 10001, read-only root):
#
#   docker run --rm --user 10001:10001 --read-only --tmpfs /tmp \
#     --tmpfs /sessions/home:uid=10001,gid=10001 -e HOME=/sessions/home \
#     <image> /opt/huddle-browser/smoke/smoke.sh
#
# Prints one line per check and exits non-zero on the first failure.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
export BROWSE_PACE_MS=0
export HOME=${HOME:-/tmp/smoke-home}
BROWSE=${BROWSE:-/opt/huddle-browser/browse}
mkdir -p "$HOME"

PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$HERE/fixture" >/tmp/smoke-http.log 2>&1 &
SRV=$!
cleanup() {
  kill "$SRV" 2>/dev/null
  if [ -f "$HOME/.browser/state.json" ]; then
    local bp; bp=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["pid"])' "$HOME/.browser/state.json")
    kill "$bp" 2>/dev/null
    # Wait for Chromium to exit so nothing is still writing its profile when the build removes it.
    for _ in $(seq 50); do kill -0 "$bp" 2>/dev/null || break; sleep 0.1; done
  fi
}
trap cleanup EXIT
for _ in $(seq 50); do python3 -c "import urllib.request as u;u.urlopen('http://127.0.0.1:$PORT/index.html')" 2>/dev/null && break; sleep 0.1; done
BASE=http://127.0.0.1:$PORT

fail() { echo "FAIL: $1"; echo "--- output:"; echo "$OUT"; exit 1; }
# run <expected exit> <description> <browse args...>; output in $OUT
run() {
  local want=$1 desc=$2; shift 2
  OUT=$($BROWSE "$@" 2>&1); local rc=$?
  [ "$rc" = "$want" ] || fail "$desc (exit $rc, wanted $want)"
}
has() { grep -qF -- "$2" <<<"$OUT" || fail "$1 (missing: $2)"; }
hasnt() { grep -qF -- "$2" <<<"$OUT" && fail "$1 (unexpected: $2)"; return 0; }
# ref of the snapshot line containing every given fragment
ref() { local l; l=$(grep -F -- "$1" <<<"$SNAP" | head -n1); [ -n "$l" ] || { OUT=$SNAP; fail "no snapshot line with: $1"; }; sed -E 's/^\[([0-9]+)\].*/\1/' <<<"$l"; }
snap() { SNAP=$($BROWSE snapshot 2>&1) || { OUT=$SNAP; fail "snapshot"; }; }
ok() { echo "ok   $1"; }

# SMOKE_SKIP_OWNER is for mutation runs that bind-mount a modified copy.
[ -n "${SMOKE_SKIP_OWNER:-}" ] || [ "$(stat -c %U "$BROWSE")" = root ] || fail "browse is not root-owned"
if [ "$(id -u)" != 0 ]; then [ ! -w /opt/huddle-browser ] || fail "/opt/huddle-browser is writable by $(id -u)"; fi
ok "browse is root-owned at its absolute path"
run 0 "open" open "$BASE/index.html";                   has open "title: Fixture shop"; ok "open"
snap
grep -q '^# Fixture shop' <<<"$SNAP" || { OUT=$SNAP; fail "snapshot lacks the heading"; }
grep -qF 'Hidden link' <<<"$SNAP" && { OUT=$SNAP; fail "snapshot lists a hidden link"; }
ok "snapshot: headings, refs, hidden elements left out"
run 0 "text" text;                                      has text "Cafe 日本語 😀"; ok "text (CJK and emoji survive)"

# --- go: only a real <a href> to http(s)
LINK=$(ref 'link "Blue Widget"')
BTN=$(ref 'button "Add to cart"')
run 2 "go on a button is refused" go "$BTN";            has "go refusal" "refused"; ok "go refuses a button"
run 2 "go on mailto" go "$(ref 'link "Email us"')";     has "mailto refusal" "not http or https"; ok "go refuses a mailto: link"
run 2 "go on javascript:" go "$(ref 'link "Script link"')"; has "js refusal" "not http or https"; ok "go refuses a javascript: link"
run 2 "go on a link acting as a button" go "$(ref 'Link acting as button')"; has "role refusal" "role=button"; ok "go refuses <a role=button>"
run 2 "go on a textbox" go "$(ref 'textbox "Nickname"')"; ok "go refuses a text field"
run 0 "go on a real link" go "$LINK";                  has go "title: Blue Widget"; has go "/product.html"; ok "go follows a real link"
run 0 "text on the product" text;                       has price '$12.34'; ok "text reads the price"
run 1 "stale refs after navigating" go "$LINK";         has stale "run: browse snapshot"; ok "refs from another page are rejected"
run 0 "back" back;                                      has back "title: Fixture shop"; ok "back"

# --- the button was never pressed by go
snap
run 0 "text after refusals" text;                       has cart "Empty"; ok "a refused go did not click the button"

# --- search: only a search box
snap
run 2 "search on a password field" search "$(ref 'textbox(password)')" hunter2; has "password refusal" "refused"; ok "search refuses a password field"
run 2 "search on a plain text field" search "$(ref 'textbox "Nickname"')" bob; has "text refusal" "not a search box"; ok "search refuses a text field outside a search form"
run 2 "search on a button" search "$BTN" shoes;          ok "search refuses a button"
run 0 "search in a search form" search "$(ref 'textbox "Find products"')" widgets; has search "title: Results"; has search "q=widgets"; ok "search accepts a text input inside role=search"
run 0 "open again" open "$BASE/index.html"; snap
run 2 "search in a POST form" search "$(ref 'textbox "Post search"')" shoes; has post "POST"; ok "search refuses a POST form"
run 2 "search with an extra field" search "$(ref 'textbox "Search with extra"')" shoes; has extra "other editable fields"; ok "search refuses a form with another editable field"
run 2 "search on a password searchbox" search "$(ref 'Secret search')" hunter2; has pw "password field"; ok "search refuses a password input even with role=searchbox"
run 0 "open again" open "$BASE/index.html"; snap
run 0 "search on input type=search" search "$(ref 'searchbox "Site search"')" blue; ok "search accepts input type=search"
run 0 "open again" open "$BASE/index.html"; snap
run 0 "search on role=searchbox" search "$(ref 'searchbox "Aria search"')" blue; ok "search accepts role=searchbox"

# --- press, fill, select act on any control (the owner is asked before they run)
run 0 "open again" open "$BASE/index.html"; snap
run 0 "press" press "$(ref 'button "Add to cart"')";     run 0 "text" text; has press "In cart"; ok "press clicks a button"
run 0 "fill" fill "$(ref 'textbox "Nickname"')" some name; ok "fill"
run 0 "select" select "$(ref 'combobox "Sort by"')" Price low; has select "Price low"; ok "select"
snap; grep -qF 'value="some name"' <<<"$SNAP" || { OUT=$SNAP; fail "fill did not stick"; }
grep -qF 'hunter2' <<<"$SNAP" && { OUT=$SNAP; fail "password value leaked into the snapshot"; }

# --- screenshot, scroll, verb and path validation
run 0 "screenshot" screenshot /tmp/browse-smoke.png;    [ -s /tmp/browse-smoke.png ] || fail "screenshot file is empty"; ok "screenshot writes a png"
run 1 "screenshot outside /tmp and /workspace" screenshot /etc/browse.png; has shot "under /workspace or /tmp"; ok "screenshot refuses other folders"
echo keep > /tmp/browse-victim.txt; rm -f /tmp/browse-link.png; ln -s /tmp/browse-victim.txt /tmp/browse-link.png
run 1 "screenshot through a symlink" screenshot /tmp/browse-link.png; has symlink "symlink"
[ "$(cat /tmp/browse-victim.txt)" = keep ] || fail "screenshot wrote through a symlink"; ok "screenshot refuses a symlink at the target"
run 1 "screenshot via .. out of /tmp" screenshot /tmp/../etc/x.png; has dotdot "under /workspace or /tmp"; [ ! -e /etc/x.png ] || fail "wrote /etc/x.png"; ok "screenshot refuses /tmp/../etc/x.png"
run 1 "open a non-http url" open file:///etc/passwd;    ok "open refuses file: URLs"
run 0 "scroll" scroll down;                             run 0 "scroll up" scroll up; ok "scroll"
run 1 "unknown verb" frobnicate;                        ok "unknown verb is an error"

# --- the persistent browser: same page across calls, and a killed one is restarted
run 0 "open product" open "$BASE/product.html"
PID=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["pid"])' "$HOME/.browser/state.json")
run 0 "text sees the page from the previous call" text; has persistence '$12.34'; ok "page persists across calls"
kill -9 "$PID"; sleep 0.5
run 0 "restart after a crash" open "$BASE/index.html";   has restart "title: Fixture shop"
NEW=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["pid"])' "$HOME/.browser/state.json")
[ "$NEW" != "$PID" ] || fail "browser was not restarted"; ok "a crashed browser is restarted"
echo "SMOKE PASSED"
