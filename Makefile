# Orkestra Project Management
#
# This Makefile is split into two halves:
#
#   1. Thin wrappers over ./orkestra.sh — the canonical entrypoint for
#      stack lifecycle (deploy, stop, status, logs). orkestra.sh handles
#      env detection, health checks, and the interactive
#      TUI. For anything beyond the targets exposed here, call it directly.
#
#   2. CI parity (further down) — single source of truth for "what is a
#      passing build." Both `make ci` and GitHub Actions invoke these.

.PHONY: help up down status logs retrieval-bench
.PHONY: mongo-shell redis-cli
.PHONY: backend-build backend-test backend-deps backend-clean
.PHONY: frontend-admin-build frontend-admin-test frontend-admin-deps
.PHONY: frontend-admin-clean frontend-admin-preview frontend-admin-type-check
.PHONY: frontend-client-build frontend-client-typecheck frontend-client-clean

# Default target ---------------------------------------------------------

help:
	@echo "Orkestra — common make targets:"
	@echo ""
	@echo "First-time setup:"
	@echo "  make init                - Scaffold docker/.env with random secrets + RS256 JWT keys"
	@echo "  make init-force          - Re-init even if .env / keys exist (invalidates tokens)"
	@echo "  make init-yes            - Non-interactive init for CI / scripted environments"
	@echo ""
	@echo "Stack lifecycle (wrappers over ./orkestra.sh):"
	@echo "  make up                  - Launch the interactive TUI to deploy a stack"
	@echo "  make down                - Stop application services + infra (volumes kept)"
	@echo "  make status              - Show containers, /health, and resources"
	@echo "  make logs SVC=<name>     - Follow logs for a service (e.g. SVC=orkestra-backend-dev)"
	@echo ""
	@echo "  For more lifecycle commands (scoped rebuilds, observability, etc.)"
	@echo "  run ./orkestra.sh --help"
	@echo ""
	@echo "Local build / test escape hatches:"
	@echo "  make backend-build       - Build backend binary on the host go toolchain"
	@echo "  make backend-test        - Run backend unit tests (no race, no coverage)"
	@echo "  make backend-deps        - go mod download + tidy"
	@echo "  make backend-clean       - Remove backend/bin/"
	@echo "  make frontend-admin-*    - build / test / preview / type-check / deps / clean"
	@echo "  make frontend-client-*   - build / typecheck / clean"
	@echo ""
	@echo "Retrieval benchmark (needs ./orkestra.sh retrieval up; backend running from the checkout):"
	@echo "  make retrieval-bench     - Benchmark keyword/dense/hybrid/rerank (RETRIEVAL_BENCH_ARGS=\"-k 5\")"
	@echo ""
	@echo "Database shells (require infra running):"
	@echo "  make mongo-shell         - mongosh into orkestra-mongodb"
	@echo "  make redis-cli           - redis-cli into orkestra-redis"
	@echo ""
	@echo "CI parity (matches GitHub Actions):"
	@echo "  make ci                  - Run checks for changed surfaces only"
	@echo "  make ci-all              - Run every surface (what CI does on dev/main)"
	@echo "  make ci-help             - Detailed CI target list"

# Stack lifecycle --------------------------------------------------------
#
# These targets are thin wrappers around ./orkestra.sh. The script owns
# env detection (docker/.env), health gates, and the
# interactive TUI — duplicating any of that here would invite drift.

up:
	@./orkestra.sh

down:
	@./orkestra.sh stop --with-infra

status:
	@./orkestra.sh status

logs:
	@if [ -z "$(SVC)" ]; then \
	  echo "Usage: make logs SVC=<service>  (e.g. SVC=orkestra-backend-dev)"; \
	  exit 1; \
	fi
	@./orkestra.sh logs $(SVC) -f

# Retrieval benchmark (ADR-0023 D14). Needs the retrieval overlay
# (./orkestra.sh retrieval up) on a development or staging stack; it runs
# inside the backend container. Pass flags with RETRIEVAL_BENCH_ARGS, e.g.
# RETRIEVAL_BENCH_ARGS="-json /tmp/retrieval-bench.json".
retrieval-bench:
	@./orkestra.sh retrieval bench $(RETRIEVAL_BENCH_ARGS)

