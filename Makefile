# MX Sentinel — developer Makefile.
COMPOSE := docker compose -f deploy/docker-compose.yml
CONFIG  ?= deploy/config/mxsentinel.example.yaml
export MXS_CONFIG := $(CONFIG)

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
	  awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

.PHONY: tidy
tidy: ## go mod tidy
	go mod tidy

.PHONY: build
build: ## Build all binaries into ./bin
	go build -o bin/ ./...

.PHONY: vet
vet: ## go vet
	go vet ./...

.PHONY: test
test: ## Run unit tests (no external services needed)
	go test ./...

.PHONY: test-integration
test-integration: ## Run ClickHouse-backed tests against a throwaway server (needs docker)
	@docker rm -f mxs-test-ch >/dev/null 2>&1 || true
	docker run -d --name mxs-test-ch -p 127.0.0.1:19000:9000 -p 127.0.0.1:18123:8123 \
		-e CLICKHOUSE_DB=mxsentinel -e CLICKHOUSE_SKIP_USER_SETUP=1 \
		clickhouse/clickhouse-server:24.8 >/dev/null
	@echo "waiting for clickhouse…"
	@until curl -sf 'http://127.0.0.1:18123/?query=SELECT+1' >/dev/null; do sleep 1; done
	@for f in migrations/clickhouse/*.sql; do \
		sed -n '/+goose Up/,/+goose Down/p' $$f | sed '/+goose/d' | \
		docker exec -i mxs-test-ch clickhouse-client --database mxsentinel --multiquery || exit 1; \
	done
	MXS_TEST_CLICKHOUSE_ADDR=127.0.0.1:19000 go test -tags integration ./internal/store/clickhouse/; \
		status=$$?; docker rm -f mxs-test-ch >/dev/null 2>&1; exit $$status

.PHONY: lint
lint: ## Run golangci-lint (if installed)
	@command -v golangci-lint >/dev/null 2>&1 && golangci-lint run || echo "golangci-lint not installed; skipping"

.PHONY: fmt
fmt: ## Format code
	gofmt -w .

.PHONY: up
up: ## Start the local dev stack
	$(COMPOSE) up -d

.PHONY: up-app
up-app: ## Build + run the FULL platform in containers (services + dashboard)
	$(COMPOSE) --profile app up --build -d

.PHONY: install
install: ## Interactive production installer (run on the VPS) — prompts, writes .env, deploys
	bash deploy/install.sh

.PHONY: up-prod
up-prod: ## Production deploy behind Caddy TLS (needs deploy/.env; see docs/deploy-vps.md)
	$(COMPOSE) -f deploy/docker-compose.prod.yml --profile app --env-file deploy/.env up -d --build

.PHONY: down
down: ## Stop the local dev stack (add --profile app to stop app services too)
	$(COMPOSE) --profile app down

.PHONY: restart
restart: ## Restart the local dev stack (services + app). For prod: bash deploy/install.sh --restart
	$(COMPOSE) --profile app restart

.PHONY: logs
logs: ## Tail dev stack logs
	$(COMPOSE) logs -f

.PHONY: migrate
migrate: ## Apply all migrations (postgres + clickhouse)
	go run ./cmd/mxctl migrate up

.PHONY: migrate-status
migrate-status: ## Show migration status
	go run ./cmd/mxctl migrate status

.PHONY: seed
seed: ## Seed a demo tenant + domain
	go run ./cmd/mxctl seed

.PHONY: bus-ensure
bus-ensure: ## Create/update JetStream streams
	go run ./cmd/mxctl bus ensure

.PHONY: selftest
selftest: ## Publish + read back one of each event family
	go run ./cmd/mxctl bus selftest

.PHONY: run-dnsd
run-dnsd: ## Run the DNS validator (polls monitored domains every 60s)
	go run ./cmd/dnsd --interval 60s

.PHONY: replay
replay: ## Replay the sample maillog into the bus (static demo tenant, no DB needed)
	go run ./cmd/telemetryd --replay test/fixtures/maillog.sample --skip-db \
	  --tenant 00000000-0000-0000-0000-000000000001 --node-ip 198.51.100.5

.PHONY: ingest-dmarc
ingest-dmarc: ## Ingest the sample DMARC report once (needs a tenant owning example.com)
	go run ./cmd/dmarcd --file test/fixtures/dmarc/valid.xml

.PHONY: run-dmarcd
run-dmarcd: ## Watch ./dmarc-drop for DMARC report files and ingest them
	go run ./cmd/dmarcd --dir ./dmarc-drop

.PHONY: run-correld
run-correld: ## Run the correlation engine (rejection spikes -> DNS-change root cause)
	go run ./cmd/correld

.PHONY: run-repd
run-repd: ## Run the reputation monitor (DNSBL checks -> reputation.blacklist_hit)
	go run ./cmd/repd

.PHONY: run-aid
run-aid: ## Run the AI diagnostics daemon (incidents -> LLM root-cause + remediation)
	go run ./cmd/aid

.PHONY: run-incidentd
run-incidentd: ## Run the incident recorder (reputation/DNS events -> incidents)
	go run ./cmd/incidentd

.PHONY: run-cpaneld
run-cpaneld: ## Run the cPanel/WHMCS sync + metrics push daemon
	go run ./cmd/cpaneld

.PHONY: run-dmarcpulld
run-dmarcpulld: ## Pull DMARC reports from dmarc.squidix.org into Postgres + ClickHouse
	go run ./cmd/dmarcpulld

.PHONY: run-apid
run-apid: ## Run the REST API server on :8080
	go run ./cmd/apid

.PHONY: run-scored
run-scored: ## Run the deliverability health-score snapshotter (hourly per-domain scores)
	go run ./cmd/scored

.PHONY: run-tlsrptd
run-tlsrptd: ## Run the TLS-RPT/MTA-STS monitor (policy checks + report drop-dir ingest)
	go run ./cmd/tlsrptd

.PHONY: run-bounced
run-bounced: ## Run the bounce classifier + suppression-list builder
	go run ./cmd/bounced

.PHONY: run-sndsd
run-sndsd: ## Run the Microsoft SNDS poller + JMRP complaint ingest
	go run ./cmd/sndsd

.PHONY: run-seedd
run-seedd: ## Run the inbox-placement seed-test runner
	go run ./cmd/seedd

.PHONY: run-probed
run-probed: ## Run the synthetic SMTP prober (relay endpoint + TLS cert health)
	go run ./cmd/probed

.PHONY: run-bimid
run-bimid: ## Run the BIMI/VMC readiness monitor
	go run ./cmd/bimid

.PHONY: run-notifyd
run-notifyd: ## Run the alert-channel dispatcher (Slack/webhook/PagerDuty/email fan-out)
	go run ./cmd/notifyd

.PHONY: run-relayfailoverd
run-relayfailoverd: ## Run the outbound-failover breaker (reroute throttled Outlook mail to a fallback smarthost)
	MXS_FAILOVER_ENABLED=true go run ./cmd/relayfailoverd

.PHONY: apikey
apikey: ## Create a read+write API token for the demo tenant (printed once)
	go run ./cmd/mxctl apikey create --tenant demo --scopes read,write

.PHONY: user
user: ## Create a demo owner login (EMAIL=you@example.com PASSWORD=secret)
	go run ./cmd/mxctl user create --tenant demo --email $(or $(EMAIL),admin@demo.test) --password $(or $(PASSWORD),changeme) --role owner

.PHONY: web-dev
web-dev: ## Run the Next.js dashboard dev server (log in at /login, or set NEXT_PUBLIC_API_TOKEN)
	cd web && npm install && npm run dev

.PHONY: bootstrap
bootstrap: up ## Start stack, then migrate + ensure streams (waits for health)
	@echo "waiting for services to become healthy..."
	@sleep 8
	$(MAKE) migrate
	$(MAKE) bus-ensure
