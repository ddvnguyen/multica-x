#!/usr/bin/env bash
# scripts/containment/migrate.sh — M-940 S4: containment migration (Owner-run, root).
#
# Moves agent runs to unix user `mmx-agent` and lane-z services to `mmx-ops`,
# per the M-981 spike. Root steps are Owner-only. Idempotent; keeps a dated
# ownership/mode manifest for rollback (no full lane tree archive).
set -euo pipefail

MODE="${1:-}"
case "$MODE" in
  --dry-run|--apply|--rollback) ;;
  *) echo "usage: $0 [--dry-run|--apply|--rollback]" >&2; exit 2 ;;
esac

AGENT_USER="mmx-agent"
OPS_USER="mmx-ops"
SHARED_GROUP="mmx-run"
OWNER_USER="${SUDO_USER:-ddv}"
OWNER_HOME="/home/$OWNER_USER"
LANE_ROOT="${LANE_ROOT:-/mnt/workspace/clouds/dsh-z}"
LANE_HOME="${LANE_HOME:-$LANE_ROOT/data/home}"
MIGRATION_ROOT="${MIGRATION_ROOT:-/mnt/workspace/containment}"
TIMESTAMP="$(date -u +%Y%m%dT%H%M%SZ)"
BACKUP_DIR="$MIGRATION_ROOT/backup-$TIMESTAMP"
STATE_FILE="$MIGRATION_ROOT/state.env"
MANIFEST="$BACKUP_DIR/ownership.manifest"   # path|owner|group|mode