# Database access (requires infra running) -------------------------------

mongo-shell:
	@echo "Connecting to MongoDB..."
	docker exec -it orkestra-mongodb mongosh -u $${MONGO_ROOT_USER:-admin} -p $${MONGO_ROOT_PASSWORD:-orkestra_mongo_admin_2024} --authenticationDatabase admin

redis-cli:
	@echo "Connecting to Redis..."
	docker exec -it orkestra-redis redis-cli -a $${REDIS_PASSWORD:-orkestra_redis_secure_2024}

# Plain-bash tests for the env helpers and the validator's secret-hygiene
# rules (scripts/test-env-file.sh, scripts/test-env-validate.sh), the
# orkestra.sh helpers (scripts/test-orkestra-helpers.sh) and the dev
# frontends' dependency install (docker/tests/dev-frontend-deps.test.sh). Part
# of `make ci-backend`: the validator is what gates a staging/production deploy.
backend-script-tests:
	@bash -n scripts/env-file.sh scripts/env-validate.sh scripts/test-env-file.sh scripts/test-env-validate.sh \
	    scripts/ci-stamp.sh scripts/test-ci-stamp.sh \
	    orkestra.sh scripts/test-orkestra-helpers.sh docker/frontend-deps.sh docker/tests/dev-frontend-deps.test.sh
	@./scripts/test-env-file.sh
	@./scripts/test-env-validate.sh
	@./scripts/test-ci-stamp.sh
	@bash scripts/test-orkestra-helpers.sh
	@bash docker/tests/dev-frontend-deps.test.sh

# Backend (host toolchain escape hatches) --------------------------------
#
# The canonical dev loop runs the backend in Docker via AIR (see
# orkestra.sh / docker-compose.dev.yml). These targets exist only for
# one-shot host-side builds and tests — they don't start a server.

backend-build:
	@echo "Building backend binary..."
	@cd backend && go build -o bin/server cmd/server/main.go
	@echo "Backend built: backend/bin/server"

backend-test:
	@echo "Running backend tests..."
	@cd backend && go test ./...

backend-deps:
	@echo "Installing backend dependencies..."
	@cd backend && go mod download && go mod tidy
	@echo "Backend dependencies installed."

backend-clean:
	@echo "Cleaning backend build artifacts..."
	@rm -rf backend/bin/
	@echo "Backend artifacts cleaned."

# Frontend admin (host npm escape hatches) -------------------------------

frontend-admin-build:
	@cd frontend-admin && npm run build

frontend-admin-preview:
	@cd frontend-admin && npm run preview

frontend-admin-test:
	@cd frontend-admin && npm test

frontend-admin-type-check:
	@cd frontend-admin && npm run typecheck

frontend-admin-deps:
	@cd frontend-admin && npm install

frontend-admin-clean:
	@rm -rf frontend-admin/dist/ frontend-admin/node_modules/.vite/ frontend-admin/.docker/node_modules/.vite/

# Frontend client (host npm escape hatches) ------------------------------

frontend-client-build:
	@cd frontend-client && npm run build

frontend-client-typecheck:
	@cd frontend-client && npm run typecheck

frontend-client-clean:
	@rm -rf frontend-client/dist/ frontend-client/node_modules/.vite/ frontend-client/.docker/node_modules/.vite/

# ============================================================================
# CI parity — single source of truth for "what is a passing build."
# Both contributors (`make ci`) and GitHub Actions (.github/workflows/*.yml)
# invoke these targets, so local and CI cannot drift. See CONTRIBUTING.md.
# ============================================================================

