# Backend — Go Modular Server

Single Go binary, single Go module. 11 core modules (always loaded) and an **empty optional-module catalog** ([ADR-0006](../docs/adr/0006-collapse-to-core-only-base.md): core-only base — a fork adds its own optional modules in-tree). Slim `cmd/server/main.go` that wires infrastructure and delegates everything else to the module registry. Port 3000 inside the container.

## Stack

Go 1.27.5 | Huma v2 (OpenAPI-first) | MongoDB 8.0 | Redis 8.2 | Chi router | AIR hot-reload (Docker)

## Module System

Every module implements the `Module` interface from the Orkestra SDK
(`pkg/sdk/module/module.go` — see [`pkg/sdk/AGENTS.md`](pkg/sdk/AGENTS.md)
for the SDK boundary rules and [`../docs/onboarding/orkestra-sdk.md`](../docs/onboarding/orkestra-sdk.md)
for the new-developer walkthrough):

```go
// The whole of it. Everything else is an OPTIONAL sub-interface,
// discovered by type assertion — see pkg/sdk/module/module.go.
type Module interface {
    Name() string
    Category() ModuleCategory
    Init(deps *Dependencies) error
}
```

The optional sub-interfaces cover routes (`Routable`), lifecycle (`Startable`,
`Stoppable`, `HealthCheckable`), and declarations (`HasDependencies`,
`HasConfigSchema`, `HasConfigGroups`, `HasCollections`, `HasNavItems`,
`HasPermissions`, `HasCapabilities`, `HasServiceContracts`, `HasDisplayInfo`,
`HasDefaultEnabled`, `HasNotificationTemplates`, `HasInfraContainers`,
`HasPreflight`). In-tree modules embed `BaseModule`, which satisfies every one
with a default, so you override only what you need. **`Module` itself is
frozen** — it is the public SDK surface, so new capabilities arrive as new
sub-interfaces, never as extra methods here. Prose reference:
[`../docs/site/sdk/module-interface.mdx`](../docs/site/sdk/module-interface.mdx).

**Registration** (`cmd/server/catalog.go` + `catalog_<name>.go`): core modules (user → notification → tenant → authz → auth → navigation → logging → jobs → llm → retrieval → compliance) are always loaded — they live in `catalog.go`. The `optionalModules` map ships empty; a fork's optional module lives in its own `cmd/server/catalog_<name>.go` file and registers itself via `init()`. Every registered module compiles into the binary; runtime enable/disable is owned by the `module_configs` collection edited at `/admin/modules`. Optional modules are instantiated, initialized, and routed at boot — only enabled ones have `Start()` called. The admin API can enable/disable modules at runtime via `StartModule()`/`StopModule()` without restart; `Start` receives a context that lives as long as the module runs, not the admin request's, and the registry cancels it after `Stop` (rule in [`pkg/sdk/AGENTS.md`](pkg/sdk/AGENTS.md)). The registry topologically sorts by `Dependencies()` so producers init before consumers, auto-creates MongoDB collections with their declared indexes, seeds configs, collects nav items, and gates routes for disabled modules via `ModuleGate` middleware.

**First-boot seeding**: on a fresh install, `ConfigService.SeedFromModules` creates the `module_configs` document from each module's `ConfigSchema().EnvVar` and `EnabledByDefault`. Subsequent boots ignore env defaults; admin-set values in `module_configs` are authoritative. Subsequent boots also **backfill** any schema key an existing document lacks (a key the schema gained after the document was created) with its `EnvVar`/`Default` **when that fallback is non-empty** — present values, explicit empty strings included, are never touched, and a key whose fallback is empty stays absent because absence is meaningful to `GetRawValue` readers (ADR-0017: an absent `sessionAbsoluteTTL` is the default cap, a present empty one disables it). The backfilled key names are logged at INFO. So a runtime read never has to guess a default for a key the document was created without. (ADR-0006 removed the `ORKESTRA_PROFILE` minimal/full seeding — with an empty catalog there is nothing to pre-enable.) Documents for modules **no longer compiled into the binary** (addons a fork removed, or anything left over from the ADR-0006 core-only collapse on an upgraded environment) are treated as **orphans**: `GetAllConfigs` / `ModuleStatusJSON` filter them out of the admin listing so the `/admin/modules` UI only ever shows registered modules. The orphan documents are *not* deleted — they stay in the collection (recoverable, secrets intact); they are simply not served.

