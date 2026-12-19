#!/usr/bin/env bash
# scripts/containment/verify.sh — check M-940 S4 acceptance criteria.
# Run as the Owner (or as mmx-agent for the readability check).
set -euo pipefail

OWNER_USER="${OWNER_USER:-ddv}"
AGENT_USER="${AGENT_USER:-mmx-agent}"
PASS=0; FAIL=0

check() {
  local name="$1"; shift
  if "$@" >/dev/null 2>&1; then
    echo "PASS: $name"; PASS=$((PASS+1))
  else
    echo "FAIL: $name"; FAIL=$((FAIL+1))
  fi
}

echo "== users =="
check "mmx-agent exists" id "$AGENT_USER"
check "mmx-ops exists" id mmx-ops
check "mmx-agent not in sudo" bash -c "! id -nG $AGENT_USER | grep -qw sudo"
check "mmx-agent not in libvirt" bash -c "! id -nG $AGENT_USER | grep -qw libvirt"
check "mmx-ops not in sudo" bash -c "! id -nG mmx-ops | grep -qw sudo"

echo "== readability (as $AGENT_USER) =="
for f in /home/"$OWNER_USER"/.ssh/id_ed25519 /home/"$OWNER_USER"/.config/gh/hosts.yml /home/"$OWNER_USER"/.multica/config.json /home/"$OWNER_USER"/.cloudflared; do
  if [ -e "$f" ]; then
    if sudo -u "$AGENT_USER" test -r "$f" 2>/dev/null; then
      echo "FAIL: readable by $AGENT_USER: $f"; FAIL=$((FAIL+1))
    else
      echo "PASS: unreadable by $AGENT_USER: $f"; PASS=$((PASS+1))
    fi
  fi
done

echo "== lane-z ownership =="
check "lane root owned by mmx-ops" bash -c "[ \"\$(stat -c %U /mnt/workspace/clouds/dsh-z)\" = mmx-ops ]"

echo "== summary: $PASS pass, $FAIL fail =="
[ "$FAIL" -eq 0 ]