.PHONY: install install-hooks fmt ci-help
.PHONY: ci ci-all ci-surfaces ci-mcp ci-agents ci-backend ci-frontend-admin ci-frontend-client ci-mobile
.PHONY: mcp-check mcp-test agents-check agents-test
.PHONY: backend-lint backend-test-ci backend-tenantscope backend-errquality backend-policycoverage backend-piiscan backend-logscope backend-vulncheck backend-build-ci backend-openapi-check backend-coverage-gate backend-mongo-config backend-credential-fallbacks backend-script-tests backend-gotenberg-hardening backend-retrieval-hardening backend-frontend-nginx
.PHONY: admin-lockcheck admin-typecheck admin-lint admin-test admin-audit admin-build
.PHONY: client-lockcheck client-typecheck client-lint client-test client-build
.PHONY: mobile-lockcheck
.PHONY: mobile-analyze mobile-test

# Detect changed surfaces vs $(BASE_REF). Override with `BASE_REF=origin/main make ci`.
BASE_REF ?= origin/dev
SINCE := $(shell git merge-base HEAD $(BASE_REF) 2>/dev/null || echo HEAD~1)
CI_CHANGED := $(shell { git diff --name-only $(SINCE)...HEAD 2>/dev/null; git diff --name-only 2>/dev/null; git diff --name-only --cached 2>/dev/null; } | sort -u)
BACKEND_CHANGED := $(if $(filter backend/% scripts/init.sh scripts/env-file.sh scripts/env-validate.sh scripts/test-env-file.sh scripts/test-env-validate.sh docker/docker-compose.% docker/.env.example docker/cloudflared/% docker/tests/% docker/frontend-admin/% frontend-admin/Dockerfile frontend-client/Dockerfile scripts/ci-stamp.sh scripts/test-ci-stamp.sh orkestra.sh scripts/test-orkestra-helpers.sh docker/frontend-deps.sh,$(CI_CHANGED)),1,)
ADMIN_CHANGED   := $(if $(filter frontend-admin/%,$(CI_CHANGED)),1,)
CLIENT_CHANGED  := $(if $(filter frontend-client/%,$(CI_CHANGED)),1,)
MOBILE_CHANGED  := $(if $(filter mobile/%,$(CI_CHANGED)),1,)
MCP_CHANGED     := $(if $(filter .mcp.json .codex/config.toml .github/workflows/mcp-config.yml scripts/check-mcp-sync.py scripts/test-mcp-sync.py,$(CI_CHANGED)),1,)
CI_SURFACES     := $(strip $(if $(BACKEND_CHANGED),backend) $(if $(ADMIN_CHANGED),frontend-admin) $(if $(CLIENT_CHANGED),frontend-client) $(if $(MOBILE_CHANGED),mobile) $(if $(MCP_CHANGED),mcp))

# ---- Setup ----

install:
	@echo "Provisioning all toolchains and dependencies..."
	@command -v mise >/dev/null 2>&1 && mise install || echo "mise not installed — see CONTRIBUTING.md"
	@command -v pre-commit >/dev/null 2>&1 && pre-commit install --install-hooks || echo "pre-commit not installed — see CONTRIBUTING.md"
	@cd backend && go mod download
	@cd frontend-admin && npm ci
	@cd frontend-client && npm ci
	@cd mobile && flutter pub get
	@echo "Install complete."

install-hooks:
	@pre-commit install --install-hooks

# Bootstrap docker/.env (random secrets) + JWT keys for a fresh checkout.
# Idempotent — preserves existing files unless --force is passed.
# Implementation lives in scripts/init.sh so orkestra.sh can call the
# same logic via `./orkestra.sh init`.
init:
	@bash scripts/init.sh

init-force:
	@bash scripts/init.sh --force

# CI-friendly init — answers "yes" to every prompt (no overwrite of existing
# files unless paired with --force, just suppresses the interactive prompt
# when stdin isn't a TTY). Equivalent to `bash scripts/init.sh --yes`.
init-yes:
	@bash scripts/init.sh --yes

# Minimum total backend statement coverage. CI used to enforce this in the
# workflow, after `make ci-backend` had already returned OK — so the gate did
# not exist locally at all. It lives here now; the workflow may still override
# the value via the environment.
COVERAGE_THRESHOLD ?= 15