Container builds: `Dockerfile` produces a single image. CI builds once per push and publishes `ghcr.io/<repo>/backend:latest` and `ghcr.io/<repo>/backend:<sha>` — no profile matrix, no build tags.

**Cross-module communication**: modules discover each other through the `ServiceRegistry` (typed key-value store). Consumer modules import interfaces from `pkg/sdk/iface/` — never import another module's `services/` or `repository/` package.

**Runtime config**: `ModuleConfigService` stores module state in MongoDB (`module_configs` collection), cached in Redis (30s TTL). Secrets encrypted with AES-256-GCM. Each module supports named config environments (production/sandbox) stored as nested maps in the same document. Admin API at `GET/PATCH /v1/admin/modules`, with per-environment endpoints at `/v1/admin/modules/{name}/environments/{env}` and `PUT /v1/admin/modules/{name}/active-environment`. Every mutation is a single compare-and-swap `UpdateOne` on `configRevision` (stale → `409 module.config_revision_stale`) validated on the target profile's snapshot, and is audited (`module.config.*`, key names only) through the compliance sink.

**Module infrastructure containers** (extension seam, unused by the core base): a module that needs an external service can declare it via `InfraContainers() []InfraContainerSpec` on the `Module` interface, and `shared/container.Manager` will create/start it (via the Docker Go SDK over the host socket) before `Start()` and stop it after `Stop()`. No core module declares any, so ADR-0006 removed the `/var/run/docker.sock` mount + `CONTAINER_CONTROL_ENABLED` from the compose files. A fork that adds a module needing managed infra (the removed `agents`→`orkestra-hindsight` and `graph`→`orkestra-memgraph` worked this way) builds with `-tags docker_infra` (the default build compiles a no-op manager and no Docker SDK), re-adds the socket mount and sets `CONTAINER_CONTROL_ENABLED=true`; the Docker advisories to re-assess first are in `.vulncheck-allowlist.txt`.

**Startup reliability**: `NewMongoConnection` and `NewRedisConnection` (in `internal/shared/database/`) retry with exponential backoff (up to 20 attempts, 500ms → 5s) to wait out first-boot auth races — container servers start accepting TCP before SCRAM user / `--requirepass` provisioning completes. The Mongo readiness probe uses `ListDatabaseNames`, not `Ping`, because `Ping` bypasses the auth path and can pass prematurely. `ensureCollection` in the registry also retries transient Mongo errors (pool cleared, `AuthenticationFailed` code 18) because the driver's background monitoring connections re-authenticate for several seconds after the main client succeeds. If you see `Transient mongo error, retrying` at debug level during startup, that's this mechanism working as intended.

## Project Structure

