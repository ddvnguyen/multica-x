#!/usr/bin/env bash
# scripts/containment/netns.sh — network namespace for mmx-agent units (M-1142).
#
# One namespace (default mmx-agent) with a private loopback, a veth to the host
# and its own resolv.conf. The namespace has no route to the host's loopback,
# and traffic from the veth to any host address is default-denied except an
# explicit TCP port allowlist. Traffic to remote hosts (public internet, or
# remote tailnet/LAN services the daemon needs) is forwarded and masqueraded.
#
# Subcommands: --dry-run|--print, --up, --down, --check
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

NETNS="${NETNS:-mmx-agent}"
VETH_HOST="${VETH_HOST:-mmx-ag0}"
VETH_NS="${VETH_NS:-mmx-ag1}"
NS_DIR="${NETNS_DIR:-/etc/netns/$NETNS}"
PHASE1_ROOT="${PHASE1_ROOT:-/var/lib/mmx-containment}"
STATE_DIR="$PHASE1_ROOT/netns"
HOST_IP="${HOST_IP:-10.88.0.2}"
NS_IP="${NS_IP:-10.88.0.1}"
SUBNET="${SUBNET:-10.88.0.0/30}"
# Host TCP ports reachable from the namespace. The defaults are the local
# Multica API/web (3702/3701) and MOCT (8310) listeners; every other host
# listener, including code-server :8097, dsh-x :3181 and Freebuff Desktop
# :4320, is denied. Override with PHASE1_ALLOW_PORTS.
ALLOW_TCP_PORTS="${PHASE1_ALLOW_PORTS:-3701 3702 8310}"
AGENT_USER="${AGENT_USER:-mmx-agent}"
AGENT_HOME="${AGENT_HOME:-/home/$AGENT_USER}"
STAGE_BIN="${STAGE_BIN:-/opt/mmx/bin}"
RESOLV_SRC="${RESOLV_SRC:-/run/systemd/resolve/resolv.conf}"
CHECK_TIMEOUT="${NETNS_CHECK_TIMEOUT:-3}"
POSITIVE_TIMEOUT="${NETNS_POSITIVE_TIMEOUT:-10}"

usage() {
  echo "usage: $0 [--dry-run|--print|--up|--down|--check]" >&2
  exit 2
}
MODE="${1:-}"
[ -n "$MODE" ] || usage
case "$MODE" in --dry-run|--print|--up|--down|--check) ;; *) usage ;; esac

port_set() {
  local p out=""
  for p in $ALLOW_TCP_PORTS; do
    case "$p" in
      ''|*[!0-9]*) containment_die "invalid allowed TCP port: $p" ;;
    esac
    [ "$p" -ge 1 ] && [ "$p" -le 65535 ] || containment_die "allowed TCP port out of range: $p"
    out="${out:+$out, }$p"
  done
  [ -n "$out" ] || containment_die "PHASE1_ALLOW_PORTS is empty"
  printf '{ %s }' "$out"
}

dns_servers() {
  local f="${1:-$RESOLV_SRC}" line ns
  [ -f "$f" ] || f=/etc/resolv.conf
  while IFS= read -r line; do
    case "$line" in
      nameserver*)
        ns="${line#nameserver}"
        ns="${ns//[[:space:]]/}"
        [ -n "$ns" ] || continue
        case "$ns" in
          127.*|::1|fe80:*|*%*) continue ;;
        esac
        printf '%s\n' "$ns"
        ;;
    esac
  done < "$f" | awk '!seen[$0]++'
}

render_nft() {
  local ports
  ports="$(port_set)"
  cat <<EOF
table inet mmx_guard {
  chain prerouting {
    type filter hook prerouting priority -150; policy accept;
    iifname "$VETH_HOST" ct state established,related accept
    iifname "$VETH_HOST" fib daddr type local tcp dport != $ports drop
    iifname "$VETH_HOST" fib daddr type local meta l4proto != tcp drop
  }
  chain input {
    type filter hook input priority -10; policy accept;
    iifname "$VETH_HOST" ct state established,related accept
    iifname "$VETH_HOST" tcp dport $ports accept
    iifname "$VETH_HOST" drop
  }
  chain forward {
    type filter hook forward priority -10; policy accept;
    iifname "$VETH_HOST" ct status dnat accept
    iifname "$VETH_HOST" oifname "virbr*" drop
    iifname "$VETH_HOST" oifname "podman*" drop
    iifname "$VETH_HOST" oifname "docker0" drop
    iifname "$VETH_HOST" oifname "br-*" drop
    iifname "$VETH_HOST" oifname "lxdbr*" drop
    iifname "$VETH_HOST" oifname "incusbr*" drop
  }
}
table ip mmx_nat {
  chain postrouting {
    type nat hook postrouting priority 100; policy accept;
    ip saddr $SUBNET oifname != "$VETH_HOST" masquerade
  }
}
EOF
}

