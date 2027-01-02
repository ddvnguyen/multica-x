#!/usr/bin/env bash
# Daily incremental PowerContext ingest — M-1191 (shadow validation arm)
# Workspace DB lives in incus container `data`; the `paperclip-pg` proxy device
# exposes it on the host at 0.0.0.0:5433 -> container 127.0.0.1:5432.
# Secrets and URLs are loaded from an uncommitted .env file next to this script.
set -u -o pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WS="${WORKSPACE_ID:-98a1c260-dc0a-469d-8f4f-27c35c5a56cb}"
TS=$(date -u +%Y%m%d-%H%M%S)
LOG="$DIR/ingest-run-$TS.log"
SINCE=$(date -u -d '72 hours ago' +%Y-%m-%dT%H:%M:%SZ)

if [ -f "$DIR/.env" ]; then set -a; . "$DIR/.env"; set +a; fi
: "${DATABASE_URL:?DATABASE_URL must be set (see $DIR/.env.example)}"
: "${MOCT_BASE_URL:?MOCT_BASE_URL must be set}"
: "${POWERCONTEXT_BASE_URL:?POWERCONTEXT_BASE_URL must be set}"
export DATABASE_URL MOCT_BASE_URL POWERCONTEXT_BASE_URL

cd "$DIR"
echo "$(date -u +%FT%TZ) starting ingest since=$SINCE" >>"$LOG"
rc=0
"$DIR/powercontext_ingest" -workspace "$WS" -since "$SINCE" >>"$LOG" 2>&1 || rc=$?
echo "$(date -u +%FT%TZ) finished rc=$rc log=$LOG" >>"$LOG"

ls -t "$DIR"/ingest-run-*.log 2>/dev/null | tail -n +31 | xargs -r rm --
exit $rc
