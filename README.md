# Bastion-RAG — RAG Security Governance Framework

> *"We don't block data. We govern its safe flow."*

**Version 0.1.0** &nbsp;·&nbsp; Go 1.26+ / Python 3.11+ &nbsp;·&nbsp; Apache 2.0

> **Origin Note — Security Study Project:** I started this repository to deeply study security engineering for AI and Retrieval-Augmented Generation (RAG) systems. Rather than treating LLM security as a single prompt wrapper, Bastion-RAG explores defense-in-depth from first principles across Go and Python: prompt-injection heuristics, deterministic PII tokenization, pre-filter tenant isolation, noise injection on embeddings, HMAC-signed audit records, and JWT/mTLS service authentication. It is a study project: read [Known gaps](#known-gaps) before relying on it.

---

## What problem does this solve?

When an organisation deploys an AI assistant powered by its own documents — a technology called RAG (Retrieval-Augmented Generation) — the AI needs to read private data to answer questions. That creates real risks:

| Risk | Example |
|---|---|
| Prompt injection | A user hides instructions inside a question to trick the AI into revealing secrets |
| PII leakage | The AI accidentally includes someone's name, email, or ID number in a response |
| Cross-tenant data exposure | Customer A's data surfaces in Customer B's response on a shared platform |
| Hallucination | The AI states facts that don't exist in any source document |
| Intrusion | An attacker queries specific records, revealing they already know data they shouldn't |

**Bastion-RAG is a security layer that wraps your RAG pipeline with checks aimed at each of these.** See [Performance](#performance) for what has been measured.

It works in both directions, like an airport that screens passengers on the way in *and* inspects luggage on the way out. Most security tools only check input. Bastion-RAG checks both.

---

## Architecture

```
                              ┌─ INPUT PATH ──────────────────────────────────────┐
  User Query                  │                                                   │
      │                       ▼                                                   ▼
      │         ┌─────────────────┐   ┌───────────────┐   ┌──────────┐   ┌──────────────┐
      └────────▶│  Sentinel-IN    │──▶│  Vault Phase1 │──▶│Navigator │──▶│  Anchor-IN   │──▶ LLM
                │ (Go)            │   │  (Go)         │   │ (Python) │   │  (Python)    │
                │ injection check │   │ PII tokenize  │   │ search   │   │ noise inject │
                └─────────────────┘   └───────────────┘   └──────────┘   └──────────────┘
                ┌─────────────────┐   ┌───────────────┐                  ┌──────────────┐
      ┌─────────│  Sentinel-OUT   │◀──│  Vault Phase2 │◀─────────────────│  Anchor-OUT  │◀── LLM
      │         │ (Go)            │   │  (Go)         │                  │  (Python)    │
      │         │ PII / hallucin. │   │ detokenize    │                  │ bias detect  │
      ▼         └─────────────────┘   └───────────────┘                  └──────────────┘
  Safe Response          │                   │                                   │
                         └───────────────────┴───────────────────────────────────┘
                                                      │
                                          ┌───────────────────────┐
                                          │  Tracker  (Go)        │
                                          │  observes every step  │
                                          │  audit · metrics · UI │
                                          └───────────────────────┘
```

Security is applied **symmetrically** — every module that processes input also processes output. This is not common in AI security tooling and is a deliberate architectural constraint: an attacker who bypasses the input layer is still caught at the output layer.

---

## The Five Modules

### Sentinel — Bidirectional Validation Gateway
*Language: Go*

Sentinel is the first and last line of defence. It runs the same engine in both directions, configured differently for each.

**Input (Sentinel-IN)**
- Detects **prompt injection** attacks: instructions hidden in user queries designed to override the AI's behaviour
- Enforces **industry-specific rulesets** — healthcare (PHI), finance (PCI), defence (export controls) — via a pluggable registry
- Validates request metadata (tenant ID, user ID, timestamp format) before any data is touched; a single user can [switch this off](#running-it-for-yourself)

**Output (Sentinel-OUT)**
- Scans LLM responses for **PII re-emergence** — personal data that leaked through despite anonymization upstream
- Detects **hallucinations** by checking whether stated facts appear in the retrieved source documents
- Applies **output permission filters** according to the caller's access level
- Blocks a response that contains a **honey-token** value the caller listed, and withholds the answer

**Key design decision:** Single engine, two configurations. This avoids the divergence problem where input and output rules drift apart over time.

---

### Vault — Privacy Shield (Two-Phase)
*Language: Go &nbsp;·&nbsp; Pattern: tokenize → process → detokenize*

Vault keeps personal data away from the AI model by replacing the sensitive fields of a record with tokens before the record is sent on, and resolving them afterwards.

```
Record in:    {"customer_id": "C-1042", "name": "홍길동",      "email": "hong@example.test"}
Model sees:   {"customer_id": "C-1042", "name": "TOK:u2g7-…", "email": "TOK:2kab…"}
Later:        POST /v1/vault/resolve-tokens turns the tokens back into values
```

Vault works **field by field**. A free-text field that contains personal data is replaced by a single token as a whole; Vault does not rewrite the text around the match.

**Phase 1 — Anonymization (input path)**
- Detects PII types such as Korean names, resident registration and mobile numbers, email, address, card number, date of birth, salary and employee IDs, by pattern and field name
- Strategies per type: deterministic tokens (`TOK:…`), HMAC, partial masking, AES-256-GCM encryption, generalisation, suppression
- Token mappings are scoped by tenant; with the SQLite or Postgres store the originals are encrypted at rest

**Phase 2 — Access control (output path)**
- OPA (Open Policy Agent) policy evaluation: each user's role determines what they can see in full vs redacted
- K-anonymity enforcement: a response must generalise enough that no individual can be uniquely re-identified from it
- Selective detokenization with `/v1/vault/resolve-tokens`; `/v1/vault/deanonymize` only decrypts `ENC:` values

**Also includes:** a Cloud LLM Connector (doc 21) that anonymizes messages before sending them to an external AI API. Restoring the tokens in the reply does not work yet (see [Known gaps](#known-gaps)).

---

### Navigator — Tenant-Isolated Hybrid Search
*Language: Python &nbsp;·&nbsp; Models: BGE-M3 (embed), BGE-reranker-v2-m3 (rerank)*

Navigator handles vector search with two properties that distinguish it from a standard RAG retrieval layer:

**Pre-filter isolation (not post-filter)**
Most multi-tenant search implementations retrieve broadly and then filter out what users shouldn't see. This is wrong — the data was still accessed. Navigator applies tenant filters *before* the search, so a tenant's documents are never touched by another tenant's query, even transiently.

**Hybrid search with RRF fusion**
```
Vector search (BGE-M3 dense embeddings)   ─┐
                                           ├─▶ RRF merge ──▶ Cross-encoder rerank ──▶ Results
BM25 keyword search                       ─┘
```
Reciprocal Rank Fusion (RRF) combines ranked lists from vector and keyword search without requiring score normalisation. The BGE cross-encoder reranker then re-scores the merged set for semantic relevance.

**Federated search**
Multiple Bastion-RAG deployments in different data centres can collaborate on a single query. A hop-depth counter prevents circular queries. Each node shares only what its own policy permits.

---

### Tracker — Observability and Human-in-the-Loop
*Language: Go, with an embedded vanilla-JavaScript dashboard &nbsp;·&nbsp; Transport: NATS event bus, WebSocket*

Tracker is an observer — it touches no data in the pipeline, but records everything that happens to it.

**Event tracing**
Every module emits Foundation-standard events (doc 02) tagged with a `trace_id`. Tracker aggregates these into a complete data lineage: for any request, you can reconstruct every security decision, every PII match, every access control check, from query to response.

**Audit log**
Each event is HMAC-signed as it is stored. The signature covers the event ID, time, module, type, tenant, severity and status, so a change to one of those made without the key shows. It does **not** cover the user ID or the event's data, and deleted records are not detected: records are not chained.

**Storage** — in memory by default. Set `storage.sqlite_path` to keep events, alerts, incidents, honey-tokens, logins and user changes across restarts, with optional daily backups and no database server ([persistence guide](https://github.com/zafrem/bastion-tracker/blob/main/docs/persistence.md)).

**Log export (SIEM)** — records can be written to a JSON Lines file (for Snowflake or any log collector) and posted to Splunk's HTTP Event Collector ([log export guide](https://github.com/zafrem/bastion-tracker/blob/main/docs/log-export.md)). Both are off by default. They are tested against a stand-in, not against a real Splunk or Snowflake service.

**Monitoring** — Prometheus metrics, health checks, alert rules, Alertmanager routing and a Grafana dashboard (`docker compose --profile monitoring up -d --build` in `tracker/`).

**Pipeline monitoring mode** — *switchable at runtime, zero restart*

| Mode | Behaviour |
|---|---|
| `off` | Standard operation, zero overhead (default) |
| `observe` | Every request's pipeline journey captured step-by-step; operators annotate in real time |
| `gate` | Pipeline pauses at each stage and waits for human approval; configurable timeout (default: reject on timeout — fail-safe) |

```bash
# Switch to gate mode — all pipeline stages now require approval
curl -X POST http://localhost:8080/v1/monitor/mode \
     -d '{"mode": "gate", "reason": "incident investigation"}'

# An operator approves a pending checkpoint
curl -X POST http://localhost:8080/v1/monitor/checkpoints/{id}/decide \
     -d '{"decision": "approve", "notes": "verified — legitimate request"}'
```

Real-time updates are pushed over WebSocket so operator dashboards update without polling.

---

### Anchor — Embedding Security
*Language: Python &nbsp;·&nbsp; Techniques: differential noise, WEAT bias analysis*

Anchor protects the vector embeddings that power search — the mathematical fingerprints that represent document meaning.

**Noise injection**
Adds Gaussian or Laplacian noise to embeddings and restores unit length. The aim is to make it harder to reconstruct text from vectors taken from the database. This is not formal differential privacy (there is no privacy budget), and resistance to an inversion attack has not been measured. The effect depends on the vector size: at the default σ = 0.01, a 1024-dimension unit vector keeps a cosine similarity of about 0.95 with the original.

**Bias monitoring**
Uses Word Embedding Association Test (WEAT) statistics to detect whether the system is responding differently for different user groups — a sign that the underlying model has demographic bias that could produce discriminatory outputs.

---

## Cross-Cutting Features

### Honey-Token Intrusion Detection

Decoy records — fake customers, keys or emails — are planted in the data. No legitimate query should touch them, so a hit is a strong warning sign.

- **Sentinel** compares the query and the model's answer with the decoy values the caller lists (`honey_token_refs`). A hit blocks the request; a response that contains a decoy is withheld.
- **Navigator** reports a search result whose metadata marks it as a honey-token.
- **Vault** reports a registered decoy value that passes through de-anonymization.
- **Tracker** counts these as detections, raises a critical alert and opens an incident.

### Multi-Tenant Isolation

Tenant isolation is enforced **independently** in every module:
- Vault: per-tenant encryption key derivation
- Navigator: pre-filter on `tenant_id` before search (not after)
- Sentinel: per-tenant rule configurations

If any single layer's isolation fails, the others still hold. This is defence-in-depth applied to the multi-tenancy problem.

### Federated Search

Multiple Bastion-RAG deployments can collaborate on a single query across data centres or organisational boundaries. Each deployment shares only what its own policy permits. Hop-depth counters prevent circular query loops. Result sets are merged using RRF at the coordinating node.

---

## Performance

Only Sentinel's engine has been benchmarked. These figures are from `go test ./engine -run '^$' -bench .` on one Apple M6 laptop, without network or HTTP:

| Input check | Time per query |
|---|---|
| Short harmless query | about 35 µs |
| Short Korean query | about 27 µs |
| Short injection attempt | about 66 µs |
| 9,000-character query | about 9 ms |

An output check on a one-sentence answer takes about 0.1 ms. The pipeline latency test in `tests/` uses stand-ins for Navigator and the model, so the end-to-end overhead of all five modules has **not** been measured.

---

## Test Coverage

| Module | Test files | Test functions |
|---|---|---|
| Sentinel (Go) | 55 | 391 |
| Vault (Go) | 48 | 241 |
| Tracker (Go) | 60 | 524 |
| Navigator (Python and Go) | 33 | 561 |
| Anchor (Python) | 13 | 177 |
| Cross-module and workbench (Go) | 14 | 81 |
| **Total** | **223** | **1,975** |

Counted from the source on 2026-11-30; table-driven and parametrised tests run more cases than there are functions. CI runs them on every push.

---

## Getting Started

### Quick start

```bash
git clone --recurse-submodules https://github.com/zafrem/bastion-rag.git
cd bastion-rag
make submodule-update   # ensure all five module submodules are checked out
make start-all          # start every module as its own process
```

> **Secrets:** `make start-vault` / `make start-tracker` / `make start-navigator` (and so `start-all`) generate a random JWT / audit-signing secret / caller token for that run, so a local start needs no setup. For anything beyond a local run, set your own — see [Security defaults](#security-defaults).

> **Note:** Navigator downloads `BAAI/bge-m3` (~1.4 GB) and `BAAI/bge-reranker-v2-m3` (~900 MB) on first run. Cached after that. Requires ~4 GB RAM.

| Service | Default ports |
|---|---|
| Sentinel | REST :8080 · gRPC :9090 |
| Vault | REST :8080 · gRPC :9090 |
| Navigator | REST :8082 · gRPC :9092 |
| Anchor | REST :8083 · gRPC :9093 |
| Tracker | dashboard, REST and WebSocket (`/ws/events`) :8080 · gRPC :9090 · metrics :9091 |

Sentinel, Vault and Tracker share these default ports when started by hand. The `make start-*` scripts move them off each other: Vault to REST :8081 and gRPC :9095, Tracker to REST :8084 and gRPC :9094 (dashboard at http://localhost:8084), Sentinel unchanged. Change them with `SENTINEL_REST_PORT`, `VAULT_REST_PORT`, `TRACKER_REST_PORT` and the matching `_GRPC_PORT` variables, for example `VAULT_REST_PORT=9000 make start-vault`. Navigator and Anchor take their ports from their config files. Do not give Vault gRPC port 9091: Tracker serves its metrics there and would not start.

### Start modules separately

Each module runs as its own process. Start them individually or all at once:

```bash
make start-sentinel    # or start-vault / start-navigator / start-anchor / start-tracker
make start-all
make stop-all          # stop everything started by start-all
```

The operator dashboard is served by **Tracker**: http://localhost:8080 when run by hand, :8084 under `start-*`.

### Running it for yourself

One person with a local model, for example Ollama, can switch off what a shared service needs. Everything here is optional.

| You want | Setting |
|---|---|
| Send Sentinel just a query, without tenant, user and timestamp | `metadata_validation.enabled: false` |
| Let a local model help judge injection attempts | `prompt_injection.ml_model.backend: llm`, `provider: ollama` ([operator guide](docs/40_operator_guide.md)) |
| Switch other checks off | `prompt_injection`, `output_validation` or `metrics` `enabled: false` |
| Keep Tracker's records across restarts, with no database server | `storage.sqlite_path` or `TRACKER_SQLITE_PATH` |
| Keep Vault's token mappings across restarts | `token_store.driver: sqlite` |
| Send records to a SIEM | Tracker's `export.file` and `export.splunk` |
| Send events to any syslog collector, with no Tracker | the [forwarder](forwarder/README.md) |

Sentinel listens on every network interface: set `SENTINEL_AUTH_TOKEN` or firewall its ports even when you are the only user. It sends events to Tracker only when `events.nats_url` is set. Details: [Sentinel configuration](https://github.com/zafrem/bastion-sentinel/blob/main/docs/configuration.md).

### Security defaults

The modules are secure by default: they refuse to start, or lock the relevant endpoints, rather than fall back to a known key.

| Module | Requirement | Set via | If missing |
|---|---|---|---|
| Sentinel | `server.auth_token` — bearer token for the REST API | `SENTINEL_AUTH_TOKEN` | `/v1/config` and `/v1/config/reload` return **403**; validation routes stay open (set a token to protect them too). Health and metrics probes are always public |
| Vault | `auth.jwt_secret` — at least 32 bytes, not the old `change-me-in-production` placeholder | `VAULT_AUTH_JWT_SECRET` | **Refuses to start** (unless `auth.skip_auth: true`, dev only) |
| Tracker | `storage.audit_secret` — at least 32 bytes; signs the audit log | `TRACKER_AUDIT_SECRET` | **Refuses to start** (unless `dev_mode: true`) |
| Tracker (auth on) | `auth.jwt_secret` — at least 32 bytes, and bcrypt-hashed `auth.users` passwords | `TRACKER_JWT_SECRET` | **Refuses to start** |
| Navigator (callers) | `server.auth_token` — shared bearer token for REST and gRPC; `server.trust_caller_permissions` (default off) is refused unless it is set | `NAVIGATOR_AUTH_TOKEN` | **Refuses to start** (unless `server.allow_unauthenticated`, dev only). Caller-supplied `allowed_categories` can only narrow what Vault allows, and a request with no user is denied when Vault is on |
| Anchor (callers) | `server.auth_token` — shared bearer token for REST and gRPC | `ANCHOR_AUTH_TOKEN` | **Refuses to start** (unless `server.allow_unauthenticated`, dev only) |
| All gRPC servers | `server.grpc_tls_cert` + `server.grpc_tls_key` (PEM files); `server.grpc_tls_client_ca` for mutual TLS | the same keys in each module's config (Vault also `VAULT_SERVER_GRPC_TLS_*`) | gRPC stays **plaintext** (Sentinel, Vault, Navigator and Anchor warn when a token or JWT is required); a half-set or unreadable setting **refuses to start** |
| Navigator (Vault enabled) | `vault.auth_token_file` / `vault.auth_token` — a service JWT that Vault accepts | `NAVIGATOR_VAULT_AUTH_TOKEN` | Vault answers `401`, and Navigator **denies access** (searches nothing) rather than searching every collection |

```bash
export SENTINEL_AUTH_TOKEN=$(openssl rand -hex 32)
export VAULT_AUTH_JWT_SECRET=$(openssl rand -hex 32)
export TRACKER_AUDIT_SECRET=$(openssl rand -hex 32)
export NAVIGATOR_AUTH_TOKEN=$(openssl rand -hex 32)
export ANCHOR_AUTH_TOKEN=$(openssl rand -hex 32)
make start-all
```

Other behaviour to know about:

- **Vault revocation fails closed.** If the Redis revocation list can't be queried, requests get `503` instead of being let through. Set `auth.revocation_fail_open: true` to opt out (not recommended).
- **Tracker CORS is an allowlist.** No CORS headers are sent unless `server.cors_allowed_origins` lists the caller's origin. `X-Forwarded-For` is only trusted with `server.trust_proxy: true`.
- **Local demos:** `dev_mode: true` (Tracker) and `auth.skip_auth: true` (Vault) bypass these checks. Never use them in production.
- **Vault's tenant comes from the token.** On REST as well as gRPC, a request can only act for the tenant its JWT was issued for; an `X-Tenant-ID` header or body `tenant_id` naming another tenant gets `403` (REST) or `PermissionDenied` (gRPC) and raises a `cross_tenant_attempt` event.
- **gRPC is authenticated too.** Sentinel's gRPC API (unary and streaming) uses the same shared token as REST, sent as `authorization: Bearer <token>` metadata; its `Health` RPC stays public. Vault's gRPC API requires the same JWT as REST, with the same fail-closed revocation, and takes the tenant and caller identity from the token, not the request body: a request naming another tenant is rejected, and the same access policy applies as for REST.

### gRPC TLS

Every gRPC server (Sentinel, Vault, Tracker, Navigator and Anchor) can serve over TLS, and Navigator's federation client can call TLS peers. It is off until you configure certificates. Without it the bearer tokens and JWTs travel in plaintext, so enable it, or terminate TLS in front of the gRPC ports, whenever they leave a private network.

Each module takes the same three keys under `server:` (Vault also reads `VAULT_SERVER_GRPC_TLS_CERT` and friends):

```yaml
server:
  grpc_tls_cert: /etc/bastion/tls/server.pem
  grpc_tls_key:  /etc/bastion/tls/server.key
  grpc_tls_client_ca: /etc/bastion/tls/ca.pem   # optional: require client certificates (mutual TLS)
```

- Cert and key must be set together; `grpc_tls_client_ca` needs both. A missing, unreadable or mismatched file makes the module **refuse to start**.
- The files are re-read when they change, so rotating certificates needs no restart. If a replacement can't be loaded, the previous working certificate keeps being served.
- Federation peers: set `tls: true` (and `tls_ca_file`, plus `tls_client_cert` / `tls_client_key` for mutual TLS) on each peer in Navigator's config.
- These settings cover the gRPC ports only. The REST ports are plaintext; put them behind a TLS-terminating proxy.

To try it locally, generate throwaway certificates (development only; the output folder is git-ignored):

```bash
scripts/gen-dev-certs.sh        # writes certs/ca.pem, server.pem/.key, client.pem/.key
openssl s_client -connect localhost:9090 -alpn h2 -CAfile certs/ca.pem </dev/null | grep 'Verify return code'
```

### Run tests

```bash
make run-tests     # mock-LLM integration suite (Go)
make integration   # end-to-end integration against the running stack
```

### Deployment configurations

| Configuration | Modules | Suitable for |
|---|---|---|
| Minimal | Sentinel | Development, proof-of-concept |
| Basic | Sentinel + Vault | GDPR-compliant AI, PII protection |
| Standard | Sentinel + Vault + Navigator | Production multi-tenant RAG |
| Full | All five modules | Sensitive data, regulated environments |
| Enterprise | All + cross-cutting features | Regulated industries, large-scale SaaS |

---

## Known gaps

Found by running or reading the code; none is fixed yet.

- **Vault tokens across modules.** Vault issues `TOK:…` tokens. Navigator's token rewriter looks for `KR_NAME_4d9e1b`-style tokens and the Cloud LLM Connector for another pattern, so neither recognises them. The connector also restores replies through a path that only decrypts `ENC:` values.
- **Free text.** Vault replaces a whole text field that contains personal data; it does not tokenize the matches inside it.
- **Tokens at the output check.** Sentinel's output check can mask a `TOK:…` token as `TOK:[REDACTED]`, and masks an email address in a response even for access level `full`.
- **Events switch.** Navigator and Anchor ignore `events.enabled`; an empty `events.nats_url` turns events off.
- **Audit records** are signed one by one, over selected fields. Deletions are not detected.
- **Not tried against the real thing:** Splunk and Snowflake export.
- **Sentinel's ONNX model** is not implemented; the built-in scorer is a heuristic, and the model judge is optional.

---

## Repository Structure

```
bastion-rag/
├── sentinel/            Go — injection detection, output validation
├── vault/               Go — PII anonymization, access control, Cloud LLM connector
├── navigator/           Python — hybrid vector search, federation
├── anchor/              Python — embedding noise, bias detection
├── tracker/             Go — observability, audit, monitoring mode, embedded web UI
├── tests/               End-to-end, scenario, and latency tests
├── forwarder/           Go — reads events from NATS and writes them as syslog, for any collector
├── workbench/           Demo UI and scoring tool: run a prompt through the pipeline, compare profiles, measure input strain
├── site/                Showcase website with the request trace simulator
├── scripts/             Per-module start/stop and integration runners
├── docs/                SRS specification library and operator guide
└── BASTION_OVERVIEW.md  Plain-English architecture guide
```

**Try the pipeline and see the strain.** `make workbench` (then open http://127.0.0.1:8090) runs one prompt through
Sentinel, the model and Anchor, stage by stage. Each run shows the **input strain**: how far the text the model
receives is stretched from what the user typed, `(sent − typed) / typed`, so 0% means untouched and 290% means the
model received 3.9× as much text because documents were added. `go run ./workbench compare` measures a whole dataset
the same way without any services running; see [`workbench/README.md`](workbench/README.md). The showcase website's
request trace simulator (`site/`) shows the same readout for its scripted scenarios.

Example source documents (customer, manufacturing, HR records with PII) used by the demo scenarios: [`navigator/tests/fixtures/source_documents.jsonl`](https://github.com/zafrem/bastion-navigator/blob/main/tests/fixtures/source_documents.jsonl)

---

## Documentation

| Audience | Document |
|---|---|
| Non-technical stakeholders | [BASTION_OVERVIEW.md](./BASTION_OVERVIEW.md) |
| Architecture overview | [docs/30_integration_master_overview.md](./docs/30_integration_master_overview.md) |
| REST API reference (all modules) | [docs/api/index.html](./docs/api/index.html) |
| Architecture principles | [docs/01_foundation_architecture_principles.md](./docs/01_foundation_architecture_principles.md) |
| Event schema standard | [docs/02_foundation_event_schema_standard.md](./docs/02_foundation_event_schema_standard.md) |
| Module interaction map | [docs/03_foundation_module_interaction_map.md](./docs/03_foundation_module_interaction_map.md) |
| Sentinel SRS v3.0 | [docs/10_module_sentinel_srs_v3.md](./docs/10_module_sentinel_srs_v3.md) |
| Vault SRS v3.0 | [docs/11_module_vault_srs_v3.md](./docs/11_module_vault_srs_v3.md) |
| Navigator SRS v3.0 | [docs/12_module_navigator_srs_v3.md](./docs/12_module_navigator_srs_v3.md) |
| Anchor SRS v3.0 | [docs/13_module_anchor_srs_v3.md](./docs/13_module_anchor_srs_v3.md) |
| Tracker SRS v3.0 | [docs/14_module_tracker_srs_v3.md](./docs/14_module_tracker_srs_v3.md) |
| Honey-token SRS | [docs/20_cross_honey_token_srs.md](./docs/20_cross_honey_token_srs.md) |
| Multi-tenancy SRS | [docs/21_cross_multi_tenancy_srs.md](./docs/21_cross_multi_tenancy_srs.md) |
| Data lineage SRS | [docs/22_cross_data_lineage_srs.md](./docs/22_cross_data_lineage_srs.md) |
| Exceptions and user notices | [docs/23_cross_exceptions_and_user_notices.md](./docs/23_cross_exceptions_and_user_notices.md) |
| Sentinel industry filters | [docs/20_extension_sentinel_industry_v1.md](./docs/20_extension_sentinel_industry_v1.md) |
| Vault cloud LLM connector | [docs/21_extension_vault_cloud_llm_v1.md](./docs/21_extension_vault_cloud_llm_v1.md) |
| Navigator federation | [docs/22_extension_navigator_federation_v1.md](./docs/22_extension_navigator_federation_v1.md) |
| Pipeline execution examples | [docs/pipeline_execution_examples.md](./docs/pipeline_execution_examples.md) |
| Modular RAG requirements | [docs/31_modular_rag_requirements.md](./docs/31_modular_rag_requirements.md) |
| Injection defense architecture | [docs/32_injection_defense_architecture.md](./docs/32_injection_defense_architecture.md) |
| Operators: tuning, the LLM judge, measuring a change | [docs/40_operator_guide.md](./docs/40_operator_guide.md) |

---

## License

Apache License 2.0

---

References: [Showcase](https://bastion.codeforlife.dev/) · [Overview](https://codeforlife.dev/bastion-project-security-rag/) ([KO](https://codeforlife.dev/bastion-project-%eb%b3%b4%ec%95%88-rag/)) · [Architecture](https://codeforlife.dev/bastion-0-get-help-from-ai-architecture-design/) ([KO](https://codeforlife.dev/bastion-0-get-help-from-ai-%ec%95%84%ed%82%a4%ed%85%8d%ec%b2%98-%ec%84%a4%ea%b3%84/)) · Sentinel ([Injection](https://codeforlife.dev/bastion-rag-1-sentinel-prompt-injection-defense/)/[KO](https://codeforlife.dev/bastion-rag-1-sentinel-%ed%94%84%eb%a1%ac%ed%94%84%ed%8a%b8-%ec%9d%b8%ec%a0%9d%ec%85%98-%eb%b0%a9%ec%96%b4/), [Metadata](https://codeforlife.dev/bastion-rag-1-sentinel-metadata-filtering/)/[KO](https://codeforlife.dev/bastion-rag-1-sentinel-%eb%a9%94%ed%83%80%eb%8d%b0%ec%9d%b4%ed%84%b0-%ed%95%84%ed%84%b0%eb%a7%81/)) · Vault ([Multi-Tenancy](https://codeforlife.dev/bastion-rag-2-vault-multi-tenancy/)/[KO](https://codeforlife.dev/bastion-rag-2-vault-%eb%a9%80%ed%8b%b0%ed%85%8c%eb%84%8c%ec%8b%9c/), [De-id](https://codeforlife.dev/bastion-rag-2-vault-de-identification/)/[KO](https://codeforlife.dev/bastion-rag-2-vault-%ea%b2%b0%ec%a0%95%ec%a0%81-%eb%b9%84%ec%8b%9d%eb%b3%84%ed%99%94/)) · Navigator ([Reranking](https://codeforlife.dev/bastion-rag-3-navigator-hybrid-reranking/)/[KO](https://codeforlife.dev/bastion-rag-3-navigator-%ed%95%98%ec%9d%b4%eb%b8%8c%eb%a6%ac%eb%93%9c-%eb%a6%ac%eb%9e%ad%ed%82%b9/), [Partitioning](https://codeforlife.dev/bastion-rag-3-navigator-logical-partitioning/)/[KO](https://codeforlife.dev/bastion-rag-3-navigator-%eb%85%bc%eb%a6%ac%ec%a0%81-%ed%8c%8c%ed%8b%b0%ec%85%94%eb%8b%9d/)) · Anchor ([Noise](https://codeforlife.dev/bastion-rag-4-anchor-embedding-noise-injection/)/[KO](https://codeforlife.dev/bastion-rag-4-anchor-%ec%9e%84%eb%b2%a0%eb%94%a9-%eb%85%b8%ec%9d%b4%ec%a6%88-%ec%a3%bc%ec%9e%85/), [Bias](https://codeforlife.dev/bastion-rag-embedding-model-bias-verification/)/[KO](https://codeforlife.dev/bastion-rag-4-anchor-%ec%9e%84%eb%b2%a0%eb%94%a9-%eb%aa%a8%eb%8d%b8-%ed%8e%b8%ed%96%a5%ec%84%b1-%ea%b2%80%ec%a6%9d/)) · Tracker ([Lineage](https://codeforlife.dev/bastion-rag-5-tracker-data-lineage-tracking/)/[KO](https://codeforlife.dev/bastion-rag-5-tracker-%eb%8d%b0%ec%9d%b4%ed%84%b0-%eb%a6%ac%eb%8b%88%ec%a7%80-%ec%b6%94%ec%a0%81/), [Honey-token](https://codeforlife.dev/bastion-rag-5-tracker-honey-token-injection/)/[KO](https://codeforlife.dev/bastion-rag-5-tracker-honey-token-%ec%a3%bc%ec%9e%85/)) · [codeforlife.dev](https://codeforlife.dev/)
