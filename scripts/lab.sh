#!/bin/sh
# A single-user lab with a private Unix socket and persistent local history.
set -eu
cd "$(dirname "$0")/.."
for tool in go initdb pg_ctl; do
  command -v "$tool" >/dev/null || {
    echo "Missing $tool. Install Go 1.26+ and PostgreSQL with server utilities on PATH." >&2
    exit 1
  }
done
umask 077
export GOMAXPROCS=2
dir="$PWD/.worldsweep/lab"
mkdir -p "$dir"
go build -p 1 -o "$dir/worldsweep" ./cmd/worldsweep
if [ ! -f "$dir/data/PG_VERSION" ]; then
  initdb -D "$dir/data" -A trust -U worldsweep --encoding=UTF8 --locale=C >/dev/null
fi
socket=$(mktemp -d /tmp/worldsweep-lab.XXXXXX)
started=no
pid=
cleanup() {
  trap - EXIT INT TERM
  if [ -n "$pid" ]; then
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" || true
  fi
  if [ "$started" = yes ]; then
    pg_ctl -D "$dir/data" -m fast -w stop >/dev/null
  fi
  rmdir "$socket"
}
trap cleanup EXIT
trap 'exit 0' INT TERM
pg_ctl -D "$dir/data" -l "$dir/postgres.log" -o "-k $socket -h '' -c shared_buffers=16MB -c max_connections=20" -w start
started=yes
export WORLDSWEEP_DATABASE_URL="postgres://worldsweep@/postgres?host=$socket"
unset WORLDSWEEP_WEBHOOK_URL OTEL_EXPORTER_OTLP_ENDPOINT WORLDSWEEP_REGISTRY
port=${WORLDSWEEP_PORT:-8080}
echo "Open http://127.0.0.1:$port • Ctrl+C stops both processes. History stays in $dir"
"$dir/worldsweep" -cpu -addr "127.0.0.1:$port" &
pid=$!
wait "$pid"
pid=
