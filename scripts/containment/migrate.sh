#!/usr/bin/env bash
# scripts/containment/migrate.sh — M-940 S4: containment migration (Owner-run, root).
set -euo pipefail

MODE="${1:-}"
FORCE=0
case "$MODE" in
  --dry-run|--apply|--rollback) ;;
  --apply-force) MODE="--apply"; FORCE=1 ;;
  *) echo "usage: $0 [--dry-run|--apply|--rollback]" >&2; exit 2 ;;
esac

# M-1142: the S4 migration is unsafe as merged. Keep --dry-run as a preview,
# but refuse to change anything: --apply misses the mmx-agent daemon units,
# leaves lane-z units disabled without replacements, and its rollback chmods
# symlink targets. Re-enable only once the M-1142 fix lands.
refuse_apply() {
  printf '[containment] ERROR: --apply is disabled (M-1142): the S4 migration is unsafe as merged. No changes were made.\n' >&2
  printf '[containment] Do not run it on this host. Preview only: %s --dry-run (see docs/containment.md, M-1142).\n' "$0" >&2
  exit 1
}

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
MANIFEST="$BACKUP_DIR/ownership.manifest"

log() { printf '[containment %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
die() { log "ERROR: $*"; exit 1; }
require_root() { [ "$(id -u)" -eq 0 ] || die "must run as root (Owner step)"; }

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
3. Enable linger for service users:
   loginctl enable-linger $OPS_USER $AGENT_USER
4. Stage shared tools OUTSIDE /home/$OWNER_USER (copy, not symlink):
   /usr/local/bin/node  <- copy of $OWNER_HOME/.nvm/versions/node/v24.15.0/bin/node
   /usr/local/bin/{gh,multica,caddy} <- copies (if present)
5. Migrate runtime state (copy) into $AGENT_USER home: .claude, .config/freebuff*, .local/share/opencode
6. Shared /mnt/workspace dirs: chgrp $SHARED_GROUP + g+rwx on
   multica_workspaces, tmp, cache, freebuff-runtime, freebuff-profiles, opencode
7. Lane-z ownership: chown -R $OPS_USER:$OPS_USER $LANE_ROOT (secrets stay 0600)
   only data/workspaces gets $SHARED_GROUP (2770); data/home stays private
8. Lane-z user units under $OPS_USER (lingered): multica-be-z, moct-backend-z,
   multica-daemon-z, lane-web-z, dsh-z, dsh-z-autodeploy(.service/.timer),
   lane-z-edge, (powercontext-z if present)
9. Handover: stop/disable ddv lane-z units; run install-units.sh as $OPS_USER
10. Reload owner user manager
11. Verify: scripts/containment/verify.sh
Rollback: $0 --rollback (restores ownership/modes from manifest)
EOF
}

apply() {
  require_root

  if [ -f "$STATE_FILE" ] && [ "$FORCE" -ne 1 ]; then
    # shellcheck source=/dev/null
    . "$STATE_FILE"
    if [ "${OPS_USER:-}" = "$OPS_USER" ] && [ -d "${LANE_ROOT:-}" ] && \
       [ "$(stat -c %U "$LANE_ROOT" 2>/dev/null)" = "$OPS_USER" ]; then
      die "already migrated (state: $STATE_FILE). Use --rollback first or --apply-force."
    fi
  fi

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
  log "linger enabled"

  # 4. stage shared tools OUTSIDE /home/$OWNER_USER (copy, not symlink)
  NODE_SRC="$OWNER_HOME/.nvm/versions/node/v24.15.0/bin/node"
  if [ -x "$NODE_SRC" ]; then
    cp -f "$NODE_SRC" /usr/local/bin/node
    chmod 755 /usr/local/bin/node
    log "installed /usr/local/bin/node"
  fi
  for tool in gh multica caddy; do
    src="$OWNER_HOME/.local/bin/$tool"
    if [ -f "$src" ]; then
      cp -Lf "$src" "/usr/local/bin/$tool"
      chmod 755 "/usr/local/bin/$tool"
      log "installed /usr/local/bin/$tool"
    fi
  done

  # traversal bits on owner home (read/execute only, no group write)
  chmod g+rx "$OWNER_HOME" "$OWNER_HOME/.local" "$OWNER_HOME/.local/bin" 2>/dev/null || true
  chmod g+rx "$OWNER_HOME/.nvm" 2>/dev/null || true

  # 5. migrate runtime state (copy)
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

  # 7. record full LANE_ROOT manifest (all depths)
  record "$LANE_ROOT"
  find "$LANE_ROOT" -print0 2>/dev/null | while IFS= read -r -d '' p; do
    record "$p"
  done

  # 8. lane-z ownership: mmx-ops:mmx-ops (secrets stay 0600); only workspaces shared
  chown -R "$OPS_USER:$OPS_USER" "$LANE_ROOT"
  # keep secret env files 0600
  find "$LANE_ROOT" -type f \( -name '*.env' -o -name '*.url' -o -name 'env' \) -exec chmod 600 {} \; 2>/dev/null || true
  # workspaces shared with agent group
  if [ -d "$LANE_ROOT/data/workspaces" ]; then
    chgrp -R "$SHARED_GROUP" "$LANE_ROOT/data/workspaces"
    chmod -R 2770 "$LANE_ROOT/data/workspaces"
  fi
  # data/home stays private to mmx-ops
  if [ -d "$LANE_HOME" ]; then
    chown -R "$OPS_USER:$OPS_USER" "$LANE_HOME"
    chmod 700 "$LANE_HOME"
  fi

  # 9. backup owner user units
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
MIGRATED_AT=$TIMESTAMP
EOF
  log "backup recorded in $STATE_FILE"

  # 10. reload owner user manager
  runuser -u "$OWNER_USER" -- systemctl --user daemon-reload 2>/dev/null || true
  log "owner user manager reloaded"

  log "HANDOVER: stop/disable ddv lane-z units, then run as $OPS_USER:"
  log "  runuser -u $OPS_USER -- scripts/lane-z/install-units.sh"
  log "migration applied. Run scripts/containment/verify.sh"
}

rollback() {
  require_root
  [ -f "$STATE_FILE" ] || die "no state file at $STATE_FILE"
  # shellcheck source=/dev/null
  . "$STATE_FILE"
  [ -f "$MANIFEST" ] || die "manifest missing: $MANIFEST"
  log "restoring from manifest $MANIFEST"
  tac "$MANIFEST" | while IFS='|' read -r p owner group mode; do
    [ -e "$p" ] || continue
    chown "$owner:$group" "$p" 2>/dev/null || true
    chmod "$mode" "$p" 2>/dev/null || true
  done
  if [ -d "$BACKUP_DIR/owner-units/user" ]; then
    rm -rf "$OWNER_HOME/.config/systemd/user"
    cp -a "$BACKUP_DIR/owner-units/user" "$OWNER_HOME/.config/systemd/user"
  fi
  runuser -u "$OWNER_USER" -- systemctl --user daemon-reload 2>/dev/null || true
  log "rollback complete; verify with scripts/containment/verify.sh"
}

case "$MODE" in
  --dry-run) dry_run ;;
  --apply)   refuse_apply ;;
  --rollback) rollback ;;
esac