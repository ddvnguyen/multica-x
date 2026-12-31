#!/usr/bin/env bash
# Runs deploy-server01.sh against a fake server-01: ssh runs the remote command
# locally, and a fake incus models the two rules that bit a real rollback
# (pinned address conflicts, and remote-side variable expansion).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(mktemp -d "${TMPDIR:-$PWD}/deploy-server01-test.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
mkdir -p "$root/bin"

cat > "$root/bin/ssh" <<'FAKE'
#!/usr/bin/env bash
shift 3 # -o BatchMode=yes HOST
# server-01's login shell is zsh, which does not word-split unquoted expansions.
cd "$FAKE_STATE/home" && exec bash -c "IFS=; $*"
FAKE
cat > "$root/bin/incus" <<'FAKE'
#!/usr/bin/env bash
d=$FAKE_STATE/instances
case "$1 ${2:-}" in
  "info "*) [ -d "$d/$2" ] ;;
  "exec data") echo dump ;;
  "snapshot list"|"exec "*|"image "*) exit 0 ;;
  "file pull") echo x > "$4" ;;
  "file push") exit 0 ;;
  "copy "*)
    src=$2 dst=$3; [ ! -e "$d/$dst" ] || exit 1; cp -r "$d/$src" "$d/$dst"; echo STOPPED > "$d/$dst/state"
    shift 3; while [ $# -gt 0 ]; do [ "$1" != -d ] || echo "${2#eth0,ipv4.address=}" > "$d/$dst/ip"; shift; done ;;
  "config device")
    case $3 in get) cat "$d/$4/ip" ;; unset) rm "$d/$4/ip" ;; esac ;;
  "config set") echo "${4#*=}" > "$d/$3/${4%%=*}" ;;
  "config get") cat "$d/$3/$4" 2>/dev/null || true ;;
  "config unset") rm -f "$d/$3/$4" ;;
  "list "*) ls "$d" ;;
  "delete "*) rm -r "${d:?}/$2" ;;
  "stop "*) echo STOPPED > "$d/${!#}/state" ;;
  "start "*)
    for other in "$d"/*; do
      [ "$other" = "$d/$2" ] || [ ! -e "$other/ip" ] || [ "$(cat "$other/ip")" != "$(cat "$d/$2/ip")" ] || { echo "address already defined" >&2; exit 1; }
    done
    [ "$(cat "$d/$2/image")" != "${FAKE_BAD_IMAGE:-none}" ] || exit 1
    echo RUNNING > "$d/$2/state" ;;
  "rebuild "*) echo "$2" > "$d/$3/image" ;;
  *) echo "fake incus: $*" >&2; exit 1 ;;
esac
FAKE
cat > "$root/bin/podman" <<'FAKE'
#!/bin/sh
echo abc123
FAKE
cat > "$root/bin/curl" <<'FAKE'
#!/bin/sh
grep -q RUNNING "$FAKE_STATE/instances/app-live/state" && echo '{}'
FAKE
cat > "$root/bin/jq" <<'FAKE'
#!/bin/sh
cat >/dev/null
case "$*" in *status*) echo "ok ok" ;; *) echo abc123 ;; esac
FAKE
printf '#!/bin/sh\nexit 0\n' > "$root/bin/scp"
printf '#!/bin/sh\nexit 0\n' > "$root/bin/sleep"
chmod +x "$root"/bin/*

setup() {
  export FAKE_STATE=$root/$1
  mkdir -p "$FAKE_STATE/home"
  for i in app-live web-live data; do
    mkdir -p "$FAKE_STATE/instances/$i"
    echo RUNNING > "$FAKE_STATE/instances/$i/state"
    echo "old-$i" > "$FAKE_STATE/instances/$i/image"
    echo "addr-$i" > "$FAKE_STATE/instances/$i/ip"
  done
}
deploy() {
  env PATH="$root/bin:$PATH" MULTICA_DEPLOY_WORK="$FAKE_STATE/work" MULTICA_DEPLOY_LOCK="$FAKE_STATE/lock" \
    SKIP_LOCAL_DAEMON_UPDATE=1 "$@" bash "$here/deploy-server01.sh" t1 abc123 > "$FAKE_STATE/log" 2>&1
}
fail() { echo "FAIL: $1" >&2; cat "$FAKE_STATE/log" >&2; exit 1; }
expect() { # $1 = instance, $2 = image
  local d=$FAKE_STATE/instances/$1
  [ "$(cat "$d/image")" = "$2" ] && [ "$(cat "$d/state")" = RUNNING ] && [ "$(cat "$d/ip")" = "addr-$1" ] \
    || fail "$1 should run $2 with its address"
}

setup success
for n in 1 2 3 4; do deploy MULTICA_DEPLOY_KEEP=3 MULTICA_DEPLOY_STAMP=2026010100000$n || fail "deploy $n"; done
expect app-live multica-backend-t1
expect web-live multica-web-t1
[ "$(ls "$FAKE_STATE/instances" | grep -c '^app-live-pre-')" = 3 ] || fail "should keep 3 copies"

setup drill
! deploy MULTICA_DEPLOY_DRILL=1 || fail "drill must exit non-zero"
grep -q "was rolled back" "$FAKE_STATE/log" || fail "drill did not roll back"
expect app-live old-app-live
expect web-live old-web-live

setup bad-start
! deploy FAKE_BAD_IMAGE=multica-web-t1 || fail "a failed start must exit non-zero"
grep -q "was rolled back" "$FAKE_STATE/log" || fail "failed start did not roll back"
expect app-live old-app-live
expect web-live old-web-live

echo "deploy-server01 tests passed"