dry_run() {
  echo "== phase-1 mmx-agent network namespace plan (no changes) =="
  cat <<EOF
netns:            $NETNS
veth:             $VETH_HOST (host) <-> $VETH_NS (namespace), $SUBNET
host address:     $HOST_IP/30
namespace addr:   $NS_IP/30, private loopback up, default route via $HOST_IP
resolv.conf:      $NS_DIR/resolv.conf (nameservers: $(dns_servers "$RESOLV_SRC" | paste -sd' ' -))
allowed host TCP ports: ${ALLOW_TCP_PORTS}
                  (from the veth; every other host listener is dropped)
egress:           remote hosts (public internet and remote tailnet/LAN
                  services) are forwarded and masqueraded; host loopback,
                  LAN and tailnet addresses are behind the same port allowlist
blocked examples: 127.0.0.1:8097 (code-server), 127.0.0.1:3181 (dsh-x),
                  127.0.0.1:4320 (Freebuff Desktop), host ports other than
                  the allowlist
forwarded:        dropped from $VETH_HOST to virbr* (VM network 192.168.122.0/24),
                  podman, docker, lxd and incus bridges, even when routed via
                  the host; host ports outside the allowlist are dropped before
                  DNAT, so published container ports are denied too
state dir:        $STATE_DIR (root-owned 0700 under $PHASE1_ROOT)
EOF
  echo "-- nftables rules --"
  render_nft
  cat <<EOF
-- commands --
  ip netns add $NETNS
  ip link add $VETH_HOST type veth peer name $VETH_NS
  ip link set $VETH_NS netns $NETNS
  ip addr add $HOST_IP/30 dev $VETH_HOST; ip link set $VETH_HOST up
  ip -n $NETNS link set lo up
  ip -n $NETNS addr add $NS_IP/30 dev $VETH_NS; ip -n $NETNS link set $VETH_NS up
  ip -n $NETNS route add default via $HOST_IP
  (render nft rules above) | nft -f -
  undo: $0 --down
EOF
}

netns_exists() {
  command -v ip >/dev/null 2>&1 || return 1
  ip netns list 2>/dev/null | awk '{print $1}' | grep -qx -- "$NETNS"
}

up() {
  containment_require_root
  command -v ip >/dev/null 2>&1 || containment_die "iproute2 (ip) is not installed"
  command -v nft >/dev/null 2>&1 || containment_die "nftables (nft) is not installed"
  [ "$(sysctl -n net.ipv4.ip_forward 2>/dev/null || echo 0)" = "1" ] \
    || containment_die "net.ipv4.ip_forward is not 1; enable forwarding before creating $NETNS"
  containment_ensure_root_owned_dir "$PHASE1_ROOT"
  containment_ensure_root_owned_dir "$STATE_DIR"

  if netns_exists; then
    containment_log "netns $NETNS already exists; re-applying nftables rules"
  else
    ip netns add "$NETNS"
    ip link add "$VETH_HOST" type veth peer name "$VETH_NS"
    ip link set "$VETH_NS" netns "$NETNS"
    ip addr add "$HOST_IP/30" dev "$VETH_HOST"
    ip link set "$VETH_HOST" up
    ip -n "$NETNS" link set lo up
    ip -n "$NETNS" addr add "$NS_IP/30" dev "$VETH_NS"
    ip -n "$NETNS" link set "$VETH_NS" up
    ip -n "$NETNS" route add default via "$HOST_IP"
  fi

  local servs
  servs="$(dns_servers "$RESOLV_SRC")"
  [ -n "$servs" ] || containment_die "no usable non-loopback nameserver in $RESOLV_SRC or /etc/resolv.conf"
  mkdir -p "$NS_DIR"
  ( umask 077
    if [ -f "$NS_DIR/resolv.conf" ] && [ ! -f "$STATE_DIR/resolv.state" ]; then
      cp -p "$NS_DIR/resolv.conf" "$STATE_DIR/resolv.bak"
      echo restore > "$STATE_DIR/resolv.state"
    elif [ ! -f "$STATE_DIR/resolv.state" ]; then
      echo created > "$STATE_DIR/resolv.state"
    fi
    chmod 600 "$STATE_DIR/resolv.state" 2>/dev/null || true
    chmod 600 "$STATE_DIR/resolv.bak" 2>/dev/null || true
  )
  : > "$NS_DIR/resolv.conf"
  chmod 0644 "$NS_DIR/resolv.conf"
  local s
  for s in $servs; do printf 'nameserver %s\n' "$s" >> "$NS_DIR/resolv.conf"; done

  if nft list table inet mmx_guard >/dev/null 2>&1; then nft delete table inet mmx_guard; fi
  if nft list table ip mmx_nat >/dev/null 2>&1; then nft delete table ip mmx_nat; fi
  render_nft | nft -f -

  containment_log "netns $NETNS up: $VETH_HOST<->$VETH_NS, ns $NS_IP/30, host $HOST_IP/30, allow host TCP {$ALLOW_TCP_PORTS}"
}

