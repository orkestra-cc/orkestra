# Module: Docker Infrastructure

_Path: `/docker`_
_Parent: [../AGENTS.md](../AGENTS.md)_

<!-- Navigation -->

[← Root](../AGENTS.md) | [☰ Module Map](../AGENTS.md#module-map) | [🚀 Quick Start](../AGENTS.md#quick-start)

<!-- /Navigation -->

> ## ⚠️ ADR-0006 — core-only base
> This file predates the [core-only collapse](../docs/adr/0006-collapse-to-core-only-base.md) and still contains sections describing **removed** features. The current Docker topology is: **`docker-compose.infra.yml`** (MongoDB + Redis + RustFS + the optional Gotenberg PDF-renderer sidecar) + **one app file per environment** (`docker-compose.{dev,staging,prod}.yml`) + two opt-in overlays, **`docker-compose.observability.yml`** and **`docker-compose.retrieval.yml`** (Qdrant + TEI, ADR-0023). Removed: the `minimal`/`full`/`dev-public`/`ai-sidecar` compose files, `ORKESTRA_PROFILE`, `DEV_COMPOSE_VARIANT`, the `/var/run/docker.sock` mount + `CONTAINER_CONTROL_ENABLED`, and the Memgraph/Hindsight addon-infra services. Where a section below still describes those, treat it as **a fork's responsibility**, not the base. (Gotenberg itself was removed with that same generation of addon infra and has since returned as base-level `iface.PDFRenderer` plumbing — see "Gotenberg (PDF renderer sidecar)" under Infrastructure Services.)

## Multi-Stack Model

Every checkout × environment combination is **one Compose project**: `STACK=${APP_NAME}-${ENV}` (e.g. `orkestra-development`). Everything the stack owns is namespaced under that identity, so any number of stacks coexist on one host with zero overlap:

- **Containers**: `${APP_NAME}-<svc>-${ENV}` — e.g. `orkestra-backend-development` for the `backend` service of a stack running the `docker/.env.example` defaults (`APP_NAME=orkestra`, `ENV=development`).
- **Volumes**: `${STACK}_<vol>` — Compose auto-prefixes them (no pinned `name:` anymore).
- **Network**: `${STACK}_default` — Compose's own per-project default network. There is no shared `orkestra-network` bridge to create; nothing joins another stack's network.
- **Ports**: explicit values in `docker/.env`, seeded non-colliding by `scripts/init.sh` on first run (no arithmetic or shared defaults baked into compose).
- **Observability**: a per-stack overlay (`docker-compose.observability.yml`) layered **into** the same `${STACK}` project when opted in (`./orkestra.sh observability up`) — not a separate `orkestra-observability` project.
- **Retrieval**: the same model for `docker-compose.retrieval.yml` (`./orkestra.sh retrieval up`) — one Qdrant and one TEI per model **per stack** (ADR-0023 D3), never shared across stacks. See [Retrieval overlay](#retrieval-overlay-docker-composeretrievalyml).
- **Service names** (`backend`, `frontend-admin`, `client-frontend`, `mongodb`, `redis`, `rustfs`, plus the observability services) are uniform across dev/staging/prod — only the container/volume/network layer is stack-namespaced. `docker compose ... <cmd> <service>` always takes the bare service name; `docker exec`/`docker inspect`/`docker logs` on a raw container need the full `${APP_NAME}-<svc>-${ENV}` name.

### ⚠️ A running container does not belong to the checkout you are standing in

The names above are **worked examples using the shipped defaults, not a description of
your machine.** Because every checkout × environment is its own project, one host
commonly runs several stacks from *different clones* at once — an upstream checkout on
`staging` and a fork's checkout on `development`, for instance. Nothing in a container's
name tells you which directory owns it; `APP_NAME` is per-checkout and arbitrary.

Acting on the wrong stack is a real failure mode: a `git pull` in one clone has **zero**
effect on another clone's containers, so "I updated the code and redeployed" can restart
a stack built from a completely different repository.

Always resolve ownership from the container's own Compose labels before acting on it:

```bash
docker inspect <container> \
  --format '{{index .Config.Labels "com.docker.compose.project.working_dir"}} | {{index .Config.Labels "com.docker.compose.project"}}'
```

For *this* checkout's identity — which is only ever what its own env file says — read
`grep -E '^(APP_NAME|ENV)=' docker/.env`.

The rules above are the authoritative description; the model arrived in [#143](https://github.com/orkestra-cc/orkestra/pull/143) (`dde83ef3`), whose commit message and diff carry the migration detail.

## Module Purpose

The docker module provides **containerized infrastructure and deployment configurations** for the Orkestra system across development and production environments.

- **Primary Role**: Container orchestration and environment management
- **System Integration**: Provides database, caching, and application container services
- **Architecture**: Clean separation between infrastructure and application services

## Dependencies

### Imports

- **[`/backend/`](../backend/AGENTS.md)** - Go application containerization
- **[`/frontend-admin/`](../frontend-admin/AGENTS.md)** - React application containerization

### Importers

- **[`/scripts/`](../scripts/AGENTS.md)** - Automation scripts for container orchestration
- **Developers**: Local development environment setup
- **Production**: Deployment and scaling configurations

## AI Assistant Critical Rules

### 🚨 MANDATORY: Check ENV Variable FIRST

**BEFORE running ANY Docker command, you MUST check the current environment:**

```bash
# ALWAYS run this FIRST before any docker operations (run from the repo root)
grep -E "^(APP_NAME|ENV)=" docker/.env
```

**This determines which compose file to use:**
- `ENV=development` → Use `docker-compose.dev.yml`
- `ENV=staging` → Use `docker-compose.staging.yml`
- `ENV=production` → Use `docker-compose.prod.yml`

**⛔ NEVER assume the environment. ALWAYS check first.**

---

### 🚨 ALWAYS use `--env-file` when running Docker Compose commands:

```bash
# ✅ CORRECT - Always specify the env file
docker compose -f docker-compose.staging.yml --env-file .env up -d
docker compose -f docker-compose.staging.yml --env-file .env restart frontend-admin
docker compose -f docker-compose.staging.yml --env-file .env logs frontend-admin

# ❌ WRONG - Using wrong compose file without checking ENV first
docker compose -f docker-compose.dev.yml up -d
```

**Compose file selection based on ENV variable:**
- `ENV=development` → `docker-compose.dev.yml` with `--env-file .env`
- `ENV=staging` → `docker-compose.staging.yml` with `--env-file .env`
- `ENV=production` → `docker-compose.prod.yml` with `--env-file .env`

---

## Three-Stage Environment Workflow

ORKESTRA uses a three-stage DevOps workflow: **Development**, **Staging**, and **Production**.

### Environment Files

| File | Environment | Purpose |
|------|-------------|---------|
| `.env.development` | Development | Local dev with hot reload, relaxed security |
| `.env.staging` | Staging | Production-like behavior, staging credentials |
| `.env.production` | Production | Full security, production credentials |
| `.env.example` | Template | Copy to create new environment files |

### Quick Commands

```bash
# Interactive TUI — single entry point for every stack operation
./orkestra.sh                      # Main menu: full stack / observability

# CLI mode (scriptable, same operations)
ENV=development ./orkestra.sh deploy --scope backend --rebuild --yes
./orkestra.sh status
./orkestra.sh logs backend -f
./orkestra.sh observability up
./orkestra.sh --help               # Full command surface

# Validate docker/.env — required keys, security settings, same-site pairings.
# Takes no arguments (--help aside): the ENV= inside the file selects the rules.
./scripts/env-validate.sh
```

### Cloudflare Tunnel (staging/production)

`./orkestra.sh tunnel status | reload | switch tunnel|direct [--yes]` moves a stack's public hostnames between the direct path (Cloudflare → origin IP → reverse proxy → the ports on `HOST_BIND_ADDRESS`) and the stack's own `cloudflared` service, same URLs in both modes. Runbook, setup and troubleshooting: [docs/runbooks/cloudflare-tunnel.md](../docs/runbooks/cloudflare-tunnel.md).

- **Routes**: `docker/cloudflared/<ENV>.json` is cloudflared's config and the list of hostnames the switch moves. The base ships only `*.json.example`; a fork commits its own `<ENV>.json` (service names, catch-all `http_status:404` last, `_tunnel_id` of that environment's tunnel). The tunnel is created in the dashboard **without public hostnames**.
- **Service**: `cloudflared` in `docker-compose.prod.yml` and, with the same definition, `docker-compose.staging.yml` (the test compares them), compose profile `tunnel`, pinned image, `read_only`, `no-new-privileges`, `cap_drop: ALL`, no published port, container `${APP_NAME}-cloudflared-${ENV}`, mounts the `docker/cloudflared/` directory read-only. The switch addresses it only by that exact name and only with this stack's compose project label — never a glob, never another cloudflared on the host.
- **State**: `CLOUDFLARE_TUNNEL=true` in `docker/.env` (set by the switch) makes `deploy` add `--profile tunnel` and keep cloudflared up, `status` list it, and `stop --with-infra` remove it. The direct records it replaced are in `docker/cloudflared/state/<ENV>-direct-dns.json` (gitignored); a name served only by a wildcard (`*.<zone>`) gets its own tunnel CNAME, and going back deletes it — the wildcard itself is never written.
- **Inputs** (`docker/.env`): `CLOUDFLARE_TUNNEL_TOKEN`, `CLOUDFLARE_API_TOKEN` (Zone › DNS › Edit only), `CLOUDFLARE_ZONE_ID` (recommended), optional `CLOUDFLARE_DIRECT_ORIGIN`, `CLOUDFLARE_DIRECT_CHECK_IP`. Readiness is `cloudflared tunnel ready` in cloudflared's namespace, never the tunnels API.
- **Safety**: each name's DNS change is one all-or-nothing batch call; snapshot entries are never overwritten and `switch direct` reconciles every name to them; the DNS moves only towards a path proved to work (routes probed from cloudflared, origin checked with Cloudflare bypassed), a name failing its smoke test goes back by itself, and cloudflared is removed only once drained. Deploys with `CLOUDFLARE_TUNNEL=true` check the token's tunnel id and wait for readiness; every staging/production deploy pre-pulls the switch's images while routes exist.
- **Trusted proxies**: through the tunnel the backend sees one hop fewer than through Cloudflare + a reverse proxy; a stack that switches needs `TRUSTED_PROXY_CIDRS` covering the reverse proxy and the compose network, not a hop count.
- Tests: `docker/tests/cloudflare-tunnel.test.sh` (`make backend-cloudflare-tunnel`, fake Cloudflare API, fake docker, compose contract).

### What belongs in `.env` / compose vs `/admin/modules`

After the architecture-modernization refactor, **module-level configuration lives in MongoDB** (`module_configs`), is edited at `/admin/modules`, and secrets are AES-256-GCM-encrypted with `OAUTH_TOKEN_ENCRYPTION_KEY`. The `EnvVar` field on each module's `ConfigSchema()` is consulted **only on first-boot seeding** (`pkg/sdk/module/config_service.go::buildInitialConfig`); after that the document is authoritative and editing the env var has no effect.

Keep this split when touching `.env*` or `docker-compose.*.yml`:

| Bucket | Owner | Goes in compose / `.env` |
|--------|-------|--------------------------|
| Boot identity (`APP_NAME`, `ENV`, `PORT`, host/port mappings) | process | ✅ yes |
| Database connections (`MONGO_URI`, `REDIS_URL`, credentials) | process | ✅ yes |
| JWT keys, cookies, CORS, rate limits, observability | process | ✅ yes |
| `COOKIE_NAME_PREFIX` | process — prefix of every cookie name (default `orkestra_`): refresh (`cookie`), device (`did`), OAuth state (`oauth_state`) and, through `config.js` `cookiePrefix`, the console's language cookie (`admin_lang`). Cookies are shared by name across ports on one host, so stacks sharing a host set distinct prefixes. Letters, digits, `.`, `_` and `-` only, or `config.Validate()` refuses to boot. | ✅ yes |
| `COOKIE_NAME_REFRESH` / `DEVICE_COOKIE_NAME` | process — single-cookie overrides; empty means the prefix + `cookie` / `did`. An explicit value wins over the prefix, so a `docker/.env` that still carries the old example's `COOKIE_NAME_REFRESH=orkestra_cookie` keeps that name when `COOKIE_NAME_PREFIX` is set: delete the line. `DEVICE_COOKIE_NAME` must be an RFC 6265 token or `config.Validate()` refuses to boot. | ✅ yes |
| `LOKI_QUERY_URL` / `GRAFANA_URL` | process — trusted Tier-1 log-preview upstream + optional browser deep-link base; never derived from request data | ✅ yes |
| Encryption keys (`OAUTH_TOKEN_ENCRYPTION_KEY`, `ORKESTRA_KMS_MASTER_KEY`, `LLM_SECRET_ENCRYPTION_KEY`, optional `MFA_SECRET_ENCRYPTION_KEY`) | process — bootstraps ConfigService; the LLM key seals provider credentials when no KMS is wired (ADR-0022); the backend boots without it (a missing/malformed key only disables secret writes, WARN) but staging/production `env-validate` refuses a missing, placeholder or non-64-hex key | ✅ yes |
| Process-scoped auth tunables (`AUTH_REQUIRE_EMAIL_VERIFICATION`, `AUTH_RISK_STEP_UP_THRESHOLD`, `WEBAUTHN_RP_ID`, `AUTH_GEOIP_DB_PATH`, `TENANT_KIND_ENFORCEMENT`, `CEDAR_ENFORCE_ACTIONS`) | process | ✅ yes |
| `ORKESTRA_VERSION` | process — application version surfaced in the SPA footer (frontend-admin + frontend-client) and embedded in the dev `/health` JSON. `orkestra.sh` auto-exports this from `git describe --tags --always --dirty`, and docker-compose substitutes it into both frontend `environment:` blocks (dev/staging dev-server) and the `args:` block in `docker-compose.prod.yml` (production image build). CI overrides it with `--build-arg ORKESTRA_VERSION=${{ github.ref_name }}` on tag pushes. The container has no git binary and no `.git`, so this host-side env var is the only path that delivers a real version — without it the SPA falls back to `"dev"`. | ✅ yes |
| `STORAGE_ENDPOINT` / `STORAGE_PUBLIC_ENDPOINT` / `STORAGE_REGION` / `STORAGE_BUCKET_PREFIX` / `STORAGE_ACCESS_KEY` / `STORAGE_SECRET_KEY` / `STORAGE_FORCE_PATH_STYLE` / `STORAGE_ENSURE_BUCKET` | process — S3-compatible object storage consumed by `internal/shared/blob` for user-uploaded blobs. One connection vends **per-domain buckets** `<STORAGE_BUCKET_PREFIX>-<domain>` (e.g. `orkestra-avatars`, `orkestra-crm-photos`) through `blob.Provider` / `iface.ObjectStoreProvider` (ADR-0011). `STORAGE_ENDPOINT` is the endpoint the backend uses for its own ops; `STORAGE_PUBLIC_ENDPOINT` (optional) is the browser-reachable host baked into presigned PUT/GET URLs — set it when RustFS sits behind a proxy the SPA must reach while the backend keeps using the internal endpoint (see RustFS reachability gotcha) — and `https://` only in staging/production (`scripts/env-validate.sh` refuses plain HTTP there: the presigned URLs it hosts are fetched by browsers, and by anonymous visitors for public images). `STORAGE_BUCKET` is **deprecated** (superseded by the prefix; a custom value is ignored with a boot WARN). Process-scoped because rotating credentials at runtime would invalidate every in-flight presigned URL. **The presign endpoint must be browser-reachable** for upload PUTs to succeed (RustFS gotcha in Infrastructure Services). **Production**: point `STORAGE_ENDPOINT` at a managed S3, pre-provision the per-domain buckets, set `STORAGE_ENSURE_BUCKET=false` (IAM rarely grants CreateBucket) + `STORAGE_FORCE_PATH_STYLE=false`, and apply per-bucket lifecycle (expire orphaned uncommitted uploads) + backup policies. **Credentials**: `STORAGE_SECRET_KEY` is generated by `make init` and, on the bundled RustFS, *is* the store's root secret — `docker-compose.infra.yml` derives `RUSTFS_ACCESS_KEY` / `RUSTFS_SECRET_KEY` from the `STORAGE_*` pair unless `RUSTFS_ROOT_USER` / `RUSTFS_ROOT_PASSWORD` override it. No compose file gives a credential a literal fallback (`docker/tests/credential-fallbacks.test.sh` is the gate), `scripts/env-validate.sh` refuses a placeholder or a secret under 16 characters in staging/production, and `config.Validate()` refuses to boot on one. Rotation recipe under "RustFS credentials" in Infrastructure Services. | ✅ yes |
| `PDF_RENDERER_URL` / `PDF_RENDERER_USER` / `PDF_RENDERER_PASSWORD` | process — the optional Gotenberg sidecar behind `iface.PDFRenderer` (`module.ServicePDFRenderer`, `pkg/sdk/pdf/gotenberg`), consumed by core (notification attachments) and, in a fork, any addon compositing a printable document. `PDF_RENDERER_URL` defaults to `http://gotenberg:3000` (the compose service name); empty disables PDF features, which degrade rather than fail. `_USER`/`_PASSWORD` are the sidecar's own HTTP Basic Auth pair — see "Gotenberg (PDF renderer sidecar)" in Infrastructure Services, including the fail-closed `PDF_RENDERER_PASSWORD` requirement on an existing stack. Process-scoped, the same category as `STORAGE_*`: this is core-level SDK plumbing, not a module `ConfigSchema`, so it is never edited at `/admin/modules`. | ✅ yes |
| `QDRANT_URL` / `QDRANT_API_KEY` / `QDRANT_COLLECTION_PREFIX` | process — read by `retrieval` `Init` (ADR-0023 D3). The app files pass all three with empty defaults (empty URL = retrieval "not configured", search answers `retrieval.not_configured`); `docker-compose.retrieval.yml` overrides the URL with `http://qdrant:6333` and fails closed without `QDRANT_API_KEY` (`${…:?}`). `make init` fills the key (`openssl rand -hex 32`); `env-validate` checks it whenever it is set (placeholder/short refused in staging/production), refuses `QDRANT_URL` with an empty key, and warns on a prefix outside `^[a-z][a-z0-9-]{0,31}$` | ✅ yes |
| `RETRIEVAL_INFERENCE_ENDPOINTS` / `RETRIEVAL_INFERENCE_API_KEY` / `RETRIEVAL_INFERENCE_*` | process — read by `llm` `Init` (ADR-0023 D4/D9); a JSON array of named TEI endpoints with `url`, `kind`, `boundary`, `model`, `revision`, …; operator-declared only, so they may sit on the stack's internal network (the private-address rule applies to organization endpoints, not to these); an invalid entry is a WARN, never a boot failure. The app files pass the list and the shared key (empty defaults); the retrieval overlay sets both (two `local` endpoints, `embed` and `rerank`). `env-validate` re-applies the parser's element rules with `jq` and refuses a list the backend would drop (error in staging/production). **An endpoint's `apiKeyEnv` variable is not passed by any compose file**: a fork that uses one adds `RETRIEVAL_INFERENCE_<X>: ${RETRIEVAL_INFERENCE_<X>:-}` to the backend in its app file (Compose cannot pass variables by pattern; the backend drops an endpoint whose key is empty) | ✅ yes |
| `RETRIEVAL_SKIP_SEED` / `RETRIEVAL_SEED_TIMEOUT` / `QDRANT_MEM_LIMIT` / `TEI_EMBED_MEM_LIMIT` / `TEI_RERANK_MEM_LIMIT` / `TEI_MAX_BATCH_TOKENS` | compose + `orkestra.sh` only — the retrieval overlay's knobs, never read by the backend; commented stubs in `.env.example`. See [Retrieval overlay](#retrieval-overlay-docker-composeretrievalyml) | ✅ yes |
| OAuth provider credentials (`OAUTH_GOOGLE/APPLE/GITHUB/DISCORD_*`) | ConfigService (auth module) | ❌ admin UI |
| AI provider keys (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `OLLAMA_BASE_URL`) | ConfigService (auth/notification, shared) | ❌ admin UI |
| SMTP / notification settings (`SMTP_*`, `NOTIFICATION_EMAIL_*`) | ConfigService (notification module) | ❌ admin UI |
| Per-module enable flags (`*_ENABLED`) | DB (`module_configs.enabled`) flipped at runtime | ❌ admin UI |

> A fork's addon modules add their own ConfigService-managed env (Stripe, OpenAPI/SDI, graph/agents URLs, …) — those left with the addons (ADR-0006) and are configured at `/admin/modules` in a fork that re-adds them. `PDF_RENDERER_*` above is different in kind: it is core-level SDK plumbing (like `STORAGE_*`), present in the upstream base itself, not an addon's own config.

For first-boot bootstrap of a fresh deployment without using the admin UI, export the seed env vars in the shell before `docker compose up` — they're listed as commented stubs at the bottom of `docker/.env`. Once the document exists, those env vars become inert.

Vars **deleted as dead code** during the cleanup (do not re-add): `MODULES`, `BACKEND_HOST`, `FRONTEND_HOST`, `SIGNOZ_ENABLED`, `MAX_FILE_SIZE`, `ALLOWED_FILE_TYPES`, `HINDSIGHT_LLM_*` (the agents module reuses the AI Models default LLM).

### Environment Behavior Matrix

| Feature | Development | Staging | Production |
|---------|-------------|---------|------------|
| `ENV` value | `development` | `staging` | `production` |
| Log Format | Text (pretty) | JSON | JSON |
| Error Details | Exposed | Hidden | Hidden |
| Cookie Secure | `false` | `true` | `true` |
| Cookie SameSite | `lax` | `lax` | `lax` |
| Rate Limits | 1000/min | 60/min | 30/min |
| Debug Mode | Enabled | Disabled | Disabled |
| HTTPS Required | No | Yes | Yes |
| Observability | Disabled | Enabled | Enabled |

> **`COOKIE_SAME_SITE` is a dead key.** `config.go:383` reads it into
> `CookieConfig.SameSite` and nothing ever reads it back — every mint path writes
> `http.SameSiteLaxMode` as a Go literal (`utils/http.go:62,77`,
> `middleware/device.go:75`, `setup/routes.go:440`,
> `oauth_state_binding.go:70,85`, `password_handler.go:532`). So the SameSite row
> above is `lax` in all three columns, and there is **no configuration path to
> `SameSite=None`** without a code change. Do not reach for this key to fix a
> cross-site cookie problem — fix the host layout instead (below).

---

## Clean Docker Compose Architecture

> **ADR-0006:** the runtime-profile (`minimal`/`full`) and `dev-public` variant compose files, the AI sidecar, and the addon infra (Memgraph / Hindsight) were removed when Orkestra collapsed to a core-only base. The topology is now **one infra base + one app file per environment + an opt-in observability overlay**. Sections below that still mention SKU profiles, `ORKESTRA_PROFILE`, `DEV_COMPOSE_VARIANT`, or backend-managed containers describe a fork's responsibility, not the base. Gotenberg, removed at the same time as a per-addon service, has since returned as a base-level static service (not addon infra) behind `iface.PDFRenderer` — see "Gotenberg (PDF renderer sidecar)" under Infrastructure Services.

### Core Philosophy

Separate infrastructure from applications. One infra compose + one app compose per environment:

1. **`docker-compose.infra.yml`** — infrastructure only: MongoDB, Redis, RustFS (S3-compatible blob store). No addon infra.
2. **`docker-compose.dev.yml`** — development stack (hot reload). The backend builds `Dockerfile.dev-backend` (public `golang:alpine`, AIR pre-baked; `GO_BASE` build-arg for a Chainguard base); frontends use `node:24-alpine`.
3. **`docker-compose.staging.yml`** — application services in staging mode (staging-like env + AIR/Vite hot reload).
4. **`docker-compose.prod.yml`** — application services in production mode.
5. **`docker-compose.observability.yml`** — opt-in OTEL overlay (Tempo, Prometheus, Loki, Alloy, Grafana). Runs alongside any app stack.
6. **`docker-compose.retrieval.yml`** — opt-in retrieval overlay (Qdrant + two TEI CPU inference servers, ADR-0023). Runs alongside any app stack, on the internal `retrieval-net`.

### File Organization

```
/                              # Project root
├── README.md
├── orkestra.sh                # Unified TUI + CLI for the whole stack (replaces deploy.sh and logs.sh)
└── docker/
    ├── docker-compose.infra.yml   # Infrastructure: MongoDB, Redis, RustFS
    ├── docker-compose.dev.yml     # Development: backend (AIR) + both frontends (Vite), public Alpine
    ├── Dockerfile.dev-backend     # Dev backend image (golang:alpine + AIR; GO_BASE build-arg)
    ├── docker-compose.staging.yml # Staging: AIR/Vite hot reload + staging-like env
    ├── docker-compose.prod.yml    # Production: optimized backend + frontends
    ├── docker-compose.observability.yml # Opt-in OTEL overlay
    ├── docker-compose.retrieval.yml # Opt-in retrieval overlay: Qdrant + TEI (ADR-0023)
    ├── .env.example               # Template for environment files
    ├── .env                       # Active env (gitignored) - contains ENV=development|staging|production
    ├── keys/                      # JWT and OAuth keys (gitignored)
    └── mongo-init/                # MongoDB initialization scripts
```

### Environment Combinations

- **Development**: `docker-compose.infra.yml` + `docker-compose.dev.yml` + `.env` (with `ENV=development`)
- **Staging**: `docker-compose.infra.yml` + `docker-compose.staging.yml` + `.env` (with `ENV=staging`)
- **Production**: `docker-compose.infra.yml` + `docker-compose.prod.yml` + `.env` (with `ENV=production`)
- **+ Observability** (any env): add `-f docker-compose.observability.yml` or `./orkestra.sh observability up`
- **+ Retrieval** (any env): `./orkestra.sh retrieval up` (it also seeds the model weights; a bare `-f docker-compose.retrieval.yml` skips that step)

**IMPORTANT**: All Docker files must remain in `/docker` directory for proper build contexts.

## Quick Start

### Prerequisites

```bash
# First-time setup — scaffolds docker/.env with random secrets, generates RS256
# JWT keys under docker/keys/, and seeds a non-colliding block of host ports.
# Idempotent: re-runs preserve existing files unless --force.
make init                # from the repo root
# equivalently:
./orkestra.sh init       # same script, via the TUI entry point
bash scripts/init.sh     # direct invocation
```

For a multi-environment setup (separate `.env.development` / `.env.staging` / `.env.production`), copy the generated `docker/.env` to per-env files after `make init` and tweak each. See [Three-Stage Environment Workflow](#three-stage-environment-workflow) above.

### Using orkestra.sh (Recommended)

`orkestra.sh` is the single entry point for every stack operation — interactive TUI and scriptable CLI. The TUI's main menu is **Full stack** (dev / staging / prod, auto-detected from `docker/.env`) or **Observability**.

```bash
# Interactive TUI
./orkestra.sh

# CLI mode (ENV from docker/.env, or ENV=... prefix)
ENV=development ./orkestra.sh deploy [--scope all|backend|frontend-admin|frontend-admin+backend|infra] [--rebuild] [--yes]
./orkestra.sh stop [--with-infra]
./orkestra.sh status
./orkestra.sh logs <service> [-f] [-n N] [-t]
./orkestra.sh observability {up|down|reset|status|info|logs}
```

**Image rebuilds pull their bases.** A deploy with rebuild runs `compose build --no-cache --pull`: `--no-cache` alone kept every `FROM` at the host's cached copy, which for a minor-pinned tag such as `dhi.io/golang:1.27` means months without security patches. Consequences: the deploy host needs a valid `docker login dhi.io` for the backend (a cached base is no longer enough), and a registry outage now stops a rebuild deploy — roll back by redeploying an existing image tag without `--rebuild`. No Dockerfile builds `FROM` a locally built image, so `--pull` has nothing local to miss.

### Manual Docker Compose (Alternative)

```bash
# Navigate to docker directory
cd docker

# Development
docker compose -f docker-compose.infra.yml up -d
docker compose -f docker-compose.dev.yml --env-file .env.development up -d

# Production
docker compose -f docker-compose.infra.yml --env-file .env.production up -d
docker compose -f docker-compose.prod.yml --env-file .env.production up -d
```

## Service Architecture

### Infrastructure Services (`docker-compose.infra.yml`)

**One instance per stack** — layered into the same `${STACK}` Compose project as the app services, not shared across stacks (see [Multi-Stack Model](#multi-stack-model)). Host ports below are the compose defaults; `docker/.env` overrides them per stack so several stacks coexist. They bind to `INFRA_BIND_ADDRESS` (default `127.0.0.1`) — except the RustFS S3 API port, which follows `HOST_BIND_ADDRESS` because presigned browser uploads reach it through the reverse proxy when `STORAGE_PUBLIC_ENDPOINT` is set. Nothing else off-host needs them — the backend uses service names on the stack network and backup/restore/audit go through `docker exec` — and a port published on `0.0.0.0` bypasses the host firewall. Every infra service runs with `cap_drop: [ALL]` + `no-new-privileges`. Mongo **and redis** re-add `CHOWN/DAC_OVERRIDE/SETGID/SETUID`: mongo for its entrypoints' keyfile write, chown and gosu; redis because its entrypoint fixes `/data` ownership and drops to the `redis` user only when it holds setuid+setgid — without them it stays root, and a **fresh** volume (seeded 999-owned from the image) then refuses `appendonlydir` outright. In both cases the capabilities buy a privilege *drop*: the server process ends up non-root holding none of them.

| Service       | Host port (default) | Purpose             | Health Check     |
| ------------- | ----------- | ------------------- | ---------------- |
| **mongodb**   | 27017       | Primary database (single-node `rs0`) | writable-primary check |
| **redis**     | 6379        | Cache & sessions    | redis-cli incr ping |
| **rustfs**    | 9100 / 9101 | S3-compatible object storage for user-uploaded blobs (avatars today) | wget /health |
| **gotenberg** | — (internal only, `pdf-net`) | Optional HTML→PDF rendering sidecar behind `iface.PDFRenderer` (`pkg/sdk/pdf/gotenberg`) | `curl /health` (in-container) |

> **ADR-0006:** the Memgraph / Hindsight addon-infra services, the backend-managed-container wiring (`Module.InfraContainers()` → `shared/container.Manager`), the `/var/run/docker.sock` mount, and `CONTAINER_CONTROL_ENABLED` were all removed with the addons. A fork that adds a module declaring `InfraContainers()` re-adds the socket mount + `CONTAINER_CONTROL_ENABLED=true` and provisions its own infra service. The `shared/container.Manager` seam is kept in the codebase for that purpose. **Gotenberg is back**, but not through that mechanism: it is a plain static service in the base `docker-compose.infra.yml` (below), because `iface.PDFRenderer` is an optional *platform* service consumed by core (notification attachments), not an addon-declared `InfraContainers()` dependency — see "Gotenberg (PDF renderer sidecar)" below and [`backend/pkg/sdk/AGENTS.md`](../backend/pkg/sdk/AGENTS.md).

**MongoDB transaction readiness:** The bundled Mongo service runs as a
single-node replica set named `rs0`; the app relies on MongoDB transactions
(tenant provisioning during setup finalization is the first thing to hit one),
which standalone `mongod` does not support. `mongo-init/replica-entrypoint.sh`
derives the internal replica key file from the generated root password on first
start and retains it in the stack's `mongodb-config` volume, so there is no
extra secret to manage. The health check idempotently calls `rs.initiate()` for
an unconfigured volume and reports healthy only after the member is writable
primary. Backend connection strings must keep both `replicaSet=rs0` and
`directConnection=true`: the latter lets a host-side tool connect through the
published port while containers connect by the `mongodb` service name, without
depending on the advertised member name. Changing an existing stack requires
**recreating** the Mongo container so it starts with `--replSet` (a plain
`restart` is not enough); the data volume is retained and initialized in place.
`docker/tests/mongodb-replica-set.test.sh` is a static gate wired into
`make ci-backend` — it exists because a merge once kept the capabilities the
entrypoint needs while dropping the entrypoint itself, leaving a standalone
mongod whose only symptom was a failure at setup-finalization time.

**RustFS status note**: the compose file pins RustFS **1.0.6** by tag and digest (1.0.0 until the 2026-11 security audit: 1.0.2 fixed the Object Lock and alternate-listener policy advisories, 1.0.5 restricts service accounts derived from root) — bump it deliberately, never via `:latest`. Single-node S3-API mode is fine for avatars. Production deploys running at scale should swap `STORAGE_ENDPOINT` to a managed S3 (AWS / Backblaze B2 / etc.) and drop `STORAGE_FORCE_PATH_STYLE`. The backend's `internal/shared/blob` package speaks the S3 API uniformly via AWS SDK v2, so swapping is an env-var change.

**RustFS credentials**: the store's root pair is `STORAGE_ACCESS_KEY` / `STORAGE_SECRET_KEY` — `docker-compose.infra.yml` maps them onto RustFS's documented `RUSTFS_ACCESS_KEY` / `RUSTFS_SECRET_KEY` (the `RUSTFS_ROOT_USER` / `RUSTFS_ROOT_PASSWORD` spellings it used to set are undocumented aliases), and `RUSTFS_ROOT_*` in `docker/.env` override the derivation for a deployment whose backend must not be root. No compose file carries a literal fallback for any credential any more: the base once shipped `changeme-rustfs` as both the example `STORAGE_SECRET_KEY` and the RustFS fallback, which made every un-edited checkout a browser-facing S3 API whose root password was printed in this repository. `make init` generates the secret, `scripts/env-validate.sh` refuses a placeholder (or anything under 16 characters) before a staging/production deploy, `config.Validate()` refuses to boot on one, and `docker/tests/credential-fallbacks.test.sh` keeps the fallbacks out. A deployment with object storage disabled (both `STORAGE_*` keys empty) still starts the bundled rustfs container with the infra stack, so it needs a `RUSTFS_ROOT_*` pair of its own — the infra file refuses to render without any credential, and the validator says so first. RustFS reads the pair from the environment on every start and does not persist it in the volume, so **rotation** is: set the new values, recreate `rustfs` then `backend`, then `redis-cli --scan --pattern 'blob:url:*' | xargs redis-cli DEL` — presigned GET URLs cached under the old signature otherwise 403 for up to an hour. The key id rides in every presigned URL and is not secret. **Least privilege** on the bundled store: RustFS serves the MinIO-compatible admin API, so a dedicated backend user with a policy scoped to `arn:aws:s3:::<STORAGE_BUCKET_PREFIX>-*` (`s3:CreateBucket`, `s3:ListBucket`, `s3:GetBucketLocation`, `s3:GetBucketCORS`, `s3:PutBucketCORS` on the buckets; `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject` on their objects) can be created with `mc admin user add` / `mc admin policy attach` against the root pair; `STORAGE_*` then names that user and `RUSTFS_ROOT_*` keeps the root.

**Redis eviction policy is load-bearing for authz** — do not add a `maxmemory` with an `allkeys-*` policy, and check the setting on any managed Redis you point this stack at. The effective-permission cache retires verdicts by bumping two counters (`authz:gen`, `authz:gen:<userUUID>`) that carry **no TTL**; an evicted counter reads back as `0` and *resurrects* the pre-revocation entries still inside their 60s TTL, so a revoked permission silently comes back. `noeviction` and the `volatile-*` policies are both safe (`volatile-*` only ever selects keys that have a TTL, which these do not); every `allkeys-*` policy is not. The bundled service sets no `maxmemory`, so Redis's own defaults apply — verified on the running stack as `maxmemory 0` / `maxmemory-policy noeviction`. See the cache invariant in [`backend/internal/core/authz/AGENTS.md`](../backend/internal/core/authz/AGENTS.md).

**Redis persistence**: the compose `command:` replaces the image's entrypoint, which is what used to pass `--dir`; without it `redis-server` writes its RDB and AOF into its working directory, `/`, outside the `redis-data` volume, and every recreate started from an empty dataset. The command therefore carries `--dir /data` explicitly and `docker/tests/credential-fallbacks.test.sh` asserts it stays there. `backup.sh` / `restore.sh` read `CONFIG GET dir` from the live server either way, so a bundle taken before the fix restores into the right place.

**RustFS endpoint reachability gotcha**: the backend uses `STORAGE_ENDPOINT` for its own ops (HEAD/Delete/Get). The **browser** uploads to a *presigned* URL, whose host is `STORAGE_PUBLIC_ENDPOINT` when set, else `STORAGE_ENDPOINT`. The internal default `http://rustfs:9000` (the compose **service** name — stable across stacks; not the stack-namespaced container name) works for the backend but leaves browser uploads broken unless rustfs is also reachable from the host at that URL. Two fixes:

- **Single-endpoint (local dev)**: make `STORAGE_ENDPOINT` itself browser-reachable — add `127.0.0.1 rustfs` to `/etc/hosts` and publish `RUSTFS_API_PORT=9000` (default 9100). Works because a plain browser can reach `rustfs:9000` directly with no proxy in between.
- **Dual-endpoint (behind a TLS proxy, e.g. Cloudflare/HAProxy)**: keep `STORAGE_ENDPOINT=http://rustfs:9000` (internal, for backend ops) and set `STORAGE_PUBLIC_ENDPOINT` to the browser-reachable public host (e.g. `https://storage.example.com`). Only the presigned PUT/GET URLs get the public host; the backend never hairpins through the proxy. **This split is required behind Cloudflare** — presigned URLs sign only `host` and survive proxying, but the backend's SDK-signed HEAD/Delete sign more headers and **403 through the proxy**, so they must hit the origin directly. The proxy must preserve the `Host` header (the presigned signature validates against it) and answer the browser's CORS preflight (`OPTIONS` → 204 + `Access-Control-Allow-Origin: <SPA origin>`, methods `GET,PUT,HEAD,OPTIONS`). Wired via `blob.S3Config.PublicEndpoint` (ADR-0011). Production: terminate rustfs behind a publicly-resolvable hostname or use managed S3 (where endpoint == public endpoint and the split is moot).

**Gotenberg (PDF renderer sidecar)**: an optional HTML→PDF converter behind `iface.PDFRenderer` — a core-adjacent **platform** service (`pkg/sdk/AGENTS.md`'s `system.*` `ServiceKey` pattern), not an addon. It has **no published host port and no egress**: it joins only the internal `pdf-net` network, reachable from `backend` alone, and its own outbound reach is restricted at the Chromium level (`--chromium-deny-list`, `--chromium-deny-private-ips`, `--chromium-deny-public-ips`, JavaScript disabled, LibreOffice/webhook routes disabled) — `docker/tests/gotenberg-hardening.test.sh` (wired into `make ci-backend`) asserts those flags and the network shape stay in place. `PDF_RENDERER_URL` defaults to the compose **service** name (`http://gotenberg:3000`, stable across stacks); left empty, PDF features degrade (no attachment, 503 on a PDF-only route) rather than fail the rest of a request. `PDF_RENDERER_USER` / `PDF_RENDERER_PASSWORD` gate the sidecar's own API with HTTP Basic Auth — the same pair on both sides, since the backend is the only permitted caller. **`docker-compose.infra.yml` requires `PDF_RENDERER_PASSWORD` fail-closed** (`${PDF_RENDERER_PASSWORD:?PDF_RENDERER_PASSWORD is not set — run make init}`): a fresh `make init` (or `make init --force`) fills it, but **an existing `docker/.env` predating this feature does not have it**, and infra refuses to start until it does — add the three `PDF_RENDERER_*` keys by hand (see `docker/.env.example`) or re-run `make init` before restarting infra on an existing stack or clone. Health is exposed two ways: `docker exec <stack>-gotenberg-<env> curl -fsS http://localhost:3000/health` from the host (no published port to curl directly), or `GET /v1/admin/modules/health`'s `platform` array (`ModuleAdminHandler.SetPlatformChecks`), which reflects live reachability rather than a boot-time snapshot. `orkestra.sh` starts `gotenberg` alongside `mongodb`/`redis`/`rustfs` on every `deploy`; `scripts/health-check.sh` checks it the same way as the other infra containers (state + Docker healthcheck, no HTTP probe — it has no published port).

**Upgrading an existing stack (or clone) to the Gotenberg sidecar.** A stack whose `docker/.env` predates the sidecar breaks on its next infra restart — `docker-compose.infra.yml` refuses to render **at all** (Mongo and Redis included) until `PDF_RENDERER_PASSWORD` is set. Do these steps, in order, before anything restarts infra:

1. **Add the three keys to `docker/.env`** (see `docker/.env.example`): `PDF_RENDERER_URL=http://gotenberg:3000`, `PDF_RENDERER_USER=orkestra`, `PDF_RENDERER_PASSWORD=<openssl rand -hex 16>`. `make init` fills them only when it creates a fresh `.env` — on an existing one it skips, so add them by hand. An explicitly empty `PDF_RENDERER_URL=` disables PDF features (the sidecar still starts; the password is still required).
2. **Start the sidecar:** `./orkestra.sh deploy --scope infra` (or `docker compose -f docker-compose.infra.yml --env-file .env up -d gotenberg`).
3. **Recreate the backend** so it joins `pdf-net`: `./orkestra.sh deploy --scope backend`. A plain `docker restart` does **not** add a network to an existing container — only a recreate (which `up -d` does when the service config changed) does.
4. **Verify** with an administrator token: `curl -fsS -H "Authorization: Bearer $T" <api>/v1/admin/modules/health | jq '.platform'` — the `pdf_renderer` row must report healthy (its `platform` array is omitted when no platform check is registered, i.e. `PDF_RENDERER_URL` empty). From the host, `docker exec <stack>-gotenberg-<env> curl -fsS http://localhost:3000/health` checks the sidecar alone.
5. **Infra and app must share one compose project name** (the stack's `APP_NAME`-derived project, as `orkestra.sh` does). Under two different project names `pdf-net` becomes two separate networks and the backend cannot resolve `gotenberg`.


### Application Services

#### Development (`docker-compose.dev.yml`)

**Hot-reload dev stack on public Alpine images (Dockerfile.dev-backend; Chainguard via GO_BASE build-arg).**

| Service                  | Host port | Purpose                              | Features                                                       |
| ------------------------ | --------- | ------------------------------------ | -------------------------------------------------------------- |
| **backend**              | 3007      | Go API server                        | Hot reload (AIR), debug logs                                   |
| **frontend-admin**             | 8087      | Operator console (Tier-1)            | Vite dev server, HMR; host `localhost`; consumes the operator API on `localhost:3000` (same site — see below) |
| **client-frontend**      | 8081      | Tier-2 client demo SPA               | Vite dev server, HMR; host `client.localhost`; consumes the client API on `client.localhost:3000` (same site — see below) |

Frontend dependencies, the same for both dev servers:

- **Where.** `<app>/.docker/node_modules` (gitignored) is bound over
  `/app/node_modules`, so the Alpine (musl) install never touches the host's
  `<app>/node_modules`: host tests, lint and the git hooks keep their glibc
  native bindings. The path contains a `node_modules` segment, so Vite's
  watcher, ESLint, Prettier and Vitest skip it with their defaults.
  `orkestra.sh` (`prepare_dev_frontend_dirs`, development deploys only) and
  `make init` create it, the `node_modules` mount point and the
  `.npm-cache`/`.vite-cache` bind sources before `up` (`.docker/` is ignored
  by the root `.gitignore`; the images' `.dockerignore` files keep it out of
  the production build context). Docker would create a missing one as root,
  or under a userns-remap daemon as the remapped root (uid 100000), which the
  uid-1000 container cannot write: a fresh checkout's frontends then looped on
  an unwritable `.npm-cache`. A dependency or npm cache directory Docker
  already created stops the deploy with its path: delete it and deploy again.
- **Install.** `docker/frontend-deps.sh`, mounted read-only, runs before
  `npm run dev`: `npm ci`, never a plain `npm install` (which would rewrite a
  lockfile that is behind `package.json`), and only when `package.json` or
  `package-lock.json` changed since the last install (a stamp in
  `node_modules`) or `node_modules/.bin/vite` is missing, so a restart skips
  it. If ci refuses because the two are out of sync, it logs
  `orkestra dev: package.json and package-lock.json are out of sync …`,
  installs without reading or writing the lockfile and starts anyway; run
  `npm install` on the host and commit the lockfile. Any other failure exits,
  and Docker restarts the container: see `docker logs <container>`.
  `docker/tests/dev-frontend-deps.test.sh` covers both.
- **Older checkouts.** Before this layout both containers installed into the
  host's `node_modules`: run `npm ci` there once on the host.

#### Staging (`docker-compose.staging.yml`)

**Hot-reload stack with staging-like behavior (cookie strict, JWT, CORS, rate limits).** Used as the primary development environment on long-lived VMs that mirror production-style URLs/cookies but still need fast iteration.

| Service                      | Host port | Purpose                              | Features                                                        |
| ---------------------------- | --------- | ------------------------------------ | --------------------------------------------------------------- |
| **backend**                  | 3000      | Go API server                        | Hot reload (AIR), staging-like env, RS256 JWT                   |
| **frontend-admin**           | 8080      | Operator console (Tier-1)            | Vite dev server, HMR; host `staging.orkestra.cc`                |
| **client-frontend**          | 8081      | Tier-2 client demo SPA               | Vite dev server, HMR; host `app.orkestra.cc`; consumes `staging-api.*` |
| **cloudflared**              | none      | Cloudflare Tunnel connector (profile `tunnel`) | Same service as production; see [Cloudflare Tunnel](#cloudflare-tunnel-stagingproduction). Through the tunnel the console and the client SPA are these Vite dev servers (port 5173 on the stack network) |

Service names are uniform across dev/staging/prod (`backend`/`frontend-admin`/`client-frontend`); only the `container_name:` is stack-namespaced (`${APP_NAME}-<svc>-${ENV}`), e.g. `orkestra-backend-development` on the shipped defaults.

The backend mounts `../backend:/app` and runs AIR from the bind mount — no image rebuild on code change. AIR and the Go module/build cache live under `backend/.go-bin/` and `backend/.go-mod-cache/` (gitignored), pre-installed by the host. To bootstrap on a fresh machine:

```bash
cd backend
GOMODCACHE=$PWD/.go-mod-cache go mod download
GOBIN=$PWD/.go-bin GOMODCACHE=$PWD/.go-mod-cache go install github.com/air-verse/air@v1.67.1
```

**AIR is pinned, never `@latest`.** A release that raises its `go` directive above the project's toolchain (`go.mod`, `.mise.toml`, CI) refuses to build under `GOTOOLCHAIN=local` — air v1.67.2 did exactly that on Go 1.25, and `@latest` would have broken every dev-image build the day it was tagged. The pin lives in `Dockerfile.dev-backend` (`ARG AIR_VERSION`), `backend/Dockerfile`, `backend/Makefile` and `scripts/install-air.sh`; bump all four together with the Go version (currently Go 1.27.5 / air v1.67.4).

`userns_mode: "host"` is required when the Docker daemon runs with `userns-remap` (otherwise `group_add` for the docker GID is rewritten and the mounted socket stays unreadable). DNS is inherited from the daemon (`/etc/docker/daemon.json` → `dns: [...]`); the staging compose deliberately does **not** set per-service `dns:`, because public resolvers (8.8.8.8, 1.1.1.1) may be blocked on UDP/53 in restricted networks.

#### Production (`docker-compose.prod.yml`)

**Optimized production services**

| Service      | Host port (default) | Purpose       | Features                       |
| ------------ | --------- | ------------- | ------------------------------ |
| **backend**  | `${BACKEND_PORT:-3000}`  | Go API server | Optimized build, health checks, `read_only` rootfs |
| **frontend-admin** | `${FRONTEND_PORT:-8080}` | React web app | Nginx static serving           |
| **cloudflared** | none | Cloudflare Tunnel connector (profile `tunnel`) | Started only by `./orkestra.sh tunnel switch tunnel` or a deploy with `CLOUDFLARE_TUNNEL=true`; see [Cloudflare Tunnel](#cloudflare-tunnel-stagingproduction) |

Both bind to `${HOST_BIND_ADDRESS:-127.0.0.1}` — closed by default; `docker/.env` opens them to the address the reverse proxy reaches. See [Container hardening](#container-hardening) for the capability/rootfs contract.

## Network Architecture

### Internal Communication

- **Network**: `${STACK}_default` — Compose's own per-project default network (no `name:`/`external:` pin; see [Multi-Stack Model](#multi-stack-model)). Each stack gets its own network; nothing is shared across stacks.
- **Service Discovery**: Docker internal DNS resolution by **service name** (`backend`, `mongodb`, `otel-collector`, …) — stable across stacks since only the container/network layer is namespaced.
- **Security**: Isolated per-stack container network, no external access to internal services
- **Subnet**: Docker-assigned per project (no fixed subnet pinned in compose)

### `pdf-net` — the Gotenberg sidecar's network

A second, `internal: true` Compose network layered onto `${STACK}_default`, declared identically in `docker-compose.infra.yml` (where `gotenberg` joins it) and in each app compose file (where `backend` also joins it, alongside its `default` network membership). `internal: true` means the network has no gateway to the outside — a container on `pdf-net` alone (`gotenberg`) cannot reach the internet or be reached from the host, only from another container that also joins it. `backend` is the only such container, so `gotenberg` is reachable from exactly one place. This is deliberate defense in depth on top of the Chromium-level restrictions described under "Gotenberg (PDF renderer sidecar)" — a document the sidecar renders could otherwise try to reach `169.254.169.254` (cloud metadata) or another internal service by URL, and the deny-list flags are the primary control, `pdf-net`'s isolation the second. A stack without `PDF_RENDERER_URL` set still starts `gotenberg` and joins `pdf-net` — the network costs nothing idle; only the backend's own use of it is conditional.

### `retrieval-net` and `retrieval-egress` — the retrieval overlay's networks

`docker-compose.retrieval.yml` declares two more networks, created only when the overlay runs:

- **`retrieval-net`** (`internal: true`): `qdrant`, `tei-embed`, `tei-rerank` and the `backend` (the overlay adds it to the backend's networks; Compose merges network lists as a union, so `default` and `pdf-net` stay). No gateway to the outside and no published port, in development included: tenant text sent for embedding never leaves it, and only the backend reaches the engine and the inference servers.
- **`retrieval-egress`** (a plain bridge): joined **only** by the two weight seeds (`tei-embed-seed`, `tei-rerank-seed`), which need huggingface.co. No other service joins it, so the seeds cannot reach MongoDB, Redis or the backend, and the serving containers never get egress. `retrieval up` removes the seeds; the network itself stays (Compose `rm` does not remove networks) until a project `down`.

### Host split (ADR-0003)

The backend serves three audiences from one Go binary, dispatched by `Host` header at the application layer (no reverse-proxy needed for the split itself):

| Audience | Default host (dev) | Default host (prod) | Purpose |
|---|---|---|---|
| `operator` | `console.localhost:3000` | `console.orkestra.com` | Tier-1 operator dashboard — module admin, SDI/FatturaPA self-invoicing, dev tooling |
| `client` | `client.localhost:3000` | `api.orkestra.com` | Tier-2 client tenants — subscriptions, payments, future AI runtime (PR-E) |
| `service` | *(internal docker network only)* | *(internal docker network only)* | AI sidecar `/v1/internal/*` — never published by ingress |

The host mux ([cmd/server/hostmux.go](../backend/cmd/server/hostmux.go)) indexes each configured host and, when it carries a port, its bare form too ([`hostmux.go:61-67`](../backend/cmd/server/hostmux.go)); on the request side it matches `r.Host` exactly, then bare ([`:75-84`](../backend/cmd/server/hostmux.go)). It then dispatches to the matching audience's chi.Mux — so `CLIENT_API_HOST=client.localhost` and `client.localhost:3000` behave the same. Each mux mounts its own `RequireAudience` middleware ([shared/middleware/audience.go](../backend/internal/shared/middleware/audience.go)) so a token issued for the wrong audience is rejected before any handler runs (defense in depth above per-route RBAC).

**Dev fallthrough**: when `ENV=development` an unmatched Host falls through to the operator mux, so `curl http://localhost:3000` keeps working without `/etc/hosts` gymnastics. In staging/prod an unmatched Host returns 421 Misdirected Request — the canonical signal that an HTTP/1.1 request reached a server that doesn't serve it. This closes the door on host-header smuggling against the Tier-1 console.

#### Client tier: the SPA and the client API must be same-site

`CLIENT_API_HOST` is not a free choice. Every client-tier cookie the backend mints
is `SameSite=Lax` with an **empty `Domain`** (host-only) — the refresh cookie
(`password_handler.go:522-535`, `utils/http.go:53-64`), the OAuth state cookie
(`oauth_state_binding.go:70,85`) and the device cookie
(`middleware/device.go:68-76`). A `SameSite=Lax` cookie is neither stored from nor
sent on a **cross-site** subresource request, and the client SPA reaches its API
exclusively through `fetch(..., {credentials: "include"})`.

`localhost` is not in the Public Suffix List, so Chromium's `SchemefulSite` falls
back to `scheme://host`: `client.localhost` and `api.localhost` are **different
sites**. The historical dev layout (SPA on `client.localhost:8081`, client API on
`api.localhost:3000`) therefore could never carry them — measured on Chrome 151,
client login succeeds and the refresh cookie is simply absent from the jar, so
`POST /v1/auth/client/refresh-cookie` answers `401 No refresh token provided`.
Moving only the API hostname to `client.localhost` makes the cookie appear.

Hence the dev defaults: SPA `http://client.localhost:8081`, client API
`http://client.localhost:3000`. **A port is not part of a site**, so the two share
a site while staying cross-*origin* — the CORS preflight and
`Access-Control-Allow-Credentials` are still on the path, which is what
`CLIENT_CORS_ORIGINS` is for. Neither cookie knob is an alternative:
`CLIENT_COOKIE_DOMAIN` cannot help (SameSite is computed from the request's site,
not from the cookie's `Domain`) and `COOKIE_SAME_SITE` is unread (above).

Staging and prod keep the three-host ADR-0003 split, because there the hosts *do*
share a registrable domain — `app.orkestra.cc` and `staging-api.orkestra.cc` are
both `orkestra.cc`, i.e. same-site. The rule is "same site", not "same host"; only
`*.localhost` forces the hostnames to coincide.

**Upgrading an existing dev checkout.** A `docker/.env` written before this change
carries the previous triple — `CLIENT_API_HOST=api.localhost`,
`CLIENT_API_URL=http://api.localhost:3000`,
`CLIENT_FRONTEND_URL=http://localhost:8081` — and an existing `.env` value always
wins over the compose default, so only the SPA moves: it is built with
`VITE_CLIENT_API_BASE`, which is **not** in `.env.example` and therefore takes the
new compose default `http://client.localhost:3000`, while the client mux is still
listening on `api.localhost`. In dev that is not a connection error — the
unmatched Host falls through to the operator mux (above), which mounts no
`/v1/auth/client/*` routes, so every client-tier call answers **404**. Migrate the
three keys by hand:

```bash
CLIENT_API_HOST=client.localhost
CLIENT_API_URL=http://client.localhost:3000
CLIENT_FRONTEND_URL=http://client.localhost:8081
```

**`scripts/env-validate.sh` refuses the un-migrated pairing.** With scheme and
port stripped and the hostname lowercased, `CLIENT_API_HOST`, `CLIENT_API_URL`
and `CLIENT_FRONTEND_URL` must resolve to the same **site** — each key compared
only when it is set. The operator twin is checked the same way: `VITE_API_URL`
against `FRONTEND_URL`.

"Site" is what a browser computes, because that is what decides whether the
cookie survives. Under `*.localhost`, which has no Public Suffix List entry, the
site is the **whole hostname** — `client.localhost` and `api.localhost` are
different sites, and the dev hostnames must therefore be identical. Everywhere
else it is the **last two labels**, so `staging.orkestra.cc` and
`staging-api.orkestra.cc` are one site and a real deployment passes untouched.
Those two labels are a deliberate eTLD+1 approximation: a shell script has no
PSL, so a `co.uk`-style suffix under-reports and the check can miss a genuine
cross-site pairing — it never invents one, which is the safe direction for
something that hard-stops a deploy. Ports cannot take part, because
`.env.example` and the wizard write these hosts bare while the compose defaults
write them ported. A `CLIENT_API_HOST` under the RFC 2606 `.invalid` TLD is how a
deployment says it has **no** client tier (staging uses
`client-disabled.invalid`); the client pairing is then skipped with a note.

Both groups are checked in **every** `ENV`, not only development, and a mismatch
is an **error**, not a warning, whose remediation is the three-key block above.

It runs from two places, with deliberately different severities:
`./orkestra.sh init` prints whatever the validator reported and carries on (the
wizard user is still mid-file), while `./orkestra.sh deploy` runs it in
**"Pre-deployment checks"** — ahead of the image build and every `docker compose`
command — and **aborts**. `--yes` skips confirmation prompts, never this. The
rule is pinned by `scripts/test-orkestra-helpers.sh`, which runs the validator
against a scratch `.env` and drives the deploy preflight with a stubbed `docker`
to prove it aborts having issued no compose command (spec §8 follow-up #16).

**The operator console is bound by the same condition**, and only its shipped
default satisfies it. It has no `OPERATOR_API_HOST`: the console SPA calls
whatever `VITE_API_URL` says (`docker-compose.dev.yml:205`, default
`http://localhost:3000`), with `credentials: 'include'` on every request
(`frontend-admin/src/store/api/baseApi.ts:295-297`). Opened at
`http://localhost:8080` — the shipped entry point, and the only hostname besides
`127.0.0.1` in the console dev server's allow-list
(`frontend-admin/vite.config.js:366-381`; `VITE_ADMIN_ALLOWED_HOSTS` is empty by
default) — origin and API are both `localhost`, hence same site. Open that same
console at `http://console.localhost:8080` while `VITE_API_URL` still points at
`http://localhost:3000` and the operator tier reproduces this bug exactly:
`POST /v1/auth/operator/refresh-cookie` becomes a cross-site credentialed
request and drops the `SameSite=Lax` cookie. **Both on `localhost`, or both on
`console.localhost` (which also needs `VITE_API_URL=http://console.localhost:3000`
and `console.localhost` in `VITE_ADMIN_ALLOWED_HOSTS`) — never one of each.**

**The shipped convention is `localhost` end to end** (spec §8 follow-up #13): the
console's origin (`FRONTEND_URL=http://localhost:8080`), the API its SPA calls
(`VITE_API_URL=http://localhost:3000`), the code fallbacks in
`frontend-admin/src/config/environment.ts` and `public/config.example.js`, and the
compiled OAuth callback defaults (`http://localhost:3000/v1/auth/oauth/…`) all name
one host, and `scripts/env-validate.sh` refuses a **mixed** pairing (either
convention passes; one of each does not). It costs no env key, no allow-list entry
and no host registration — `localhost:3000` reaches the operator mux through the
dev fallthrough above. `CONSOLE_HOST` keeps its `console.localhost:3000` default
and is what it has always been in practice, a staging/production knob: nothing
stops a contributor putting the console on `console.localhost` end to end, but the
docs, the defaults and the OAuth recipe all prescribe `localhost`.

**Per-audience env vars** (compose passes these through to the backend):

| Variable | Purpose | Default |
|---|---|---|
| `CONSOLE_HOST` | Hostname the operator mux answers on | `console.localhost:3000` (dev) / unset (prod, operator-set) |
| `CLIENT_API_HOST` | Hostname the client mux answers on. **Must be same-site with the client SPA's origin** — see "Client tier: the SPA and the client API must be same-site" above. A host under the RFC 2606 `.invalid` TLD (e.g. `client-disabled.invalid`) disables the client tier: no Host can ever match it, and `env-validate` skips the pairing check. | `client.localhost:3000` (dev) / unset (prod) |
| `OPERATOR_API_URL` | Operator API public origin (scheme + host, no path); fills `Server.Operator.PublicURL`. The llm module's Sign in with ChatGPT loopback mode (`siwc_mode=loopback_local`) builds its redirect from it and needs exactly `http://127.0.0.1:<port>`. A `HOST_BIND_ADDRESS` other than `0.0.0.0` / `127.0.0.1` makes loopback mode unreachable. | `http://127.0.0.1:${BACKEND_PORT:-3000}` (dev) / derived from `CONSOLE_HOST` when unset (prod) |
| `OPERATOR_CORS_ORIGINS` | CORS allowlist for operator mux | falls back to `CORS_ORIGINS` |
| `CLIENT_CORS_ORIGINS` | CORS allowlist for client mux | falls back to `CORS_ORIGINS` |
| `OPERATOR_RATE_LIMIT_REQUESTS_PER_MINUTE` / `_BURST` | Per-audience throttling | falls back to `RATE_LIMIT_*` |
| `CLIENT_RATE_LIMIT_REQUESTS_PER_MINUTE` / `_BURST` | Per-audience throttling | falls back to `RATE_LIMIT_*` |
| `OPERATOR_COOKIE_DOMAIN` | Refresh-cookie `Domain=` for operator-tier tokens (ADR-0003 PR-D D-9). | **empty / host-only** (dev — works on localhost, *.localhost, AND a LAN IP) / empty (prod, operator-set for cross-subdomain) |
| `CLIENT_COOKIE_DOMAIN` | Refresh-cookie `Domain=` for client-tier tokens. | **empty / host-only** (dev) / empty (prod, operator-set for cross-subdomain) |
| `OPERATOR_FRONTEND_URL` | Operator-tier SPA origin (`console.*`) used to build verify-email / reset-password links in transactional email. | falls back to `FRONTEND_URL` |
| `CLIENT_FRONTEND_URL` | Client-tier SPA origin (`app.*`) used to build verify-email / reset-password links for signups landing on the client API host. | falls back to `FRONTEND_URL` |
| `TRUSTED_PROXY_CIDRS` | Networks your reverse proxies live in. **Preferred** form — survives a topology change without a recount. | empty |
| `TRUSTED_PROXY_COUNT` | How many proxy hops sit in front of the backend. Used only when `TRUSTED_PROXY_CIDRS` is empty. | `0` (dev) / `2` (staging: Cloudflare → HAProxy) / `0` (prod — **set this before going live**) |
| `API_DOCS_ENABLED` | Serve `/docs` + `/openapi.json`. When off, huma's own spec routes (`/openapi.*`, `/openapi-3.0.*`, `/schemas/*`) answer 404 too. The spec is a complete route inventory and the docs page runs a third-party bundle on the API origin (the one holding the refresh cookie) — gate `/docs`, `/openapi*` and `/schemas/*` at the edge if you turn this on in prod. | `true` (dev) / `false` (staging, prod) |

**Trusted proxies are a security control, not a logging nicety.** `X-Forwarded-For` is an ordinary request header, so with no policy configured the backend ignores it entirely and attributes every request to its direct peer. Behind a proxy that means all callers collapse onto the proxy's address — they share one login rate-limit bucket, the operator IP allowlist matches nothing real, and geo-blocking sees the proxy's country. Set one of the two vars in any environment that terminates TLS somewhere other than the Go process. A production-like boot with neither set logs a startup warning; a malformed value is fatal at boot. Details in [backend/AGENTS.md](../backend/AGENTS.md#client-ip-resolution-trusted-proxies).

In production-like environments **set both `OPERATOR_COOKIE_DOMAIN` and `CLIENT_COOKIE_DOMAIN` explicitly** — leaving one empty mints that tier's cookie without a `Domain` attribute (scoped to the minting host), so each tier's session is confined to its own subdomain.

**JWT audience** (post PR-D): operator login mints `aud=operator`, client login mints `aud=client`; both issuance paths now exist. Each mux's `RequireAudience` gate rejects cross-audience tokens with `401 audience_mismatch`. The dev token endpoint accepts an `audience` field (`operator`|`client`) to mint a matching token for either surface — see `scripts/devtoken.sh --audience client`.

**Smoke test**:
```bash
# Operator surface (default — works via dev fallthrough or *.localhost):
curl -i http://console.localhost:3000/health
curl -i http://localhost:3000/health   # dev fallthrough → operator
# Client surface (post-PR-D registers per-tier auth + onboarding/subscriptions/payments):
curl -i http://client.localhost:3000/health
# 421 in non-dev when Host doesn't match (run with ENV=staging):
curl -i -H 'Host: example.com' http://localhost:3000/health

# Mint per-audience dev tokens (see scripts/devtoken.sh):
./scripts/devtoken.sh administrator                  # default — aud=operator
./scripts/devtoken.sh administrator --audience client  # aud=client (api.* surface)
```

### Port Mapping Strategy

Every published host port is an `.env` variable with a compose default. `scripts/init.sh` seeds a non-colliding block per stack on first run, so multiple stacks coexist without arithmetic baked into compose. Container-internal ports stay standard.

```
Infra (docker-compose.infra.yml) — one instance per stack, bound to
${INFRA_BIND_ADDRESS:-127.0.0.1} (loopback unless docker/.env says otherwise):
${MONGO_PORT:-27017}        → mongodb:27017
${REDIS_PORT:-6379}         → redis:6379
${RUSTFS_API_PORT:-9100}    → rustfs:9000    # S3 API — on HOST_BIND_ADDRESS (browser-facing via proxy)
${RUSTFS_CONSOLE_PORT:-9101}→ rustfs:9001    # admin console

App (docker-compose.dev.yml / docker-compose.staging.yml):
${BACKEND_PORT:-3000}         → backend:3000
${FRONTEND_PORT:-8080}        → frontend-admin:5173    # operator console (Vite)
${CLIENT_FRONTEND_PORT:-8081} → client-frontend:5173   # Tier-2 client SPA (Vite)

Production (docker-compose.prod.yml) — bound to ${HOST_BIND_ADDRESS:-127.0.0.1}:
${BACKEND_PORT:-3000}  → backend:3000
${FRONTEND_PORT:-8080} → frontend-admin:80   # Nginx static
```

`HOST_BIND_ADDRESS` defaults to `0.0.0.0` in dev (the compose default) and to `127.0.0.1` in prod: a production stack publishes nothing unless `docker/.env` says where. `scripts/env-validate.sh` warns when a production `.env` leaves either bind address at `0.0.0.0`. Inside the container the backend listens on `:$PORT`, every interface, by design (`cmd/server/main.go`: `Addr: fmt.Sprintf(":%s", cfg.Server.Port)`; no listen-address variable): exposure is the port mapping's job, not the process's. Do not add a bind-address setting to the backend to "close" it.

The observability overlay publishes its own block (Grafana, Prometheus, Loki, Tempo, OTel) — see the [observability section](#self-hosted-otel-stack-docker-composeobservabilityyml).

### Security & Secrets Management

**Environment File Security:**

```bash
# Ensure .env files are gitignored
echo ".env*" >> .gitignore
echo "!.env.example" >> .gitignore

# Encrypt production secrets (optional)
openssl enc -aes-256-cbc -salt -in .env.prod -out .env.prod.enc
openssl enc -aes-256-cbc -d -in .env.prod.enc -out .env.prod

# Use external secret management in production
# - HashiCorp Vault
# - AWS Secrets Manager
# - Kubernetes Secrets
```

### Container hardening

What `docker-compose.prod.yml` and `docker-compose.infra.yml` actually enforce (as opposed to aspire to):

| Service | `cap_drop` | `cap_add` | `read_only` | Why |
| --- | --- | --- | --- | --- |
| backend | ALL | — | yes (+ `tmpfs: /tmp`) | Listens on 3000, no socket, writes only to mounted volumes. Runs as `user: "1000:1000"` (like staging): the image's own `nonroot` uid 65532 cannot read the 0600 JWT private key `orkestra.sh` enforces on the deploy user's `docker/keys/` |
| frontend-admin | ALL | `CHOWN SETGID SETUID NET_BIND_SERVICE` | no | nginx master is root on :80 and drops workers to `nginx`; `10-write-config.sh` rewrites `config.js` inside the docroot at every start, so the rootfs must stay writable |
| mongodb | ALL | `CHOWN DAC_OVERRIDE SETGID SETUID` | no | `replica-entrypoint.sh` writes the keyfile into the `mongodb`-owned config volume as root, then `docker-entrypoint.sh` chowns and `gosu`s |
| redis, rustfs | ALL | — | no | Run on unprivileged ports, own their data dirs |
| qdrant | ALL | — | no | `-unprivileged` image (uid 1000, owns its `qdrant-data` volume); listens on 6333 inside `retrieval-net` only; API key required; web UI off (`QDRANT__SERVICE__ENABLE_STATIC_CONTENT=false`) |
| tei-embed, tei-rerank (+ seeds) | ALL | — | no | Bind :80 inside `retrieval-net` (verified under `userns-remap`); serving containers mount `tei-weights` **read-only**, seeds read-write; `mem_limit` set (8g / 9g, qdrant 2g) — `docker/tests/retrieval-hardening.test.sh` gates all of it |
| gotenberg | ALL | — | no | Listens on 3000 inside `pdf-net` only (no published port); hardening leans on network isolation + Chromium flags (deny-list, no JS, no private/public IP fetch) rather than a read-only rootfs — `docker/tests/gotenberg-hardening.test.sh` gates the flags and the network shape |
| cloudflared (profile `tunnel`) | ALL | — | yes | Outbound-only connections to the Cloudflare edge, metrics on its own loopback (`127.0.0.1:20241`), no published port; image user is non-root, routes directory mounted read-only (verified under `userns-remap` with `ingress validate`) — `docker/tests/cloudflare-tunnel.test.sh` gates the compose contract |

Every service also sets `security_opt: [no-new-privileges:true]`. The backend's mutable paths are named volumes (`backend-uploads`, `backend-logs`) rather than `./backend/*` binds, which used to appear as root-owned untracked files under `docker/`. `backend/Dockerfile` pre-creates both mount points `1777` so an empty named volume inherits a directory a non-root uid can write — Docker never chowns volumes for you.

**Adding a service**: start from `cap_drop: [ALL]` + `no-new-privileges`, bring it up, and add only the capability the failing syscall names — commenting *why* next to each `cap_add`. Prefer `read_only: true` + `tmpfs` for scratch paths; if the image's entrypoint writes into its own filesystem (as nginx does here), say so in the compose comment instead of silently leaving it writable.

**Follow-up**: `read_only` for frontend-admin needs `config.js` relocated out of the docroot (a `tmpfs` dir + an `alias` in the `location = /config.js` block of `frontend-admin/nginx.conf` and the Dockerfile's baked config) — tracked, not done.

**Still aspirational**: resource limits (only the retrieval overlay sets `mem_limit` today), Trivy scanning, a non-root `USER` in the backend's production stage (the DHI base picks the uid today).

## Environment Configuration

### Current Setup

The existing `.env` file contains development defaults. For production, create `.env.prod` with secure values.

### Development Environment Variables (`.env`)

```bash
# Infrastructure Ports
MONGO_PORT=27017              # Host port for MongoDB
REDIS_PORT=6379               # Host port for Redis

# Application Ports
BACKEND_PORT=3000             # Host port for backend API
FRONTEND_PORT=8080            # Host port for frontend

# MongoDB
MONGO_ROOT_USERNAME=admin
MONGO_ROOT_PASSWORD=<hex>     # generated by make init — compose refuses an empty value
MONGO_DATABASE=orkestra

# Redis
REDIS_PASSWORD=<hex>          # generated by make init — compose refuses an empty value

# JWT (Development defaults)
JWT_SECRET=dev-jwt-secret-key-change-in-production
JWT_REFRESH_SECRET=dev-jwt-refresh-secret-change-in-production
JWT_ACCESS_EXPIRY=15m
JWT_REFRESH_EXPIRY=7d

# URLs (Development)
FRONTEND_URL=http://localhost:8080
BACKEND_URL=http://localhost:3000
VITE_API_URL=http://localhost:3000
VITE_WS_URL=ws://localhost:3000

# Security (Development - relaxed)
CORS_ORIGINS=http://localhost:8080,http://localhost:5173
RATE_LIMIT_MAX=1000
RATE_LIMIT_WINDOW=1m

# OAuth (Development - optional)
GOOGLE_CLIENT_ID_DEV=your_dev_google_client_id
GOOGLE_CLIENT_SECRET_DEV=your_dev_google_secret
APPLE_CLIENT_ID_DEV=your_dev_apple_client_id
APPLE_TEAM_ID_DEV=your_dev_apple_team_id
APPLE_KEY_ID_DEV=your_dev_apple_key_id
APPLE_PRIVATE_KEY_DEV=your_dev_apple_private_key
```

### Production Environment Template (`.env.prod`)

```bash
# Database Credentials (CHANGE THESE)
MONGO_USERNAME=orkestra_prod_user
MONGO_PASSWORD=SECURE_MONGO_PASSWORD_HERE
MONGO_DATABASE=orkestra
REDIS_PASSWORD=SECURE_REDIS_PASSWORD_HERE

# JWT Configuration
JWT_SECRET=BASE64_ENCODED_SECRET_KEY_HERE
JWT_REFRESH_SECRET=BASE64_ENCODED_REFRESH_SECRET_HERE
JWT_ACCESS_EXPIRY=15m
JWT_REFRESH_EXPIRY=7d

# OAuth Credentials
GOOGLE_CLIENT_ID=your_production_google_client_id
GOOGLE_CLIENT_SECRET=your_production_google_client_secret
APPLE_CLIENT_ID=your_production_apple_client_id
APPLE_TEAM_ID=your_apple_team_id
APPLE_KEY_ID=your_apple_key_id
APPLE_PRIVATE_KEY=your_apple_private_key

# Production URLs
FRONTEND_URL=https://orkestra.cc
BACKEND_URL=https://api.orkestra.cc
WS_URL=wss://io.orkestra.cc
CORS_ORIGINS=https://orkestra.cc

# Security Settings
RATE_LIMIT_MAX=100
RATE_LIMIT_WINDOW=15m

# Email Configuration
SMTP_HOST=smtp.gmail.com
SMTP_PORT=587
SMTP_USER=your_email@gmail.com
SMTP_PASSWORD=your_app_password
SMTP_FROM=noreply@orkestra.cc

# AWS S3 Storage
S3_BUCKET=orkestra-prod-uploads
S3_REGION=us-east-1
AWS_ACCESS_KEY_ID=your_access_key
AWS_SECRET_ACCESS_KEY=your_secret_key
```

## Monitoring & Observability

### Self-hosted OTEL stack (docker-compose.observability.yml)

Phase 5.2 of the tenancy plan ships a self-hosted observability profile that layers on top of the dev/staging/prod stacks. After ADR-0005 Phase D, six containers, all public images pinned by tag and digest (bumped by the 2026-11 security audit; Promtail, end of life since 2026-03-02, replaced by Alloy). Every host port binds to `INFRA_BIND_ADDRESS` (default `127.0.0.1`); Grafana requires `GRAFANA_ADMIN_PASSWORD` (filled by `make init`) and keeps anonymous access off unless `GRAFANA_ANONYMOUS_ENABLED=true`:

| Service           | Image                                         | Host port | Purpose                                                                            |
| ----------------- | --------------------------------------------- | --------- | ---------------------------------------------------------------------------------- |
| **otel-collector**| `otel/opentelemetry-collector-contrib:0.163.2` | 4318 / 4317 | OTLP receiver; fans traces to Tempo, exposes collected metrics for Prometheus, OTLP logs to Loki's `/otlp` |
| **tempo**         | `grafana/tempo:2.10.10`                       | 3200        | Trace backend (local storage, 72 h retention)                                      |
| **prometheus**    | `prom/prometheus:v3.13.5`                     | 9090        | Metric scraper (15 d retention)                                                    |
| **loki**          | `grafana/loki:3.7.9`                          | 3100        | Log backend (filesystem store; 14 d info / 30 d warn+ via per-stream retention)   |
| **alloy**         | `grafana/alloy:v1.21.2`                       | —           | Log shipper (replaced Promtail); reads the stack's container logs via the Docker API, JSON-parses, ships to Loki (`alloy/config.alloy`) |
| **grafana**       | `grafana/grafana:13.2.5`                      | 3010        | UI; Tempo + Prometheus + Loki datasources auto-provisioned with cross-jumping; six dashboards under `Orkestra/` pre-loaded |

**Upgrading a host that ran the 2024 overlay** (Promtail, Tempo 2.4, Grafana 10):

- Add `GRAFANA_ADMIN_PASSWORD` to `docker/.env` (`openssl rand -hex 16`); `observability up` and every deploy of a stack whose overlay is running refuse an empty or placeholder value. The overlay is detected from its containers' Compose labels, so a missing password fails loudly instead of dropping the overlay from the deploy.
- `observability up` cleans up the leftovers once: it removes the retired `promtail` container and the `promtail-positions` volume, and when it finds them it chowns `tempo-data` to uid 10001 (Tempo 2.4 ran as root, so 2.10 would crash-loop on the old volume). Alloy starts without Promtail's positions: log lines younger than Loki's 168 h `reject_old_samples_max_age` may be ingested twice once.
- Grafana keeps the password stored in `grafana-data` at its first boot: on an install that started with `admin/admin`, run `docker exec <APP_NAME>-grafana-<ENV> grafana cli admin reset-admin-password "$GRAFANA_ADMIN_PASSWORD"`.

Boot it alongside the dev stack. Easiest path via `orkestra.sh`:

```bash
./orkestra.sh observability up      # CLI
./orkestra.sh                       # TUI → option 3 "Observability"
```

Or directly via docker compose — one project spanning all three files, named to match what `orkestra.sh` would use (`${APP_NAME}-${ENV}` from `docker/.env`, e.g. `orkestra-development`):

```bash
cd docker
export COMPOSE_PROJECT_NAME="${APP_NAME}-${ENV}"   # match docker/.env's APP_NAME + ENV
docker compose -f docker-compose.infra.yml -f docker-compose.dev.yml --env-file .env up -d
docker compose -f docker-compose.infra.yml -f docker-compose.dev.yml -f docker-compose.observability.yml --env-file .env up -d
```

The orkestra.sh launcher also exposes `observability {down,reset,status,info,logs}`. Observability is a **per-stack overlay** layered into the same `${STACK}` project (see [Multi-Stack Model](#multi-stack-model)) — `docker-compose.observability.yml` contains a partial `backend` override and is deliberately invalid as a standalone Compose project. The launcher validates the merged infra + app + overlay graph before acting and fails closed if that graph cannot be resolved. Lifecycle ownership is explicit: `down`/`reset` target only `otel-collector`, `tempo`, `prometheus`, `loki`, `alloy`, and `grafana`; reset removes only their five named data volumes. App and infra containers/volumes are never widened into an observability reset.

The base app compose files pass `LOKI_QUERY_URL` and `GRAFANA_URL` through with empty defaults, so the logging workspace degrades cleanly without the overlay. `observability up` applies the overlay's `LOKI_QUERY_URL=http://loki:3100` and default `GRAFANA_URL=http://localhost:3010` to an already-running backend through the valid merged graph; `down` and `reset` restore the app-only backend configuration. Later full-stack deploys retain the override while observability containers are active. Set `GRAFANA_URL` explicitly when the browser reaches Grafana through another hostname, scheme, or host port; it is a browser link, whereas the Loki URL remains internal to the stack network.

Point the backend at the collector by setting in `docker/.env`:

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
OTEL_TRACES_ENABLED=true
```

Restart the backend (`docker compose -f docker-compose.dev.yml restart backend`) and open:

- Grafana — http://localhost:3010 (admin / admin; anonymous Viewer access is enabled so shareable links work without login)
- Prometheus — http://localhost:9090
- Tempo — http://localhost:3200 (not meant for direct use; query via Grafana's Tempo datasource)
- Loki — http://localhost:3100 (not meant for direct use; query via Grafana's Loki datasource or the Explore tab)

Six pre-provisioned dashboards ship under the `Orkestra/` folder in Grafana (`docker/grafana/provisioning/dashboards/*.json`):

| Dashboard | Purpose | Primary signal sources |
| --- | --- | --- |
| **Service Overview** | Operator landing page — request rate, error %, p95 latency, log volume by level, top routes, recent error tail | Prometheus (Phase B histogram) + Loki |
| **HTTP RED** | Per-audience RED method with `audience`/`route` template variables; latency percentiles, status-class breakdown, top slow/heavy routes | Prometheus histogram |
| **Logs Explorer** | Log volume by level + by module, application log feed (filter by `module`+`level`), HTTP request feed (filter by `audience`+`level`). Split into two feeds because `module` and `audience` labels are mutually exclusive per stream | Loki |
| **Observability Pipeline Health** | Self-check for the trifecta: collector receiver/exporter rates, drops, failures, scrape target up/down, scrape duration | Prometheus (`otelcol_*` self-telemetry + `up`) |
| **Module Health Matrix** | Per-module log volume + ERROR count, rate by module over time, ADR-0001 Cedar/capability/entitlement panels (populate when those code paths fire) | Loki + Prometheus |
| **Tenant traces + logs** | Multi-tenant correlation surface. Takes a `tenant.id`, an optional tier filter, and an optional module name. The traces panel shows every span where the `TenantBaggage` middleware stamped the matching `tenant.id` attribute; the logs panels show every Loki entry where the structured JSON line carries the matching `tenant_id` or `module` field | Tempo + Loki |

All six cross-link by `trace_id` — clicking a span jumps to filtered Loki logs, and clicking `trace_id` in any log line jumps back to Tempo. Backing evidence: `backend/internal/shared/middleware/tenant_baggage.go`, `backend/internal/shared/middleware/request_logger.go` (ADR-0005 Phase A), and `backend/internal/shared/utils/per_module_level_handler.go` (ADR-0005 Phase C).

Phase 5.3 landed `/metrics` on the backend (`GET http://backend:3000/metrics`), scraped automatically by Prometheus. The handler is mounted on the `lanOpsHandler`, so a scrape against the `backend` service (`backend:3000` by service-name DNS within the stack's network) works without spoofing a Host header — Prometheus has no per-scrape Host override. The hostMux `opsPaths` allowlist (`/health`, `/ready`, `/metrics`) is the single source of truth for paths that escape the audience gate. Outside development no audience host serves `/metrics`: the operator and client hosts are internet-facing origins, and behind a tunnel or a proxy that forwards every path the endpoint would publish route templates, job names and auth counters (`mountOperatorMetrics`, `cmd/server/health.go`; `TestOperatorMetrics_OnTheOperatorHostInDevelopmentOnly`). In development the operator mux serves it too, because there the host mux sends an unmatched host to the operator mux before the ops handler. Four metric families ship today — Cedar shadow divergence, capability denial, entitlement projection lag, and (ADR-0005 Phase B) `orkestra_http_request_duration_seconds` — with the label schema frozen in [ADR-0002](../docs/adr/0002-metrics-label-schema.md). Disable the endpoint by setting `METRICS_ENABLED=false`.

Prometheus scrapes two endpoints on the OTel collector — `:8889` (the Prometheus exporter for OTLP-received customer metrics, populated only when a sender sets `OTEL_METRICS_ENABLED=true`) and `:8888` (the collector's own self-telemetry — `otelcol_receiver_*`, `otelcol_exporter_*`, `otelcol_processor_dropped_*`). The latter is what the Pipeline Health dashboard reads to surface drops, failures, and signal-throughput regressions.

The HTTP latency histogram is labelled `{audience, method, route, status_class}` (Chi route template, never raw path) and carries `trace_id` as a Prometheus exemplar. With Prometheus's `--enable-feature=exemplar-storage` and Grafana's "Prometheus → Tempo" datasource link, clicking a slow bucket jumps straight to the matching trace — no external correlation table.

[ADR-0005](../docs/adr/0005-observability-logging-tracing-metrics.md) (Phase C) adds per-module log levels. Set `LOG_LEVEL_<MODULE>=debug` for any module (e.g. `LOG_LEVEL_RAG=debug`, `LOG_LEVEL_BILLING=warn`) to override the global `LOG_LEVEL` for just that module — the registry auto-stamps `module=<name>` on every line emitted from a module's `deps.Logger`, and the slog handler gates by it. Unset overrides fall back to `LOG_LEVEL`.

[ADR-0005](../docs/adr/0005-observability-logging-tracing-metrics.md) (Phase A) replaced Chi's unstructured request logger with a structured one that emits one JSON line per request with `trace_id`, `span_id`, `tenant_id`, `tenant_kind`, `user_id`, `user_role`, `audience`, `request_id`, `method`, `path`, `status`, `duration_ms`, `bytes`, `remote`, `ua` (and `slow=true` when over threshold). Two process-scoped tunables, both safe to leave at the default:

- `LOG_HTTP_SKIP_PATHS` — comma list of exact paths to suppress (`/health,/ready,/metrics,/openapi.json` by default). When set, REPLACES the default list — include defaults explicitly to extend.
- `LOG_HTTP_SLOW_THRESHOLD_MS` — integer milliseconds; default `1000`. Slower requests get `slow=true` stamped so `{slow=true}` is a one-liner in Loki.

The request-log payload is **allowlist-only** by ADR contract — bodies, the `Authorization` header, and raw query strings never reach the log surface.

### Retrieval overlay (docker-compose.retrieval.yml)

Opt-in Qdrant + local inference for the core `retrieval` module (ADR-0023 D3, D4, D9). Operator guide (sizing, offline seeding, model inventory, benchmark, troubleshooting): [`docs/site/operating/retrieval-overlay.mdx`](../docs/site/operating/retrieval-overlay.mdx). Same overlay model as observability: layered into the stack's own `${STACK}` project, a partial `backend` override, **invalid as a standalone Compose file**.

| Service | Image (pinned by digest) | Networks | Notes |
| --- | --- | --- | --- |
| `qdrant` | `qdrant/qdrant:v1.20.2-unprivileged@sha256:f60765…5277` | `retrieval-net` | Volume `qdrant-data`; `QDRANT__SERVICE__API_KEY` from `QDRANT_API_KEY`; telemetry and web UI off; healthcheck via bash `/dev/tcp` on `/readyz` (the image has no curl/wget); `mem_limit ${QDRANT_MEM_LIMIT:-2g}` |
| `tei-embed` | `ghcr.io/huggingface/text-embeddings-inference:cpu-1.9.4@sha256:2538ea…c78d` (linux/amd64 only) | `retrieval-net` | `BAAI/bge-m3` @ `5617a9f…`, `--pooling cls`; `tei-weights:/data:ro`; `mem_limit ${TEI_EMBED_MEM_LIMIT:-8g}` |
| `tei-rerank` | same TEI image | `retrieval-net` | `BAAI/bge-reranker-v2-m3` @ `953dc6f…`; `tei-weights:/data:ro`; `mem_limit ${TEI_RERANK_MEM_LIMIT:-9g}` |
| `tei-embed-seed`, `tei-rerank-seed` | same image, command and volume as the serving twin | `retrieval-egress` only | Profile `retrieval-seed`, `restart: "no"`, `tei-weights:/data` read-write, healthcheck `start_period ${RETRIEVAL_SEED_TIMEOUT:-1800}s`; same `mem_limit` variable as the twin |
| `backend` (override) | — | adds `retrieval-net` | Sets `QDRANT_URL=http://qdrant:6333`, `QDRANT_API_KEY`, `RETRIEVAL_INFERENCE_ENDPOINTS` (two `local` endpoints, `embed` → `http://tei-embed:80`, `rerank` → `http://tei-rerank:80`, each naming its TEI's model and revision) and `RETRIEVAL_INFERENCE_API_KEY` |

Every TEI command carries `--auto-truncate`, `--payload-limit 16777216` (32 × 64 KiB inputs plus JSON escaping; the TEI default of 2 MB answers 413), `--max-batch-tokens ${TEI_MAX_BATCH_TOKENS:-2048}` and `--port 80`; `API_KEY` comes from `RETRIEVAL_INFERENCE_API_KEY`. Both keys are `${…:?}`: the overlay refuses to render without them, which is also how emptying them opts out.

**Seed vs serve (the egress rule).** Model weights come from huggingface.co, but a serving TEI processes tenant text and must have no egress (D9) — nor reach MongoDB/Redis on `default`. So the seeds, and only the seeds, fetch the weights over `retrieval-egress`; TEI is healthy only after it has loaded the model, so "seed healthy" means "weights complete". `orkestra.sh` runs them **one after the other** (embed, then rerank), each with its own `up -d --wait --wait-timeout` and removed as soon as it is healthy, and removes them on every path (success, failure of either, timeout, Ctrl-C, SIGTERM, SIGHUP: the trap covers `INT TERM HUP` and only sets a flag, so a signal sent to the script alone, e.g. by `timeout`, still ends the `up` after the cleanup with "Interrupted: …" and starts nothing) before starting the serving containers. Sequential on purpose: a re-run of `retrieval up` on a live overlay holds one seed next to the serving pair, a peak of ≈ 22 GiB (21.6 GiB `docker stats` sum over all retrieval containers, measured 2026-10-30: rerank seed 8.32 + tei-embed 6.37 + tei-rerank 6.82 GiB + qdrant) instead of ≈ 27 GB with both seeds, just inside the ≥ 24 GB guidance; a tight host runs `retrieval down` first. `HF_HUB_OFFLINE=1` on the serving containers is **declared intent only** — TEI 1.9.x does not read it; offline serving is guaranteed by `retrieval-net` being internal plus the cached weights under the pinned revision. Offline hosts import a seeded `tei-weights` volume and set `RETRIEVAL_SKIP_SEED=true`.

**TEI memory and logs (measured, keep).** `--max-batch-tokens` is the memory lever (embed ≈ 6.5 GB at 2048, 8.1 GB at 4096, 14.5 GB at 8192; rerank 7.0–7.7 GB at 2048; embed floor ≈ 6 GB even at 512, so 4g never works on CPU) and it also caps the max input length (the backend reads it from `/info`; chunks ≤ 1024 tokens at 2048). `--max-batch-requests` is not a knob (TEI forces 8 on ORT, 4 on candle). CPU rerank is slow (smoke run under contention: median 15.9 s per 20-candidate call, ~14 cores): interactive budgets need a GPU/external reranker or no rerank. TEI prints its parsed `Args`, **`api_key` included**, at INFO: every TEI service sets the literal `LOG_LEVEL: info,text_embeddings_router=warn,text_embeddings_router::http=info`. Never turn it into `${LOG_LEVEL}` (`docker/.env` carries `LOG_LEVEL=info` for the backend, which would bring the key line back, and Alloy would ship it to Loki); `RUST_LOG` has no effect on TEI 1.9.x. An external TEI needs the same filter. The reranker's offline start logs `Could not download …` WARNs and two ERRORs (`Model ONNX files not found`, `Could not start ORT backend`) before falling back to candle — expected.

**CLI** (`orkestra.sh`, section "Retrieval stack"):

```bash
./orkestra.sh retrieval up       # validate the merged graph, refuse REPLACE_WITH_* keys, seed one model at a time (unless RETRIEVAL_SKIP_SEED=true), start qdrant/tei-*, recreate the backend with the override
./orkestra.sh retrieval down     # rm -sf the 3 services + both seeds, recreate the backend without the override; volumes kept
./orkestra.sh retrieval status   # ps -a of the 3 services + both seeds (a leftover seed is flagged: it has egress; cleanup = retrieval down) + docker stats MemUsage against each limit (the sizing source)
./orkestra.sh retrieval info     # internal URLs, variable NAMES (never values), opt-out, offline notes
./orkestra.sh retrieval logs <svc> [-f] [-n N] [-t]   # one of the 5 services, through the merged stack files of THIS project
./orkestra.sh retrieval bench [flags]                 # = make retrieval-bench; backend running from the checkout only (dev, hot-reload staging)
```

- **One base `-f` list** (`compose_base_files`: infra + the ENV's app file + its overlays, `COMPOSE_OVERLAY_FILES`, empty in every ENV of this base) is used by `compose_stack`, which every compose command of the stack goes through, and by `stack_compose_files`, which adds observability and retrieval while their containers exist for every overlay's apply/restore. `deploy` adds the same active overlays to its `compose_stack` calls, the production rolling update of backend **and** admin frontend included, so changing one overlay never drops the other's backend override. Never pass a shell function other than `compose_stack` to `with_spinner`: `gum spin` cannot run one (a function takes the bash spinner instead), and that spinner's subshell loses any global the function sets, such as `STACK_COMPOSE_FILES`.
- Ownership is explicit (`RET_SERVICES`, `RET_SEED_SERVICES`, `RET_VOLUMES`): no project-wide `down`, no volume removal. After `down`, `docker volume rm <project>_tei-weights` is safe (`retrieval up` downloads it again); `<project>_qdrant-data` is the index and is **not rebuilt until delivery step 2** (Mongo keeps `retrieval_corpus_state` / `retrieval_tenant_progress`, so only items enqueued again are re-indexed) — see the operating page, which also has the backup recipe (`backup.sh` does not cover it).
- **Rotating a key or bumping a pin → `./orkestra.sh retrieval up`, never `deploy` alone**: a production `deploy` recreates only the backend (`--no-deps`), which then holds a key Qdrant/TEI do not know or declares a revision the running TEI does not serve; `retrieval up` re-seeds and recreates Qdrant, TEI and the backend together.
- `retrieval logs` does not go through `view_logs`: that would parse the overlay alone (invalid) and fall back to a host-wide label match, which on a shared host can read another stack's `qdrant`.
- **Order matters.** Opt out with `retrieval down` **first**, then empty `QDRANT_API_KEY` / `RETRIEVAL_INFERENCE_API_KEY` (without the keys the overlay cannot render, so `down` cannot run and the containers are stranded while a deploy unwires the backend). `./orkestra.sh stop --with-infra` leaves the overlay running (as it does observability): run `retrieval down` before it.

**Variables** (all optional, read from `docker/.env`; the shell wins): `QDRANT_API_KEY` and `RETRIEVAL_INFERENCE_API_KEY` (required by the overlay, `make init`), `QDRANT_MEM_LIMIT` (2g), `TEI_EMBED_MEM_LIMIT` (8g), `TEI_RERANK_MEM_LIMIT` (9g), `TEI_MAX_BATCH_TOKENS` (2048; raise the limits with it), `RETRIEVAL_SKIP_SEED` (false; `orkestra.sh` reads only an active line, never a commented stub), `RETRIEVAL_SEED_TIMEOUT` (1800 s **per seed**, they run one after the other; one value drives both the seeds' `start_period` and each seed's `up --wait` bound, validated as a positive integer before any compose call). A host for the defaults needs ≈ 19 GB of limits — plan ≥ 24 GB RAM free; a re-`up` on a live overlay peaks at ≈ 22 GiB, measured (see the seed paragraph).

**Hardening gate.** `docker/tests/retrieval-hardening.test.sh` (`make backend-retrieval-hardening`, part of `make ci-backend`; `backend.yml` path filters include the overlay) renders infra + each app file + the overlay with `--profile retrieval-seed` and fails unless: images are digest-pinned (Qdrant ≥ 1.20 `-unprivileged`, TEI `cpu-*`) and each seed runs its twin's image and command; no service publishes a port; every service has `no-new-privileges`, `cap_drop: ALL`, a healthcheck, the `orkestra.stack` label, a `container_name` and a `mem_limit`; serving services sit on `retrieval-net` only, seeds on `retrieval-egress` only, the backend on `default` + `pdf-net` + `retrieval-net`; the seeds' `start_period` follows `RETRIEVAL_SEED_TIMEOUT`; Qdrant, every TEI and the backend carry the keys; `tei-weights` is at `/data`, read-only when serving; `HF_HUB_OFFLINE` is on the serving side only; `--payload-limit` ≥ 13,000,000; `--max-batch-tokens` defaults to 2048; `LOG_LEVEL` is the literal filter (even with `LOG_LEVEL` exported) and no `RUST_LOG`; the default limits are 8g / 9g / 2g; the endpoints JSON names exactly the model and revision of each TEI command and the URL host/port of each service, with `boundary: local`; the base app files alone render retrieval empty or from `.env`; and the overlay refuses to render without either key. Renders run under `env -u` for the retrieval variables, so an exported developer shell cannot make it pass.

**Benchmark.** `make retrieval-bench` → `./orkestra.sh retrieval bench` → `docker compose … exec [-T] backend go run ./cmd/retrieval-bench -fixture internal/core/retrieval/bench/testdata/smoke-it-en.jsonl [flags]` (`-T` only when stdin or stdout is not a TTY: with a TTY, Ctrl-C reaches the bench, which then drops its scratch collection; without one the bench may keep running in the container, check with `docker top <app>-backend-<env>`); it checks Docker and the overlay file, needs the overlay up and refuses production (the image has no sources; the binary refuses `ENV=production` too). Before the `go run` it probes the container (`exec -T backend sh -c 'command -v go && test -f cmd/retrieval-bench/main.go'`, stdin closed) and dies when that fails, appending any Compose or Docker error: only a backend running from the checkout (development, the base's hot-reload staging) has the sources, and a fork's staging on the production image has none (the image ships Go but not the source tree, `go.mod` or the fixture, on a read-only root), whatever `ENV` says. See `backend/internal/core/retrieval/AGENTS.md` ("Benchmark (D14)").

**Out of scope here:** dev-slot wiring (one overlay per parallel worktree) lives in the octolabs-worktree kit, a separate repository.

### Legacy: External monitoring integrations

### External monitoring alternatives

For production environments, consider managed services instead of (or in addition to) the self-hosted stack above:

- **DataDog**: Comprehensive APM and infrastructure monitoring
- **New Relic**: Application performance monitoring
- **Prometheus + Grafana**: Self-hosted metrics and alerting
- **Cloud Provider Solutions**: AWS CloudWatch, GCP Operations, Azure Monitor

### Basic Health Checks

Container names below use the shipped defaults (`APP_NAME=orkestra`, `ENV=development`) as a worked example — substitute your own `${APP_NAME}-<svc>-${ENV}`, read from `docker/.env`.

```bash
# Check MongoDB health
docker exec orkestra-mongodb-development mongosh --eval "db.adminCommand('ping')"

# Check Redis health
docker exec orkestra-redis-development redis-cli ping

# Check Gotenberg health (PDF renderer sidecar) — no published port, pdf-net only
docker exec orkestra-gotenberg-development curl -fsS http://localhost:3000/health
# or, live reachability as the backend sees it (admin-only route — mint a dev
# token first, see scripts/devtoken.sh):
T=$(ORKESTRA_API_URL=http://localhost:3000 ./scripts/devtoken.sh administrator --quiet)
curl -H "Authorization: Bearer $T" http://localhost:3000/v1/admin/modules/health | jq '.platform'

# Check application health endpoints
curl http://localhost:3000/health  # Backend health
curl http://localhost:8080         # Frontend availability
```

## Backup & Restore

**Prefer `./backup.sh` / `./restore.sh` at the repo root** (documented in [scripts/AGENTS.md](../scripts/AGENTS.md) and [docs/site/operating/backup-and-restore.mdx](../docs/site/operating/backup-and-restore.mdx)) — they resolve the current stack's container/network names from `docker/.env` automatically. The manual snippets below are illustrative only; container names again use the `orkestra`/`development` worked example — substitute your own `${APP_NAME}-<svc>-${ENV}`.

### Manual Backup Commands

**MongoDB Backup:**

```bash
#!/bin/bash
# Create timestamped backup
TIMESTAMP=$(date +%Y%m%d_%H%M%S)
BACKUP_DIR="./backups/mongo_${TIMESTAMP}"

# Run mongodump
docker exec orkestra-mongodb-development mongodump \
  --uri="mongodb://admin:changeme@localhost:27017" \
  --out=/tmp/backup \
  --gzip

# Copy to host
docker cp orkestra-mongodb-development:/tmp/backup ${BACKUP_DIR}

# Upload to S3 (optional)
# aws s3 cp ${BACKUP_DIR} s3://orkestra-backups/mongo/${TIMESTAMP}/ --recursive
```

**Redis Backup:**

```bash
#!/bin/bash
# Force Redis to save current dataset
docker exec orkestra-redis-development redis-cli --pass changeme BGSAVE
sleep 5

# Copy RDB file
TIMESTAMP=$(date +%Y%m%d_%H%M%S)
docker cp orkestra-redis-development:/data/dump.rdb ./backups/redis_${TIMESTAMP}.rdb
```

### Restore Procedures

**MongoDB Restore:**

```bash
# Stop application services
docker compose -f docker-compose.dev.yml down    # Or prod.yml
docker compose -f docker-compose.prod.yml down

# Restore from backup
docker exec orkestra-mongodb-development mongorestore \
  --uri="mongodb://admin:changeme@localhost:27017" \
  --gzip \
  /path/to/backup/directory

# Restart services
docker compose -f docker-compose.dev.yml up -d   # Or prod.yml
docker compose -f docker-compose.prod.yml up -d
```

**Redis Restore:**

```bash
# Stop Redis
docker compose stop redis

# Copy backup file
docker cp ./backups/redis_backup.rdb orkestra-redis-development:/data/dump.rdb

# Start Redis
docker compose start redis
```

## Common Operations

### Service Management

```bash
# Navigate to docker directory first
cd docker

# Start infrastructure only (its own instance per stack — see Multi-Stack Model)
docker compose -f docker-compose.infra.yml up -d

# Start development environment
docker compose -f docker-compose.dev.yml up -d

# Start production environment
docker compose -f docker-compose.prod.yml --env-file .env.prod up -d

# View logs for specific services
docker compose -f docker-compose.dev.yml logs -f backend frontend-admin

# Restart a specific service
docker compose -f docker-compose.dev.yml restart backend

# Scale production backend
docker compose -f docker-compose.prod.yml up -d --scale backend=3

# Stop application services (keep infrastructure running)
docker compose -f docker-compose.dev.yml down
docker compose -f docker-compose.prod.yml down

# Stop infrastructure (when completely done)
docker compose -f docker-compose.infra.yml down
```

### Troubleshooting

```bash
# Check service health
docker compose ps

# View detailed logs
docker compose logs --tail=100 backend

# Execute commands in containers (container names are stack-namespaced —
# ${APP_NAME}-<svc>-${ENV}; worked example below is orkestra/development)
docker exec -it orkestra-backend-development sh
docker exec -it orkestra-mongodb-development mongosh

# Check network connectivity (${STACK}_default, e.g.:)
docker network inspect orkestra-development_default

# Monitor resource usage
docker stats
```

### Development Workflow

```bash
# Start infrastructure (once per development session)
docker compose -f docker-compose.infra.yml up -d

# Hot reload development (recommended)
docker compose -f docker-compose.dev.yml up -d

# Rebuild after Dockerfile changes
docker compose -f docker-compose.dev.yml up -d --build backend

# Clean rebuild (remove cache)
docker compose -f docker-compose.dev.yml build --no-cache backend

# Update dependencies and rebuild
docker compose -f docker-compose.dev.yml pull
```

## Log Management - CRITICAL FOR DEVELOPMENT

### 🚫 NEVER manually start servers

The backend and frontend run automatically in Docker with hot reload. **ALWAYS** use Docker Compose commands to check logs and status.

### ✅ Essential Logging Commands

#### Backend Server Logs

```bash
# View backend logs (MOST IMPORTANT - use this to check server status)
docker compose logs backend

# Follow backend logs in real-time (for debugging)
docker compose logs -f backend

# View recent backend logs with timestamps
docker compose logs -t --tail=50 backend

# Search backend logs for errors
docker compose logs backend | grep -i error
```

#### Frontend Logs

```bash
# View admin frontend logs (Tier-1 operator console)
docker compose logs frontend-admin

# Follow admin frontend logs in real-time
docker compose logs -f frontend-admin

# Frontend build errors
docker compose logs frontend-admin | grep -i error
```

#### Infrastructure Logs

```bash
# Database logs
docker compose -f docker-compose.infra.yml logs mongodb

# Cache logs
docker compose -f docker-compose.infra.yml logs redis

# All infrastructure logs
docker compose -f docker-compose.infra.yml logs
```

#### Service Status

```bash
# Check all service health
docker compose ps

# Check infrastructure status
docker compose -f docker-compose.infra.yml ps

# View resource usage
docker stats
```

### 🔄 Hot Reload Status

```bash
# Backend: AIR hot reload logs
docker compose logs backend | grep -i "watching\|building\|reload"

# Frontend: Vite HMR logs
docker compose logs frontend-admin | grep -i "hmr\|updated\|ready"
```

### 🚨 Troubleshooting

```bash
# Restart specific service (rarely needed)
docker compose restart backend

# Rebuild service after Dockerfile changes
docker compose up -d --build backend

# View complete container information (stack-namespaced name — worked
# example uses the shipped defaults, orkestra/development)
docker inspect orkestra-backend-development

# Access container shell for debugging (emergency only)
docker exec -it orkestra-backend-development sh
docker compose -f docker-compose.dev.yml up -d --build

# Quick restart of application services (keep infrastructure running)
docker compose -f docker-compose.dev.yml restart
```

## Security Best Practices

### Container Security

1. **Alpine base images** - Minimal attack surface
2. **Non-root users** - Run containers as unprivileged users
3. **Image scanning** - Use Trivy/Snyk for vulnerability scanning
4. **Resource limits** - CPU/memory limits to prevent DoS
5. **Read-only filesystems** - Mount as read-only where possible
6. **Secrets management** - Never hardcode secrets in images
7. **Network isolation** - Use custom bridge networks
8. **Regular updates** - Keep base images and dependencies current

### Production Security Checklist

- [ ] Change all default passwords in `.env.prod`
- [ ] Use strong, unique passwords (>20 characters)
- [ ] Enable Docker Content Trust for image signing
- [ ] Configure firewall rules (only expose necessary ports)
- [ ] Set up SSL certificates for Nginx
- [ ] Enable audit logging for containers
- [ ] Implement backup encryption
- [ ] Configure log rotation and retention
- [ ] Set up intrusion detection
- [ ] Regular security scanning

---

## Module-Specific Guidelines

- **Environment Separation**: Maintain clear separation between infrastructure and application services
- **Security**: Use secure defaults and environment-specific configurations
- **Scalability**: Design for horizontal scaling in production environments
- **Monitoring**: Implement comprehensive health checks and logging
- **Backup**: Ensure data persistence and backup strategies for databases
- **Documentation**: Maintain clear instructions for development and production setup

---

### Related Guides

- [Project Overview](../AGENTS.md) - System architecture and design principles
- [Backend Containerization](../backend/AGENTS.md) - Go API server configuration
- [Frontend Containerization](../frontend-admin/AGENTS.md) - React application setup
- [SDK package](../backend/pkg/sdk/AGENTS.md) - the Module contract a fork builds addons against
- [Deployment Scripts](../scripts/AGENTS.md) - Automation and deployment orchestration