# A lockfile that disagrees with its manifest is invisible locally: every check
# below runs against whatever node_modules already exists, while CI installs
# with `npm ci` first and fails outright. A lockfile can therefore sit unable
# to satisfy its own manifest for weeks — nothing local notices, and on a fork
# whose Actions runners are unavailable, nothing notices at all until the next
# production image build.
#
# `npm install --package-lock-only` resolves the tree on paper and rewrites the
# lockfile when it disagrees. No node_modules is touched, so this is safe in a
# working checkout, and the original file is restored either way. npm's own
# exit code is not a usable signal here — it reports failure even on a healthy
# tree — so the rewritten file is what we read.
define npm-lockcheck
	cd $(1) && cp package-lock.json /tmp/orkestra-lockcheck-$(1).bak && \
	{ npm install --package-lock-only --no-audit --no-fund >/dev/null 2>&1 || true; }; \
	if cmp -s /tmp/orkestra-lockcheck-$(1).bak package-lock.json; then \
	  rm -f /tmp/orkestra-lockcheck-$(1).bak; \
	  echo "$(1): package-lock.json is in sync with package.json"; \
	else \
	  cp /tmp/orkestra-lockcheck-$(1).bak package-lock.json; \
	  rm -f /tmp/orkestra-lockcheck-$(1).bak; \
	  echo "FAIL: $(1)/package-lock.json is out of sync with package.json."; \
	  echo "      'npm ci' — what CI and the production image build both run —"; \
	  echo "      would refuse this tree. Your lockfile was left untouched."; \
	  echo "      Fix: cd $(1) && npm install, then commit the lockfile."; \
	  exit 1; \
	fi
endef

# ---- Top-level CI dispatch ----

ci:
	@echo "Detecting changed surfaces vs $(BASE_REF)..."
	@if [ -z "$(BACKEND_CHANGED)$(ADMIN_CHANGED)$(CLIENT_CHANGED)$(MOBILE_CHANGED)$(MCP_CHANGED)" ]; then \
	  echo "  (no surface changes — nothing to check)"; \
	else \
	  [ -n "$(BACKEND_CHANGED)" ] && echo "  - backend"          || true; \
	  [ -n "$(ADMIN_CHANGED)"   ] && echo "  - frontend-admin"   || true; \
	  [ -n "$(CLIENT_CHANGED)"  ] && echo "  - frontend-client"  || true; \
	  [ -n "$(MOBILE_CHANGED)"  ] && echo "  - mobile"           || true; \
	  [ -n "$(MCP_CHANGED)"     ] && echo "  - MCP configuration" || true; \
	fi
	@if [ -n "$(BACKEND_CHANGED)" ]; then $(MAKE) ci-backend;         fi
	@if [ -n "$(ADMIN_CHANGED)"   ]; then $(MAKE) ci-frontend-admin;  fi
	@if [ -n "$(CLIENT_CHANGED)"  ]; then $(MAKE) ci-frontend-client; fi
	@if [ -n "$(MOBILE_CHANGED)"  ]; then $(MAKE) ci-mobile;          fi
	@if [ -n "$(MCP_CHANGED)"     ]; then $(MAKE) ci-mcp;             fi
	@# No path filter: agents-check is sub-second, and a filter would miss the
	@# untracked CLAUDE.md that /init writes in a new directory.
	@$(MAKE) --no-print-directory agents-check
	@# Reached only when everything above passed: lets the pre-push hook skip
	@# a second gate on the same tree (scripts/ci-stamp.sh).
	@./scripts/ci-stamp.sh write $(CI_SURFACES)

# The surfaces `make ci` would check now, one word each (read by
# scripts/ci-stamp.sh prepush to match a stamp).
ci-surfaces:
	@echo $(CI_SURFACES)

ci-all: ci-mcp ci-agents ci-backend ci-frontend-admin ci-frontend-client ci-mobile
	@echo "All surface checks passed."
	@./scripts/ci-stamp.sh write backend frontend-admin frontend-client mobile mcp

# ---- Shared MCP configuration ----

ci-mcp: mcp-test mcp-check
	@echo "MCP configuration CI: OK"

