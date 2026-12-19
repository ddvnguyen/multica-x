#!/usr/bin/env bash
# scripts/containment/migrate.sh — M-940 S4: containment migration (Owner-run, root).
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
LANE_ROOT="${LANE_ROOT:-/mnt/workspace/clouds/dsh-z}"
LANE_HOME="${LANE_HOME:-$LANE_ROOT/data/home}"
MIGRATION_ROOT="${MIGRATION_ROOT:-/mnt/workspace/containment}"
BACKUP_DIR="$MIGRATION_ROOT/backup-$(date -u +%Y%m%dT%H%M%SZ)"
STATE_FILE="$MIGRATION_ROOT/state.env"

log() { printf '[containment %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
die() { log "ERROR: $*"; exit 1; }
require_root() { [ "$(id -u)" -eq 0 ] || die "must run as root (Owner step)"; }

dry_run() {
  log "DRY RUN - no changes"
  cat <<EOF
1. Create unprivileged users (no sudo/libvirt/lxd/kvm/adm):
   useradd --system --create-home --home-dir /home/$AGENT_USER --shell /bin/bash $AGENT_USER
   useradd --system --create-home --home-dir /home/$OPS_USER   --shell /bin/bash $OPS_USER
2. Shared group for workspace access:
   groupadd $SHARED_GROUP; usermod -aG $SHARED_GROUP $OWNER_USER $AGENT_USER $OPS_USER
3. Migrate runtime state (copy, then chown) into mmx-agent home:
   rsync -a /home/$OWNER_USER/.claude /home/$AGENT_USER/  (Claude)
   rsync -a /home/$OWNER_USER/.config/freebuff* /home/$AGENT_USER/.config/ (Freebuff)
   rsync -a /home/$OWNER_USER/.local/share/opencode /home/$AGENT_USER/.local/share/ (OpenCode)
   chown -R $AGENT_USER:$AGENT_USER /home/$AGENT_USER
4. Lane-z services become system units with User=$OPS_USER Group=$OPS_USER:
   multica-be-z, moct-backend-z, multica-daemon-z, lane-web-z, dsh-z
5. Ownership: chown -R $OPS_USER:$OPS_USER $LANE_ROOT
   keep $LANE_HOME group-accessible to $SHARED_GROUP for agent workdirs
6. Keep $OWNER_USER as break-glass admin; remove routine agent/service work.
7. Verify: scripts/containment/verify.sh
Rollback: scripts/containment/rollback.sh
EOF
}

apply() {
  require_root
  mkdir -p "$MIGRATION_ROOT" "$BACKUP_DIR"
  log "backup -> $BACKUP_DIR"

  if ! id "$AGENT_USER" >/dev/null 2>&1; then
    useradd --system --create-home --home-dir "/home/$AGENT_USER" --shell /bin/bash "$AGENT_USER"
    log "created $AGENT_USER"
  else log "$AGENT_USER exists"; fi
  if ! id "$OPS_USER" >/dev/null 2>&1; then
    useradd --system --create-home --home-dir "/home/$OPS_USER" --shell /bin/bash "$OPS_USER"
    log "created $OPS_USER"
  else log "$OPS_USER exists"; fi

  if ! getent group "$SHARED_GROUP" >/dev/null 2>&1; then
    groupadd "$SHARED_GROUP"; log "created group $SHARED_GROUP"
  fi
  for u in "$OWNER_USER" "$AGENT_USER" "$OPS_USER"; do usermod -aG "$SHARED_GROUP" "$u"; done

  if [ -d /home/"$OWNER_USER"/.claude ] && [ ! -d /home/"$AGENT_USER"/.claude ]; then
    rsync -a /home/"$OWNER_USER"/.claude /home/"$AGENT_USER"/.claude
    chown -R "$AGENT_USER":"$AGENT_USER" /home/"$AGENT_USER"/.claude
    log "migrated Claude state"
  fi
  if [ -d /home/"$OWNER_USER"/.config ] && [ ! -d /home/"$AGENT_USER"/.config/freebuff ]; then
    mkdir -p /home/"$AGENT_USER"/.config
    rsync -a /home/"$OWNER_USER"/.config/freebuff* /home/"$AGENT_USER"/.config/ 2>/dev/null || true
    chown -R "$AGENT_USER":"$AGENT_USER" /home/"$AGENT_USER"/.config
    log "migrated Freebuff config"
  fi
  if [ -d /home/"$OWNER_USER"/.local/share/opencode ] && [ ! -d /home/"$AGENT_USER"/.local/share/opencode ]; then
    mkdir -p /home/"$AGENT_USER"/.local/share
    rsync -a /home/"$OWNER_USER"/.local/share/opencode /home/"$AGENT_USER"/.local/share/
    chown -R "$AGENT_USER":"$AGENT_USER" /home/"$AGENT_USER"/.local/share
    log "migrated OpenCode state"
  fi

  tar -C / -czf "$BACKUP_DIR/lane-root-ownership.tar.gz" "$LANE_ROOT" 2>/dev/null || true
  cp -a "$HOME/.config/systemd/user" "$BACKUP_DIR/user-units" 2>/dev/null || true
  cat > "$STATE_FILE" <<EOF
BACKUP_DIR=$BACKUP_DIR
AGENT_USER=$AGENT_USER
OPS_USER=$OPS_USER
LANE_ROOT=$LANE_ROOT
OWNER_USER=$OWNER_USER
EOF
  log "backup recorded in $STATE_FILE"

  chown -R "$OPS_USER":"$OPS_USER" "$LANE_ROOT"
  chgrp -R "$SHARED_GROUP" "$LANE_ROOT/data/workspaces" 2>/dev/null || true
  chmod -R g+rwX "$LANE_ROOT/data/workspaces" 2>/dev/null || true

  log "unit conversion (system units, User=$OPS_USER) is documented in docs/containment.md"
  log "migration applied. Run scripts/containment/verify.sh"
}

rollback() {
  require_root
  [ -f "$STATE_FILE" ] || die "no state file at $STATE_FILE"
  . "$STATE_FILE"
  [ -d "$BACKUP_DIR" ] || die "backup dir missing: $BACKUP_DIR"
  log "restoring from $BACKUP_DIR"
  chown -R "$OWNER_USER":"$OWNER_USER" "$LANE_ROOT" 2>/dev/null || true
  if [ -d "$BACKUP_DIR/user-units" ]; then
    rm -rf "$HOME/.config/systemd/user"
    cp -a "$BACKUP_DIR/user-units" "$HOME/.config/systemd/user"
  fi
  systemctl daemon-reload 2>/dev/null || true
  log "rollback complete; verify with scripts/containment/verify.sh"
}

case "$MODE" in
  --dry-run) dry_run ;;
  --apply)   apply ;;
  --rollback) rollback ;;
esac