log() { printf '[containment %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
die() { log "ERROR: $*"; exit 1; }
require_root() { [ "$(id -u)" -eq 0 ] || die "must run as root (Owner step)"; }

# record path|owner|group|mode for a path if it exists
record() {
  local p="$1"
  [ -e "$p" ] || return 0
  stat -c '%n|%U|%G|%a' "$p" >> "$MANIFEST"
}

dry_run() {
  log "DRY RUN - no changes"
  cat <<EOF
1. Create unprivileged users (no sudo/libvirt/lxd/kvm/adm):
   useradd --system --create-home --home-dir /home/$AGENT_USER --shell /bin/bash $AGENT_USER
   useradd --system --create-home --home-dir /home/$OPS_USER   --shell /bin/bash $OPS_USER
2. Shared group for workspace access:
   groupadd $SHARED_GROUP; usermod -aG $SHARED_GROUP $OWNER_USER $AGENT_USER $OPS_USER
3. Enable linger for service users (no admin session needed):
   loginctl enable-linger $OPS_USER $AGENT_USER
4. Stage shared tool paths off /home/$OWNER_USER:
   symlink /usr/local/bin/node    -> $OWNER_HOME/.nvm/versions/node/v24.15.0/bin/node
   symlink /usr/local/bin/multica  -> lane multica (if present)
   symlink /usr/local/bin/gh      -> $OWNER_HOME/.local/bin/gh (if present)
   symlink /usr/local/bin/caddy   -> $OWNER_HOME/.local/bin/caddy (if present)
   chmod g+rx on $OWNER_HOME/.local, .local/bin, .nvm (traversal)
5. Migrate runtime state (copy, then chown) into $AGENT_USER home:
   .claude, .config/freebuff*, .local/share/opencode
6. Shared /mnt/workspace dirs: chgrp $SHARED_GROUP + g+rwx on
   multica_workspaces, tmp, cache, freebuff-runtime, freebuff-profiles, opencode
7. Lane-z ownership: chown -R $OPS_USER:$SHARED_GROUP $LANE_ROOT
   chmod -R g+rwX; setgid (2770) on data/home and data/main-dsh-daemon
   (keeps DSH_HOME group-accessible to $AGENT_USER)
8. Lane-z services (user units under $OPS_USER, lingered):
   multica-be-z, moct-backend-z, multica-daemon-z, lane-web-z, dsh-z,
   dsh-z-autodeploy(.service/.timer), lane-z-edge, (powercontext-z if present)
9. Reload user manager for $OWNER_USER: runuser -u $OWNER_USER -- systemctl --user daemon-reload
10. Verify: scripts/containment/verify.sh
Rollback: $0 --rollback (restores ownership/modes from manifest)
EOF
}

apply() {
  require_root
  mkdir -p "$MIGRATION_ROOT" "$BACKUP_DIR"
  log "backup -> $BACKUP_DIR"
  : > "$MANIFEST"

  # 1. users
  for u in "$AGENT_USER" "$OPS_USER"; do
    if ! id "$u" >/dev/null 2>&1; then
      useradd --system --create-home --home-dir "/home/$u" --shell /bin/bash "$u"
      log "created $u"
    else
      log "$u exists"
    fi
  done

  # 2. shared group
  if ! getent group "$SHARED_GROUP" >/dev/null 2>&1; then
    groupadd "$SHARED_GROUP"; log "created group $SHARED_GROUP"
  fi
  for u in "$OWNER_USER" "$AGENT_USER" "$OPS_USER"; do
    usermod -aG "$SHARED_GROUP" "$u"
  done

  # 3. linger
  loginctl enable-linger "$OPS_USER" "$AGENT_USER" 2>/dev/null || true
  log "linger enabled for $OPS_USER $AGENT_USER"

  # 4. shared tool paths off /home/$OWNER_USER
  # record before changing
  record "$OWNER_HOME/.local"
  record "$OWNER_HOME/.local/bin"
  record "$OWNER_HOME/.nvm"
  chmod g+rx "$OWNER_HOME/.local" "$OWNER_HOME/.local/bin" 2>/dev/null || true
  chmod g+rx "$OWNER_HOME/.nvm" 2>/dev/null || true
  # find node binary
  NODE_BIN="$OWNER_HOME/.nvm/versions/node/v24.15.0/bin/node"
  [ -x "$NODE_BIN" ] || NODE_BIN="$(command -v node 2>/dev/null || true)"
  if [ -n "$NODE_BIN" ] && [ -x "$NODE_BIN" ]; then
    ln -sfn "$NODE_BIN" /usr/local/bin/node
    log "symlinked /usr/local/bin/node -> $NODE_BIN"
  fi
  for tool in gh multica caddy; do
    src="$OWNER_HOME/.local/bin/$tool"
    if [ -x "$src" ]; then
      ln -sfn "$src" "/usr/local/bin/$tool"
      log "symlinked /usr/local/bin/$tool"
    fi
  done
  # lane multica if present
  if [ -x "$LANE_ROOT/multica-be/current/bin/multica" ]; then
    ln -sfn "$LANE_ROOT/multica-be/current/bin/multica" /usr/local/bin/multica-lane
  fi

  # 5. migrate runtime state (copy, never move)
  if [ -d "$OWNER_HOME/.claude" ] && [ ! -d "/home/$AGENT_USER/.claude" ]; then
    rsync -a "$OWNER_HOME/.claude" "/home/$AGENT_USER/.claude"
    chown -R "$AGENT_USER:$AGENT_USER" "/home/$AGENT_USER/.claude"
    log "migrated Claude state"
  fi
  if [ -d "$OWNER_HOME/.config" ] && [ ! -d "/home/$AGENT_USER/.config/freebuff" ]; then
    mkdir -p "/home/$AGENT_USER/.config"
    rsync -a "$OWNER_HOME/.config"/freebuff* "/home/$AGENT_USER/.config/" 2>/dev/null || true
    chown -R "$AGENT_USER:$AGENT_USER" "/home/$AGENT_USER/.config"
    log "migrated Freebuff config"
  fi
  if [ -d "$OWNER_HOME/.local/share/opencode" ] && [ ! -d "/home/$AGENT_USER/.local/share/opencode" ]; then
    mkdir -p "/home/$AGENT_USER/.local/share"
    rsync -a "$OWNER_HOME/.local/share/opencode" "/home/$AGENT_USER/.local/share/"
    chown -R "$AGENT_USER:$AGENT_USER" "/home/$AGENT_USER/.local/share"
    log "migrated OpenCode state"
  fi

  # 6. shared /mnt/workspace dirs
  for d in /mnt/workspace/multica_workspaces /mnt/workspace/tmp /mnt/workspace/cache \
           /mnt/workspace/freebuff-runtime /mnt/workspace/freebuff-profiles /mnt/workspace/opencode; do
    if [ -d "$d" ]; then
      record "$d"
      chgrp -R "$SHARED_GROUP" "$d" 2>/dev/null || true
      chmod -R g+rwX "$d" 2>/dev/null || true
    fi
  done

  # 7. record LANE_ROOT manifest before changes
  record "$LANE_ROOT"
  # record top-level entries (one level) to keep manifest small but useful
  find "$LANE_ROOT" -maxdepth 2 -print0 2>/dev/null | while IFS= read -r -d '' p; do
    record "$p"
  done

  # 8. lane-z ownership: mmx-ops owner, shared group; group-accessible
  chown -R "$OPS_USER:$SHARED_GROUP" "$LANE_ROOT"
  chmod -R g+rwX "$LANE_ROOT"
  # setgid on DSH_HOME and main-dsh-daemon so new files inherit group
  for sd in "$LANE_HOME" "$LANE_ROOT/data/main-dsh-daemon"; do
    if [ -d "$sd" ]; then
      chmod 2770 "$sd"
    fi
  done
  # workspaces writable
  if [ -d "$LANE_ROOT/data/workspaces" ]; then
    chmod -R 2770 "$LANE_ROOT/data/workspaces"
  fi

  # 9. backup user units for owner (recorded; restored on rollback)
  OWNER_UNIT_DIR="$OWNER_HOME/.config/systemd/user"
  if [ -d "$OWNER_UNIT_DIR" ]; then
    mkdir -p "$BACKUP_DIR/owner-units"
    cp -a "$OWNER_UNIT_DIR" "$BACKUP_DIR/owner-units/" 2>/dev/null || true
  fi
  cat > "$STATE_FILE" <<EOF
BACKUP_DIR=$BACKUP_DIR
AGENT_USER=$AGENT_USER
OPS_USER=$OPS_USER
LANE_ROOT=$LANE_ROOT
OWNER_USER=$OWNER_USER
OWNER_HOME=$OWNER_HOME
MANIFEST=$MANIFEST
EOF
  log "backup recorded in $STATE_FILE"

  # 10. reload owner user manager
  runuser -u "$OWNER_USER" -- systemctl --user daemon-reload 2>/dev/null || true
  log "owner user manager reloaded"

  log "migration applied. Run scripts/containment/verify.sh"
}

rollback() {
  require_root
  [ -f "$STATE_FILE" ] || die "no state file at $STATE_FILE"
  # shellcheck source=/dev/null
  . "$STATE_FILE"
  [ -f "$MANIFEST" ] || die "manifest missing: $MANIFEST"
  log "restoring from manifest $MANIFEST"
  # restore owner:group:mode per manifest, reverse order
  tac "$MANIFEST" | while IFS='|' read -r p owner group mode; do
    [ -e "$p" ] || continue
    chown "$owner:$group" "$p" 2>/dev/null || true
    chmod "$mode" "$p" 2>/dev/null || true
  done
  # restore owner user units
  if [ -d "$BACKUP_DIR/owner-units/user" ]; then
    rm -rf "$OWNER_HOME/.config/systemd/user"
    cp -a "$BACKUP_DIR/owner-units/user" "$OWNER_HOME/.config/systemd/user"
  fi
  runuser -u "$OWNER_USER" -- systemctl --user daemon-reload 2>/dev/null || true
  log "rollback complete; verify with scripts/containment/verify.sh"
}

case "$MODE" in
  --dry-run) dry_run ;;
  --apply)   apply ;;
  --rollback) rollback ;;
esac