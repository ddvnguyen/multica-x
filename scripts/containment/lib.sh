#!/usr/bin/env bash
# scripts/containment/lib.sh — shared helpers for the containment scripts (M-940 S4 / M-1142).
# Sourced by migrate.sh, rehearse.sh and netns.sh; never executed directly.
set -euo pipefail

containment_log() { printf '[containment %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
containment_die() { containment_log "ERROR: $*"; exit 1; }
containment_require_root() {
  [ "$(id -u)" -eq 0 ] || containment_die "must run as root (Owner step)"
}

# containment_valid_abs_path PATH
# True for a plain absolute path without traversal or shell/control characters.
containment_valid_abs_path() {
  local p="$1"
  [ -n "$p" ] || return 1
  [ "$p" != "/" ] || return 1
  case "$p" in
    /*) ;;
    *) return 1 ;;
  esac
  case "$p" in
    *..*|*$'\n'*|*$'\r'*|*$'\t'*|*' '*|*'"'*|*"'"*) return 1 ;;
  esac
  return 0
}

# containment_path_under PATH DIR
# True when PATH is strictly below DIR (both plain absolute paths).
containment_path_under() {
  local p="$1" d="${2%/}"
  [ -n "$d" ] || return 1
  [ "$p" != "$d" ] || return 1
  case "$p" in
    "$d"/*) return 0 ;;
    *) return 1 ;;
  esac
}

# containment_require_root_owned_dir DIR
# State and list directories must be real root-owned 0700 directories: agent
# runs (user ddv) can write /mnt/workspace, so nothing root trusts may live in
# a directory they own.
containment_require_root_owned_dir() {
  local dir="$1" uid mode
  [ -e "$dir" ] || containment_die "state dir $dir does not exist"
  [ -L "$dir" ] && containment_die "state dir $dir is a symlink; refusing"
  [ -d "$dir" ] || containment_die "state dir $dir is not a directory"
  uid="$(stat -c '%u' -- "$dir")"
  mode="$(stat -c '%a' -- "$dir")"
  [ "$uid" = "0" ] || containment_die "state dir $dir is not root-owned (uid $uid); refusing"
  [ "$mode" = "700" ] || containment_die "state dir $dir is mode $mode, not 700; refusing"
}

# containment_ensure_root_owned_dir DIR
# Creates DIR as root:root 0700 when missing, refuses any existing non-root or
# non-0700 directory (including a symlink).
containment_ensure_root_owned_dir() {
  local dir="$1"
  if [ -e "$dir" ] || [ -L "$dir" ]; then
    containment_require_root_owned_dir "$dir"
  else
    install -d -m 700 -o root -g root -- "$dir"
    containment_require_root_owned_dir "$dir"
  fi
}

# containment_require_root_owned_file FILE
# State and list files must be regular root-owned files, never symlinks, not
# readable or writable by group/other (mode 0600/0400).
containment_require_root_owned_file() {
  local f="$1" uid mode mode_num
  [ -e "$f" ] || containment_die "state file $f does not exist"
  [ -L "$f" ] && containment_die "state file $f is a symlink; refusing"
  [ -f "$f" ] || containment_die "state file $f is not a regular file"
  uid="$(stat -c '%u' -- "$f")"
  mode="$(stat -c '%a' -- "$f")"
  [ "$uid" = "0" ] || containment_die "state file $f is not root-owned (uid $uid); refusing"
  mode_num=$((8#$mode))
  [ $((mode_num & 077)) -eq 0 ] || containment_die "state file $f is mode $mode; refusing group/other access"
}

# manifest_record_path MANIFEST PATH...
#
# Record each path with lstat (symlinks are never followed) as a tab-separated
# line:
#   type <TAB> path <TAB> owner <TAB> group <TAB> mode <TAB> link-target-or-dash
#
# The type lets restore treat symlinks specially: GNU chmod follows a symlink
# and would change the target (the M-1142 rollback bug).
manifest_record_path() {
  local manifest="$1"; shift
  local p type owner group mode target
  for p in "$@"; do
    [ -e "$p" ] || [ -L "$p" ] || continue
    type="$(stat -c '%F' -- "$p" 2>/dev/null || echo unknown)"
    owner="$(stat -c '%U' -- "$p")"
    group="$(stat -c '%G' -- "$p")"
    mode="$(stat -c '%a' -- "$p")"
    target="-"
    if [ -L "$p" ]; then
      target="$(readlink -- "$p")"
    fi
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$type" "$p" "$owner" "$group" "$mode" "$target" >> "$manifest"
  done
}

# manifest_record_tree MANIFEST DIR
# Record DIR and every path below it without following symlinks.
manifest_record_tree() {
  local manifest="$1" dir="$2" p
  [ -e "$dir" ] || [ -L "$dir" ] || return 0
  manifest_record_path "$manifest" "$dir"
  if [ -d "$dir" ] && [ ! -L "$dir" ]; then
    while IFS= read -r -d '' p; do
      manifest_record_path "$manifest" "$p"
    done < <(find -P "$dir" -mindepth 1 -print0 2>/dev/null || true)
  fi
}

containment_chown() {
  local cmd="${MANIFEST_CHOWN:-chown}"
  "$cmd" "$@"
}
containment_chmod() {
  local cmd="${MANIFEST_CHMOD:-chmod}"
  "$cmd" "$@"
}

_manifest_restore_entry() {
  local type="$1" p="$2" owner="$3" group="$4" mode="$5"
  local cur_owner cur_group
  if [ "$type" = "symbolic link" ]; then
    # Never chmod a symlink: GNU chmod follows it and changes the target file.
    cur_owner="$(stat -c '%U' -- "$p" 2>/dev/null || true)"
    cur_group="$(stat -c '%G' -- "$p" 2>/dev/null || true)"
    if [ "$cur_owner:$cur_group" != "$owner:$group" ]; then
      containment_chown -h "$owner:$group" -- "$p" 2>/dev/null || return 1
    fi
    return 0
  fi
  [ -e "$p" ] || return 1
  cur_owner="$(stat -c '%U' -- "$p")"
  cur_group="$(stat -c '%G' -- "$p")"
  if [ "$cur_owner:$cur_group" != "$owner:$group" ]; then
    containment_chown "$owner:$group" -- "$p" || return 1
  fi
  if [ -n "$mode" ] && [ "$(stat -c '%a' -- "$p")" != "$mode" ]; then
    containment_chmod "$mode" -- "$p" || return 1
  fi
}

# manifest_restore MANIFEST
# Restore recorded paths in reverse order. Symlinks get chown -h only; regular
# files and directories get owner/group and mode. Returns non-zero if any
# entry could not be restored.
manifest_restore() {
  local manifest="$1" failures=0
  local type p owner group mode target
  [ -f "$manifest" ] || return 0
  while IFS=$'\t' read -r type p owner group mode target; do
    [ -n "$p" ] || continue
    if ! _manifest_restore_entry "$type" "$p" "$owner" "$group" "$mode"; then
      printf 'rollback: failed to restore %s\n' "$p" >&2
      failures=$((failures + 1))
    fi
  done < <(tac -- "$manifest")
  [ "$failures" -eq 0 ]
}

# manifest_chown_new MANIFEST ROOT OWNER [GROUP]
#
# Rollback also returns files that mmx-* created after apply: anything under
# ROOT that is not in MANIFEST (which holds the pre-apply tree) is chowned back
# to OWNER[:GROUP]. The manifest must have been written with manifest_record_tree.
manifest_chown_new() {
  local manifest="$1" root="$2" owner="$3" group="${4:-}" failures=0
  [ -d "$root" ] || return 0
  local dest="$owner${group:+:$group}"
  local -A known=()
  local type p o g m t cur
  if [ -f "$manifest" ]; then
    while IFS=$'\t' read -r type p o g m t; do
      [ -n "$p" ] && known["$p"]=1
    done < "$manifest"
  fi
  while IFS= read -r -d '' p; do
    if [ -z "${known[$p]+x}" ]; then
      cur="$(stat -c '%U:%G' -- "$p" 2>/dev/null || true)"
      if [ "$cur" != "$dest" ]; then
        if [ -L "$p" ]; then
          containment_chown -h "$dest" -- "$p" || { failures=$((failures + 1)); continue; }
        else
          containment_chown "$dest" -- "$p" || { failures=$((failures + 1)); continue; }
        fi
      fi
      if [ -L "$p" ]; then
        containment_log "rollback: returned new symlink $p to $dest"
      else
        containment_log "rollback: returned new path $p to $dest"
      fi
    fi
  done < <(find -P "$root" -mindepth 1 -print0 2>/dev/null || true)
  [ "$failures" -eq 0 ]
}
