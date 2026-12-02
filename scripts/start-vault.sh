#!/usr/bin/env bash
# Start the Vault module (Go) in the foreground. Ports: see _common.sh (default REST :8081, gRPC :9095).
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/_common.sh"

cd "$ROOT/vault"
# Vault refuses to start without a real JWT secret. For local runs, generate an
# ephemeral one; set VAULT_AUTH_JWT_SECRET yourself to keep tokens valid across restarts.
if [[ -z "${VAULT_AUTH_JWT_SECRET:-}" ]]; then
  VAULT_AUTH_JWT_SECRET="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  export VAULT_AUTH_JWT_SECRET
  echo "[vault] VAULT_AUTH_JWT_SECRET not set — generated an ephemeral secret for this run"
fi
# Same for the key-encryption master key. An ephemeral one is fine for the in-memory token store;
# with a persistent store (sqlite, postgres) set VAULT_KMS_LOCAL_MASTER_KEY (64 hex characters) yourself,
# or the stored tokens cannot be read after a restart.
if [[ -z "${VAULT_KMS_LOCAL_MASTER_KEY:-}" ]]; then
  VAULT_KMS_LOCAL_MASTER_KEY="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  export VAULT_KMS_LOCAL_MASTER_KEY
  echo "[vault] VAULT_KMS_LOCAL_MASTER_KEY not set — generated an ephemeral key for this run"
fi
echo "[vault] building ./cmd/vault ..."
go build -o bin/vault ./cmd/vault
# The shipped config says 8080/9090, which Sentinel uses; the environment wins over the file.
export VAULT_SERVER_HTTP_PORT="${VAULT_SERVER_HTTP_PORT:-$VAULT_REST_PORT}"
export VAULT_SERVER_GRPC_PORT="${VAULT_SERVER_GRPC_PORT:-$VAULT_GRPC_PORT}"
echo "[vault] starting server (REST :$VAULT_SERVER_HTTP_PORT, gRPC :$VAULT_SERVER_GRPC_PORT) — Ctrl-C to stop"
exec ./bin/vault server -c configs/vault.yaml
