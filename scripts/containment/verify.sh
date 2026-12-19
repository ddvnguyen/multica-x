#!/usr/bin/env bash
# scripts/containment/verify.sh — check M-940 S4 acceptance criteria.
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

# must run as root or as the agent user
if [ "$(id -un)" != "root" ] && [ "$(id -un)" != "$AGENT_USER" ]; then
  echo "ERROR: run as root or as $AGENT_USER" >&2; exit 2
fi

echo "== users =="
check "mmx-agent exists" id "$AGENT_USER"
check "mmx-ops exists" id mmx-ops
check "mmx-agent not in sudo" bash -c "! id -nG $AGENT_USER | grep -qw sudo"
check "mmx-agent not in libvirt" bash -c "! id -nG $AGENT_USER | grep -qw libvirt"
check "mmx-ops not in sudo" bash -c "! id -nG mmx-ops | grep -qw sudo"

echo "== readability (as $AGENT_USER) =="
for f in /home/"$OWNER_USER"/.ssh/id_ed25519 /home/"$OWNER_USER"/.config/gh/hosts.yml \
         /home/"$OWNER_USER"/.multica/config.json /home/"$OWNER_USER"/.cloudflared; do
  [ -e "$f" ] || continue
  if [ "$(id -un)" = "$AGENT_USER" ]; then
    if [ -r "$f" ]; then echo "FAIL: readable: $f"; FAIL=$((FAIL+1)); else echo "PASS: unreadable: $f"; PASS=$((PASS+1)); fi
  else
    # root: use runuser; treat only exit 0/1 as valid results
    rc=0
    runuser -u "$AGENT_USER" -- test -r "$f" >/dev/null 2>&1 || rc=$?
    if [ "$rc" -eq 0 ]; then echo "FAIL: readable: $f"; FAIL=$((FAIL+1))
    elif [ "$rc" -eq 1 ]; then echo "PASS: unreadable: $f"; PASS=$((PASS+1))
    else echo "ERROR: runuser failed (rc=$rc) for $f"; FAIL=$((FAIL+1)); fi
  fi
done

echo "== lane-z ownership =="
check "lane root owned by mmx-ops" bash -c "[ \"\$(stat -c %U /mnt/workspace/clouds/dsh-z)\" = mmx-ops ]"
# verify node actually executes as each service user (not just -x as root)
for u in "$AGENT_USER" mmx-ops; do
  if runuser -u "$u" -- /usr/local/bin/node --version >/dev/null 2>&1; then
    echo "PASS: node runs as $u"; PASS=$((PASS+1))
  else
    echo "FAIL: node does not run as $u"; FAIL=$((FAIL+1))
  fi
done

echo "== summary: $PASS pass, $FAIL fail =="
[ "$FAIL" -eq 0 ]