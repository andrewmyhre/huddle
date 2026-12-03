#!/bin/sh
# ci-cache-guard.sh keeps the shared ci-cache volume (IMM-2160) from filling
# up (IMM-2411). Every step that mounts the volume runs it as its first
# command, before any Go or pnpm work. It trims the Go build cache when it is
# over the limit and only reports the pnpm store.
#
# It never fails the step: every error is logged to stderr and the script
# exits 0, so a broken guard costs cache, never a pipeline.
#
# Trimming the Go build cache (GOCACHE, default /ci-cache/go-build), IMM-2545:
#   - past the limit the guard evicts the least recently used files, oldest
#     mtime first, until the cache is under a low-water mark (default 70% of
#     the limit). Go touches the mtime of an entry it uses (about hourly), so
#     mtime is the LRU signal, and the warm entries survive: discarding the
#     whole cache made every pipeline after a trim compile cold (a cold ./db
#     test compile is about 360 CPU-seconds).
#   - a concurrent go process that reads an entry being removed sees a miss,
#     because cache.get treats a failed open as not found. The 256 fan-out
#     directories are never removed, so cache.Put never has to recreate one.
#   - only files under GOCACHE are listed, so go-mod, the pnpm store and
#     tools/ on the same volume are never touched.
#   - sizes: the volume is 40Gi. Pipeline 1229 measured go-build at 19868 MiB
#     and the pnpm store at 1097 MiB; go-mod and tools/ are small next to
#     them. A 20 GiB limit leaves about 18 GiB of headroom for the rest and
#     for growth between measurements, so the limit is unchanged. Trimming to
#     70% frees 6 GiB per trim, which is many pipelines of headroom, instead
#     of a cold cache every time.
#   - a trim left by an older guard (a moved-aside .trash.* tree) is deleted.
#
# The pnpm store (npm_config_store_dir, default /ci-cache/pnpm-store) is
# reported, not trimmed: pnpm store prune is not safe to run while another
# install is writing the store, and corepack has not yet put pnpm on PATH
# in the ui step when this runs.
#
# Measuring is slow: du over a 12 GiB build cache and a pnpm store of tens of
# thousands of files took 5 to 50 seconds in every step of every pipeline
# (IMM-2543), and eight steps start together. So the work is rate limited: the
# first guard to mkdir the lock directory measures, and every other guard that
# starts within CI_CACHE_GUARD_INTERVAL_MIN minutes of it logs and returns at
# once. mkdir is atomic, so only one guard wins a claim. A lock older than the
# interval is removed and claimed again; two guards that both see it expired
# can both measure, which only costs the time this saves.
#
# Environment:
#   CI_CACHE_GUARD_INTERVAL_MIN      minutes between measurements (default 10)
#   GOCACHE                          Go build cache (default /ci-cache/go-build)
#   CI_CACHE_GO_BUILD_MAX_MIB        trim above this many MiB (default 20480 = 20 GiB)
#   CI_CACHE_GO_BUILD_LOW_PCT        evict down to this percent of the limit (default 70)
#   npm_config_store_dir             pnpm store, reported only (default /ci-cache/pnpm-store)

GO_BUILD=${GOCACHE:-/ci-cache/go-build}
PNPM_STORE=${npm_config_store_dir:-/ci-cache/pnpm-store}
LIMIT_MIB=${CI_CACHE_GO_BUILD_MAX_MIB:-20480}
INTERVAL_MIN=${CI_CACHE_GUARD_INTERVAL_MIN:-10}
LOW_PCT=${CI_CACHE_GO_BUILD_LOW_PCT:-70}

log() {
  echo "ci-cache-guard: $*" >&2
}

# mib prints the size of $1 in MiB, or nothing when it cannot be measured.
mib() {
  du -sm "$1" 2>/dev/null | awk 'NR == 1 { print $1 }'
}