```
backend/
├── cmd/
│   ├── server/                     # The binary
│   │   ├── main.go                 # Boot, register modules, start
│   │   ├── catalog.go              # Core module catalog + empty optionalModules
│   │   └── catalog_<name>.go       # (none in the base) one per fork-added module
│   ├── migrations/                 # One-shot data migrations (0002, 0003)
│   └── retrieval-bench/            # ADR-0023 D14 benchmark CLI (make retrieval-bench; imports retrieval/engine and llm/installation by documented exception)
├── internal/
│   ├── core/                       # Always loaded (init order: user → notification → tenant → authz → auth → navigation → logging → jobs → llm → retrieval → compliance)
│   │   ├── user/                   # User CRUD, roles, documents
│   │   ├── notification/           # Email delivery, templates, preferences, unsubscribe
│   │   ├── tenant/                 # Orgs + memberships (two-tier tenancy)
│   │   ├── authz/                  # Permissions, roles, Cedar policy engine
│   │   ├── auth/                   # Email/password + OAuth 2.1, JWT, sessions, RBAC
│   │   ├── navigation/             # Dynamic menu from module NavItems
│   │   ├── logging/                # Runtime log-level admin (ADR-0005 Phase F)
│   │   ├── llm/                    # LLM credentials, models, grants, gateway (ADR-0022)
│   │   ├── retrieval/              # Corpora, hybrid search, Qdrant engine driver (ADR-0023)
│   │   └── compliance/             # Audit trail + GDPR DSR, KMS, legal hold, policy engine (ADR-0009)
│   │   # internal/addons/ does not exist in the base — a fork adds it
│   ├── shared/                     # Backend-internal infrastructure
│   │   ├── config/                 # App configuration
│   │   ├── database/               # MongoDB, Redis connections
│   │   ├── middleware/             # Auth, JWT validator, rate limiting
│   │   ├── blob/                   # S3-compatible object storage (avatars)
│   │   ├── openapiauth/            # OpenAPI.com OAuth-token minter (in-tree helper)
│   │   ├── container/              # Docker SDK manager for module InfraContainers()
│   │   ├── setup/                  # First-install wizard endpoints (/v1/setup/*)
│   │   ├── systeminit/             # Two-phase bootstrap: first-admin sentinel + setup-finalization saga (system_init collection)
│   │   ├── ownerrepo/              # Polymorphic-owner scope helpers
│   │   ├── telemetry/ geoip/ errcode/ errors/ types/ utils/
│   └── testkit/                    # Test helpers for auth identity + context
├── pkg/
│   └── sdk/                        # In-tree SDK package (Module, registry, iface, …)
├── tools/
│   ├── tenantscope/                # Static analyzer: enforces tenantrepo use (CI gate)
│   ├── policycoverage/             # Static analyzer: permission ↔ route ↔ Cedar coverage (CI gate)
│   └── piiscan/                    # Static analyzer: subject-PII collection ⇒ PIIProducer (CI gate, ADR-0009)
├── openapi/enterprise.json         # Committed OpenAPI spec (make openapi-dump)
├── Dockerfile                      # Multi-stage: dev (AIR) / production
└── go.mod                          # Single module — pkg/sdk + everything else
```

Each module follows: `module.go` → `handlers/` → `services/` → `repository/` → `models/`

## Adding a New Module

1. Create `internal/addons/yourmodule/module.go` implementing the `Module` interface
2. Create `cmd/server/catalog_yourmodule.go` with a single `init()` that registers `optionalModules["yourmodule"] = func() module.Module { return yourmodule.NewModule() }` (the registry auto-sorts by `Dependencies()`)
3. Declare `Collections()` for auto-created MongoDB collections + indexes
4. Declare `NavItems()` for sidebar entries (group, icon, path, minRole)
5. Declare `ConfigSchema()` for admin-configurable fields
   - Optionally declare `ConfigGroups()` to give the admin settings page a
     sectioned rail instead of one flat form. Omit it and the form stays flat —
     that is a supported end state, not a gap.
6. Declare `Dependencies()` if your module needs other modules to init first
7. Use `pkg/sdk/iface` interfaces for cross-module deps — add new interfaces there if needed
8. Use `deps.Services.Register(key, impl)` to expose services to other modules

Users enable the module via the admin UI at `/admin/modules` (takes effect immediately, no restart needed). For first boot of a fresh install, the module's `ConfigSchema().EnvVar` fields seed the initial `module_configs` document from the host environment, and its `EnabledByDefault` decides the initial enabled state — see [docker/AGENTS.md](../docker/AGENTS.md) for the env-var-vs-admin-UI split.

## API Endpoints

- **`/docs`** — Interactive API documentation (Scalar; bundle pinned by version + SRI, same-origin CSP). **Development only by default** — see `API_DOCS_ENABLED` below
- **`/openapi.json`** — Auto-generated OpenAPI 3.1 spec. Same gate as `/docs`
- **`/v1/admin/modules`** — Module management (administrator only)
- **`/v1/admin/modules/{name}/environments/{env}`** — Per-environment config CRUD
- **`/v1/admin/modules/{name}/active-environment`** — Switch active environment
- **`/v1/admin/modules/health`** — Per-module health checks

