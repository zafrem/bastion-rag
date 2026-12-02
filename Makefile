.PHONY: forwarder test-forwarder workbench test-workbench score mock-llm test-integration test-flow test-communication run-tests integration \
        submodule-update start-all stop-all \
        start-sentinel start-vault start-navigator start-anchor start-tracker

mock-llm:
	go run tests/mock-llm/main.go

# ── Forwarder (NATS events to syslog; set FORWARDER_TO, e.g. tcp://logs.example:514) ──
forwarder:
	cd forwarder && go run .
test-forwarder:
	cd forwarder && go vet ./... && go test -race ./...

# ── Workbench (demo UI + pipeline tests; talks to modules over HTTP only) ──
workbench:
	cd workbench && go run .
test-workbench:
	cd workbench && go vet ./... && go test ./...
# Score the built-in dataset against running Sentinel and Anchor.
score:
	cd workbench && go run . score -profiles internal-staff,external-customer -out reports

# ── Start modules individually ─────────────────────────────────────────────
start-sentinel:
	./scripts/start-sentinel.sh
start-vault:
	./scripts/start-vault.sh
start-navigator:
	./scripts/start-navigator.sh
start-anchor:
	./scripts/start-anchor.sh
start-tracker:
	./scripts/start-tracker.sh

# ── Start / stop the whole stack ───────────────────────────────────────────
start-all:
	./scripts/start-all.sh
stop-all:
	./scripts/stop-all.sh

# ── Tests ──────────────────────────────────────────────────────────────────
test-integration:
	go test -v ./tests/ -run "TestIntegration|TestFullPipeline|TestCase|TestHealth"

test-flow:
	go test -v ./tests/ -run "TestBidirectionalFlow|TestDemoScenarios|TestPipeline"

test-communication:
	go test -v ./navigator/internal/vault/...

run-tests:
	./scripts/run-tests.sh

integration:
	./scripts/run-integration.sh

submodule-update:
	git submodule update --init --recursive
