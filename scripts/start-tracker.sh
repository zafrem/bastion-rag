#!/usr/bin/env bash
# Start the Tracker module (Go) in the foreground.
# Ports: see _common.sh (default REST/UI and dashboard :8084, gRPC :9094; metrics :9091).
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/_common.sh"

cd "$ROOT/tracker"
# Tracker refuses to start without an audit-signing key (the built-in demo key is
# public, so signatures made with it are forgeable). For local runs, generate an
# ephemeral one; set TRACKER_AUDIT_SECRET yourself to keep signatures verifiable.
if [[ -z "${TRACKER_AUDIT_SECRET:-}" ]]; then
  TRACKER_AUDIT_SECRET="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  export TRACKER_AUDIT_SECRET
  echo "[tracker] TRACKER_AUDIT_SECRET not set — generated an ephemeral key for this run"
fi
echo "[tracker] building ./cmd/tracker-cli ..."
go build -o bin/tracker-cli ./cmd/tracker-cli
export TRACKER_REST_PORT TRACKER_GRPC_PORT
echo "[tracker] starting server (dashboard http://localhost:$TRACKER_REST_PORT, gRPC :$TRACKER_GRPC_PORT) — Ctrl-C to stop"
exec ./bin/tracker-cli server