OpenAPI specs are auto-generated by Huma v2 — add endpoints with `huma.Register()` and they appear in `/docs` after restart.

**`API_DOCS_ENABLED`** (`cmd/server/docs.go`, `shared/config`): `/docs` and `/openapi.json` are registered only when this is true — default `true` in `development`, `false` in `staging`/`production`. Off means off for huma's built-in copies as well: every `humachi.New(r, ri.APIConfig)` registers `/openapi.json`, `/openapi.yaml`, `/openapi-3.0.*` and `/schemas/{schema}` from the shared config, so `setupMiddleware` mounts `denySpecRoutes` on both audience muxes when the flag is false and those paths answer 404 (`TestSpecRoutes_NotServedWhenAPIDocsAreDisabled`). The `$schema` links in response bodies stay as they are; they resolve only where the docs are on. The document is a complete route inventory, and the docs page executes a third-party bundle on the API origin, which is the origin that carries the HttpOnly refresh cookie — so a production-like stack that opts in must also gate `/docs`, `/openapi*` and `/schemas/*` at the edge (Cloudflare Access, IP allowlist). `make openapi-dump` / `OPENAPI_DUMP` read the in-memory document and are unaffected. The page's CSP allows exactly one script (the pinned Scalar bundle) and `connect-src 'self'`; bumping Scalar means updating `scalarScriptURL` and `scalarScriptSRI` together (recipe in the file), and `TestDocsPage_IsNotAScriptSinkOnTheAPIOrigin` fails on any loosening.

### Canonical spec for docs.orkestra.cc