mcp-check:
	@python3 scripts/check-mcp-sync.py

mcp-test:
	@python3 scripts/test-mcp-sync.py

# ---- Agent instruction files ----

# AGENTS.md is the only instruction filename: a single CLAUDE.md (or
# CLAUDE.local.md) makes Claude Code drop every AGENTS.md. See
# docs/onboarding/claude-codex-interoperability.md.
ci-agents: agents-test agents-check
	@echo "Agent instructions CI: OK"

agents-check:
	@python3 scripts/check-agent-instructions.py

agents-test:
	@python3 scripts/test-agent-instructions.py

# ---- Backend ----

ci-backend: backend-script-tests backend-mongo-config backend-credential-fallbacks backend-gotenberg-hardening backend-cloudflare-tunnel backend-retrieval-hardening backend-frontend-nginx backend-lint backend-tenantscope backend-errquality backend-policycoverage backend-piiscan backend-logscope backend-vulncheck backend-test-ci backend-coverage-gate backend-build-ci backend-openapi-check
	@echo "Backend CI: OK"

# Static gate: the compose stacks and CI must all provide a transaction-capable
# MongoDB. This caught a real regression — a merge once kept the capabilities
# the replica entrypoint needs while dropping the entrypoint itself, leaving a
# standalone mongod that failed only at setup-finalization time.
backend-mongo-config:
	@docker/tests/mongodb-replica-set.test.sh

# Static gate: a credential never has a default. The bundled RustFS once fell
# back to a literal root password printed in this repository — on a browser-
# facing S3 API — and nothing said so. Also pins Redis to its volume (--dir).
backend-credential-fallbacks:
	@docker/tests/credential-fallbacks.test.sh

# Static gate: the Gotenberg sidecar (optional HTML→PDF renderer)
# keeps its hardening — no published port, pdf-net only, chromium deny-lists
# and IP flags on. See docker/tests/gotenberg-hardening.test.sh.
backend-gotenberg-hardening:
	@bash docker/tests/gotenberg-hardening.test.sh

# Cloudflare Tunnel <-> direct switch (`./orkestra.sh tunnel`) against a fake
# Cloudflare API on loopback and a fake docker, plus the compose contract of
# the cloudflared service (profile `tunnel`, read-only, pinned, no port). See
# docker/tests/cloudflare-tunnel.test.sh and docs/runbooks/cloudflare-tunnel.md.
.PHONY: backend-cloudflare-tunnel
backend-cloudflare-tunnel:
	@bash docker/tests/cloudflare-tunnel.test.sh

# Live gate: the console nginx config answers with the cache contract —
# index.html (every SPA route) no-cache, hashed /assets/ immutable,
# /config.js no-store — and keeps its security headers. Runs nginx:alpine on
# a fake build; see docker/tests/frontend-nginx-cache.test.sh.
backend-frontend-nginx:
	@bash docker/tests/frontend-nginx-cache.test.sh

# Static gate: the retrieval overlay (Qdrant + TEI, ADR-0023) keeps its
# hardening — no published port, retrieval-net only (egress only for the weight
# seeds), digest-pinned images, API keys on every sidecar, and the endpoints
# JSON matching the model each TEI serves. See
# docker/tests/retrieval-hardening.test.sh.
backend-retrieval-hardening:
	@bash docker/tests/retrieval-hardening.test.sh

# backend-openapi-check fails if the committed openapi/enterprise.json drifted
# from the routes in the current source — same gate as policycoverage but for
# the API surface that docs.orkestra.cc renders. Requires Mongo+Redis; CI gets
# them as services on the backend job.
.PHONY: backend-openapi-check
backend-openapi-check:
	@cd backend && $(MAKE) openapi-check