trim_go_build() {
  case "$GO_BUILD" in
    ""|/) log "refusing to trim GOCACHE='$GO_BUILD'"; return 0 ;;
  esac
  case "$LIMIT_MIB" in
    ''|*[!0-9]*) log "CI_CACHE_GO_BUILD_MAX_MIB='$LIMIT_MIB' is not a number, using 20480"; LIMIT_MIB=20480 ;;
  esac

  case "$LOW_PCT" in
    ''|*[!0-9]*|0) log "CI_CACHE_GO_BUILD_LOW_PCT='$LOW_PCT' is not a positive number, using 70"; LOW_PCT=70 ;;
  esac
  if [ "$LOW_PCT" -gt 100 ]; then LOW_PCT=100; fi

  parent=$(dirname "$GO_BUILD")
  base=$(basename "$GO_BUILD")

  # Deletions left by an earlier guard that died mid-trim.
  for stale in "$parent/$base".trash.*; do
    [ -e "$stale" ] && rm -rf "$stale"
  done

  if [ ! -d "$GO_BUILD" ]; then
    log "$GO_BUILD is absent, nothing to trim"
    return 0
  fi

  size=$(mib "$GO_BUILD")
  case "$size" in
    ''|*[!0-9]*) log "could not measure $GO_BUILD, leaving it"; return 0 ;;
  esac
  if [ "$size" -le "$LIMIT_MIB" ]; then
    log "$GO_BUILD is ${size} MiB, within the ${LIMIT_MIB} MiB limit"
    return 0
  fi

  low=$((LIMIT_MIB * LOW_PCT / 100))
  need=$(((size - low) * 2048)) # 512-byte blocks to free
  # stat -c is in both GNU coreutils and busybox. %b is allocated blocks, the
  # same unit du counts. Oldest mtime first; awk stops listing once enough
  # blocks are chosen, and rm -f ignores a file another process removed.
  list="$parent/$base.evict.$$"
  find "$GO_BUILD" -type f -exec stat -c '%Y %b %n' {} + 2>/dev/null |
    sort -n -k1,1 |
    awk -v need="$need" 'freed < need { freed += $2; sub(/^[0-9]+ [0-9]+ /, ""); print }' >"$list"
  count=$(wc -l <"$list" | tr -d ' ')
  tr '\n' '\0' <"$list" | xargs -0 rm -f 2>/dev/null
  rm -f "$list"
  after=$(mib "$GO_BUILD")
  log "${size} MiB is over the ${LIMIT_MIB} MiB limit, evicted the ${count} oldest files from $GO_BUILD, now ${after:-unknown} MiB (low-water ${low} MiB), newer entries kept"
}

report_pnpm_store() {
  if [ -d "$PNPM_STORE" ]; then
    size=$(mib "$PNPM_STORE")
    log "pnpm store $PNPM_STORE is ${size:-unknown} MiB (reported, not trimmed)"
  fi
}

# claim returns 0 when this guard should measure, 1 when another guard
# measured within the interval.
claim() {
  case "$INTERVAL_MIN" in
    ''|*[!0-9]*) log "CI_CACHE_GUARD_INTERVAL_MIN='$INTERVAL_MIN' is not a number, using 10"; INTERVAL_MIN=10 ;;
  esac
  lock="$(dirname "$GO_BUILD")/.ci-cache-guard.lock"
  if mkdir "$lock" 2>/dev/null; then
    return 0
  fi
  if [ -d "$lock" ] && [ -n "$(find "$lock" -maxdepth 0 -mmin "+$INTERVAL_MIN" 2>/dev/null)" ]; then
    rmdir "$lock" 2>/dev/null
    mkdir "$lock" 2>/dev/null && return 0
  fi
  # The lock cannot be made at all (read-only volume) or is fresh.
  [ -d "$lock" ] || return 0
  return 1
}

if claim; then
  trim_go_build
  report_pnpm_store
else
  log "another guard measured within the last ${INTERVAL_MIN} minutes, skipping"
fi
exit 0
