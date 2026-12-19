# Architecture Decision Records

Durable, dated records of architectural decisions that shape Orkestra. One file per decision. Numbered sequentially.

## Index

| # | Title | Status | Date |
|---|-------|--------|------|
| [0001](0001-unified-tenant-model.md) | Unified Tenant model for two-tier multi-tenancy | Accepted | 2026-04-18 |
| [0002](0002-metrics-label-schema.md) | Prometheus metric label schema | Accepted | 2026-04-20 |
| [0003](0003-three-audience-host-split.md) | Three-audience API host split (operator / client / service) | Accepted | 2026-04-30 |
| [0004](0004-external-services-integration.md) | External services integration framework | Proposed | 2026-05-14 |
| [0005](0005-observability-logging-tracing-metrics.md) | Observability — logging, tracing, metrics as core platform features | Accepted | 2026-05-16 |
| [0006](0006-collapse-to-core-only-base.md) | Collapse Orkestra to a core-only base; addons become per-fork responsibility | Accepted (amended by 0009, 0022) | 2026-06-01 |
| [0007](0007-per-addon-i18n-namespaces.md) | Per-addon i18n namespaces; addon translations never touch core locale files | Proposed | 2026-06-14 |
| [0008](0008-partition-openapi-spec-per-module.md) | Partition the OpenAPI spec per module so a fork's addons never collide with core | Proposed | 2026-06-14 |
| [0009](0009-core-compliance-module.md) | Re-home the compliance plane (audit + GDPR DSR) to core | Accepted (Phases 1–4 shipped; amended by 0023) | 2026-06-18 |
| [0010](0010-commons-fork-chain.md) | Two-level fork chain for multi-product operators (the commons pattern) | Accepted | 2026-07-04 |
| [0011](0011-object-storage-foundation.md) | Object-storage foundation (per-domain buckets, presigned upload, SDK seam) | Accepted | 2026-07-16 |
| [0012](0012-module-config-group-contract.md) | Module configuration group contract (data-driven settings rail) | Accepted | 2026-08-03 |
| [0014](0014-service-accounts-client-credentials.md) | Service accounts via OAuth2 client-credentials grant (Tier-1 user row, `aud: service`, admin REST lifecycle) | Accepted | 2026-08-18 |
| [0017](0017-session-lifetime-and-token-retention.md) | Absolute session lifetime, single-sourced token TTL, and auth retention | Accepted | 2026-08-21 |
| [0019](0019-notification-multi-sender.md) | Multi-sender email delivery (sender profiles, category routing, driver seam) | Accepted (amended by 0021) | 2026-08-26 |
| [0020](0020-bearer-only-require-auth.md) | RequireAuth is bearer-only; refresh-token rotation only through explicit refresh endpoints | Accepted | 2026-08-29 |
| [0021](0021-explicit-sender-selection.md) | Explicit per-send sender selection under operator policy | Accepted | 2026-09-11 |
| [0022](0022-core-llm-module.md) | Core `llm` module: credentials, models, grants, budget and gateway for language models | Accepted | 2026-10-10 |
| [0023](0023-core-retrieval-module.md) | Core `retrieval` module: hybrid search with local inference, principal-filtered visibility, durable erasure | Proposed | 2026-10-26 |
| [0024](0024-core-jobs-module.md) | Core `jobs` module: scheduled background work with a cluster lease, durable retries, run log and operator workspace | Accepted | 2026-11-08 |
| [0025](0025-refresh-token-cookie-only.md) | The refresh token leaves the server only in an HttpOnly `Set-Cookie`, for every client | Proposed | 2026-12-19 |

## Numbering across the fork chain

ADR numbers are a **single space shared by every repository in the fork chain**
([ADR-0010](0010-commons-fork-chain.md)). A downstream fork adds its own ADRs on
top of the ones it inherits, so a number this index skips is not free — it has
been claimed downstream, and reusing it here would collide on the next sync.

Before allocating a number, check the highest number in use across the chain, not
just the highest in this table. Gaps here (0013, 0015, 0016, 0018) are downstream ADRs
that upstream never sees.

## Format

Every ADR follows the shape:

- **Status** — Proposed / Accepted / Superseded-by-XXXX / Deprecated
- **Context** — what forced the decision
- **Decision** — what we chose
- **Consequences** — what changes, what we give up, what we enable
- **Alternatives considered** — rejected paths and why
