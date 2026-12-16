.PHONY: build check drive golden check-race check-packaging check-macos bench bench-save bench-diff memory-e2e ingest-stages freshness-load workload-import recall-bench tla

build:
	go build -tags sqlite_fts5 -o bin/ohya ./cmd/ohya

check:
	@bad="$$(git ls-files -z --cached --others --exclude-standard -- '*.go' | xargs -0 -r gofmt -l)" || exit 1; \
	test -z "$$bad" || { printf 'gofmt needed:\n%s\n' "$$bad" >&2; exit 1; }
	go test -tags sqlite_fts5 -timeout 20m ./...
	go vet -tags sqlite_fts5 ./...
	go run ./cmd/commentcheck
	go run ./cmd/repocheck

RUN ?= .

drive:
	@d="$(CURDIR)/drive-runs/$$(date -u +%Y%m%dT%H%M%SZ)"; \
	go test -tags sqlite_fts5 -count=1 -run '^TestFixtureGolden$$/$(RUN)' ./cmd/ohya -args -drive-out="$$d"; \
	status=$$?; echo "reports: $$d"; exit $$status

golden:
	go test -tags sqlite_fts5 -count=1 -run '^TestFixtureGolden$$/$(RUN)' ./cmd/ohya -args -update-golden

check-race:
	go test -tags sqlite_fts5 -race -p 2 -timeout 20m ./...

check-packaging:
	python3 scripts/test_brand_logo.py
	python3 scripts/test_prepare_formula.py
	python3 scripts/test_prepare_cask.py
	python3 -B scripts/test_release_local.py

check-macos:
	cd macos/OhyaMenuBar && xcrun swift test && xcrun swift build

bench:
	go test -tags sqlite_fts5 -run '^$$' -bench . -benchmem \
		./internal/events ./internal/hubsync ./internal/memory ./internal/secrets

COUNT ?= 10
OUT = perf/bench-$(shell git rev-parse --short HEAD).txt

bench-save:
	mkdir -p $(dir $(OUT))
	go test -tags sqlite_fts5 -run '^$$' -bench . -benchmem -count $(COUNT) \
		./internal/events ./internal/hubsync ./internal/memory ./internal/secrets > $(OUT)
	@echo wrote $(OUT)

bench-diff:
	benchstat $(BASE) $(NEW)

memory-e2e: build
	go run ./cmd/memory-e2e -ohya bin/ohya

STAGE_MIB ?= 32

ingest-stages:
	OHYA_STAGE_MIB=$(STAGE_MIB) go test -tags sqlite_fts5 -run '^TestIngestStageAttribution$$' \
		-v -count=1 ./internal/events

FRESH_DEVICES ?= 2
FRESH_DEVICE_MIB ?= 32
FRESH_BACKLOG_BPS ?= 256000
FRESH_QUERIES_EVERY ?= 1s

freshness-load:
	OHYA_FRESH_DEVICES=$(FRESH_DEVICES) OHYA_FRESH_DEVICE_MIB=$(FRESH_DEVICE_MIB) \
		OHYA_FRESH_BACKLOG_BPS=$(FRESH_BACKLOG_BPS) OHYA_FRESH_QUERIES_EVERY=$(FRESH_QUERIES_EVERY) \
		go test -tags sqlite_fts5 -run '^TestFreshnessSmoke$$' -v -count=1 ./cmd/ohya

workload-import:
	OHYA_WORKLOAD_IMPORT=1 go test -tags sqlite_fts5 -run '^TestWorkloadImport$$' \
		-v -count=1 ./cmd/ohya

# Full recall exercise against the local production hub: plant canaries
# through the real agents, wait out the settle gate, run both arms, and
# write report.md under recall-runs/<timestamp>. Real API spend; run it
# deliberately, never from check.
recall-bench: build
	@d=$$(date -u +%Y%m%dT%H%MZ); mkdir -p recall-runs; \
	go run ./cmd/recall-bench plant -out recall-runs/$$d && \
	go run ./cmd/recall-bench run -out recall-runs/$$d \
		-questions questions/recall-bench-curated.json -ohya bin/ohya

tla:
	python3 -B scripts/test_run_tlc.py
	./tla/run-tlc.sh