down() {
  containment_require_root
  # Never trust state in a directory the agent user could have written.
  if [ -e "$PHASE1_ROOT" ] || [ -L "$PHASE1_ROOT" ]; then
    containment_require_root_owned_dir "$PHASE1_ROOT"
  fi
  if [ -e "$STATE_DIR" ] || [ -L "$STATE_DIR" ]; then
    containment_require_root_owned_dir "$STATE_DIR"
  fi
  if command -v ip >/dev/null 2>&1; then
    if netns_exists; then ip netns del "$NETNS" || true; fi
    if ip link show "$VETH_HOST" >/dev/null 2>&1; then ip link del "$VETH_HOST" || true; fi
  fi
  if command -v nft >/dev/null 2>&1; then
    nft delete table inet mmx_guard 2>/dev/null || true
    nft delete table ip mmx_nat 2>/dev/null || true
  fi
  if [ -f "$STATE_DIR/resolv.state" ]; then
    case "$(cat "$STATE_DIR/resolv.state")" in
      restore)
        [ -f "$STATE_DIR/resolv.bak" ] && cp -p "$STATE_DIR/resolv.bak" "$NS_DIR/resolv.conf"
        ;;
      created) rm -f "$NS_DIR/resolv.conf" ;;
    esac
    rm -f "$STATE_DIR/resolv.state" "$STATE_DIR/resolv.bak"
  fi
  rmdir "$NS_DIR" 2>/dev/null || true
  containment_log "netns $NETNS down"
}

run_in_netns() {
  local cmd="$1"
  ip netns exec "$NETNS" runuser -u "$AGENT_USER" -- \
    env HOME="$AGENT_HOME" PATH="$STAGE_BIN:/usr/local/bin:/usr/bin:/bin" \
    bash -c "cd \"$AGENT_HOME\" && $cmd"
}

tcp_probe() {
  local host="$1" port="$2" timeout="${3:-$CHECK_TIMEOUT}"
  ip netns exec "$NETNS" runuser -u "$AGENT_USER" -- \
    env HOME="$AGENT_HOME" PATH="$STAGE_BIN:/usr/local/bin:/usr/bin:/bin" \
    /usr/bin/timeout "$timeout" bash -c 'exec 3<>/dev/tcp/$1/$2' _ "$host" "$port" \
    >/dev/null 2>&1
}

port_in_allowlist() {
  local want="$1" p
  for p in $ALLOW_TCP_PORTS; do
    [ "$p" = "$want" ] && return 0
  done
  return 1
}

host_lan_ip() {
  ip route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i <= NF; i++) if ($i == "src") {print $(i+1); exit}}'
}

host_listens_on() {
  local addr="$1" port="$2" esc
  esc="$(printf '%s' "$addr" | sed 's/[.]/\\./g')"
  # No grep -q: an early exit would SIGPIPE ss and fail the pipeline.
  ss -Hltn 2>/dev/null | awk '{print $4}' \
    | grep -E "^($esc|0\\.0\\.0\\.0|\\*):${port}\$" >/dev/null
}

