#!/usr/bin/env bash
# scripts/containment/netns.test.sh — tests for netns.sh's plan/rules and guards (M-1142).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/containment/netns.sh"

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "PASS: $*"; }

# no arg is a usage error
if bash "$SCRIPT" >/dev/null 2>&1; then fail "expected usage error with no arg"; fi
pass "usage error with no arg"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# dry-run prints the namespace, veth, default-deny rules, allowlist and resolv.conf
out="$(PHASE1_ROOT="$TMP/phase1" bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -q "netns:            mmx-agent" || fail "dry-run missing netns name"
echo "$out" | grep -q "mmx-ag0 (host) <-> mmx-ag1" || fail "dry-run missing veth"
echo "$out" | grep -q 'iifname "mmx-ag0" tcp dport { 3701, 3702, 8310 } accept' || fail "dry-run missing default allowlist rule"
echo "$out" | grep -q 'iifname "mmx-ag0" drop' || fail "dry-run missing default-deny rule"
echo "$out" | grep -q '127.0.0.1:8097' || fail "dry-run missing blocked host-service example"
echo "$out" | grep -Fq 'chain forward' || fail "dry-run missing forward chain"
echo "$out" | grep -Fq 'iifname "mmx-ag0" oifname "virbr*" drop' || fail "dry-run missing VM network forward drop"
echo "$out" | grep -Fq 'iifname "mmx-ag0" oifname "podman*" drop' || fail "dry-run missing podman bridge forward drop"
echo "$out" | grep -Fq 'root-owned 0700' || fail "dry-run missing root-owned state dir note"
default_out="$(env -u PHASE1_ROOT bash "$SCRIPT" --dry-run 2>&1)"
echo "$default_out" | grep -Fq '/var/lib/mmx-containment' || fail "dry-run must default the state dir to /var/lib/mmx-containment"
grep -Fq 'PHASE1_ROOT="${PHASE1_ROOT:-/var/lib/mmx-containment}"' "$SCRIPT" || fail "default netns state dir changed"
grep -Fq 'containment_ensure_root_owned_dir "$STATE_DIR"' "$SCRIPT" || fail "netns state dir must be root-owned 0700"
grep -Fq 'containment_require_root_owned_dir "$STATE_DIR"' "$SCRIPT" || fail "netns down must refuse a non-root-owned state dir"
grep -Fq 'forward drop active: $fwd_pat' "$SCRIPT" || fail "netns check must assert the forward drops are active"
grep -Fq 'forward drop missing from table inet mmx_guard' "$SCRIPT" || fail "netns check must fail when a forward drop is missing"
echo "$out" | grep -q 'nameserver' || fail "dry-run missing resolv.conf plan"
echo "$out" | grep -Eq 'nameservers: [0-9]' || fail "dry-run missing upstream nameserver"
if echo "$out" | grep -q 'ip daddr { 127.0.0.0/8, 10.0.0.0/8'; then
  fail "dry-run still blocks remote egress in the forward chain"
fi
[ ! -e "$TMP/phase1" ] || fail "dry-run created its state dir"
pass "dry-run renders namespace, default-deny and allowlist without changes"

# allowlist comes from PHASE1_ALLOW_PORTS and is validated
out="$(PHASE1_ALLOW_PORTS="3702" bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -q 'tcp dport { 3702 } accept' || fail "custom allowlist not rendered"
if PHASE1_ALLOW_PORTS="8310 http" bash "$SCRIPT" --dry-run >/dev/null 2>&1; then
  fail "invalid port accepted"
fi
if PHASE1_ALLOW_PORTS="70000" bash "$SCRIPT" --dry-run >/dev/null 2>&1; then
  fail "out-of-range port accepted"
fi
pass "allowlist is configurable and validated"

# published container ports are denied before DNAT, container bridges are dropped
out="$(bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -Fq 'fib daddr type local tcp dport != { 3701, 3702, 8310 } drop' || fail "dry-run missing pre-DNAT drop"
echo "$out" | grep -Fq 'iifname "mmx-ag0" oifname "br-*" drop' || fail "dry-run missing docker bridge forward drop"
pass "published container ports and bridges are denied"

# the listener probe must see real listeners, or every negative control is skipped
eval "$(sed -n '/^host_listens_on()/,/^}/p' "$SCRIPT")"
ss() { printf 'LISTEN 0 128 %s 0.0.0.0:*\n' 0.0.0.0:22 '*:4320' 192.168.7.99:8097 127.0.0.1:3181; }
for t in "192.168.7.99 22" "127.0.0.1 22" "10.88.0.2 4320" "192.168.7.99 8097" "127.0.0.1 3181"; do
  host_listens_on $t || fail "listener not detected: $t"
done
for t in "192.168.7.99 2" "192.168.7.99 3181" "127.0.0.1 8097"; do
  if host_listens_on $t; then fail "false listener: $t"; fi
done
unset -f ss
pass "host listener detection"

# --up refuses to run without root
if [ "$(id -u)" -ne 0 ]; then
  if out="$(PHASE1_ROOT="$TMP/phase1" bash "$SCRIPT" --up 2>&1)"; then
    fail "--up should require root"
  fi
  echo "$out" | grep -q "must run as root" || fail "--up refusal message missing"
  pass "--up requires root"
else
  pass "--up root check skipped (running as root)"
fi

echo "ALL NETNS TESTS PASSED"
