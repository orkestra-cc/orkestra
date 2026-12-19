# Module: Scripts - Automation & Development Tools
*Path: `/scripts`*
*Parent: [../AGENTS.md](../AGENTS.md)*

<!-- Navigation -->
[← Root](../AGENTS.md) | [☰ Module Map](../AGENTS.md#module-map) | [🚀 Quick Start](../AGENTS.md#quick-start)
<!-- /Navigation -->

## Module Purpose

The scripts module contains **automation scripts, development tools, and utilities** for managing the Orkestra monorepo lifecycle and development workflows.

- **Primary Role**: Development environment automation and CI/CD pipeline support
- **System Integration**: Orchestrates build, test, and deployment processes across all modules
- **Architecture**: Bash scripts with Makefile orchestration for cross-platform compatibility

## Dependencies

### Imports
- **[`/docker/`](../docker/AGENTS.md)** - Infrastructure and container orchestration
- **All Modules**: Build and deployment targets for backend, frontend, and mobile

### Importers
- **Developers**: Local development environment setup and automation
- **CI/CD Pipelines**: Automated build, test, and deployment processes

## Overview

This module contains automation scripts, development tools, and utilities for managing the Orkestra monorepo. All scripts should be idempotent and include proper error handling.

## 🚫 CRITICAL: Development Workflow

**All stack management lives at project root in `orkestra.sh`.** No management scripts belong in this directory — only utilities called by the main script.

### ✅ Current Development Workflow

```bash
# Single entry point — interactive TUI
./orkestra.sh                         # Main menu: full stack or observability

# Same operations via CLI (scriptable)
ENV=development ./orkestra.sh deploy --scope backend --rebuild --yes
./orkestra.sh logs backend -f
./orkestra.sh observability up
./orkestra.sh retrieval up            # opt-in Qdrant + TEI (ADR-0023)
./orkestra.sh --help                  # Full command surface
```

ADR-0006 collapsed Orkestra to a core-only base, removing the runtime-profile (minimal/full) path. `orkestra.sh` handles every docker compose operation for the full-stack dev/staging/prod environments (`docker-compose.infra.yml` + `docker-compose.{dev,staging,prod}.yml`) plus the opt-in observability and retrieval overlays. See [docker/AGENTS.md](../docker/AGENTS.md) for compose-file details.

### Top-level operational scripts (project root)

Alongside `orkestra.sh` at the repo root:

- **backup.sh** — TUI/CLI tool that bundles every stateful surface (`mongodb`, `redis`, `rustfs`, `secrets`) into a single tarball under `./backups/`. Scopes `mongodump` to `$MONGO_DATABASE` (default `orkestra`) so the `orkestra_openapi_dump` sandbox DB from `make openapi-dump` is not captured. Run `./backup.sh --help` for flags.
- **scripts/backup-cron.sh** — non-interactive nightly wrapper around `backup.sh --yes all`, meant for a `cron.d` stanza (`/etc/cron.d/orkestra-<stack>-backup`). It does not trust `backup.sh`'s exit code: it re-opens the produced tarball, checks the manifest lists all four components and that the Mongo archive has real bytes, so a future regression cannot turn the schedule back into a silent no-op. `chmod 600`s the tarball, prunes past `BACKUP_RETENTION_DAYS` (default 30) but always keeps at least `BACKUP_MIN_KEEP` (default 3), and logs every run to `backups/backup-cron.log`. Nothing in this repo installs it — see [docs/site/operating/backup-and-restore.mdx](../docs/site/operating/backup-and-restore.mdx#scheduled-backups).
- **restore.sh** — reverses a bundle produced by `backup.sh`. Reads the archive's `manifest.json` to know which components are available; supports `--dry-run` to preflight the entire restore (uses `mongorestore --dryRun` and `aws s3 sync --dryrun` internally) without mutating any container. Documented in [docs/site/operating/backup-and-restore.mdx](../docs/site/operating/backup-and-restore.mdx).

### systemd units (`scripts/systemd/`)

Installed by copying into `/etc/systemd/system/`. The `WorkingDirectory`, `User=` and `Group=` inside are placeholders (`/opt/orkestra`, `deploy`) — edit them for your checkout path and deploy user before installing. `SupplementaryGroups=docker` is what lets a system service reach `docker.sock`: system units do not pick up the user's supplementary groups unless they are named explicitly.

- **orkestra.service** — brings the production stack up on boot (after `docker.service`) and stops it on shutdown: `docker compose -f docker-compose.infra.yml -f docker-compose.prod.yml --env-file .env up -d`. `stop`, not `down`, so containers and their logs survive a reboot; with `restart: unless-stopped` a stopped container stays stopped until this unit's `ExecStart` brings it back. `Environment=COMPOSE_PROJECT_NAME` must match what `orkestra.sh` derives (`${APP_NAME}-${ENV}`), or the unit manages a different set of volumes than your deploys. Deliberately no `EnvironmentFile=` — `--env-file` already feeds compose substitution, while `EnvironmentFile=` would copy every secret in `docker/.env` into the unit's environment, visible in `systemctl show`. Rolling out a new version is still `./orkestra.sh deploy`; this unit only guarantees the stack comes back after a reboot. Documented in [docs/site/operating/deployment/single-vm.mdx](../docs/site/operating/deployment/single-vm.mdx).

```bash
sudo cp scripts/systemd/orkestra.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now orkestra.service
systemctl status orkestra.service
```

### 🚫 Removed / Consolidated Scripts

The following scripts used to exist and have been folded into `./orkestra.sh`:

- **deploy.sh** (project root): deploy/stop/status for dev/staging/prod → `./orkestra.sh deploy|stop|status`
- **logs.sh** (project root): interactive log viewer → `./orkestra.sh logs`
- **docker-manage.sh** (scripts/): removed earlier, now `./orkestra.sh`
- **env-switch.sh** (scripts/): removed earlier, now edit `docker/.env` and rerun `./orkestra.sh`
- **start-infra.sh** (scripts/): removed earlier, handled automatically by `./orkestra.sh deploy`

### ✅ Utility Scripts (still in this directory)

These are called by `orkestra.sh` or used directly during development:

- **init.sh**: Bootstrap a fresh checkout — copy `docker/.env.example` → `docker/.env`, fill `REPLACE_WITH_RANDOM_HEX_*` placeholders with `openssl rand -hex N`, generate RS256 JWT keys, seed a non-colliding block of host ports (per-`ENV` base + free-port scan). Every stack is namespaced by `APP_NAME`+`ENV` — there is no shared `orkestra-network` bridge to create (removed; see [docker/AGENTS.md](../docker/AGENTS.md#multi-stack-model)). Idempotent (preserves existing files unless `--force`). `make init` invokes it directly (non-interactive, CI path); `./orkestra.sh init` on a TTY — and the fresh-clone missing-`.env` path via `fullstack_init_env()` — now launch the guided `env_wizard` instead, which calls init.sh under the hood for scaffolding, while flags/`--quick`/non-TTY runs still delegate straight to init.sh. POSIX-bash safe (`[ ]` / `case`, no `[[ ]]` or `<<<`).
- **ci-stamp.sh**: remembers green `make ci` / `make ci-all` runs by git tree (`<git-common-dir>/ci-stamps/<tree>`, one surface per line, newest 200 kept) and is the pre-push hook entry (`prepush`): the push skips the gate when the pushed commit's tree is stamped for every surface `make ci-surfaces` lists, otherwise it runs `make ci` through the host's `ci-gate` queue when installed. Only a clean tree is stamped. `CI_GATE_FORCE=1 git push` forces the gate. Tests: `scripts/test-ci-stamp.sh`.
- **env-detect.sh**: Sourced by `orkestra.sh` to detect ENV from `docker/.env`
- **env-validate.sh**: Validates `docker/.env` — required keys, ENV-appropriate security settings, and the **same-site host pairings** (`CLIENT_API_HOST` / `CLIENT_API_URL` / `CLIENT_FRONTEND_URL`, and `VITE_API_URL` / `FRONTEND_URL`), compared as **sites** with scheme and port stripped — the whole host under `*.localhost`, the last two labels elsewhere — and only for the keys that are set. Takes no arguments (`--help` aside): `./scripts/env-validate.sh`. Called by `orkestra.sh` twice, on purpose with different severities — the `init` wizard warns and continues, `deploy` aborts before any compose command (`--yes` does not bypass it). Covered by `scripts/test-orkestra-helpers.sh` and `scripts/test-env-validate.sh`.
  - **Retrieval (ADR-0023, opt-in overlay).** `QDRANT_API_KEY` and `RETRIEVAL_INFERENCE_API_KEY` are in `SECRET_VARS` but, like `RUSTFS_ROOT_PASSWORD`, checked **only when set** (the validator cannot see which compose files a deploy merges; emptying both is the opt-out; hint `openssl rand -hex 32`). Then: exactly one of the two keys set → warning in every environment; `QDRANT_URL` set with an empty `QDRANT_API_KEY` → error in staging/production (warning in development); a non-empty `QDRANT_COLLECTION_PREFIX` outside `^[a-z][a-z0-9-]{0,31}$` → warning (the backend falls back to `orkestra`). `RETRIEVAL_INFERENCE_ENDPOINTS` is read with `env_raw_value` (first **active** line only, one surrounding quote pair stripped, inner JSON quotes kept) and checked with `jq` by `inference_endpoints_error`, which mirrors `llm/installation.parseElement` in the same order (a JSON array — `[]` passes, as Go reads it as no endpoints; per entry: only known keys, name, url (`http(s)`, host, no userinfo/query/fragment), kind, boundary, model, revision, pooling required on embed only, `normalize` embed-only, `truncate` not on chat, prefixes embed-only and ≤ 256 bytes, `apiKeyEnv` shape; then unique names) and reports `entry <i>: …` / `duplicate name <n>`. Also refused: a `hosted` endpoint on `http://`, an `apiKeyEnv` variable that is empty in `.env` (the message says to pass it to the backend in the app compose file too), and an empty shared key with an endpoint that names no `apiKeyEnv`. These are errors in staging/production and warnings in development, because the backend only WARNs and drops what this refuses. Duplicate **profile** IDs need the Go canonical-JSON hash and are left to the backend's WARN. Without `jq` a set list cannot be validated: error in staging/production, warning in development (ruling M8 of the PR 8 final review, overriding the plan's warning-only wording); `scripts/test-env-validate.sh` hides `jq` from `PATH` to pin it.
- **generate-jwt-keys.sh**: Generates the RS256 JWT key pair (called by `init.sh`)
- **install-air.sh**: Installs AIR hot-reload tool
- **devtoken.sh**: Generates dev JWT tokens for testing (`ORKESTRA_API_URL=... ./scripts/devtoken.sh administrator`). Pass `--audience client` (or `-a client`) to mint an `aud=client` token that satisfies the `api.*` surface; default is `operator` (ADR-0003 PR-D D-10). **Local development only** — the backing `POST /dev/token` endpoint is unauthenticated and mints a `super_admin` token to any caller, so it is gated on `IsProductionLike()` and does not exist in production *or* staging. Token lifetime follows the deployment's access-token TTL and is not settable per request (there is no `--expiry` flag).
- **refresh-coverage-badge.sh**: Refreshes a coverage badge SVG under `.github/badges/` from a project's coverage artifact. Called by the `coverage-badge` job in `.github/workflows/{backend,frontend-admin,mobile}.yml` on push to dev (main receives the badges with the dev → main promotion). Usage: `scripts/refresh-coverage-badge.sh <backend|frontend-admin|mobile>`. Project-aware: parses `go tool cover` (backend), `coverage-summary.json` via `jq` (admin), or `lcov.info` via awk (mobile).
- **commit-coverage-badge.sh**: Commits + pushes the refreshed badge SVG (the step after `refresh-coverage-badge.sh` in the `coverage-badge` job). Resilient to the badge-push race between the backend and frontend-admin workflows: each push attempt resets to the latest remote tip, re-applies the badge, commits and pushes, so a concurrent sibling push costs a retry instead of a non-fast-forward failure. Usage: `scripts/commit-coverage-badge.sh <backend|frontend-admin|mobile>` (reads `GITHUB_REF_NAME`; CI-only).
- **health-check.sh**: Post-deploy verification, called by `orkestra.sh deploy` (gating) and `orkestra.sh status` (informational). Usage: `scripts/health-check.sh <env> [scope]` where scope is `all` (default) | `backend` | `frontend-admin` | `frontend-admin+backend` | `infra`. Exit `0` = every in-scope service healthy, `1` = at least one in-scope failure, `2` = bad usage. Checks container state plus an HTTP `/health` probe on `127.0.0.1:<port>` for `backend`/`frontend-admin`/`client-frontend`, and Docker health only for `mongodb`/`redis`/`rustfs`/`gotenberg` (no published port to probe over HTTP). **Services outside the deploy scope are still probed but only warn**, so a `--scope backend` deploy is not failed by an unrelated pre-existing frontend problem. `client-frontend` is skipped when the stack does not define it. Resolves container names as `${APP_NAME}-<svc>-${ENV}` from `docker/.env` — never guessed, because one machine runs several stacks from different checkouts. Until 2026-08-07 this file did not exist and the seam in `orkestra.sh` silently skipped on staging and hard-failed every production deploy.

## Script Categories

- **Development**: Local development environment setup and management
- **Build**: Build and compilation scripts
- **Testing**: Test execution and coverage reporting
- **Deployment**: Deployment automation
- **Database**: Migration and seeding scripts
- **Monitoring**: Health checks and performance monitoring
- **Utilities**: General purpose helper scripts

## Development Scripts

### setup.sh - Initial Project Setup
```bash
#!/bin/bash
set -e

echo "Setting up orkestra development environment..."

# Check prerequisites
command -v docker >/dev/null 2>&1 || { echo "Docker is required but not installed. Aborting." >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "Go is required but not installed. Aborting." >&2; exit 1; }
command -v node >/dev/null 2>&1 || { echo "Node.js is required but not installed. Aborting." >&2; exit 1; }

# Create necessary directories
mkdir -p logs
mkdir -p data/{mongo,redis,timescale}

# Copy environment template
if [ ! -f .env ]; then
    cp .env.template .env
    echo "Created .env file. Please update with your configuration."
fi

# Install backend dependencies
echo "Installing backend dependencies..."
for service in backend/*/; do
    if [ -f "$service/go.mod" ]; then
        echo "Installing dependencies for $service"
        (cd "$service" && go mod download)
    fi
done

# Install frontend dependencies
echo "Installing frontend dependencies..."
(cd frontend-admin && npm install)

# Install mobile dependencies
echo "Installing mobile dependencies..."
(cd mobile && flutter pub get)

echo "Setup complete! Run './scripts/dev.sh' to start development environment."
```

### dev.sh - Start Development Environment
```bash
#!/bin/bash
set -e

# Load environment variables
source .env

# Function to cleanup on exit
cleanup() {
    echo "Stopping services..."
    docker-compose down
}
trap cleanup EXIT

# Start infrastructure services
echo "Starting infrastructure services..."
docker-compose up -d mongo redis timescale

# Wait for services to be ready
echo "Waiting for services..."
./scripts/wait-for-services.sh

# Run database migrations
echo "Running database migrations..."
./scripts/migrate.sh

# Start backend services
echo "Starting backend services..."
for service in backend/*/; do
    service_name=$(basename "$service")
    echo "Starting $service_name..."
    (cd "$service" && go run cmd/server/main.go) &
done

# Start frontend
echo "Starting frontend..."
(cd frontend-admin && npm run dev) &

echo "Development environment is ready!"
echo "Frontend: http://localhost:3000"
echo "API: http://localhost:8001"

# Wait for user interrupt
wait
```

### test.sh - Run All Tests
```bash
#!/bin/bash
set -e

FAILED_TESTS=0

# Backend tests
echo "Running backend tests..."
for service in backend/*/; do
    if [ -f "$service/go.mod" ]; then
        echo "Testing $(basename $service)..."
        (cd "$service" && go test -v -cover ./...) || FAILED_TESTS=$((FAILED_TESTS + 1))
    fi
done

# Frontend tests
echo "Running frontend tests..."
(cd frontend-admin && npm test) || FAILED_TESTS=$((FAILED_TESTS + 1))

# Mobile tests
echo "Running mobile tests..."
(cd mobile && flutter test) || FAILED_TESTS=$((FAILED_TESTS + 1))

if [ $FAILED_TESTS -gt 0 ]; then
    echo "❌ $FAILED_TESTS test suite(s) failed"
    exit 1
else
    echo "✅ All tests passed"
fi
```

## Build Scripts

### build.sh - Build All Services
```bash
#!/bin/bash
set -e

VERSION=${1:-latest}

echo "Building orkestra services (version: $VERSION)..."

# Build backend services
for service in backend/*/; do
    service_name=$(basename "$service")
    echo "Building $service_name..."
    docker build -t orkestra/$service_name:$VERSION -f $service/Dockerfile $service
done

# Build frontend
echo "Building frontend..."
docker build -t orkestra/frontend-admin:$VERSION -f frontend-admin/Dockerfile frontend-admin

echo "Build complete!"
```

### build-mobile.sh - Build Mobile Apps
```bash
#!/bin/bash
set -e

# Build Android APK
echo "Building Android APK..."
(cd mobile && flutter build apk --release)

# Build iOS IPA
if [[ "$OSTYPE" == "darwin"* ]]; then
    echo "Building iOS IPA..."
    (cd mobile && flutter build ipa --release)
fi

echo "Mobile builds complete!"
echo "Android APK: mobile/build/app/outputs/flutter-apk/app-release.apk"
if [[ "$OSTYPE" == "darwin"* ]]; then
    echo "iOS IPA: mobile/build/ios/ipa/*.ipa"
fi
```

## Database Scripts

### migrate.sh - Run Database Migrations
```bash
#!/bin/bash
set -e

MONGO_URI=${MONGO_URI:-"mongodb://localhost:27017/orkestra"}

echo "Running database migrations..."

# MongoDB migrations
for migration in migrations/mongo/*.js; do
    if [ -f "$migration" ]; then
        echo "Applying migration: $(basename $migration)"
        docker exec orkestra-mongo mongosh $MONGO_URI < $migration
    fi
done

# TimescaleDB migrations
for migration in migrations/timescale/*.sql; do
    if [ -f "$migration" ]; then
        echo "Applying migration: $(basename $migration)"
        docker exec orkestra-timescale psql -U postgres -d orkestra_metrics -f $migration
    fi
done

echo "Migrations complete!"
```

### seed.sh - Seed Database with Test Data
```bash
#!/bin/bash
set -e

MONGO_URI=${MONGO_URI:-"mongodb://localhost:27017/orkestra"}

echo "Seeding database with test data..."

# Seed users
docker exec orkestra-mongo mongosh $MONGO_URI --eval '
db.users.insertMany([
    {
        email: "admin@orkestra.com",
        name: "Admin User",
        roles: ["admin"],
        created_at: new Date()
    },
    {
        email: "operator@orkestra.com",
        name: "Test Operator",
        roles: ["operator"],
        created_at: new Date()
    }
]);
'

# Seed vehicles
docker exec orkestra-mongo mongosh $MONGO_URI --eval '
db.vehicles.insertMany([
    {
        registration_number: "ABC123",
        make: "Ford",
        model: "Transit",
        year: 2023,
        status: "active",
        created_at: new Date()
    },
    {
        registration_number: "XYZ789",
        make: "Mercedes",
        model: "Sprinter",
        year: 2022,
        status: "active",
        created_at: new Date()
    }
]);
'

echo "Database seeded successfully!"
```

## Deployment Scripts

### deploy.sh - Deploy to Environment
```bash
#!/bin/bash
set -e

ENVIRONMENT=${1:-staging}
VERSION=${2:-latest}

if [ "$ENVIRONMENT" != "staging" ] && [ "$ENVIRONMENT" != "production" ]; then
    echo "Invalid environment. Use 'staging' or 'production'"
    exit 1
fi

echo "Deploying version $VERSION to $ENVIRONMENT..."

# Load environment-specific config
source ./config/$ENVIRONMENT.env

# Export version for docker-compose
export VERSION=$VERSION

# Push Docker images
echo "Pushing Docker images..."
for service in auth user operator tracking task; do
    docker push orkestra/$service:$VERSION
done
docker push orkestra/frontend-admin:$VERSION

# Deploy using docker-compose
echo "Deploying with Docker Compose to $ENVIRONMENT..."

# Select compose files based on environment
if [ "$ENVIRONMENT" == "production" ]; then
    COMPOSE_FILES="-f docker-compose.yml -f docker-compose.prod.yml"
    ENV_FILE="--env-file .env.prod"
else
    COMPOSE_FILES="-f docker-compose.yml -f docker-compose.dev.yml"
    ENV_FILE="--env-file .env.dev"
fi

# Pull latest images
docker-compose $COMPOSE_FILES $ENV_FILE pull

# Stop old containers and start new ones
docker-compose $COMPOSE_FILES $ENV_FILE down
docker-compose $COMPOSE_FILES $ENV_FILE up -d

# For production, scale services for high availability
if [ "$ENVIRONMENT" == "production" ]; then
    echo "Scaling services for production..."
    docker-compose $COMPOSE_FILES $ENV_FILE up -d --scale auth-service=3 --scale user-service=2 --scale tracking-service=2
fi

# Health check
echo "Waiting for services to become healthy..."
sleep 10

# Check container status
docker-compose $COMPOSE_FILES $ENV_FILE ps

echo "Deployment complete!"
```

### rollback.sh - Rollback Deployment
```bash
#!/bin/bash
set -e

ENVIRONMENT=${1:-staging}
SERVICE=${2:-all}
PREVIOUS_VERSION=${3:-previous}

echo "Rolling back $SERVICE in $ENVIRONMENT to version $PREVIOUS_VERSION..."

# Load environment-specific config
source ./config/$ENVIRONMENT.env

# Export version for docker-compose
export VERSION=$PREVIOUS_VERSION

# Select compose files based on environment
if [ "$ENVIRONMENT" == "production" ]; then
    COMPOSE_FILES="-f docker-compose.yml -f docker-compose.prod.yml"
    ENV_FILE="--env-file .env.prod"
else
    COMPOSE_FILES="-f docker-compose.yml -f docker-compose.dev.yml"
    ENV_FILE="--env-file .env.dev"
fi

if [ "$SERVICE" == "all" ]; then
    echo "Rolling back all services..."

    # Stop current containers
    docker-compose $COMPOSE_FILES $ENV_FILE down

    # Start with previous version
    docker-compose $COMPOSE_FILES $ENV_FILE up -d

    # Scale for production if needed
    if [ "$ENVIRONMENT" == "production" ]; then
        docker-compose $COMPOSE_FILES $ENV_FILE up -d --scale auth-service=3 --scale user-service=2 --scale tracking-service=2
    fi
else
    echo "Rolling back $SERVICE service..."

    # Stop and remove specific service
    docker-compose $COMPOSE_FILES $ENV_FILE stop $SERVICE
    docker-compose $COMPOSE_FILES $ENV_FILE rm -f $SERVICE

    # Start service with previous version
    docker-compose $COMPOSE_FILES $ENV_FILE up -d $SERVICE

    # Scale if production
    if [ "$ENVIRONMENT" == "production" ]; then
        case $SERVICE in
            auth-service)
                docker-compose $COMPOSE_FILES $ENV_FILE up -d --scale auth-service=3
                ;;
            user-service|tracking-service)
                docker-compose $COMPOSE_FILES $ENV_FILE up -d --scale $SERVICE=2
                ;;
        esac
    fi
fi

# Check container status
docker-compose $COMPOSE_FILES $ENV_FILE ps

echo "Rollback complete!"
```

## Monitoring Scripts

### health-check.sh - Check Service Health
```bash
#!/bin/bash

SERVICES=(
    "http://localhost:8001/health:Auth Service"
    "http://localhost:8002/health:User Service"
    "http://localhost:8003/health:Operator Service"
    "http://localhost:8004/health:Tracking Service"
    "http://localhost:8005/health:Task Service"
    "http://localhost:8006/health:Reporting Service"
)

echo "Checking service health..."

for service in "${SERVICES[@]}"; do
    IFS=':' read -r url name <<< "$service"

    if curl -f -s "$url" > /dev/null; then
        echo "✅ $name is healthy"
    else
        echo "❌ $name is unhealthy"
    fi
done
```

### performance-test.sh - Run Performance Tests with SigNoz
```bash
#!/bin/bash
set -e

echo "Running performance tests with SigNoz monitoring..."

# Install k6 if not present (with xk6-client-tracing for SigNoz)
if ! command -v k6 &> /dev/null; then
    echo "Installing k6 with OpenTelemetry support..."
    go install go.k6.io/xk6/cmd/xk6@latest
    xk6 build --with github.com/grafana/xk6-client-tracing
fi

# Export SigNoz endpoint
export K6_TRACING_ENABLED=true
export K6_OTEL_GRPC_EXPORTER_ENDPOINT=localhost:4317
export K6_OTEL_GRPC_EXPORTER_INSECURE=true

# Run load tests with tracing
for test in tests/load/*.js; do
    if [ -f "$test" ]; then
        echo "Running $(basename $test) with SigNoz tracing..."
        ./k6 run --vus 10 --duration 30s \
            --tag testid=$(date +%s) \
            --tag test_name=$(basename $test .js) \
            $test
    fi
done

echo "Performance tests complete! View results in SigNoz: http://localhost:3301"
```

### signoz-check.sh - Check SigNoz Health
```bash
#!/bin/bash

echo "Checking SigNoz services health..."

# Check SigNoz services
SIGNOZ_SERVICES=(
    "http://localhost:3301:SigNoz Frontend"
    "http://localhost:8080/api/v1/health:Query Service"
    "http://localhost:4318:OTEL Collector HTTP"
    "http://localhost:8888/metrics:OTEL Collector Metrics"
    "http://localhost:8123/ping:ClickHouse"
)

for service in "${SIGNOZ_SERVICES[@]}"; do
    IFS=':' read -r url port name <<< "$service"
    full_url="${url}:${port}"

    if curl -f -s "$full_url" > /dev/null 2>&1; then
        echo "✅ $name is healthy"
    else
        echo "❌ $name is unhealthy"
    fi
done

# Check if services are sending telemetry
echo ""
echo "Checking telemetry flow..."

# Query recent traces
TRACES=$(curl -s "http://localhost:8080/api/v1/traces" | jq '.data | length')
if [ "$TRACES" -gt 0 ]; then
    echo "✅ Traces are being collected ($TRACES recent traces)"
else
    echo "⚠️  No traces found"
fi

# Query recent metrics
METRICS=$(curl -s "http://localhost:8080/api/v1/query_range?query=up" | jq '.data.result | length')
if [ "$METRICS" -gt 0 ]; then
    echo "✅ Metrics are being collected ($METRICS series)"
else
    echo "⚠️  No metrics found"
fi
```

## Utility Scripts

### clean.sh - Clean Build Artifacts
```bash
#!/bin/bash
set -e

echo "Cleaning build artifacts..."

# Clean Go builds
find . -type f -name "*.exe" -delete
find . -type f -name "main" -delete
find . -type d -name "vendor" -exec rm -rf {} + 2>/dev/null || true

# Clean Node modules
find . -type d -name "node_modules" -exec rm -rf {} + 2>/dev/null || true
find . -type d -name "dist" -exec rm -rf {} + 2>/dev/null || true
find . -type d -name "build" -exec rm -rf {} + 2>/dev/null || true

# Clean Flutter
(cd mobile && flutter clean)

# Clean Docker
docker system prune -f

echo "Cleanup complete!"
```

### generate-docs.sh - Generate Documentation
```bash
#!/bin/bash
set -e

echo "Generating documentation..."

# Generate Go docs
for service in backend/*/; do
    if [ -f "$service/go.mod" ]; then
        echo "Generating docs for $(basename $service)..."
        (cd "$service" && go doc -all > ../../docs/api/$(basename $service).md)
    fi
done

# Generate API documentation
echo "Generating OpenAPI documentation..."
for service in backend/*/; do
    service_name=$(basename "$service")
    port=$((8000 + $(echo $service_name | wc -c)))
    curl -s http://localhost:$port/openapi.json > docs/api/$service_name-openapi.json
done

# Generate frontend docs
(cd frontend-admin && npm run build:docs)

echo "Documentation generated in docs/"
```

### backup.sh - Backup Databases
```bash
#!/bin/bash
set -e

TIMESTAMP=$(date +%Y%m%d_%H%M%S)
BACKUP_DIR="backups/$TIMESTAMP"

echo "Creating backup at $BACKUP_DIR..."
mkdir -p $BACKUP_DIR

# Backup MongoDB
docker exec orkestra-mongo mongodump \
    --archive=$BACKUP_DIR/mongo.archive \
    --gzip

# Backup Redis
docker exec orkestra-redis redis-cli --rdb $BACKUP_DIR/redis.rdb

# Backup TimescaleDB
docker exec orkestra-timescale pg_dump \
    -U postgres -d orkestra_metrics \
    | gzip > $BACKUP_DIR/timescale.sql.gz

# Upload to S3 (if configured)
if [ ! -z "$S3_BACKUP_BUCKET" ]; then
    echo "Uploading to S3..."
    aws s3 cp $BACKUP_DIR s3://$S3_BACKUP_BUCKET/backups/$TIMESTAMP/ --recursive
fi

echo "Backup complete!"
```

### wait-for-services.sh - Wait for Services to be Ready
```bash
#!/bin/bash

echo "Waiting for services to be ready..."

# Wait for MongoDB
until docker exec orkestra-mongo mongosh --eval "db.adminCommand('ping')" &>/dev/null; do
    echo "Waiting for MongoDB..."
    sleep 2
done
echo "MongoDB is ready!"

# Wait for Redis
until docker exec orkestra-redis redis-cli ping &>/dev/null; do
    echo "Waiting for Redis..."
    sleep 2
done
echo "Redis is ready!"

# Wait for TimescaleDB
until docker exec orkestra-timescale pg_isready -U postgres &>/dev/null; do
    echo "Waiting for TimescaleDB..."
    sleep 2
done
echo "TimescaleDB is ready!"

echo "All services are ready!"
```

## Makefile

```makefile
.PHONY: help setup dev test build deploy clean

help:
	@echo "Available commands:"
	@echo "  make setup    - Set up development environment"
	@echo "  make dev      - Start development environment"
	@echo "  make test     - Run all tests"
	@echo "  make build    - Build all services"
	@echo "  make deploy   - Deploy to staging"
	@echo "  make clean    - Clean build artifacts"

setup:
	./scripts/setup.sh

dev:
	./scripts/dev.sh

test:
	./scripts/test.sh

build:
	./scripts/build.sh

deploy:
	./scripts/deploy.sh staging

clean:
	./scripts/clean.sh

# Advanced targets
test-unit:
	@echo "Running unit tests..."
	@./scripts/test.sh unit

test-integration:
	@echo "Running integration tests..."
	@./scripts/test.sh integration

test-e2e:
	@echo "Running end-to-end tests..."
	@./scripts/test.sh e2e

build-backend:
	@echo "Building backend services..."
	@./scripts/build.sh backend

build-frontend:
	@echo "Building frontend..."
	@./scripts/build.sh frontend

deploy-staging:
	./scripts/deploy.sh staging

deploy-production:
	./scripts/deploy.sh production

rollback:
	./scripts/rollback.sh

backup:
	./scripts/backup.sh

restore:
	./scripts/restore.sh

monitor:
	./scripts/health-check.sh

logs:
	docker-compose logs -f

db-migrate:
	./scripts/migrate.sh

db-seed:
	./scripts/seed.sh

docs:
	./scripts/generate-docs.sh
```

## CI/CD Scripts

### ci-test.sh - CI Test Runner
```bash
#!/bin/bash
set -e

# This script is used by CI/CD pipelines

echo "Starting CI test suite..."

# Set up test environment
export CI=true
export NODE_ENV=test
export GO_ENV=test

# Start test databases
docker-compose -f docker-compose.test.yml up -d

# Wait for services
./scripts/wait-for-services.sh

# Run migrations
./scripts/migrate.sh

# Run tests with coverage
echo "Running backend tests..."
for service in backend/*/; do
    if [ -f "$service/go.mod" ]; then
        (cd "$service" && go test -v -race -coverprofile=coverage.out ./...)
        (cd "$service" && go tool cover -html=coverage.out -o coverage.html)
    fi
done

echo "Running frontend tests..."
(cd frontend-admin && npm run test:ci)

echo "Running mobile tests..."
(cd mobile && flutter test --coverage)

# Generate reports
echo "Generating test reports..."
mkdir -p reports
find . -name "coverage.out" -exec cp {} reports/ \;
find . -name "coverage.html" -exec cp {} reports/ \;

# Cleanup
docker-compose -f docker-compose.test.yml down

echo "CI tests complete!"
```

## Best Practices

1. **Idempotency**: All scripts should be safe to run multiple times
2. **Error Handling**: Use `set -e` and proper error checking
3. **Logging**: Provide clear output about what's happening
4. **Documentation**: Include help text and usage examples
5. **Environment Variables**: Use defaults but allow overrides
6. **Cleanup**: Always clean up resources on exit
7. **Validation**: Check prerequisites before running
8. **Atomic Operations**: Use transactions where possible
9. **Rollback Support**: Provide rollback mechanisms
10. **Testing**: Test scripts in isolated environments first

## Module-Specific Guidelines

- **Idempotency**: All scripts must be safe to run multiple times without side effects
- **Error Handling**: Use comprehensive error checking and graceful failure modes
- **Documentation**: Provide clear usage instructions and examples for all scripts
- **Cross-Platform**: Ensure scripts work across development environments
- **Security**: Never hardcode secrets; use environment variables and secure storage
- **Logging**: Implement detailed logging for debugging and monitoring
- **Modularity**: Create reusable functions and avoid code duplication

---

### Related Guides
- [Project Overview](../AGENTS.md) - System architecture and development workflow
- [Docker Infrastructure](../docker/AGENTS.md) - Container orchestration and environment setup
- [Backend Deployment](../backend/AGENTS.md) - Go application build and deployment
- [Frontend Build](../frontend-admin/AGENTS.md) - React application build process
- [Mobile Build](../mobile/AGENTS.md) - Flutter application build and release