# The pinned golangci-lint is the one CI runs — `.mise.toml` is the single
# source of truth and the workflow does `mise install golangci-lint` before
# calling this target. A stale copy first on PATH silently changes the verdict
# rather than failing: 2.12.2 reported three `deferInLoop` hits on lines the
# pinned 2.13.2 accepts, because it did not honour their `//nolint:gocritic`
# directives. That reads as a real regression and sends you editing correct
# code. So the mismatch is refused up front, with the fix, instead of lying.
GOLANGCI_PINNED := $(shell sed -n 's/^golangci-lint *= *"\(.*\)"/\1/p' .mise.toml)
GOLANGCI_ACTUAL := $(shell golangci-lint version 2>/dev/null | sed -n 's/.*has version \([0-9.]*\).*/\1/p')

# --allow-serial-runners: two gates on one host lint at once, and without it the
# run that misses golangci-lint's lock exits 3 ("parallel golangci-lint is
# running"); with it, that run waits for the lock instead.
backend-lint:
	@if [ -n "$(GOLANGCI_PINNED)" ] && [ "$(GOLANGCI_ACTUAL)" != "$(GOLANGCI_PINNED)" ]; then \
	  echo "✗ golangci-lint on PATH is '$(GOLANGCI_ACTUAL)', but .mise.toml pins $(GOLANGCI_PINNED)."; \
	  echo "  Different versions disagree on real findings — fix the toolchain, don't chase the diff:"; \
	    echo "    mise install golangci-lint"; \
	  exit 1; \
	fi
	@cd backend && golangci-lint run --config=.golangci.yml --allow-serial-runners

# `-race` requires cgo. CI runners have CGO_ENABLED=1 by default, but the
# Go toolchain mise installs locally defaults to 0 — force it on so local
# and CI behave the same. Needs a working C compiler on PATH (gcc/clang).
backend-test-ci:
	@cd backend && CGO_ENABLED=1 go test -race -coverprofile=coverage.out ./...
	@cd backend && go tool cover -func=coverage.out | tail -1

backend-tenantscope:
	@cd backend && go test ./tools/tenantscope/...
	@cd backend && go run ./tools/tenantscope/cmd/tenantscope \
	  -baseline=tools/tenantscope/baseline.txt ./internal/...

# backend-errquality fails on any client-facing error response that leaks
# raw error text, says nothing, or reports a server fault as a client
# error. Pre-existing violations are frozen in tools/errquality/baseline.txt;
# new ones fail the build. See docs/superpowers/specs/2026-08-21-backend-error-quality-design.md.
backend-errquality:
	@cd backend && go test ./tools/errquality/...
	@cd backend && go run ./tools/errquality/cmd/errquality \
	  -baseline=tools/errquality/baseline.txt ./internal/...

backend-policycoverage:
	@cd backend && go test ./tools/policycoverage/...
	@cd backend && go run ./tools/policycoverage/cmd/policycoverage \
	  -baseline=tools/policycoverage/baseline.txt \
	  -cedar=internal/core/authz/cedar/policies ./internal/...

# backend-piiscan flags modules that persist data-subject PII (a userUUID-style
# bson field) but register no iface.PIIProducer, so personal data can't silently
# escape the GDPR DSR export/erase sweep (ADR-0009). Baseline carries the
# retained-by-design exceptions (compliance audit/erasure/legal-hold rows).
backend-piiscan:
	@cd backend && go test ./tools/piiscan/...
	@cd backend && go run ./tools/piiscan/cmd/piiscan \
	  -baseline=tools/piiscan/baseline.txt ./internal/...

# backend-logscope flags slog calls the compliance PolicyHandler cannot mask
# reliably: slog.Any with an opaque value, secret-looking keys with a dynamic
# value (compliance spec §2.6). Baseline carries the pre-existing calls.
backend-logscope:
	@cd backend && go test ./tools/logscope/...
	@cd backend && go run ./tools/logscope/cmd/logscope \
	  -baseline=tools/logscope/baseline.txt ./internal/... ./pkg/... ./cmd/...