check() {
  containment_require_root
  local fail=0 rc
  if ! netns_exists; then
    echo "FAIL: netns $NETNS does not exist"
    return 1
  fi
  if ! id "$AGENT_USER" >/dev/null 2>&1; then
    echo "FAIL: service user $AGENT_USER does not exist"
    return 1
  fi

  echo "== netns $NETNS layout =="
  if ip netns exec "$NETNS" ip link show lo 2>/dev/null | grep -q "LOOPBACK,UP"; then
    echo "PASS: private loopback is up"
  else
    echo "FAIL: private loopback is not up"; fail=$((fail + 1))
  fi
  if ip netns exec "$NETNS" ip route show default 2>/dev/null | grep -q "via $HOST_IP"; then
    echo "PASS: default route via $HOST_IP"
  else
    echo "FAIL: default route via $HOST_IP missing"; fail=$((fail + 1))
  fi
  if ip netns exec "$NETNS" grep -q '^nameserver ' /etc/resolv.conf 2>/dev/null; then
    echo "PASS: namespace has its own resolv.conf"
  else
    echo "FAIL: namespace resolv.conf missing nameserver"; fail=$((fail + 1))
  fi

  echo "== positive controls (as $AGENT_USER inside $NETNS) =="
  if run_in_netns "getent hosts github.com >/dev/null" 2>/dev/null; then
    echo "PASS: DNS resolves github.com from the namespace"
  else
    echo "FAIL: DNS does not resolve github.com from the namespace"; fail=$((fail + 1))
  fi
  if run_in_netns "curl -sf --max-time $POSITIVE_TIMEOUT https://github.com/ -o /dev/null" 2>/dev/null; then
    echo "PASS: public egress to github.com works from the namespace"
  else
    echo "FAIL: public egress to github.com blocked from the namespace"; fail=$((fail + 1))
  fi

  local lan
  lan="$(host_lan_ip)"
  if [ -n "$lan" ]; then
    local tested_allow=0 p
    for p in $ALLOW_TCP_PORTS; do
      if host_listens_on "$lan" "$p"; then
        tested_allow=1
        if tcp_probe "$lan" "$p" "$POSITIVE_TIMEOUT"; then
          echo "PASS: allowlisted host port $lan:$p reachable from the namespace"
        else
          echo "FAIL: allowlisted host port $lan:$p not reachable from the namespace"; fail=$((fail + 1))
        fi
      fi
    done
    if [ "$tested_allow" -eq 0 ]; then
      echo "WARN: no host listener on allowlisted ports ($ALLOW_TCP_PORTS) at $lan; positive allowlist probe skipped"
    fi
  else
    echo "WARN: could not determine host LAN IP; allowlist probe skipped"
  fi

  echo "== forwarded VM/container networks must be unreachable from the veth =="
  local fwd_table fwd_pat
  fwd_table="$(nft list table inet mmx_guard 2>/dev/null || true)"
  for fwd_pat in \
    "iifname \"$VETH_HOST\" oifname \"virbr*\" drop" \
    "iifname \"$VETH_HOST\" oifname \"podman*\" drop" \
    "iifname \"$VETH_HOST\" oifname \"docker0\" drop" \
    "iifname \"$VETH_HOST\" oifname \"br-*\" drop" \
    "iifname \"$VETH_HOST\" oifname \"lxdbr*\" drop" \
    "iifname \"$VETH_HOST\" oifname \"incusbr*\" drop"; do
    if printf '%s\n' "$fwd_table" | grep -Fq -- "$fwd_pat"; then
      echo "PASS: forward drop active: $fwd_pat"
    else
      echo "FAIL: forward drop missing from table inet mmx_guard: $fwd_pat"
      fail=$((fail + 1))
    fi
  done

  echo "== negative controls (host services must be unreachable) =="
  local targets="${NETNS_BLOCK_TARGETS:-127.0.0.1:8097 127.0.0.1:3181 127.0.0.1:4320 $HOST_IP:8097 $HOST_IP:3181 $HOST_IP:4320}"
  if [ -n "$lan" ]; then
    targets="$targets $lan:8097 $lan:3181 $lan:4320 $lan:22"
  fi
  local tail_ip
  tail_ip="$(ip -o addr show 2>/dev/null | awk '$2 == "tailscale0" && $3 == "inet" {split($4,a,"/"); print a[1]; exit}')"
  if [ -n "$tail_ip" ]; then
    targets="$targets $tail_ip:8097 $tail_ip:3181 $tail_ip:4320"
  fi
  local target host port blocked_tested=0
  for target in $targets; do
    host="${target%:*}"
    port="${target##*:}"
    if port_in_allowlist "$port"; then
      echo "SKIP: $target is in the allowlist"
      continue
    fi
    # Only assert a block for targets that really answer on the host; otherwise
    # the negative test would pass for the wrong reason.
    if ! host_listens_on "$host" "$port"; then
      echo "SKIP: $target has no host listener to prove the block against"
      continue
    fi
    blocked_tested=$((blocked_tested + 1))
    rc=0
    tcp_probe "$host" "$port" "$CHECK_TIMEOUT" || rc=$?
    if [ "$rc" -ne 0 ]; then
      echo "PASS: $target blocked from the namespace (tcp probe rc=$rc)"
    else
      echo "FAIL: $target reachable from the namespace"; fail=$((fail + 1))
    fi
  done
  if [ "$blocked_tested" -eq 0 ]; then
    echo "FAIL: no listening host target was available to prove the default-deny"; fail=$((fail + 1))
  fi

  if [ "$fail" -eq 0 ]; then
    echo "NETNS CHECK PASSED"
  else
    echo "NETNS CHECK FAILED ($fail failures)"
    return 1
  fi
}

case "$MODE" in
  --dry-run|--print) dry_run ;;
  --up) up ;;
  --down) down ;;
  --check) check ;;
esac
