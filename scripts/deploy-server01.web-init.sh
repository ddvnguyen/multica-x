#!/bin/sh
# PID 1 of the web-live Incus container (server-01). deploy-server01.sh installs
# it as /mmx-init.sh; the container needs raw.lxc lxc.signal.halt=SIGTERM.
ip link set eth0 up
ip addr add 10.20.20.24/24 dev eth0 2>/dev/null
ip route add default via 10.20.20.1 2>/dev/null
echo nameserver 10.20.20.1 > /etc/resolv.conf
grep -q ' backend$' /etc/hosts || echo "10.20.20.21 backend" >> /etc/hosts
cd /app

/usr/local/bin/docker-entrypoint.sh node apps/web/server.js &
pid=$!
# Next's server.close() waits for proxied websockets, which never end on their
# own, so give it 2s and then kill it.
stop() {
  kill -TERM "$pid" 2>/dev/null
  (sleep 2; kill -KILL "$pid" 2>/dev/null) &
  wait "$pid"
  exit 0
}
trap stop TERM INT
wait "$pid"