# Reads OSV IDs (one per line, '#'-comments) from backend/.vulncheck-allowlist.txt.
# Fails only if a reachable vulnerability is NOT on the allowlist.
#
# The scan's exit status is load-bearing. With -format=json govulncheck returns
# 0 whether or not it finds anything -- the findings live in the JSON, not the
# status -- so a non-zero status means the scan itself did not run. Discarding
# it made a dead scanner indistinguishable from a clean report: no findings to
# parse, "Reachable vulnerability IDs: <none>", target passes. That is exactly
# what happens when govulncheck is built against a different Go than the one on
# PATH: it fails to load packages and writes nothing but its config header.
#
# The JSON goes to a file of this run only (mktemp, removed on exit). A fixed
# /tmp/govuln.json let two gates admitted together on one host truncate each
# other's output mid-scan, and the progress check then refused it as invalid.
backend-vulncheck:
	@cd backend && { \
	  govuln_json=$$(mktemp "$${TMPDIR:-/tmp}/govuln.XXXXXX") || { echo "::error::cannot create a temporary file for the govulncheck output"; exit 1; }; \
	  trap '[ -n "$$govuln_json" ] && rm -f -- "$$govuln_json"' EXIT; \
	  set +e; \
	  govulncheck -format=json ./... > "$$govuln_json"; \
	  scan_status=$$?; \
	  set -e; \
	  if [ $$scan_status -ne 0 ]; then \
	    echo "::error::govulncheck exited $$scan_status -- the scan did not run, so its silence proves nothing."; \
	    echo "  On a Go version mismatch, rebuild it against the Go on PATH:"; \
	    echo "    go install golang.org/x/vuln/cmd/govulncheck@latest"; \
	    exit 1; \
	  fi; \
	  if ! jq -e -s 'any(.[]; has("progress"))' "$$govuln_json" > /dev/null; then \
	    echo "::error::govulncheck exited 0 but logged no scan progress -- refusing to read its output as a clean result."; \
	    exit 1; \
	  fi; \
	  govulncheck ./... || true; \
	  reachable_ids=$$(jq -r 'select(.finding != null and (.finding.trace | length) > 0) | .finding.osv' "$$govuln_json" | sort -u); \
	  echo "Reachable vulnerability IDs: $${reachable_ids:-<none>}"; \
	  allowlist=$$(grep -vE '^\s*(#|$$)' .vulncheck-allowlist.txt | tr '\n' ' '); \
	  unaccepted=""; \
	  for id in $$reachable_ids; do \
	    case " $$allowlist " in \
	      *" $$id "*) ;; \
	      *) unaccepted="$$unaccepted $$id" ;; \
	    esac; \
	  done; \
	  if [ -n "$$unaccepted" ]; then \
	    echo "::error::Unaccepted vulnerabilities reachable from our code:$$unaccepted"; \
	    exit 1; \
	  fi; \
	  echo "All reachable vulnerabilities are on the allowlist."; \
	}

# Depends on backend-test-ci rather than trusting prerequisite order, so the
# coverage profile it reads is always the one this run produced.
backend-coverage-gate: backend-test-ci
	@cd backend && PCT=$$(go tool cover -func=coverage.out | awk '/^total:/ {gsub("%",""); print $$NF}'); \
	echo "Coverage: $${PCT}%"; \
	awk -v p="$${PCT}" -v t="$(COVERAGE_THRESHOLD)" 'BEGIN { exit !(p+0 >= t+0) }' \
	  || { echo "FAIL: coverage $${PCT}% is below the $(COVERAGE_THRESHOLD)% threshold"; exit 1; }

backend-build-ci:
	@cd backend && $(MAKE) build

# ---- Frontend Admin ----

ci-frontend-admin: admin-lockcheck admin-typecheck admin-lint admin-test admin-audit admin-build
	@echo "Frontend-admin CI: OK"

admin-lockcheck:
	@$(call npm-lockcheck,frontend-admin)

# tsc peaks above Node's default heap on a CI runner (about 2 GB there, more
# on a large host): pin 4 GB for the targets that run it (typecheck, and build
# through `tsc && vite build`) so they behave the same on both.
ADMIN_TSC_NODE_OPTIONS = NODE_OPTIONS="--max-old-space-size=4096 $${NODE_OPTIONS:-}"

admin-typecheck:
	@cd frontend-admin && $(ADMIN_TSC_NODE_OPTIONS) npm run typecheck

