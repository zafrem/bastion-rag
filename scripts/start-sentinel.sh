#!/usr/bin/env bash
# Start the Sentinel module (Go) in the foreground. Ports: see _common.sh (default REST :8080, gRPC :9090).
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/_common.sh"

cd "$ROOT/sentinel"
echo "[sentinel] building ./cmd/sentinel ..."
go build -o bin/sentinel ./cmd/sentinel
# Sentinel has no port environment variables, so the ports go in a small config file
# (the rest of the configuration keeps its defaults). SENTINEL_CONFIG uses your own file instead.
CONFIG="${SENTINEL_CONFIG:-}"
if [[ -z "$CONFIG" ]]; then
  ensure_dirs
  CONFIG="$PID_DIR/sentinel-ports.yaml"
  printf 'server:\n  rest_port: %s\n  grpc_port: %s\n' "$SENTINEL_REST_PORT" "$SENTINEL_GRPC_PORT" >"$CONFIG"
  echo "[sentinel] starting server (REST :$SENTINEL_REST_PORT, gRPC :$SENTINEL_GRPC_PORT) — Ctrl-C to stop"
else
  echo "[sentinel] starting server with $CONFIG — Ctrl-C to stop"
fi
exec ./bin/sentinel server --config "$CONFIG"
