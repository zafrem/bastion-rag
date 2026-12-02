#!/usr/bin/env bash
# Show which modules started by start-all.sh are currently running.
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/_common.sh"

echo "Bastion-RAG module status:"
for m in "${ALL_MODULES[@]}"; do
  if is_running "$m"; then
    port_var="$(echo "$m" | tr a-z A-Z)_REST_PORT"
    printf "  %-10s RUNNING (PID %s, REST :%s)\n" "$m" "$(cat "$PID_DIR/$m.pid")" "${!port_var}"
  else
    printf "  %-10s stopped\n" "$m"
  fi
done
