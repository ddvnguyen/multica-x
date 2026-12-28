#!/usr/bin/env bash
# scripts/containment/netns.live.test.sh — real-kernel test of netns.sh (M-1142).
# Changes the host firewall: run only on a disposable machine, as root.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/netns.sh"
fail() { echo "FAIL: $*" >&2; exit 1; }

[ "${MMX_NETNS_LIVE:-}" = 1 ] || fail "set MMX_NETNS_LIVE=1 (disposable machines only)"
[ "$(id -u)" -eq 0 ] || fail "must run as root"
if ip netns list | grep -qw mmx-agent; then fail "netns mmx-agent already exists"; fi

export AGENT_USER=nobody AGENT_HOME=/ PHASE1_ROOT=/var/lib/mmx-netns-live
pids=()
cleanup() {
  [ "${#pids[@]}" -eq 0 ] || kill "${pids[@]}" 2>/dev/null || true
  docker rm -f mmx-live-allow mmx-live-deny >/dev/null 2>&1 || true
  iptables -D DOCKER-USER -i mmx-ag0 -j ACCEPT 2>/dev/null || true
  iptables -D DOCKER-USER -o mmx-ag0 -j ACCEPT 2>/dev/null || true
  bash "$SCRIPT" --down || true
}
trap cleanup EXIT

for port in 3702 8097; do
  python3 -m http.server "$port" --bind 0.0.0.0 --directory /var/empty >/dev/null 2>&1 &
  pids+=("$!")
done
docker run -d --name mmx-live-allow -p 8310:80 nginx:alpine >/dev/null
docker run -d --name mmx-live-deny -p 4320:80 nginx:alpine >/dev/null
# Docker's FORWARD policy is DROP; open it so only the mmx rules are under test.
iptables -I DOCKER-USER -i mmx-ag0 -j ACCEPT
iptables -I DOCKER-USER -o mmx-ag0 -j ACCEPT

bash "$SCRIPT" --up
sleep 3
out="$(bash "$SCRIPT" --check)" || { echo "$out"; fail "netns check failed"; }
echo "$out"

for want in 'host port [0-9.]+:3702 reachable' 'host port [0-9.]+:8310 reachable' \
  '^PASS: 10\.88\.0\.2:8097 blocked' '^PASS: 10\.88\.0\.2:4320 blocked'; do
  grep -Eq "$want" <<<"$out" || fail "check output missing: $want"
done

container_ip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' mmx-live-deny)"
if ip netns exec mmx-agent curl -s --max-time 3 "http://$container_ip/" >/dev/null; then
  fail "container $container_ip reachable from the namespace"
fi
echo "ALL LIVE NETNS TESTS PASSED"
