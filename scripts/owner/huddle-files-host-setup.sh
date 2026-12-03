#!/usr/bin/env bash
# Owner script for node-a (IMM-2463): lets the owner reach the
# huddle-go project files over Samba and SSH. An agent does NOT run this; the
# owner does, with sudo, on the host. It never prompts (it is meant to run via
# `!` in a session with no TTY).
#
# Dry run by default: it prints what it would do. Add --yes to apply.
#
#   sudo scripts/owner/huddle-files-host-setup.sh                 # plan
#   sudo scripts/owner/huddle-files-host-setup.sh --yes           # apply
#
# What it does, each step skipped if already done:
#   1. group huddle-files with gid 10001 (the harness gid), and a no-login system
#      user huddle-files with uid 10001 (Samba's force user needs a name that
#      resolves; a bare number does not), owner added to the group
#   2. the links folder (default ~owner/huddle), a symlink farm for SSH and
#      VS Code only (cmd/huddle-files-links keeps it)
#   3. an empty Samba include file and ONE marker-guarded line in smb.conf,
#      "include = <file>". Nothing else in smb.conf changes: no [global]
#      edits, no wide links, no unix extensions change. The shares themselves
#      (one per project, named huddle-<env>-<org>-<slug>, each over the real
#      export folder) are written into the include file by
#      huddle-files-links -samba-include, which you run as a user that may
#      write that file. Samba is then reloaded: smbcontrol all reload-config.
#   4. optional --acl-ns NS: default ACL g:huddle-files:rwx on the export
#      folder for that namespace, so what the owner creates over SSH or VS
#      Code is group-writable for the agent (uid 10001) whatever the owner's
#      umask. This is the documented way. The recursive part uses rwX (execute
#      only on folders and already-executable files), the default part rwx.
#   5. testparm, then reload smbd
#
# Why per-project shares and no wide links: a share over the link farm would
# need "wide links = yes", and an agent can plant a symlink in its workspace
# (cache -> /data/k8s-nfs). The SMB client would see a normal folder, and
# deleting it from Explorer or Finder would recurse through every project, dev
# and prod. With a share per real folder and "wide links = no", Samba does not
# follow a link out of its own share.
#
# Options:
#   --yes               apply (default is a dry run)
#   --owner USER        default: $SUDO_USER, else the current user
#   --links-dir DIR     default: <owner home>/huddle
#   --smb-conf FILE     default: /etc/samba/smb.conf
#   --samba-include F   default: /etc/samba/huddle-shares.conf
#   --acl-ns NS         also set the default ACL on /data/k8s-nfs/NS
#   --export-root DIR   default: /data/k8s-nfs
set -euo pipefail

apply=0 owner="${SUDO_USER:-$(id -un)}" links_dir="" smb_conf="/etc/samba/smb.conf"
acl_ns="" export_root="/data/k8s-nfs" inc_file="/etc/samba/huddle-shares.conf"
gid=10001 group="huddle-files"
mark_begin="# BEGIN huddle-files (IMM-2463)"
mark_end="# END huddle-files (IMM-2463)"

die() { echo "huddle-files-host-setup: $*" >&2; exit 2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --yes) apply=1; shift ;;
    --owner) owner="${2:?}"; shift 2 ;;
    --links-dir) links_dir="${2:?}"; shift 2 ;;
    --smb-conf) smb_conf="${2:?}"; shift 2 ;;
    --samba-include) inc_file="${2:?}"; shift 2 ;;
    --acl-ns) acl_ns="${2:?}"; shift 2 ;;
    --export-root) export_root="${2:?}"; shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d'; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
done

owner_home=$(getent passwd "$owner" | cut -d: -f6) || true
[ -n "$owner_home" ] || die "no such user: $owner"
[ -n "$links_dir" ] || links_dir="$owner_home/huddle"
if [ "$apply" = 1 ] && [ "$(id -u)" != 0 ]; then die "--yes needs root (sudo)"; fi

# run prints the command in a dry run and runs it otherwise.
run() {
  if [ "$apply" = 1 ]; then echo "+ $*"; "$@"; else echo "would: $*"; fi
}
note() { echo "-- $*"; }

# 1. group and membership
existing=$(getent group "$gid" | cut -d: -f1 || true)
if [ -n "$existing" ] && [ "$existing" != "$group" ]; then
  die "gid $gid is already group '$existing'; use it or free the gid"
fi
if getent group "$group" >/dev/null; then
  note "group $group exists"
else
  run groupadd --gid "$gid" "$group"
fi
existing_uid=$(getent passwd "$gid" | cut -d: -f1 || true)
if [ -n "$existing_uid" ] && [ "$existing_uid" != "$group" ]; then
  die "uid $gid is already user '$existing_uid'; use it or free the uid"
fi
if getent passwd "$group" >/dev/null; then
  note "user $group exists"
else
  run useradd --system --uid "$gid" --gid "$gid" --no-create-home --shell /usr/sbin/nologin "$group"
fi
if id -nG "$owner" | tr ' ' '\n' | grep -qx "$group"; then
  note "$owner is already in $group"
else
  run usermod -aG "$group" "$owner"
  note "$owner must log in again (and restart VS Code's remote server) to get the group"
fi

# 2. links folder
if [ -d "$links_dir" ]; then note "$links_dir exists"; else run install -d -o "$owner" -g "$owner" -m 0755 "$links_dir"; fi

# 3. the include file and its one line in smb.conf
[ -f "$smb_conf" ] || die "$smb_conf not found"
if [ -f "$inc_file" ]; then
  note "$inc_file exists"
else
  run install -m 0644 /dev/null "$inc_file"
fi
if grep -qF "$mark_begin" "$smb_conf"; then
  note "$smb_conf already includes $inc_file"
else
  stamp=$(date +%Y%m%d%H%M%S)
  note "appending to $smb_conf (backup: $smb_conf.huddle-$stamp):"
  printf '%s\ninclude = %s\n%s\n' "$mark_begin" "$inc_file" "$mark_end"
  if [ "$apply" = 1 ]; then
    cp -p "$smb_conf" "$smb_conf.huddle-$stamp"
    printf '\n%s\ninclude = %s\n%s\n' "$mark_begin" "$inc_file" "$mark_end" >>"$smb_conf"
  fi
fi
if command -v pdbedit >/dev/null && ! pdbedit -L 2>/dev/null | cut -d: -f1 | grep -qx "$owner"; then
  note "$owner has no Samba password yet; run once: sudo smbpasswd -a $owner"
fi

# 4. optional default ACL (recommended)
if [ -n "$acl_ns" ]; then
  command -v setfacl >/dev/null || die "setfacl not found (apt install acl)"
  run setfacl -R -m "g:$group:rwX" "$export_root/$acl_ns"
  run setfacl -R -d -m "g:$group:rwx" "$export_root/$acl_ns"
fi

# 5. check and reload
if [ "$apply" = 1 ]; then
  testparm -s "$smb_conf" >/dev/null
  echo "+ testparm ok"
  if systemctl reload smbd 2>/dev/null; then echo "+ smbd reloaded"; else smbcontrol all reload-config; echo "+ smbcontrol reload-config"; fi
else
  echo "would: testparm -s $smb_conf, then reload smbd"
  echo "(dry run: nothing changed; re-run with --yes to apply)"
fi
