#!/usr/bin/env bash
# scripts/containment/rehearse.sh — M-1142 phase 1: reversible containment rehearsal (Owner-run, root).
#
# Creates the two service users, a root-owned read-only tool dir, copies only
# named runtime credential/config files into mmx-agent's home, builds the
# mmx-agent network namespace and starts one throwaway daemon system unit
# inside it. No live agent daemon, lane-z unit or Owner file is modified.
# --undo reverses everything this script created.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

AGENT_USER="${AGENT_USER:-mmx-agent}"
OPS_USER="${OPS_USER:-mmx-ops}"
SHARED_GROUP="${SHARED_GROUP:-mmx-run}"
OWNER_USER="${SUDO_USER:-ddv}"
OWNER_HOME="${OWNER_HOME:-/home/$OWNER_USER}"
PHASE1_ROOT="${PHASE1_ROOT:-/var/lib/mmx-containment}"
STAGE_BIN="${STAGE_BIN:-/opt/mmx/bin}"
STAGE_LIB="$(dirname "$STAGE_BIN")/lib"
AGENT_HOME="${AGENT_HOME:-/home/$AGENT_USER}"
NETNS="${NETNS:-mmx-agent}"
NETNS_DIR="${NETNS_DIR:-/etc/netns/$NETNS}"
DAEMON_PROFILE="${PHASE1_DAEMON_PROFILE:-phase1}"
UNIT_NAME="mmx-phase1-daemon.service"
UNIT_PATH="/etc/systemd/system/$UNIT_NAME"
STATE_FILE="$PHASE1_ROOT/state.env"
REPORT_FILE="$PHASE1_ROOT/report.txt"
STAGED_LIST="$PHASE1_ROOT/staged-tools.txt"
STAGED_TREES="$PHASE1_ROOT/staged-trees.txt"
COPIED_LIST="$PHASE1_ROOT/copied-files.txt"

CREATED_GROUP=0
CREATED_AGENT_USER=0
CREATED_OPS_USER=0
ADDED_GROUP_MEMBERS=""
UNIT_INSTALLED=0

write_state() {
  local tmp="$STATE_FILE.tmp.$$"
  (
    umask 077
    cat > "$tmp" <<EOF
CREATED_GROUP=$CREATED_GROUP
CREATED_AGENT_USER=$CREATED_AGENT_USER
CREATED_OPS_USER=$CREATED_OPS_USER
ADDED_GROUP_MEMBERS="$ADDED_GROUP_MEMBERS"
UNIT_INSTALLED=$UNIT_INSTALLED
AGENT_USER=$AGENT_USER
OPS_USER=$OPS_USER
SHARED_GROUP=$SHARED_GROUP
OWNER_USER=$OWNER_USER
PHASE1_ROOT=$PHASE1_ROOT
STAGE_BIN=$STAGE_BIN
AGENT_HOME=$AGENT_HOME
NETNS=$NETNS
NETNS_DIR=$NETNS_DIR
EOF
    chmod 600 "$tmp"
  )
  mv -fT -- "$tmp" "$STATE_FILE"
}

# state_load FILE
# Parse the key=value state without sourcing it (no code execution), then
# validate every value and path before undo or status uses it.
state_load() {
  local file="$1" line val key p
  containment_require_root_owned_file "$file"
  CREATED_GROUP=0
  CREATED_AGENT_USER=0
  CREATED_OPS_USER=0
  ADDED_GROUP_MEMBERS=""
  UNIT_INSTALLED=0
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      CREATED_GROUP=*) CREATED_GROUP="${line#*=}" ;;
      CREATED_AGENT_USER=*) CREATED_AGENT_USER="${line#*=}" ;;
      CREATED_OPS_USER=*) CREATED_OPS_USER="${line#*=}" ;;
      ADDED_GROUP_MEMBERS=*)
        val="${line#*=}"
        val="${val#\"}"
        val="${val%\"}"
        ADDED_GROUP_MEMBERS="$val"
        ;;
      UNIT_INSTALLED=*) UNIT_INSTALLED="${line#*=}" ;;
      AGENT_USER=*) AGENT_USER="${line#*=}" ;;
      OPS_USER=*) OPS_USER="${line#*=}" ;;
      SHARED_GROUP=*) SHARED_GROUP="${line#*=}" ;;
      OWNER_USER=*) OWNER_USER="${line#*=}" ;;
      PHASE1_ROOT=*) PHASE1_ROOT="${line#*=}" ;;
      STAGE_BIN=*) STAGE_BIN="${line#*=}" ;;
      AGENT_HOME=*) AGENT_HOME="${line#*=}" ;;
      NETNS=*) NETNS="${line#*=}" ;;
      NETNS_DIR=*) NETNS_DIR="${line#*=}" ;;
      '') ;;
      *) containment_die "unrecognized line in state file $file: $line" ;;
    esac
  done < "$file"

  for key in CREATED_GROUP CREATED_AGENT_USER CREATED_OPS_USER UNIT_INSTALLED; do
    case "${!key}" in
      0|1) ;;
      *) containment_die "invalid $key value in state file: ${!key}" ;;
    esac
  done
  for key in AGENT_USER OPS_USER SHARED_GROUP OWNER_USER; do
    case "${!key}" in
      ''|*[!a-z0-9_-]*) containment_die "invalid $key in state file: ${!key}" ;;
    esac
  done
  case "$NETNS" in
    ''|*[!A-Za-z0-9_.-]*) containment_die "invalid NETNS in state file: $NETNS" ;;
  esac
  for p in "$PHASE1_ROOT" "$STAGE_BIN" "$AGENT_HOME" "$NETNS_DIR"; do
    containment_valid_abs_path "$p" || containment_die "invalid path in state file: $p"
  done
  for p in $ADDED_GROUP_MEMBERS; do
    case "$p" in
      *[!a-z0-9_-]*) containment_die "invalid member in state file: $p" ;;
    esac
  done
}

