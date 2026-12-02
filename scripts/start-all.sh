#!/usr/bin/env bash
# Start every Bastion-RAG module in the background, tracking each PID so that
# stop-all.sh can shut the whole stack down. Each module still runs as its own
# independent process — this is just a convenience wrapper over the per-module
# start-<module>.sh scripts.
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/_common.sh"

echo "================================================================================"
echo "BASTION RAG: starting all modules"
echo "================================================================================"
echo "  Ports (REST/gRPC): sentinel $SENTINEL_REST_PORT/$SENTINEL_GRPC_PORT · vault $VAULT_REST_PORT/$VAULT_GRPC_PORT · navigator $NAVIGATOR_REST_PORT/$NAVIGATOR_GRPC_PORT · anchor $ANCHOR_REST_PORT/$ANCHOR_GRPC_PORT · tracker $TRACKER_REST_PORT/$TRACKER_GRPC_PORT"
echo

for m in "${ALL_MODULES[@]}"; do
  start_bg "$m" -- bash "$SCRIPTS_DIR/start-$m.sh"
done

echo
echo "All modules launched. Watch logs with:  tail -f logs/<module>.log"
echo "Stop everything with:                   scripts/stop-all.sh"