admin-lint:
	@cd frontend-admin && npx eslint src/ --ext .js,.jsx,.ts,.tsx --max-warnings 0

admin-test:
	@cd frontend-admin && npm run test:coverage

admin-audit:
	# Audit runtime deps only: the admin SPA ships a static bundle, so dev
	# tooling (vitest et al.) never reaches users. A dev-only advisory (e.g. the
	# Vitest-UI-server RCE, only exposed under `vitest --ui` — we run `vitest run`)
	# must not gate a release. See docs/adr/0006 + project_ci_release_blockers.
	@cd frontend-admin && npm audit --omit=dev --audit-level=high

admin-build:
	@cd frontend-admin && $(ADMIN_TSC_NODE_OPTIONS) npm run build

# ---- Frontend Client ----

ci-frontend-client: client-lockcheck client-typecheck client-lint client-test client-build
	@echo "Frontend-client CI: OK"

client-lockcheck:
	@$(call npm-lockcheck,frontend-client)

client-typecheck:
	@cd frontend-client && npm run typecheck

client-lint:
	@cd frontend-client && npm run lint -- --max-warnings 0

client-test:
	@cd frontend-client && npm test

client-build:
	@cd frontend-client && npm run build

# ---- Mobile ----

ci-mobile: mobile-lockcheck mobile-analyze mobile-test
	@echo "Mobile CI: OK"

# Flutter ships the check natively: --enforce-lockfile fails pub get when
# pubspec.lock cannot satisfy pubspec.yaml, and never rewrites the lockfile.
mobile-lockcheck:
	@cd mobile && flutter pub get --enforce-lockfile

mobile-analyze:
	@cd mobile && flutter analyze

mobile-test:
	@cd mobile && flutter test

# ---- Formatters (write mode) ----

fmt:
	@echo "Running all formatters..."
	@cd backend && gofmt -w .
	@cd frontend-admin && npx prettier --write 'src/**/*.{ts,tsx,js,jsx,json,css,scss}' 2>/dev/null || true
	@cd frontend-client && npx prettier --write 'src/**/*.{ts,tsx,js,jsx,json,css,scss}' 2>/dev/null || true
	@cd mobile && dart format .
	@echo "Formatters done."

# ---- Help ----

ci-help:
	@echo "CI parity targets (see CONTRIBUTING.md for the full guide):"
	@echo ""
	@echo "  make install               - Provision toolchains + dependencies (mise, npm, go, flutter)"
	@echo "  make install-hooks         - (Re-)install pre-commit git hooks"
	@echo "  make fmt                   - Run all formatters in write mode"
	@echo ""
	@echo "  make ci                    - Run CI checks for changed surfaces only (pre-push)"
	@echo "  make ci-all                - Run every surface (what CI does on dev/main)"
	@echo ""
	@echo "  make ci-backend            - Backend CI (lint + tests + analyzers + vuln + coverage + build)"
	@echo "  make ci-frontend-admin     - Admin SPA CI (lockfile + typecheck + lint + tests + build + audit)"
	@echo "  make ci-frontend-client    - Client SPA CI (lockfile + typecheck + lint + test + build)"
	@echo "  make ci-mobile             - Flutter CI (lockfile + analyze + test)"
	@echo "  make ci-mcp                - Shared Claude Code/Codex MCP config check"
	@echo "  make mcp-check             - Verify project MCP definitions are in sync"
	@echo "  make agents-check          - Verify the repo has AGENTS.md only (no CLAUDE.md)"
	@echo ""
	@echo "  make admin-lockcheck       - Is frontend-admin/package-lock.json in sync? (no install)"
	@echo "  make client-lockcheck      - Same for frontend-client"
	@echo "  make mobile-lockcheck      - Same for mobile/pubspec.lock"
	@echo ""
	@echo "Scope detection uses BASE_REF (default: origin/dev)."
	@echo "  BASE_REF=origin/main make ci"
	@echo "  COVERAGE_THRESHOLD=25 make ci-backend   (default: $(COVERAGE_THRESHOLD))"