`backend/openapi/enterprise.json` is the **canonical OpenAPI document** consumed by [docs.orkestra.cc](https://docs.orkestra.cc) (rendered under `/api` via `docusaurus-plugin-openapi-docs`). It is **committed**, **regenerated by `make openapi-dump`**, and **gated by `make openapi-check`** in `ci-backend`.

When you change routes, regenerate before committing:

```bash
# from backend/
(cd ../docker && docker compose -f docker-compose.infra.yml up -d)   # if not already running
make openapi-dump                                                     # writes openapi/enterprise.json
git add openapi/enterprise.json
```

The dump runs the full enterprise build (`cmd/server` with default tags) with `OPENAPI_DUMP=1` set, which serializes `huma.API.OpenAPI()` to disk and exits before binding any listener. Module Init runs against an isolated Mongo namespace (`orkestra_openapi_dump`) and Redis DB index `15`, so dev/staging data is never touched. Both `operatorAPI` and `clientAPI` share a single in-memory OpenAPI document (the audience split lives at the mux/host level today), so one file covers both surfaces.

## Error-code contract

Admin-facing handlers return a stable `code` field alongside the human-fallback `detail` so frontends can localize the user-visible string without coupling to the handler's English text. Codes follow `<module>.<situation>` in **snake_case** — the module owns its namespace, the situation names the failure semantically (not the HTTP status). Codes live in `internal/shared/errcode/codes.go` as `const` strings and are covered by a golden-file contract test (`codes_test.go`) that snapshots every const name + value against an AST-parsed inventory of the file — a silent rename or value drift fails CI loudly.

Return a code-bearing failure with the typed builders:

```go
return nil, errcode.Conflict(errcode.AuthEmailInUse, "Email already in use")
// → 409 {"status":409,"title":"Conflict","detail":"Email already in use","code":"auth.email_in_use"}
```

Builders cover the common statuses (`BadRequest`, `Unauthorized`, `Forbidden`, `NotFound`, `Conflict`, `UnprocessableEntity`, `TooManyRequests`, `ServiceUnavailable`, `Internal`); `errcode.New(status, code, detail)` exists for one-offs. `TooManyRequests` is the one builder that composes with `WithHeader` in practice — a 429 without `Retry-After` gives the caller nothing to act on, so every emitter chains `.WithHeader("Retry-After", "<seconds>")`. `FeatureNotConfigured(code, detail)` builds the same 503 body as `ServiceUnavailable` but opts in as an *expected* unavailability (an optional feature the installation has deliberately left unconfigured), which the request logger grades WARN; never use it for a fault that breaks a core flow (`auth.jwt_not_configured` stays `ServiceUnavailable`). Handlers not yet migrated keep returning `huma.ErrorXxx` text-only — the frontend falls back to `detail` when `code` is missing.

Examples:

- `auth.email_in_use` — `POST /v1/users` rejected because the email is already registered (409). Worked example, in `user_handler.go`.
- `auth.too_many_attempts` — 429; an attempt counter reached its threshold inside its window, or the account carries an unexpired durable lock. Always carries `Retry-After` (integer seconds, never below 1).
- `billing.invoice_not_found` — SDI invoice UUID lookup miss (404). Future.
- `authz.permission_denied` — Cedar policy refused the action (403). Future.

See [`../docs/archive/frontend-admin-i18n.md`](../docs/archive/frontend-admin-i18n.md) (Phase 2) for the rollout. Until a handler is migrated, do not invent a code for it from the frontend — read it off the response or fall back to `detail`.

`make ci-backend` runs the **errquality** analyzer over `internal/`: a client-facing error may not pass `err.Error()` as its detail (R1), may not use a detail that repeats the status code — "Request failed", "Failed" — (R2), and may not return a 4xx from the `default:` branch of an `errors.Is` switch (R3), because an error the handler cannot name is the server's fault, not the caller's. Pre-existing violations are frozen in `tools/errquality/baseline.txt` and burned down per module; a genuine exception carries `//errquality:allow <reason>`.

**5xx bodies carry no wrapped error outside development.** Huma serialises every error passed to `huma.ErrorNNN(msg, err)` into `errors[].message` as `err.Error()`, and a bare error returned from a handler is wrapped as a 500 whose detail is that text — so a Redis or Mongo outage used to answer anonymous callers with dial errors naming hosts and ports. `shared/errors.HumaErrorDetailPolicy` is a response transformer installed once on the shared `huma.Config` in `cmd/server/main.go` (so both audience surfaces and every module sub-router inherit it): on a production-like deployment it withholds the `errors[]` items of any error model with status ≥ 500 and logs them at WARN with the operation id and path; the handler's own `detail` survives. 4xx bodies and Huma's 422 validation errors are untouched — they are written for the caller — and in development the wrapped error stays in the body. It replaces nothing the errquality rules ask for: R1 still forbids `err.Error()` as a *detail*; this covers the `errors[]` channel the rule does not see. Pinned by `shared/errors/huma_error_policy_test.go`.

## Dev Tokens (LOCAL DEVELOPMENT ONLY)

```bash
./scripts/devtoken.sh developer                       # Generate operator-aud token
./scripts/devtoken.sh admin --quiet                   # Token only (for piping)
./scripts/devtoken.sh operator --curl                 # Ready-to-use curl command
./scripts/devtoken.sh administrator --audience client # ADR-0003 PR-D — mint aud=client for api.*
```

Roles (highest to lowest): `super_admin` > `administrator` > `developer` > `manager` > `operator` > `guest`.

Audiences (ADR-0003 PR-D D-10): `operator` (default, hits `console.*`) or `client` (hits `api.*`). Both surfaces' `RequireAudience` gates reject cross-audience tokens with `401 audience_mismatch`.

Creates synthetic users (no DB writes).

**`POST /dev/token` is an unauthenticated endpoint that mints a signed `super_admin` JWT to anyone who can reach it.** It is therefore gated on `IsProductionLike()` — it does not exist in **production *or* staging**, only in development. (It used to be gated on `IsProduction()` alone, which left it live and anonymous on internet-reachable staging hosts.) The gate is enforced twice: `cmd/server/main.go` skips the wiring, and `devtoken.Handler.RegisterRoutes` refuses to register regardless of what the caller passes.

Token lifetime is **not** caller-controllable: the `JWTProvider` seam mints with the deployment's access-token TTL (`JWT_ACCESS_TOKEN_EXPIRY`, or the admin-managed `accessTokenTTL`). Sending an `expiry` field returns 400 — previously it was accepted, range-checked, echoed back in `expiresAt`/`expiresIn`, and then ignored, so callers were told a lifetime the token did not have. `scripts/devtoken.sh` no longer has `--expiry`.

## Browser-issued cookies

Orkestra sets three cookies, all HttpOnly. None is readable by script.

| Cookie | Set by | Lifetime | Purpose |
|---|---|---|---|
| `orkestra_cookie` (default; `COOKIE_NAME_REFRESH`, else `COOKIE_NAME_PREFIX` + `cookie`) | login / refresh | 7d | The refresh token. The only credential cookie; the SPA holds the access token in memory. |
| `orkestra_did` (default; `DEVICE_COOKIE_NAME`, else `COOKIE_NAME_PREFIX` + `did`) | `shared/middleware.DeviceMiddleware` on first sight of a browser | 1y | Server-minted random device identifier. **Not a credential** — it identifies a device, it does not authenticate one. Replaces the old MD5-of-headers id, which any caller could reproduce. Native apps send `X-Device-ID` instead. `Secure` follows `COOKIE_SECURE` like the session cookies (behind a TLS-terminating proxy the request itself is plain HTTP). |
| `orkestra_oauth_state` (default; `COOKIE_NAME_PREFIX` + `oauth_state`) | OAuth start endpoints | 10m | Per-flow CSRF nonce that binds an OAuth callback to the browser that started it. Cleared on callback. |

## Client IP resolution (trusted proxies)

`X-Forwarded-For` and friends are ordinary request headers — anyone can send them. Header interpretation therefore happens in exactly one place, `shared/middleware.RealIP`, which applies the deployment's trusted-proxy policy, rewrites `r.RemoteAddr` with the result, and deletes the forwarding headers so nothing downstream can re-derive a spoofed value. `utils.GetClientIP(r)` reads `RemoteAddr` and nothing else.

**Do not reintroduce header parsing anywhere else.** The single chokepoint is what makes the policy enforceable; four controls depend on it: the operator IP allow/blocklist (`shared/middleware/ip_gate.go`), the login geo-block (`geoBlockCountries`), the per-IP login rate limiter / lockout bucket, and the IP stamped on every audit + security event.

| Env var | Meaning |
|---|---|
| `TRUSTED_PROXY_CIDRS` | Networks our own reverse proxies live in. **Preferred** — survives a topology change without a recount. Hops are skipped right-to-left while they fall inside these networks. |
| `TRUSTED_PROXY_COUNT` | How many proxy hops sit in front of the backend. Used when `TRUSTED_PROXY_CIDRS` is empty. |

Both unset = **trust nothing**: forwarding headers are ignored and every request is attributed to its direct peer. That is the correct default for local dev and a deliberately fail-closed one elsewhere — but it is *wrong* behind a load balancer or CDN, where it collapses every caller onto the proxy's address and into a single rate-limit bucket. A production-like boot with no policy configured logs a startup warning. A malformed policy is fatal at boot rather than silently degrading to "trust nothing".

Chi's `middleware.RealIP` must **not** be used — it trusts the leftmost XFF entry unconditionally.

## Development

All services run in Docker. Never start the server manually. Two workflows depending on what you need:

**Full dev stack (Chainguard hardened images, AIR hot reload):**
```bash
cd docker
docker compose -f docker-compose.infra.yml up -d
docker compose -f docker-compose.dev.yml up -d
docker compose logs -f backend
```

The dev backend builds `docker/Dockerfile.dev-backend` (golang:alpine, AIR pre-baked; a fork with a Chainguard subscription overrides the base via the `GO_BASE` build-arg). One infra base + one app file per environment (`docker-compose.{dev,staging,prod}.yml`), plus opt-in `docker-compose.observability.yml` and `docker-compose.retrieval.yml` overlays — ADR-0006 removed the `minimal`/`full` runtime-profile compose files. The retrieval overlay (Qdrant + two TEI servers on the internal `retrieval-net`, ADR-0023) is what `cmd/retrieval-bench` measures: `make retrieval-bench` runs it with `go run` inside the dev/staging backend container (see [`internal/core/retrieval/AGENTS.md`](internal/core/retrieval/AGENTS.md#benchmark-d14)).

**WSL2 caveat**: AIR doesn't detect file changes on Windows mounts. Rebuild manually (container names are stack-namespaced — `${APP_NAME}-<svc>-${ENV}`; example below uses the shipped defaults, **not necessarily your stack** — read yours from `docker/.env`, see [docker/AGENTS.md](../docker/AGENTS.md#multi-stack-model)):
```bash
docker exec orkestra-backend-development go build -o /app/tmp/main ./cmd/server/
docker restart orkestra-backend-development
```

**Log level**: controlled by `LOG_LEVEL` env var — `debug` (dev), `info` (staging), `warn` (prod).

**Structured request logger** (ADR-0005 Phase A): every HTTP request produces one JSON line via `shared/middleware.RequestLogger` (mounted outermost on each audience mux after `RequestID` + `RealIP`). The payload is **allowlist-only** — never log bodies, headers, or raw query strings; module code uses `slog.InfoContext(ctx, "msg", slog.String(...))` so `trace_id` / `span_id` correlate to the same request automatically via `shared/utils.TraceContextHandler`. Level: 5xx → ERROR, 4xx → WARN, except a 503 built with `errcode.FeatureNotConfigured` — an explicit opt-in for an optional feature the installation has deliberately left unconfigured — → WARN; the `errors.RecordErrorCode()` Huma transformer records that opt-in via `ctxauth.RequestAnnotations.MarkExpectedUnavailable`. The code is never pattern-matched: a deployment fault such as `auth.jwt_not_configured` uses plain `errcode.ServiceUnavailable` and stays ERROR. Tunables: `LOG_HTTP_SKIP_PATHS` (default `/health,/ready,/metrics,/openapi.json`), `LOG_HTTP_SLOW_THRESHOLD_MS` (default `1000`).

**HTTP latency histogram** (ADR-0005 Phase B): the same middleware observes `orkestra_http_request_duration_seconds` on `metrics.Default()` after each request, labelled `{audience, method, route, status_class}` with the Chi route template (never raw path) and `trace_id` as a Prometheus exemplar. Streaming endpoints (paths ending `/stream`) are intentionally excluded so SSE lifetime doesn't pollute API p99. The histogram is wired by the `setupMiddleware` call sites — modules don't need to register anything.

**Per-module log levels** (ADR-0005 Phase C): every line emitted via `deps.Logger` is auto-stamped with `module=<name>` by the module registry (`pkg/sdk/module/registry.go::depsFor`). Set `LOG_LEVEL_<MODULE>=debug` (e.g. `LOG_LEVEL_RAG=debug`) to widen one module's level without affecting the global `LOG_LEVEL` — the `shared/utils.PerModuleLevelHandler` reads these at boot and gates `Enabled` accordingly. Bare `slog.Info(...)` outside the module pipeline still uses the global threshold.

**OTLP logs fanout** (ADR-0005 Phase E): set `OTEL_LOGS_ENABLED=true` + `OTEL_EXPORTER_OTLP_ENDPOINT=…` to fan every log record out to an OTLP backend (collector → Loki/Tempo, or a vendor like Honeycomb/Datadog/Grafana Cloud/Axiom). `telemetry.InitLogs` builds the exporter + `LoggerProvider`; `shared/utils.FanoutHandler` tees stdout + OTLP so stdout stays the source of truth.

**Runtime logging operations** (ADR-0005 Phase F): the `logging` core module (`internal/core/logging/`) owns the `log_levels` Mongo collection and nine Tier-1 operations under `/v1/admin/observability/log-levels`: read, atomic permanent apply, legacy global/module set/unset/reset, temporary diagnostic start/stop, and a bounded POST log preview. Every route requires `system.modules.admin`. The operator UI lives at `/admin/modules/logging?section=overview|levels|diagnostics|logs`; the former `/admin/observability/log-levels` URL is redirect-only. The slog handler's `LevelResolver` is hot-swapped at boot to a Mongo-authoritative live resolver. Writes use document `revision` CAS, permanent drafts use a separate `permanentRevision`, and a two-second refresh bounds cross-replica staleness while keeping every log read lock-free. Env vars (`LOG_LEVEL`, `LOG_LEVEL_<MODULE>`) seed boot defaults; a persisted document takes precedence.

## Rules

- **Read the module's own AGENTS.md** before modifying it — all eleven core modules (`user`, `notification`, `tenant`, `authz`, `auth`, `navigation`, `logging`, `jobs`, `llm`, `retrieval`, `compliance`) have one under `internal/core/<name>/`. Each also has a published page under [`../docs/site/modules/core/`](../docs/site/modules/core/) — the AGENTS.md is the contract, the page is the reference; **update both** when you change a module.
- **New background work uses `module.HasJobs`** — return `[]jobs.Definition` (schedule, timeout, retry) from the module and let the `jobs` core module run it; never start a `time.NewTicker` loop in `Start()`. It gives the job a cluster lease (at most one run in progress, so the body must be idempotent), durable retries, a run log, metrics and the `/admin/modules/jobs` console. Contract and example: [`internal/core/jobs/AGENTS.md`](internal/core/jobs/AGENTS.md). Existing tickers migrate in their own PRs
- **Every collection gets a tenant purge decision (`module.HasTenantPurge`)** — a module that declares collections returns a `module.TenantPurgeSpec` from `TenantPurge()`: each collection is either in `Delete` (rows whose named field equals the purged tenant's UUID are deleted on a hard purge, never on archive) or in `Exempt` with the reason it survives (no tenant key, a register kept on purpose, or erased by another named path). The registry turns every declaration into one `iface.TenantPurgeHooks` hook after `InitAll`; `cmd/server/tenant_purge_guard_test.go` fails on a collection with no decision, and `cmd/server/tenant_purge_e2e_test.go` purges a tenant across every module and checks another tenant's rows stay identical. `cmd/server/tenant_purge_guard_test.go` also requires every `Delete` field to be a key of a declared index on that collection (or to state why not in `PurgeTarget.Unindexed`), so a misspelt field cannot make the purge delete nothing. **Legal hold:** every `Delete` collection either lists in `LegalHoldOwners` every field through which its rows name a platform user — the person's own data (owner, grantee, recipient) and the trace of what they did (`createdBy`, `updatedBy`, `resolvedBy`, …); a dotted path reaches into sub-documents and arrays — or states in `HoldFree` why they name none (ids only, a module's contacts who are not platform users, addresses). While one user the tenant's rows name is under legal hold, or the holds cannot be read, all of the module's rows of the tenant are kept and the hook fails; the users are read among the rows the collection's `Delete` field matches. The guard fails on a `Delete` collection in neither, on an owner field whose segments are not bson fields of the module's sources, and on a module field that reads like a user reference (`…By`, `…UserUuid`, `operatorUuid`, …) that no owner names and `userRefNotAHoldOwner` does not excuse. That last check works per module, not per collection: a field name declared on one collection covers the same name on every other collection of the module, so a new user field on a `HoldFree` collection is caught only when its name is new to the module — declare it by hand; `cmd/server/tenant_purge_legal_hold_test.go` holds the field-by-field inventory and proves each one keeps its module. A module whose own hook erases data outside its spec (retrieval) calls `module.CheckLegalHolds` first. An optional `Precheck` does the same for any other condition. Files in object storage and data in external services are not covered.
- **Use the module system** — don't add routes or init logic directly to main.go
- **Use `pkg/sdk/iface`** for cross-module deps — never import another module's services package from module.go
- **Validate all inputs**, implement RBAC on every endpoint, never expose secrets in responses
- **MongoDB indexes** — declare them in `Collections()`, don't create them manually
- **Vulnerability allowlist** — `backend/.vulncheck-allowlist.txt` lists upstream-unfixed reachable CVEs accepted by `make backend-vulncheck` (and the Backend CI workflow). Each entry must be re-evaluated when the relevant dependency is bumped.
