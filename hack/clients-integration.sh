#!/usr/bin/env bash
# Runs each client's integration tests against a real pdf-server on a loopback
# port: the same server, directory store and Chromium as `just integration`.
# The TypeScript, Python and Kotlin tests read PDF_CLIENT_ENDPOINT and are
# skipped without it. (The Go client is exercised by ./integration itself.)
#
# The server is stopped through the PID this script started, never by name.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

work=$(mktemp -d)
pid=""
cleanup() {
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

go build -o "$work/pdf-server" ./cmd/pdf-server

port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
endpoint="http://127.0.0.1:$port"
PDF_LISTEN="127.0.0.1:$port" \
PDF_PUBLIC_URL="$endpoint" \
PDF_STORE_DIR="$work/store" \
PDF_NO_SANDBOX="${PDF_NO_SANDBOX:-1}" \
PDF_RENDER_TIMEOUT=30s \
  "$work/pdf-server" 2>"$work/server.log" &
pid=$!

for _ in $(seq 1 100); do
  # Any HTTP answer (even a 404) means the server is listening.
  if curl -s -o /dev/null "$endpoint/"; then break; fi
  if ! kill -0 "$pid" 2>/dev/null; then cat "$work/server.log" >&2; echo "pdf-server exited" >&2; exit 1; fi
  sleep 0.1
done

export PDF_CLIENT_ENDPOINT="$endpoint"
fail=0
run() {
  echo "== $1"
  shift
  if ! "$@"; then fail=1; fi
}
run "TypeScript" bash -c 'cd clients/ts && npm ci --silent && npm test'
run "Python" bash -c 'cd clients/python && uv run pytest -q'
run "Kotlin" bash -c 'cd clients/kotlin && gradle --no-daemon cleanTest test'
if [ "$fail" != 0 ]; then
  echo "--- pdf-server log (tail)" >&2
  tail -n 20 "$work/server.log" >&2
fi
exit "$fail"