owner_tool_dirs() {
  printf '%s\n' "$OWNER_HOME/.local/bin" "$OWNER_HOME/.bun/bin" \
    "$OWNER_HOME/.local/share/pnpm/bin" "$OWNER_HOME/.opencode/bin" \
    /usr/local/bin /usr/bin
  if [ -d "$OWNER_HOME/.nvm/versions/node" ]; then
    local d
    for d in $(ls -d "$OWNER_HOME"/.nvm/versions/node/*/bin 2>/dev/null | sort -Vr); do
      printf '%s\n' "$d"
    done
  fi
}

find_owner_tool() {
  local tool="$1" d
  while IFS= read -r d; do
    [ -e "$d/$tool" ] && { printf '%s\n' "$d/$tool"; return 0; }
  done < <(owner_tool_dirs)
  return 1
}

# ensure_agent_dir DIR
# Create DIR (strictly below AGENT_HOME) with the service user as owner.
# Refuses symlinks at any component and any pre-existing component not owned
# by AGENT_USER, so a planted link in the agent's home cannot redirect a root
# copy. In the unprivileged test harness (PHASE1_LIB_ONLY=1) ownership checks
# are skipped and the directories are created as the current user.
ensure_agent_dir() {
  local dir="$1" rel comp cur="$AGENT_HOME"
  local -a parts
  case "$dir" in
    "$AGENT_HOME"|"$AGENT_HOME"/*) ;;
    *) containment_die "refusing credential dir outside $AGENT_HOME: $dir" ;;
  esac
  if [ -L "$AGENT_HOME" ]; then
    containment_die "refusing symlink agent home: $AGENT_HOME"
  fi
  if [ ! -e "$AGENT_HOME" ]; then
    if [ "$(id -u)" -eq 0 ]; then
      install -d -m 700 -o "$AGENT_USER" -g "$AGENT_USER" "$AGENT_HOME"
    else
      mkdir -p -m 700 "$AGENT_HOME"
    fi
  fi
  if [ "$(id -u)" -eq 0 ]; then
    [ -d "$AGENT_HOME" ] || containment_die "agent home is not a directory: $AGENT_HOME"
    [ "$(stat -c '%U' -- "$AGENT_HOME")" = "$AGENT_USER" ] \
      || containment_die "agent home $AGENT_HOME is not owned by $AGENT_USER"
  fi
  rel="${dir#"$AGENT_HOME"}"
  IFS='/' read -r -a parts <<< "$rel"
  for comp in "${parts[@]}"; do
    [ -n "$comp" ] || continue
    cur="$cur/$comp"
    if [ -L "$cur" ]; then
      containment_die "refusing symlink in credential destination path: $cur"
    fi
    if [ -e "$cur" ]; then
      [ -d "$cur" ] || containment_die "credential destination component is not a directory: $cur"
      if [ "$(id -u)" -eq 0 ]; then
        [ "$(stat -c '%U' -- "$cur")" = "$AGENT_USER" ] \
          || containment_die "credential destination dir $cur is not owned by $AGENT_USER"
        chmod 700 "$cur"
      fi
    else
      if [ "$(id -u)" -eq 0 ]; then
        install -d -m 700 -o "$AGENT_USER" -g "$AGENT_USER" "$cur"
      else
        mkdir -m 700 "$cur"
      fi
    fi
  done
}

# read_owner_file SRC DST
# Read the Owner's own file as the Owner, never as root: a symlink planted in
# /home/ddv then cannot hand a root-only file to mmx-agent.
read_owner_file() {
  local src="$1" dst="$2"
  if [ "$(id -u)" -eq 0 ]; then
    runuser -u "$OWNER_USER" -- cat -- "$src" > "$dst"
  else
    cat -- "$src" > "$dst"
  fi
}

owner_head2() {
  local src="$1"
  if [ "$(id -u)" -eq 0 ]; then
    runuser -u "$OWNER_USER" -- head -c2 -- "$src" 2>/dev/null || true
  else
    head -c2 -- "$src" 2>/dev/null || true
  fi
}

copy_creds_for() {
  local runtime="$1"; shift
  local pattern src dst rel count=0 skipped=0 tmp
  for pattern in "$@"; do
    for src in $pattern; do
      if [ -L "$src" ]; then
        skipped=$((skipped + 1))
        containment_log "credential path is a symlink; refusing to follow: $src"
        continue
      fi
      [ -e "$src" ] || continue
      if [ -d "$src" ]; then
        skipped=$((skipped + 1))
        containment_log "credential path is a directory; refusing to copy the tree: $src"
        continue
      fi
      if [ ! -f "$src" ]; then
        skipped=$((skipped + 1))
        containment_log "credential path is not a regular file; refusing: $src"
        continue
      fi
      case "$src" in
        "$OWNER_HOME"/*) ;;
        *)
          skipped=$((skipped + 1))
          containment_log "credential path is outside $OWNER_HOME; refusing: $src"
          continue
          ;;
      esac
      rel="${src#"$OWNER_HOME"/}"
      dst="$AGENT_HOME/$rel"
      ensure_agent_dir "$(dirname "$dst")"
      tmp="$(mktemp -- "$(dirname "$dst")/.mmx-copy.XXXXXX")"
      chmod 600 "$tmp"
      if ! read_owner_file "$src" "$tmp"; then
        rm -f -- "$tmp"
        skipped=$((skipped + 1))
        containment_log "cannot read $src as $OWNER_USER; refusing to copy"
        continue
      fi
      if [ "$(id -u)" -eq 0 ]; then
        chown "$AGENT_USER:$AGENT_USER" "$tmp"
      fi
      chmod 600 "$tmp"
      # Atomic replace: never writes through a symlink at the destination.
      mv -fT -- "$tmp" "$dst"
      printf '%s\n' "$dst" >> "$COPIED_LIST"
      count=$((count + 1))
    done
  done
  if [ "$skipped" -gt 0 ]; then
    CRED_RESULTS="${CRED_RESULTS}${runtime}: ${count} file(s), ${skipped} path(s) refused"$'\n'
  else
    CRED_RESULTS="${CRED_RESULTS}${runtime}: ${count} file(s)"$'\n'
  fi
}

stage_binary() {
  local tool="$1" src="$2" real tmp="$STAGE_BIN/.$tool.rehearse.$$"
  real="$(readlink -f -- "$src" 2>/dev/null || true)"
  if [ -z "$real" ] || [ ! -f "$real" ]; then
    STAGE_NOTE="cannot resolve $src to a regular file"
    return 1
  fi
  rm -f -- "$tmp"
  ( umask 077; : > "$tmp" )
  if ! read_owner_file "$real" "$tmp"; then
    rm -f -- "$tmp"
    STAGE_NOTE="cannot read $real as $OWNER_USER"
    return 1
  fi
  chown root:root "$tmp"
  chmod 0755 "$tmp"
  mv -f -- "$tmp" "$STAGE_BIN/$tool"
  printf '%s\n' "$STAGE_BIN/$tool" >> "$STAGED_LIST"
  STAGED_RESULTS="${STAGED_RESULTS}${tool}: staged from $src"$'\n'
  return 0
}

# stage_node_package TOOL SRC
# Node CLI entrypoints live inside an installed package tree; copying only the
# script breaks relative requires. Copy the package root root-owned under
# /opt/mmx/lib and write a wrapper that runs it with the staged node.
stage_node_package() {
  local tool="$1" src="$2" real pkg dest tmp rel
  STAGE_NOTE=""
  real="$(readlink -f -- "$src" 2>/dev/null || true)"
  [ -n "$real" ] || { STAGE_NOTE="cannot resolve $src"; return 1; }
  pkg="$(dirname "$real")"
  while [ "$pkg" != "/" ] && [ ! -f "$pkg/package.json" ]; do pkg="$(dirname "$pkg")"; done
  if [ ! -f "$pkg/package.json" ]; then
    STAGE_NOTE="no package.json above $real"
    return 1
  fi
  dest="$STAGE_LIB/$tool"
  if [ -e "$dest" ]; then
    STAGE_NOTE="package already present at $dest (left untouched)"
    return 2
  fi
  mkdir -p "$STAGE_LIB"
  chown root:root "$STAGE_LIB"
  chmod 0755 "$STAGE_LIB"
  tmp="$STAGE_LIB/.$tool.rehearse.$$"
  rm -rf -- "$tmp"
  mkdir -- "$tmp"
  chmod 0700 "$tmp"
  local tar_rc=0
  # Read the package tree as the Owner, never as root: a planted symlink in
  # the Owner's home must not publish a root-only file under /opt/mmx/lib.
  if [ "$(id -u)" -eq 0 ]; then
    runuser -u "$OWNER_USER" -- tar -C "$pkg" -cf - . \
      | tar -C "$tmp" -xf - --no-same-owner --no-same-permissions || tar_rc=$?
  else
    tar -C "$pkg" -cf - . \
      | tar -C "$tmp" -xf - --no-same-owner --no-same-permissions || tar_rc=$?
  fi
  if [ "$tar_rc" -ne 0 ]; then
    rm -rf -- "$tmp"
    STAGE_NOTE="cannot read package $pkg as $OWNER_USER"
    return 1
  fi
  chown -R -h root:root "$tmp"
  find "$tmp" ! -type l -exec chmod go-w {} +
  mv -- "$tmp" "$dest"
  rel="${real#"$pkg"/}"
  {
    printf '#!/bin/sh\n'
    printf 'exec "%s/node" "%s/%s" "$@"\n' "$STAGE_BIN" "$dest" "$rel"
  } > "$STAGE_BIN/.$tool.wrapper.$$"
  chown root:root "$STAGE_BIN/.$tool.wrapper.$$"
  chmod 0755 "$STAGE_BIN/.$tool.wrapper.$$"
  mv -f -- "$STAGE_BIN/.$tool.wrapper.$$" "$STAGE_BIN/$tool"
  printf '%s\n' "$dest" >> "$STAGED_TREES"
  printf '%s\n' "$STAGE_BIN/$tool" >> "$STAGED_LIST"
  STAGE_NOTE="staged node package from $pkg (wrapper $STAGE_BIN/$tool)"
  return 0
}

stage_tools() {
  local tool src real rc
  local -a tools=(node multica gh caddy bun claude opencode codebuddy agy pi)
  local dir
  for dir in "$(dirname "$STAGE_BIN")" "$STAGE_BIN"; do
    install -d -m 755 -- "$dir"
    if [ "$(id -u)" -eq 0 ]; then
      chown root:root "$dir"
    fi
    chmod 0755 "$dir"
  done
  for tool in "${tools[@]}"; do
    if [ -e "$STAGE_BIN/$tool" ]; then
      STAGED_RESULTS="${STAGED_RESULTS}${tool}: already present (left untouched)"$'\n'
      continue
    fi
    if ! src="$(find_owner_tool "$tool")"; then
      STAGED_RESULTS="${STAGED_RESULTS}${tool}: NOT FOUND in owner tool dirs"$'\n'
      continue
    fi
    real="$(readlink -f -- "$src" 2>/dev/null || true)"
    if [ -z "$real" ] || [ ! -f "$real" ] || [ ! -r "$real" ]; then
      STAGED_RESULTS="${STAGED_RESULTS}${tool}: SKIPPED (resolved target is not a readable file: $src)"$'\n'
      continue
    fi
    STAGE_NOTE=""
    if [ "$(owner_head2 "$real")" = "#!" ]; then
      rc=0
      stage_node_package "$tool" "$src" || rc=$?
      if [ "$rc" -eq 0 ]; then
        STAGED_RESULTS="${STAGED_RESULTS}${tool}: ${STAGE_NOTE}"$'\n'
      else
        STAGED_RESULTS="${STAGED_RESULTS}${tool}: SKIPPED (${STAGE_NOTE})"$'\n'
      fi
    else
      if ! stage_binary "$tool" "$src"; then
        STAGED_RESULTS="${STAGED_RESULTS}${tool}: SKIPPED (${STAGE_NOTE:-staging failed})"$'\n'
      fi
    fi
  done
}

dry_run() {
  echo "== M-1142 phase-1 rehearsal plan (dry run, no changes) =="
  cat <<EOF
owner user:       $OWNER_USER ($OWNER_HOME)
users:            $AGENT_USER, $OPS_USER (system users, bash shell, home 0700)
shared group:     $SHARED_GROUP (owner + both service users)
forbidden groups: neither service user may be in sudo, libvirt, lxd, incus-admin, kvm, docker
staged tools:     root-owned read-only under $STAGE_BIN (and $STAGE_LIB for Node
                  CLI packages): node multica gh caddy bun claude opencode
                  codebuddy agy pi when present
credentials:      copy only named files (0600) into $AGENT_HOME:
                  claude (.claude/.credentials.json, .claude.json)
                  opencode (.local/share/opencode/auth.json, .config/opencode/opencode.jsonc)
                  codebuddy (.codebuddy/settings.json, user-state.json, .mcp.json)
                  antigravity (.gemini/antigravity-cli/antigravity-oauth-token,
                    .gemini/jetski-standalone-oauth-token, .gemini settings,
                    .config/antigravity/credential-user-scope, plugin-secrets.json)
                  pi (.pi/agent/auth.json, models.json, settings.json, mcp.json)
                  freebuff: NOT RUN (profiles live under /mnt/workspace/freebuff-profiles;
                    Freebuff Desktop stays uncontained)
                  bili-claude/bili-antigravity: NOT RUN (custom wrappers not migrated)
network:          namespace $NETNS, veth, private loopback, own resolv.conf;
                  host ports default-denied except TCP allowlist (see below)
throwaway daemon: system unit $UNIT_NAME (User=$AGENT_USER, NetworkNamespacePath=/run/netns/$NETNS)
                  runs only with PHASE1_TOKEN_FILE + PHASE1_SERVER_URL + PHASE1_WORKSPACE_ID
runtime probes:   claude non-interactive prompt inside $NETNS as $AGENT_USER;
                  other staged runtimes: availability (--version) only
push/PR test:     NOT RUN (M-988: GitHub App not created; S1 blocked)
report:           $REPORT_FILE
state:            $STATE_FILE (root-owned 0700 dir $PHASE1_ROOT)
undo:             $0 --undo
EOF
  echo "-- network namespace --"
  PHASE1_ROOT="$PHASE1_ROOT" NETNS="$NETNS" NETNS_DIR="$NETNS_DIR" bash "$SCRIPT_DIR/netns.sh" --dry-run
}

wait_daemon_active() {
  local tries=0
  while [ "$tries" -lt 30 ]; do
    if systemctl is-active --quiet "$UNIT_NAME" 2>/dev/null; then return 0; fi
    sleep 1
    tries=$((tries + 1))
  done
  return 1
}

wait_daemon_registered() {
  local log="$AGENT_HOME/.multica/profiles/$DAEMON_PROFILE/daemon.log" tries=0
  while [ "$tries" -lt 45 ]; do
    if [ -f "$log" ] && grep -q "registered runtime" "$log" 2>/dev/null; then return 0; fi
    if ! systemctl is-active --quiet "$UNIT_NAME" 2>/dev/null; then return 1; fi
    sleep 1
    tries=$((tries + 1))
  done
  return 2
}

apply() {
  containment_require_root
  if [ -f "$STATE_FILE" ] || [ -L "$STATE_FILE" ]; then
    containment_die "phase 1 already applied (state: $STATE_FILE); run $0 --undo first"
  fi
  local check_path
  for check_path in "$PHASE1_ROOT" "$STAGE_BIN" "$AGENT_HOME" "$NETNS_DIR"; do
    containment_valid_abs_path "$check_path" || containment_die "invalid path: $check_path"
  done
  # State and path lists live only in a root-owned 0700 directory: agent runs
  # (user ddv) must never be able to write a path that root later removes.
  containment_ensure_root_owned_dir "$PHASE1_ROOT"
  # Keep umask 077 scoped to the state/list files: stage_tools must create
  # /opt/mmx and /opt/mmx/lib traversable (0755) for mmx-agent.
  (
    umask 077
    : > "$STAGED_LIST"
    : > "$STAGED_TREES"
    : > "$COPIED_LIST"
  )
  chmod 600 "$STAGED_LIST" "$STAGED_TREES" "$COPIED_LIST"
  write_state

  local failures=0
  local STAGED_RESULTS="" CRED_RESULTS="" STAGE_NOTE=""

  # --- 1. users and shared group ---
  if ! getent group "$SHARED_GROUP" >/dev/null 2>&1; then
    groupadd --system "$SHARED_GROUP"
    CREATED_GROUP=1
    write_state
  fi
  local role rest u create_flag
  for pair in "agent:$AGENT_USER:CREATED_AGENT_USER" "ops:$OPS_USER:CREATED_OPS_USER"; do
    role="${pair%%:*}" rest="${pair#*:}"
    u="${rest%%:*}"
    create_flag="${rest##*:}"
    if id "$u" >/dev/null 2>&1; then
      containment_log "$u exists; leaving its home ownership alone"
    else
      useradd --system --user-group --create-home --home-dir "/home/$u" --shell /bin/bash "$u"
      case "$create_flag" in
        CREATED_AGENT_USER) CREATED_AGENT_USER=1 ;;
        CREATED_OPS_USER) CREATED_OPS_USER=1 ;;
      esac
      write_state
      containment_log "created $u"
    fi
    if [ -d "/home/$u" ] && id -u "$u" >/dev/null 2>&1; then
      local howner
      howner="$(stat -c '%U' "/home/$u" 2>/dev/null || true)"
      if [ "$howner" != "$u" ]; then
        write_state
        containment_die "/home/$u is owned by ${howner:-unknown}, not $u; refusing phase-1 rehearsal"
      fi
      chmod 700 "/home/$u"
    fi
    if ! id -nG "$u" | tr ' ' '\n' | grep -qx "$SHARED_GROUP"; then
      usermod -aG "$SHARED_GROUP" "$u"
      ADDED_GROUP_MEMBERS="$ADDED_GROUP_MEMBERS $u"
      write_state
    fi
    local g
    for g in sudo libvirt lxd incus-admin kvm docker; do
      if id -nG "$u" | tr ' ' '\n' | grep -qx "$g"; then
        write_state
        containment_die "$u is in privileged group $g; refusing phase-1 rehearsal"
      fi
    done
  done
  if ! id -nG "$OWNER_USER" | tr ' ' '\n' | grep -qx "$SHARED_GROUP"; then
    usermod -aG "$SHARED_GROUP" "$OWNER_USER"
    ADDED_GROUP_MEMBERS="$ADDED_GROUP_MEMBERS $OWNER_USER"
  fi
  write_state
  containment_log "users and group ready"

  # --- 2. staged root-owned tools ---
  stage_tools
  containment_log "tool staging complete"
  write_state

  # --- 3. explicit credential/config files only (never whole trees) ---
  copy_creds_for claude \
    "$OWNER_HOME/.claude/.credentials.json" \
    "$OWNER_HOME/.claude.json"
  copy_creds_for opencode \
    "$OWNER_HOME/.local/share/opencode/auth.json" \
    "$OWNER_HOME/.config/opencode/opencode.jsonc"
  copy_creds_for codebuddy \
    "$OWNER_HOME/.codebuddy/settings.json" \
    "$OWNER_HOME/.codebuddy/user-state.json" \
    "$OWNER_HOME/.codebuddy/.mcp.json"
  copy_creds_for antigravity \
    "$OWNER_HOME/.gemini/antigravity-cli/antigravity-oauth-token" \
    "$OWNER_HOME/.gemini/jetski-standalone-oauth-token" \
    "$OWNER_HOME/.gemini/antigravity-cli/settings.json" \
    "$OWNER_HOME/.gemini/settings.json" \
    "$OWNER_HOME/.config/antigravity/credential-user-scope" \
    "$OWNER_HOME/.config/antigravity/plugin-secrets.json"
  copy_creds_for pi \
    "$OWNER_HOME/.pi/agent/auth.json" \
    "$OWNER_HOME/.pi/agent/models.json" \
    "$OWNER_HOME/.pi/agent/settings.json" \
    "$OWNER_HOME/.pi/agent/mcp.json"
  containment_log "credential copy complete"

  # --- 4. network namespace ---
  local netns_report="$PHASE1_ROOT/netns-report.txt"
  local netns_fail=0
  PHASE1_ROOT="$PHASE1_ROOT" AGENT_USER="$AGENT_USER" AGENT_HOME="$AGENT_HOME" \
    STAGE_BIN="$STAGE_BIN" NETNS="$NETNS" NETNS_DIR="$NETNS_DIR" \
    bash "$SCRIPT_DIR/netns.sh" --up
  PHASE1_ROOT="$PHASE1_ROOT" AGENT_USER="$AGENT_USER" AGENT_HOME="$AGENT_HOME" \
    STAGE_BIN="$STAGE_BIN" NETNS="$NETNS" NETNS_DIR="$NETNS_DIR" \
    bash "$SCRIPT_DIR/netns.sh" --check > "$netns_report" 2>&1 || netns_fail=1
  cat "$netns_report"
  if [ "$netns_fail" -ne 0 ]; then failures=$((failures + 1)); fi

  # --- 5. throwaway daemon ---
  local daemon_result="NOT RUN"
  if [ -n "${PHASE1_TOKEN_FILE:-}" ] && [ -r "${PHASE1_TOKEN_FILE:-}" ] \
     && [ -n "${PHASE1_SERVER_URL:-}" ] && [ -n "${PHASE1_WORKSPACE_ID:-}" ]; then
    local token
    token="$(tr -d '\r\n' < "$PHASE1_TOKEN_FILE")"
    case "$token$PHASE1_SERVER_URL$PHASE1_WORKSPACE_ID" in
      *'"'*|*'\'*|*$'\n'*)
        containment_die "PHASE1_TOKEN_FILE / PHASE1_SERVER_URL / PHASE1_WORKSPACE_ID contain invalid characters"
        ;;
    esac
    local cfg_dir="$AGENT_HOME/.multica/profiles/$DAEMON_PROFILE"
    ensure_agent_dir "$AGENT_HOME/.multica"
    ensure_agent_dir "$AGENT_HOME/.multica/profiles"
    ensure_agent_dir "$cfg_dir"
    (
      umask 077
      printf '{"server_url":"%s","app_url":"%s","workspace_id":"%s","token":"%s"}\n' \
        "$PHASE1_SERVER_URL" "${PHASE1_APP_URL:-$PHASE1_SERVER_URL}" "$PHASE1_WORKSPACE_ID" "$token" \
        > "$cfg_dir/config.json"
    )
    chown "$AGENT_USER:$AGENT_USER" "$cfg_dir/config.json"
    chmod 600 "$cfg_dir/config.json"
    printf '%s\n' "$cfg_dir/config.json" >> "$COPIED_LIST"

    local ns_path
    if [ -e "/run/netns/$NETNS" ]; then
      ns_path="/run/netns/$NETNS"
    else
      ns_path="/var/run/netns/$NETNS"
    fi
    local resolv_src="$NETNS_DIR/resolv.conf"
    [ -f "$resolv_src" ] || containment_die "namespace resolv.conf missing at $resolv_src"
    local resolv_dest
    resolv_dest="$(readlink -f /etc/resolv.conf 2>/dev/null || echo /etc/resolv.conf)"
    cat > "$UNIT_PATH" <<EOF
[Unit]
Description=MMX phase-1 throwaway multica daemon (M-1142)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$AGENT_USER
Group=$AGENT_USER
SupplementaryGroups=$SHARED_GROUP
NetworkNamespacePath=$ns_path
BindReadOnlyPaths=$resolv_src:$resolv_dest
Environment=HOME=$AGENT_HOME
Environment=PATH=$STAGE_BIN:/usr/local/bin:/usr/bin:/bin
Environment=AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1
ExecStart=$STAGE_BIN/multica daemon start --foreground --profile $DAEMON_PROFILE
Restart=no
NoNewPrivileges=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
    chown root:root "$UNIT_PATH"
    chmod 0644 "$UNIT_PATH"
    UNIT_INSTALLED=1
    write_state
    systemctl daemon-reload
    if systemctl start "$UNIT_NAME" && wait_daemon_active; then
      local reg=0
      wait_daemon_registered || reg=$?
      local pid uid joined reg_note
      pid="$(systemctl show -p MainPID --value "$UNIT_NAME" 2>/dev/null || echo 0)"
      uid="$(ps -o user= -p "$pid" 2>/dev/null | tr -d ' ' || true)"
      joined="$(ip netns identify "$pid" 2>/dev/null || true)"
      case "$reg" in
        0) reg_note="registered runtime in ${AGENT_HOME}/.multica/profiles/${DAEMON_PROFILE}/daemon.log" ;;
        1) reg_note="unit exited before registering a runtime" ;;
        *) reg_note="no 'registered runtime' line after 45s; inspect ${AGENT_HOME}/.multica/profiles/${DAEMON_PROFILE}/daemon.log" ;;
      esac
      if [ "$uid" = "$AGENT_USER" ] && [ "$joined" = "$NETNS" ] && [ "$reg" -eq 0 ]; then
        daemon_result="PASS (pid $pid user $uid namespace $joined; $reg_note)"
      else
        daemon_result="FAIL (pid $pid user '${uid:-none}' namespace '${joined:-none}'; $reg_note)"
        failures=$((failures + 1))
      fi
    else
      daemon_result="FAIL (unit did not become active)"
      failures=$((failures + 1))
    fi
    containment_log "throwaway daemon: $daemon_result"
  else
    daemon_result="NOT RUN (set PHASE1_TOKEN_FILE, PHASE1_SERVER_URL, PHASE1_WORKSPACE_ID for a dedicated non-Owner member PAT)"
    containment_log "throwaway daemon: $daemon_result"
  fi

  # --- 6. runtime probes inside the namespace ---
  local probe_results=""
  local claude_probe="${PHASE1_CLAUDE_PROBE:-claude -p \"Reply with the single word OK.\"}"
  if [ -x "$STAGE_BIN/claude" ] && id "$AGENT_USER" >/dev/null 2>&1; then
    local probe_out rc=0
    probe_out="$(ip netns exec "$NETNS" runuser -u "$AGENT_USER" -- \
      env HOME="$AGENT_HOME" PATH="$STAGE_BIN:/usr/local/bin:/usr/bin:/bin" \
      /usr/bin/timeout 180 bash -c "cd \"$AGENT_HOME\" && $claude_probe" 2>&1)" || rc=$?
    local short
    short="$(printf '%s' "$probe_out" | tr '\n' ' ' | tail -c 200)"
    if [ "$rc" -eq 0 ]; then
      probe_results="${probe_results}claude: PASS (${short})"$'\n'
    else
      probe_results="${probe_results}claude: FAIL (rc=$rc: ${short})"$'\n'
      failures=$((failures + 1))
    fi
  else
    probe_results="${probe_results}claude: NOT RUN (claude not staged)"$'\n'
  fi
  probe_results="${probe_results}freebuff: NOT RUN (profiles under /mnt/workspace/freebuff-profiles are not copied in phase 1; Freebuff Desktop stays uncontained and a headless Freebuff turn needs a runtime account via the UI)"$'\n'
  probe_results="${probe_results}bili-claude/bili-antigravity: NOT RUN (custom wrappers in $OWNER_HOME/bin are not migrated in phase 1; list as dropped at cutover unless added)"$'\n'
  local tool
  for tool in opencode codebuddy agy pi; do
    if [ -x "$STAGE_BIN/$tool" ]; then
      if ip netns exec "$NETNS" runuser -u "$AGENT_USER" -- \
          env HOME="$AGENT_HOME" PATH="$STAGE_BIN:/usr/local/bin:/usr/bin:/bin" \
          /usr/bin/timeout 30 bash -c 'cd "$HOME" && "$1" --version' _ "$STAGE_BIN/$tool" >/dev/null 2>&1; then
        probe_results="${probe_results}${tool}: PASS (--version; auth/turn not tested)"$'\n'
      else
        probe_results="${probe_results}${tool}: FAIL (--version failed inside namespace)"$'\n'
        failures=$((failures + 1))
      fi
    else
      probe_results="${probe_results}${tool}: NOT RUN (not staged)"$'\n'
    fi
  done
  probe_results="${probe_results}push/PR as mmx-agent with App token (no workflows): NOT RUN (M-988: GitHub App not created; S1 blocked)"$'\n'

  # --- 7. report ---
  {
    echo "M-1142 phase-1 containment rehearsal report"
    echo "host: $(hostname -s)  time: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo
    echo "== users =="
    echo "created group $SHARED_GROUP: $CREATED_GROUP; created $AGENT_USER: $CREATED_AGENT_USER; created $OPS_USER: $CREATED_OPS_USER"
    echo "added to $SHARED_GROUP:$ADDED_GROUP_MEMBERS"
    echo
    echo "== staged tools (root-owned read-only in $STAGE_BIN) =="
    printf '%s' "$STAGED_RESULTS"
    echo
    echo "== credentials copied to $AGENT_HOME (0600, named files only) =="
    printf '%s' "$CRED_RESULTS"
    echo "missing runtime credentials are NOT staged; such runtimes are dropped at cutover unless added"
    echo
    echo "== throwaway daemon =="
    echo "$daemon_result"
    echo
    echo "== runtime probes (inside $NETNS as $AGENT_USER) =="
    printf '%s' "$probe_results"
    echo
    echo "== network namespace check =="
    cat "$netns_report" 2>/dev/null || echo "(no netns report)"
    echo
    if [ "$failures" -eq 0 ]; then
      echo "SUMMARY: phase-1 rehearsal completed with no FAIL results"
    else
      echo "SUMMARY: phase-1 rehearsal completed with $failures FAIL result(s)"
    fi
  } > "$REPORT_FILE"
  chmod 0644 "$REPORT_FILE"
  containment_log "report written to $REPORT_FILE"
  if [ "$failures" -ne 0 ]; then
    containment_log "phase-1 rehearsal had $failures failure(s); inspect $REPORT_FILE and run $0 --undo when done"
    exit 1
  fi
  containment_log "phase-1 rehearsal complete; inspect $REPORT_FILE, then run $0 --undo to reverse"
}

# undo_remove_listed LIST MODE(file|tree) ALLOWED_DIR...
# Every path must be a plain absolute path strictly inside one of the allowed
# roots; the list itself must be a root-owned regular file.
undo_remove_listed() {
  local list="$1" mode="$2"; shift 2
  [ -e "$list" ] || return 0
  containment_require_root_owned_file "$list"
  local p root ok
  while IFS= read -r p; do
    [ -n "$p" ] || continue
    containment_valid_abs_path "$p" || containment_die "refusing unsafe path in $list: $p"
    ok=0
    for root in "$@"; do
      if containment_path_under "$p" "$root"; then ok=1; break; fi
    done
    [ "$ok" = "1" ] || containment_die "refusing path outside allowed roots in $list: $p"
    if [ "$mode" = "tree" ]; then
      rm -rf -- "$p"
    else
      rm -f -- "$p"
    fi
  done < "$list"
}

undo() {
  containment_require_root
  containment_require_root_owned_dir "$PHASE1_ROOT"
  [ -f "$STATE_FILE" ] || containment_die "no phase-1 state at $STATE_FILE"
  containment_require_root_owned_file "$STATE_FILE"
  local invoked_root="${PHASE1_ROOT%/}"
  # Parse the state file (never source it) and validate every value/path.
  state_load "$STATE_FILE"
  [ "${PHASE1_ROOT%/}" = "$invoked_root" ] \
    || containment_die "state file names another root (${PHASE1_ROOT}); refusing"
  # Paths follow the state file in case the invoker's environment differs.
  STAGED_LIST="$PHASE1_ROOT/staged-tools.txt"
  STAGED_TREES="$PHASE1_ROOT/staged-trees.txt"
  COPIED_LIST="$PHASE1_ROOT/copied-files.txt"
  STAGE_LIB="$(dirname "$STAGE_BIN")/lib"
  local u

  if [ "${UNIT_INSTALLED:-0}" = "1" ]; then
    systemctl disable --now "$UNIT_NAME" >/dev/null 2>&1 || true
    rm -f "$UNIT_PATH"
    systemctl daemon-reload || true
    containment_log "removed throwaway unit $UNIT_NAME"
  fi

  PHASE1_ROOT="$PHASE1_ROOT" AGENT_USER="$AGENT_USER" AGENT_HOME="$AGENT_HOME" \
    STAGE_BIN="$STAGE_BIN" NETNS="$NETNS" NETNS_DIR="$NETNS_DIR" \
    bash "$SCRIPT_DIR/netns.sh" --down || true

  undo_remove_listed "$COPIED_LIST" file "$AGENT_HOME"
  containment_log "removed copied credential/config files"
  undo_remove_listed "$STAGED_TREES" tree "$STAGE_LIB"
  if [ -e "$STAGED_LIST" ]; then
    undo_remove_listed "$STAGED_LIST" file "$STAGE_BIN" "$STAGE_LIB"
    rmdir "$STAGE_LIB" 2>/dev/null || true
    rmdir "$STAGE_BIN" 2>/dev/null || true
    rmdir "$(dirname "$STAGE_BIN")" 2>/dev/null || true
    containment_log "removed staged tools"
  fi

  if [ "${CREATED_AGENT_USER:-0}" = "1" ]; then
    userdel -r "$AGENT_USER" >/dev/null 2>&1 || containment_log "warning: userdel -r $AGENT_USER returned non-zero"
    containment_log "removed user $AGENT_USER"
  fi
  if [ "${CREATED_OPS_USER:-0}" = "1" ]; then
    userdel -r "$OPS_USER" >/dev/null 2>&1 || containment_log "warning: userdel -r $OPS_USER returned non-zero"
    containment_log "removed user $OPS_USER"
  fi
  if [ "${CREATED_GROUP:-0}" = "1" ]; then
    groupdel "$SHARED_GROUP" >/dev/null 2>&1 || containment_log "warning: groupdel $SHARED_GROUP returned non-zero"
    containment_log "removed group $SHARED_GROUP"
  else
    for u in ${ADDED_GROUP_MEMBERS:-}; do
      gpasswd -d "$u" "$SHARED_GROUP" >/dev/null 2>&1 || true
    done
  fi
  containment_require_root_owned_dir "$PHASE1_ROOT"
  rm -rf -- "$PHASE1_ROOT"
  containment_log "phase-1 undo complete; report removed with $PHASE1_ROOT (copy it before --undo if needed)"
}

status() {
  if [ -e "$PHASE1_ROOT" ] || [ -L "$PHASE1_ROOT" ]; then
    containment_require_root_owned_dir "$PHASE1_ROOT"
  fi
  if [ -e "$STATE_FILE" ] || [ -L "$STATE_FILE" ]; then
    containment_require_root_owned_file "$STATE_FILE"
    echo "== phase-1 state ($STATE_FILE) =="
    state_load "$STATE_FILE"
    printf 'CREATED_GROUP=%s\nCREATED_AGENT_USER=%s\nCREATED_OPS_USER=%s\n' \
      "$CREATED_GROUP" "$CREATED_AGENT_USER" "$CREATED_OPS_USER"
    printf 'UNIT_INSTALLED=%s\nAGENT_USER=%s\nOPS_USER=%s\nSHARED_GROUP=%s\nOWNER_USER=%s\n' \
      "$UNIT_INSTALLED" "$AGENT_USER" "$OPS_USER" "$SHARED_GROUP" "$OWNER_USER"
    printf 'PHASE1_ROOT=%s\nSTAGE_BIN=%s\nAGENT_HOME=%s\nNETNS=%s\nNETNS_DIR=%s\n' \
      "$PHASE1_ROOT" "$STAGE_BIN" "$AGENT_HOME" "$NETNS" "$NETNS_DIR"
  else
    echo "no phase-1 state at $STATE_FILE"
  fi
  if command -v ip >/dev/null 2>&1 && ip netns list 2>/dev/null | awk '{print $1}' | grep -qx -- "$NETNS"; then
    echo "netns $NETNS: present"
  else
    echo "netns $NETNS: absent"
  fi
  if [ -f "$REPORT_FILE" ]; then echo "report: $REPORT_FILE"; else echo "report: absent"; fi
  if [ -f "$UNIT_PATH" ]; then echo "unit $UNIT_NAME: installed"; else echo "unit $UNIT_NAME: absent"; fi
}

# PHASE1_LIB_ONLY=1 lets the unprivileged test suite source the helper
# functions without running the CLI dispatcher.
if [ "${PHASE1_LIB_ONLY:-0}" = "1" ]; then
  return 0 2>/dev/null || exit 0
fi

MODE="${1:-}"
case "$MODE" in
  --dry-run|--apply|--undo|--status) ;;
  *) echo "usage: $0 [--dry-run|--apply|--undo|--status]" >&2; exit 2 ;;
esac

case "$MODE" in
  --dry-run) dry_run ;;
  --apply) apply ;;
  --undo) undo ;;
  --status) status ;;
esac
