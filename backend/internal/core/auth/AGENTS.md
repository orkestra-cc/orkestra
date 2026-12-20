# Module: Auth — Email/password + OAuth 2.1, JWT, sessions

_Path: `/backend/internal/core/auth`_
_Parent: [../AGENTS.md](../AGENTS.md)_

[← Core](../AGENTS.md) | [☰ Backend](../../../AGENTS.md) | [Root](../../../../AGENTS.md)

## Purpose

Owns every flow that turns an external credential (email+password, OAuth code, Apple/Google ID token, refresh cookie) into a signed access token plus a tracked session. Manages refresh-token rotation, device-bound sessions, email verification tokens, password reset tokens, and the OAuth state machine.

Does not own user profile data (delegates to `iface.UserProvider`), org membership (delegates to `iface.TenantProvider`), permission evaluation (delegates to `iface.AuthzProvider`), or email delivery (delegates to `iface.NotificationSender`).

## What it owns

| File | Purpose |
|---|---|
| `module.go` | Module wiring — repos, providers, JWT, OAuth factory, password service, handlers |
| `maintenance.go` | `Start`/`Stop` plus the elected, adaptive-cadence refresh-token retention sweep (ADR-0017 D7) |
| `handlers/auth_handler.go` | OAuth initiate/callback endpoints, mobile ID-token routes, logout, refresh |
| `handlers/oauth_callback_flow.go` | The ONE web-callback implementation (`completeOAuthCallback`): trust before destination, strict provider resolution from one config read, per-provider `oauthExchange` closures, inline completion for operator/legacy flows, one-shot relay for client-tier flows; `HandleOAuthRelayCompleteHTTP` (client host); the four `Handle*CallbackHTTP` wrappers are thin |
| `handlers/oauth_callback_redirect.go` | The closed SPA callback contract — the ONLY file that may build `/auth/callback` or `/user/security` URLs; per-tier `spaURL()`, allowlisted codes, MFA in the fragment, relay destination, `Referrer-Policy: no-referrer`; policed by `TestCallbackURLBuilders_StructuralScan` |
| `services/oauth_provider_usability.go` | `ProviderStructurallyConfigured` (pure), `OAuthWebProviderUsable` / `UsableWebProviders` (strict, one read), `OAuthResolver` interface |
| `handlers/password_handler.go` | Register, login, verify email, forgot/reset/change password, and operator-only initial-password enrollment |
| `handlers/admin_user_auth_handler.go` | Operator-side admin endpoints under `/v1/admin/users/{id}/...` — auth-methods aggregator, send-password-reset, resend-verification, oauth unlink. Inline error mapping translates the typed service errors to 404 / 409 with body codes |
| `handlers/self_user_auth_handler.go` | Self-service endpoints under `/v1/auth/{tier}/me/...` — auth-methods aggregator, session list/revoke, OAuth self-unlink. Drives the operator-tier `/user/security` page; mirrors the admin handler's structure with self-action allowed |
| `services/auth_service.go` | OAuth orchestration, provider linking, token pair issuance, auth-methods aggregator (`GetUserAuthMethods`), admin OAuth unlink (`AdminUnlinkOAuth`) + self-service unlink (`SelfUnlinkOAuth`) sharing a `wouldLockOutOAuthUnlink` lockout helper that counts **usable** credentials (`usableProvidersForLinks` + the `SetProviderUsability` seam), session list / revoke methods with three-step revocation (refresh tokens → session doc → Redis sid) |
| `services/password_auth_service.go` | Password register/login/verify/reset/change; `Login`, `ChangePassword` and `ConfirmPasswordWithSecurity` all lock through the `AttemptCounter` scopes (see "Attempt counters" below) — this service has no `RateLimiter` dependency at all (H-1, Task 11) |
| `services/password_service.go` | Argon2id hashing + policy validation |
| `services/jwt_service.go` | RS256 JWT signing, validation, membership embedding |
| `services/oauth_provider_factory.go` | Factory for Google / Apple / Discord / GitHub providers |
| `services/oauth_config_resolver.go` | Reads live provider configs from `ModuleConfigService` on every OAuth request |
| `services/oauth_state_service.go` | Redis-backed OAuth state/nonce with 10-minute TTL |
| `services/risk_assessment_service.go` | Device-fingerprint + IP risk scoring |
| `repository/auth_repository.go` | Legacy shared repository, mainly for account/link lookups |
| `repository/auth_session_repository.go` | Device session documents |
| `repository/refresh_token_repository.go` | Hashed refresh tokens + rotation lineage |
| `repository/oauth_provider_repository.go` | `operator_oauth_providers` / `client_oauth_providers` — provider-side lookup (provider + providerID → user); per-tier constructors only after D-8 |
| `repository/email_token_repository.go` | Single-use verification + reset tokens |
| `models/*.go` | `OAuthProvider`, `RefreshToken`, `AuthSession`, `EmailToken`, `SecurityEvent`, collection-name constants |
| `services/pin_auth_service.go` | PIN sign-in: credential management (admin + self), device enrollment codes and the device registry, `Login`; reuses the tier's `PasswordAuthService` for token issuance, lockout pairs and audit. See "PIN sign-in" below |
| `services/pin_policy.go`, `services/pin_enrollment_codes.go` | PIN policy accessors and bounds; the Redis one-time enrollment code store (`GET` + `GETDEL`, hashes only) and its in-memory stand-in |
| `handlers/pin_handler.go`, `pin_wiring.go` | PIN routes for both tiers and both admin surfaces; per-tier wiring and route gates |
| `repository/pin_device_repository.go` | `operator_pin_devices` / `client_pin_devices` |
| `utils/redirect_validation.go` | Redirect-URL allowlist check (the PKCE helpers live in `internal/shared/utils/pkce.go`, shared with the llm module) |

## MongoDB collections

Declared in `module.go::Collections()`. Collection name constants live in `models/collections.go` (and `models/email_token.go` for email tokens). After ADR-0003 PR-D D-8 every PII-bearing auth collection is split per audience tier — operator-tier rows live in `operator_*`, client-tier rows in `client_*`. The legacy single-tier `auth_*` collections were removed by D-8.

| Collection | Indexes | TTL |
|---|---|---|
| `operator_oauth_providers` / `client_oauth_providers` | compound `(userUuid, provider)` unique; **ordered unique `(provider, providerId)` = `provider_1_providerId_1`** (one identity, one owner — spec §4.8 D32 item 1; on an existing install it is **migration 0010** that creates it, `ensureCollections` being create-only and non-fatal; `Start` verifies it, see "One OAuth identity, one owner" under Key invariants). Rows carry `unlinkedAt` (a tombstone, *read* from this release, written from the next) | — |
| `operator_refresh_tokens` / `client_refresh_tokens` | `uuid` unique, `userUuid`, `familyId`, `token` (the sha256 every refresh entry point looks up by — non-unique; uniqueness is the M-9 follow-up, and `GetByTokenAny` orders active rows first so a legacy duplicate resolves to the live successor) | — (application sweep, not a TTL index: bounded per-cycle progress and backlog telemetry are required for the first cleanup of an upgraded install, and a TTL index provides neither) |
| `operator_refresh_token_families` / `client_refresh_token_families` | `familyId` unique, `expiresAt` | Yes — absolute expiry is the latest token expiry in the family (with a 24h minimum fallback), so the non-PII replay fence survives every refresh token it protects |
| `operator_sessions` / `client_sessions` | `uuid` unique, `expiresAt` (TTL via ExpireAt) | Yes — `expiresAt` is the 90-day retention deadline (`models.AuthSessionRetention`) |
| `auth_security_events` | (none declared) | — — single non-tier-split (audit log keyed on userUUID alone) |
| `operator_email_tokens` / `client_email_tokens` | `uuid` unique, `tokenHash` unique, `userUuid`, `expiresAt` **TTL 24h** | Yes |
| `operator_mfa_factors` / `client_mfa_factors` | `uuid` unique, compound `(userUuid, type)` unique | — — one row per (user, factor type). The `webauthn` row carries an embedded `webauthnCredentials[]` array (zero-or-many passkeys per user) |
| `auth_device_trust` | `uuid` unique, `(userUuid, deviceId)`, `trustedUntil` (TTL via ExpireAt) | Yes — single non-tier-split (grant follows the user record) |
| `operator_pin_devices` / `client_pin_devices` | `uuid` unique, ordered unique `(userUuid, deviceId)` | — one row per (user, device); a re-enrollment replaces the secret. Deleted with the PIN and on GDPR erasure |
| `service_account_credentials` | `uuid` unique, `clientId` unique, `userUuid` | — single non-tier-split (service accounts are an operator-surface-only concept, not a per-audience one — see "Service accounts" below) |

Email tokens, device-trust grants, refresh-family replay fences, and sessions have TTL indexes. Refresh-token rows and MFA factor rows are rotated/invalidated explicitly in the service layer.

> **Zero-`expiresAt` rows are excluded structurally, not by runbook.** A session document with a zero `expiresAt` serialises as a year-1 BSON date, so a bare TTL index would delete it **immediately** — an irreversible delete of a session that has not expired at all. The write path has always set the field, but "should not happen" is not sufficient warrant for that. Both session TTL indexes therefore carry a partial filter (`module.go`'s `sessionRetentionPartialFilter`):
>
> ```
> {expiresAt: {$gt: ISODate("2000-01-01")}}
> ```
>
> A row below that floor is simply not in the index, so Mongo's TTL monitor never considers it. Any deadline this code writes is `now + AuthSessionRetention`, decades above the floor, so no legitimate row is excluded. Pinned by `TestSessionTTLIndexExcludesZeroExpiry` — including that the spec never asks for `Sparse` and `PartialFilter` together, which Mongo rejects outright.
>
> Counting such rows before a deploy is still a **recommended sanity check** — a non-zero count means something upstream is writing sessions without a deadline, and those rows will now accumulate forever rather than being reaped:
>
> ```
> db.operator_sessions.countDocuments({expiresAt: {$lt: ISODate("2000-01-01")}})
> db.client_sessions.countDocuments({expiresAt: {$lt: ISODate("2000-01-01")}})
> ```
>
> It is **no longer a deploy blocker**: a non-zero count is a bug to chase, not a reason to hold the release, because the index can no longer delete those rows.
>
> **Upgrading an environment that already built the un-filtered index:** adding `partialFilterExpression` to an existing index is not an in-place change — Mongo keys the index by name, so `createIndex` with different options on the same keys fails rather than rebuilding. Observed verbatim (both collections):
>
> ```
> Failed to ensure collection ... module=auth collection=operator_sessions
> error="create indexes for \"operator_sessions\": (IndexKeySpecsConflict) An
> existing index has the same name as the requested index. ...
> Requested index: { ... partialFilterExpression: { expiresAt: { $gt: new Date(946684800000) } } },
> existing index: { v: 2, key: { expiresAt: 1 }, name: \"expiresAt_1\", expireAfterSeconds: 0 }"
> ```
>
> `ensureCollections` logs at WARN and continues (index creation is deliberately non-fatal), so boot succeeds with the **old, unfiltered index still live** — i.e. still able to delete a zero-`expiresAt` row. Drop it once and let the next boot rebuild it:
>
> ```
> db.operator_sessions.dropIndex("expiresAt_1")
> db.client_sessions.dropIndex("expiresAt_1")
> ```
>
> Until that is done the pre-flight count above is still the only guard, so run it first. Grep boot logs for `IndexKeySpecsConflict` to tell the two states apart.

## Dependencies

- **Modules** (`module.go:31`): `user`, `notification`, `tenant`, `authz`. All four are listed so the topological sort boots them first.
- **Required services** (`module.go:32-34`): `ServiceUserService`, `ServiceTenantProvider`. Panics if missing — both are core.
- **Optional services** (`module.go:35-37`): `ServiceNotificationSender`. Graceful degradation: signup and password-reset mail endpoints still mount, but when `RequireEmailVerification=true` signup returns 503 unless the notifier is configured.
- **Provides** (`module.go:38-45`): `ServiceAuthService`, `ServiceJWTService`, `ServicePasswordService`, `ServicePasswordAuthService`.
- **Permissions contributed**: `auth.self` (edit your own password/sessions), `auth.mfa.self` (manage your own MFA factors), `system.users.mfa_reset` (admin reset of another user's MFA), `system.users.password_reset` (admin: send a password-reset email to another user), `system.users.email_verify_resend` (admin: resend the email-verification message), `system.users.oauth_unlink` (admin: unlink an OAuth identity from another user), `auth.pin_login` (may hold a PIN and sign in with it — checked by the PIN service at global scope and on the self set / enrollment-code routes; granted to `operator` by name in `SeedSystemRoles`). The four `system.users.*` keys back the operator-side admin user-auth surface (`/v1/admin/users/{userId}/...`); each gates exactly one route so the audit trail and any future RBAC tweaks stay per-action.

## Lifecycle

`Init` is where every moving part gets wired:

1. **Repositories**: auth, OAuth provider, refresh token, auth session, email token.
2. **OAuth provider factory**: constructed with an **empty** config map. Provider configs are resolved per-request by `OAuthConfigResolver` from the live `module_configs` document, then passed to `factory.CreateProvider(p, cfg)` through the override parameter. No provider state is pinned at boot — rotating a secret at `/admin/modules` takes effect on the next OAuth request.
3. **OAuth config resolver**: `NewOAuthConfigResolver(deps.ConfigService)`. It reads the current `module_configs` document on each OAuth request, so edits made in `/admin/modules` take effect without a service restart.
4. **JWT service**: loaded with the `AUTH_JWT_PRIVATE_KEY` / `AUTH_JWT_PUBLIC_KEY` pair, then has `SetTenantProvider(...)` called on it so every future `GenerateAccessToken` embeds the caller's current org memberships. The **operator-audience** JWT service additionally gets `SetDefaultTenantProvider(...)` called on it, wiring `iface.DefaultTenantProvider` (the tenant module's platform-default Tier-1 pointer, PR 3) from `module.ServiceDefaultTenantProvider` — optional (`module.GetTyped`, not `MustGetTyped`), since a missing key must not block auth boot. The **service-audience** and **client-audience** JWT services deliberately do NOT get this call — see the "Tenant fallback selection" invariant below.
5. **OAuth state service**: Redis-backed state/nonce store, 10-minute TTL.
6. **Auth service**: the orchestrator for OAuth flows.
7. **Password service**: argon2id hasher with HIBP policy validation (`services/password_service.go`).
8. **Password auth service**: register/login/verify/reset/change flows, wired to the optional notification sender and the Redis `AttemptCounter` — `Login`, `ChangePassword` and `ConfirmPasswordWithSecurity` all lock through it now. `PasswordAuthConfig` no longer carries a `RateLimiter` field — Task 11 (H-1) deleted `module.go`'s `rateLimiter` instance along with every field that threaded it through `tier_bundle.go` into this service; see "Attempt counters" below for what replaced it.
9. **Handlers**: OAuth, password, MFA, and WebAuthn handlers, each constructed twice (operator + client) and stamped with the matching tier's cookie domain at construction time (`cfg.Auth.Cookie.OperatorDomain` / `ClientDomain`; an empty value mints the cookie without a `Domain` attribute, scoped to the minting host). The shared `Cookie.Name` + `Cookie.Secure` are still process-scoped.
10. **Register services** under `ServiceAuthService`, `ServiceJWTService`, `ServicePasswordService`, `ServicePasswordAuthService`, plus the per-tier keys (`ServiceOperator{AuthService,PasswordAuthService,JWTService}` / `ServiceClient{...}`) that audience-aware consumers (dev token generator, future tier-specific addons) request directly.

`Start` / `Stop` are implemented in `maintenance.go` — they own the refresh-token retention sweep (see "Refresh-token retention is an elected, self-draining sweep" under Key invariants) **and** the `MailDispatcher`'s worker pool (see "Mail dispatcher" under Runtime configuration below), unconditionally and ahead of the sweep's own lease/tier checks. `Start` **never returns an error**: `auth` is a core module, so `ModuleRegistry.StartAll` would hand that error to `main.go`'s `log.Fatalf` and a degraded Redis would refuse to boot the platform. Every recoverable condition — no lease, no tiers, Redis unreachable — returns nil and skips maintenance; leadership is acquired inside the goroutine, after `Start` has returned. `HealthCheck` is implemented in `maintenance.go` since D32: it answers **degraded** (an error naming migration 0010) while `oauthIndexMissing` is set — see "One OAuth identity, one owner" under Key invariants — and nil otherwise.

No seeding — there are no default accounts or default tokens. The first user is created by whichever external flow gets there first (setup wizard, OAuth signup, password register); all three race through the same `ClaimFirstAdmin` sentinel, operator tier only (spec §4.7 D30), and on an install upgraded from before the sentinel existed `Start` backfills it for the oldest existing super_admin (D31, see Key invariants).

## Runtime configuration

OAuth provider settings are admin-managed through `ConfigSchema()` — stored in `module_configs`, secrets encrypted at rest with AES-256-GCM, editable at `/admin/modules`, and resolved live per OAuth request. Env vars are the **seed source** only: on first boot the registry populates the document from the `EnvVar` field on each schema entry, and after that the document is authoritative. Non-OAuth settings (JWT keys, cookies, feature toggles) still live in `cfg *config.Config` because they're process-scoped and must not rotate at runtime.

### Configuration groups (`ConfigGroups()`)

`auth` declares an 11-key group tree via `ConfigGroups()` — 7 top-level groups
(`registration`, `login`, `password`, `mfa`, `oauth`, `antiabuse`, `sessions`) plus
`oauth.google` / `oauth.apple` / `oauth.github` / `oauth.discord` nested under `oauth`
(`Parent: "oauth"`). It is the largest configuration surface in the base — 67
`ConfigField` entries — and is the first (and so far only) module to actually render
the settings page's sectioned rail rather than the plain-form degradation path. This is
the shape a contributor adding a field to `ConfigSchema()` must keep valid:

- Every `ConfigField.Group` must name one of the 11 declared keys. `Group` used to be a
  human-readable display label; it is now a `ConfigGroup.Key` — the panel heading and
  description are pulled from the matching `ConfigGroup.Label`/`Description` (and, once
  resolved through i18n, from `moduleConfig.auth.groups.<key>.label`/`.desc` in the
  locale bundles).
- A provider credential field (one of the 19 fields under `oauth.google` / `oauth.apple` /
  `oauth.github` / `oauth.discord`) needs `DependsOnMatch: "any"` plus a `DependsOn` pair
  naming that **same** provider's own two toggles — `{provider}EnabledAdmin` and
  `{provider}EnabledClient` — each with `In: ["true"]`. It must be `"any"`, not the
  default `"all"`: the field has to appear as soon as *either* audience surface enables
  the provider, and an AND gate would stay hidden until both toggles are on — wrong the
  moment an operator enables a provider on only one surface.
- The 8 provider-enable toggles themselves (`{provider}Enabled{Admin,Client}`) are
  **never** gated by a `DependsOn` — they live directly in the `oauth` parent group with
  no conditions. Gating a toggle on anything, including itself, would make that provider
  permanently unrecoverable through the admin UI: there would be no visible control left
  to switch it back on.
- `cmd/server/config_declarations_test.go` runs `module.ValidateConfigDeclarations` over
  every module compiled into the binary, `auth` included. A `Group` that doesn't resolve
  to a declared key, a `DependsOn.Key` that doesn't resolve to a field of the same
  module, an unknown `DependsOnMatch` value, or a `DependsOnMatch` set with no
  `DependsOn` to combine — all of these **fail the build**, rather than silently
  rendering a phantom rail entry.
- `auth`'s own `config_groups_test.go` goes further than "does it validate": it pins the
  exact field count per group (`TestConfigGroups_FieldCountPerGroup`), the exact
  `DependsOn` condition set and `DependsOnMatch` on every one of the 19 provider
  credentials (`TestProviderCredentials_HiddenUntilEitherSurfaceEnabled`), and that all 8
  toggles stay ungated (`TestProviderToggles_NeverGated`). Moving a field to a different
  group, or changing its gating, will fail one of these tests by design — update the
  count map / gating assertions **deliberately** alongside the change, not by
  reflexively editing numbers until the suite goes green.

### Admin-managed (ConfigSchema, per-provider)

Schema keys below are what handlers and the resolver look up. The `EnvVar` column is the one-time seed source — once the document exists, editing the env var has no effect without a wipe.

#### Auth Policy tabs (added 2026-05-07)

The `auth` module config document also carries five admin-managed
policy tabs that drive runtime behaviour without a restart. All values
are read through `services.AuthPolicyService` (nil-tolerant — accessors
fall back to the legacy hardcoded defaults when the service or its
ConfigService is missing).

| Group | Keys | Effect |
|---|---|---|
| Registration | `registrationEnabledAdmin/Client`, `defaultRoleClient`, `allowedEmailDomainsAdmin/Client` | **`registrationEnabledAdmin/Client` both default to `false`** — a fresh install accepts no self-service signups until the super_admin opens them. `Register` returns 403 `auth.registration_disabled` / `auth.email_domain_not_allowed` per surface, and the OAuth callback's new-user branch returns `ErrOAuthSignupDisabled` (mapped to the `error=oauth_signup_disabled` callback redirect) when `registrationEnabledAdmin/Client=false` — both paths share the same umbrella kill switch. `defaultRoleClient` overrides the role assigned to a new Tier-2 signup (consulted by both the password and OAuth paths). Non-first operator-tier signups default to `guest` (lowest system role) on both paths so a fresh callback can't grant elevated privileges; the first-admin sentinel still upgrades the very first account to `super_admin`. The very first user on a fresh install bypasses the password Register's kill switch so a misconfigured flag can't lock everyone out — the OAuth path has no first-user bypass; operators bootstrap via password. |
| Login & Sessions | `loginEnabledAdmin/Client`, `passwordLoginEnabledAdmin/Client`, `accountLockoutThreshold`, `accountLockoutDuration`, `ipLockoutThreshold`, `ipLockoutDuration`, `sessionAbsoluteTTL` | `Login` returns 403 `auth.login_disabled` per surface; OAuth start endpoints (`InitiateOAuthLogin`, `HandleMobile{Google,Apple}Auth`) honour the same gate. The lockout pair is the `email` scope's pair on the Redis `AttemptCounter` (see "Attempt counters" below), read per attempt against the LIVE threshold — so an admin edit takes effect on the very next attempt, including one already inside an open window. `accountLockoutDuration` (like `accessTokenTTL` / `passwordResetTokenTTL`) is parsed by `utils.ParseDuration`, so `30d` typed into the admin UI now works the same as it does in an env var. `ipLockoutThreshold` (default 100) / `ipLockoutDuration` (default 15m) are the `ip` scope's OWN pair — resolved via `AuthPolicyService.IPLockoutThreshold`/`IPLockoutDuration` — and are deliberately much looser than the account pair: an egress address is not an account, and one office or VPN NAT can be hundreds of people, so locking the address on five wrong passwords among them would take the whole office offline. `ValidateConfigSnapshot` refuses `ipLockoutThreshold` below `accountLockoutThreshold` with 422 `auth.ip_threshold_below_account` (absent keys resolve to their 5/100 defaults, which satisfy the rule) — an address that locks BEFORE the account does turns a shared egress into an oracle for which accounts exist behind it. `sessionAbsoluteTTL` (ADR-0017 D1) caps total session age from login, independent of the refresh TTL's idle-timeout behaviour; resolved via `AuthPolicyService.SessionAbsoluteTTL` — see the dedicated section below. `passwordLoginEnabledAdmin/Client` (both default `true`, the password-login toggle) is read strictly via `services.StrictBool` on every password sign-in, signup and reset-request check on `/v1/auth/{tier}/*` (absent key → `true`; malformed → the read fails closed rather than silently defaulting), refusing with 403 `auth.password_login_disabled` when off, and 503 `auth.policy_unavailable` when the policy cannot be established. Which routes are gated, which stay open, and with what status, is owned by the "Password-login gate verdicts" section below — read the table there rather than a copy here. The boot-time `AUTH_OPERATOR_PASSWORD_LOGIN_BREAK_GLASS` override rescues the **operator `Login` path and the MFA/WebAuthn completion of a challenge that login created** — never registration, never a reset, never the client surface — and a rescue emits exactly one `auth.policy.break_glass_used` audit event, from the direct full-token login OR from the winning completion, carrying audience, user UUID, session id and source IP (never a password, token or full email). A failed credential attempt under the override claims nothing. Turning either off is additionally guarded at config-write time — see the login-method invariant below — so it can never be flipped into a state with no usable sign-in method. One field pair per audience tier, unlike `sessionAbsoluteTTL` which is shared. |
| Password Policy | `passwordMinLength`, `passwordMaxLength`, `passwordRequireUpper/Lower/Digit/Symbol`, `breachedPasswordCheck` | `passwordService.ValidatePolicy` reads the live policy on every signup / change-password / reset. Defaults match the legacy hardcoded values (10..128 chars, no complexity, HIBP on). New errors: `ErrPasswordMissing{Upper,Lower,Digit,Symbol}`. An inverted min/max range is swapped on read so a misedit can't reject every password. |
| OAuth Providers | `{google,apple,github,discord}Enabled{Admin,Client}`, `oauthAllowSignup{Admin,Client}`, `oauthAutoLinkByEmail` | **All eight `{provider}Enabled{Admin,Client}` toggles default to `false`** — a fresh install exposes no social-login button until the super_admin both configures the provider's credentials AND flips its surface toggle on (a provider with no client ID is already filtered out regardless; the toggle is the explicit second gate). The **web** path (`/providers`, OAuth start, callback) reads the toggles strictly through `OAuthConfigResolver.OAuthWebProviderUsable` — absent → `false` (the schema default), malformed → that provider alone is unusable with a WARN naming the key — while the **mobile** ID-token endpoints keep the permissive `OAuthProviderEnabled` (absent → `true`) until the native flow gets its own decision. A disabled or incomplete provider answers 403 `auth.oauth_provider_disabled` on start; an unreadable auth document answers 503 `auth.policy_unavailable`. Credentials still live one-set-per-provider in the existing tabs. Phase 9: `oauthAllowSignup{Admin,Client}` (default true) is the OAuth-specific signup gate — checked **in addition to** `registrationEnabledAdmin/Client` on the Registration tab (both must allow). When either is off, the OAuth callback returns `ErrOAuthSignupDisabled` and redirects to `/auth/callback?success=false&error=oauth_signup_disabled` instead of creating the user. Phase 10: `oauthAutoLinkByEmail` (default true) gates auto-attaching a provider to an existing account whose email matches the IdP's **verified** address; read strictly by `OAuthAutoLinkByEmailEnabled` (absent → true; malformed/unreadable → 503 `auth.policy_unavailable` before any lookup). When off, the callback returns `ErrOAuthLinkDisabled` (`error=oauth_link_disabled`) and the user must initiate linking from authenticated settings. |
| MFA | `mfaEnabled`, `mfaEnrollmentGraceDays`, `mfaRequiredForRoles`, `recoveryCodesCount` | `mfaEnabled` **defaults to `false`** — a fresh install's first account is `super_admin` (privileged), so seeding it `true` would block that operator from the config writes (e.g. SMTP) needed to finish setup with an MFA prompt for a factor they never enrolled. Operators turn it on **after** enrolling a second factor; otherwise privileged users hit the enrollment grace window on their next login. `mfaEnabled=false` short-circuits `MFARequired` to false. `MFARequired` is the **obligation** only — who must HOLD a factor: a factor a user holds is asked at every sign-in whatever `mfaEnabled` and the role lists say (`services/login_factors.go`, see "Login state machine" under MFA implementation notes); existing enrollments are never deleted. `mfaEnrollmentGraceDays` overrides the legacy 7-day `MFAEnrollmentGraceWindow` constant — new value takes effect on the next login. Phase 9: `mfaRequiredForRoles` (stringList, lowercased on read) replaces the built-in privileged-role list when set. Empty falls back to the built-in (super_admin, administrator, org_owner, org_admin). The kill switch wins over both the built-in and the configured list. Phase 10: `recoveryCodesCount` overrides the legacy `BackupCodeCount` constant when in the safe range 1..50; out-of-range falls back to the legacy default 10. Read at enrollment-confirm time so admin edits take effect on the next user's enrollment. |
| Anti-abuse & Notifications | `notifyUserOnNewDeviceLogin`, `notifyAdminOnSuspiciousLogin`, `suspiciousLoginRecipients`, `ipAllowlistAdmin`, `ipBlocklistAdmin`, `geoBlockCountries`, `inactiveAccountAutoDisableDays` | New-device user email fires from `PasswordAuthService.notifyNewDeviceLogin` when no prior session exists for the (deviceId, userUUID) pair (template `auth.new_device_login`). Admin half of the suspicious-login fan-out reads `notifyAdminOnSuspiciousLogin` + `suspiciousLoginRecipients` live on every `OnLogin` (template `auth.admin_suspicious_login`, distinct idempotency key per recipient). `ipAllowlistAdmin` / `ipBlocklistAdmin` drive a chi middleware (`shared/middleware/ip_gate.go`) mounted on the operator host mux only — empty allowlist = open, blocklist always wins. `geoBlockCountries` resolves the request IP via `geoip.Resolver` and rejects login with 403 `country_blocked` (fails open when geoip is disabled or unable to resolve). `inactiveAccountAutoDisableDays` = N>0 flips `user.IsActive=false` on next login when `lastLogin` is older than N days; 0 disables the check. |
| Sessions & Account | `revokeSessionsOnPasswordChange`, `selfServiceAccountDeletionClient` | Phase 8 trivial toggles. `revokeSessionsOnPasswordChange` (default true) gates both the device-trust revocation in `PasswordAuthService.ChangePassword` and the handler-side session-id revocation — when off, password change leaves existing sessions alive (migration / staged-rollout escape hatch; not recommended in steady state). `selfServiceAccountDeletionClient` (default false) controls whether `POST /v1/me/dsr/erase` is mounted on the client surface; export stays unconditional. The compliance module pulls `*AuthPolicyService` from `ServiceAuthPolicy` at Init and reads the toggle live on every erase request. Operator-side erasure is unaffected by either toggle. `audiencePinning` was originally on this list but is structural (host-mux `RequireAudience`) — exposing it as a flippable toggle would be a security-regression vector, so it stays as a non-toggleable invariant. |

The privileged-role list itself (`super_admin`, `administrator`,
`org_owner`, `org_admin`) is still hardcoded in
`services/mfa_policy.go`. Making it admin-managed is a deliberate
follow-up — the change is security-sensitive and worth a PR diff.

#### Duration bounds on credential-governing config (ADR-0017 D6)

`accessTokenTTL` and `passwordResetTokenTTL` govern credentials that may
already be in a user's hands, so an absurd value is exploitable, not just
inconvenient — a multi-week access token would outlive its own Redis
revocation entry. Both are bounded, and the bound is enforced **twice**
on purpose: once at the PATCH boundary so the stored value can never
disagree with the effective value, and again at read time as a second
line of defence for legacy or out-of-band data. Read-time clamping alone
was explicitly rejected because it leaves the two disagreeing — the
admin UI would show one value while a different one governed logins.

| Input | `accessTokenTTL` | `passwordResetTokenTTL` |
|---|---|---|
| empty | unset **at the policy** — but `ModuleConfigService.GetValue` re-supplies the schema default `15m` for an empty key, so the env fallback below is not reached in practice (see the env-var table) | 30m default |
| malformed or out-of-range PATCH | 422, not persisted | 422, not persisted |
| malformed value already in DB | warn, fall through to env | warn, use 30m |
| out of range already in DB | warn and clamp | warn and clamp |
| env / direct constructor above 24h | warn and clamp to 24h | n/a |
| env / direct constructor below 1m | warn and clamp to 1m — below a minute the SPA's proactive refresh (inside a 30s skew of expiry) would rotate the token on every request (ADR-0020 D3, #317) | n/a |

Write-time enforcement is `(*AuthModule).ValidateConfigSnapshot` in
`config_validation.go` — the module's implementation of the optional
`module.HasConfigSnapshotValidator` seam (ADR-0017 D6; PR 1's snapshot
contract). It judges the complete target snapshot on **all three**
mutation surfaces — active-profile PATCH, named-environment PATCH, and
environment activation — running two rules in sequence: these duration
bounds, then the password-login toggle's anti-lockout invariant (see
"Login method invariant" below). It rejects a non-empty duration value
outside `[services.MinAccessTokenTTL, services.MaxAccessTokenTTL]`
(1m–24h) or `[services.MinPasswordResetTokenTTL,
services.MaxPasswordResetTokenTTL]` (5m–24h) with a
`*module.ConfigValidationError`, which the admin API maps to 422 before
the value ever reaches `UpdateConfig`. An empty value is always accepted —
emptiness is a decision with field-specific meaning, not an omission to
reject. Generic `UpdateConfig` still validates nothing on its own; the
seam is opt-in per module, and `auth` is currently its only implementer.
`auth` no longer implements the legacy value-only `HasConfigValidator` —
the snapshot seam replaced it so the login-method invariant can see
secret *presence*, which the legacy value-only hook never could.
`AuthModule.HotReloadConfig()` returns `true`: `AuthPolicyService` and the
OAuth resolver have always read config live at request time, so a
successful write now persists `needsRestart=false` in the same atomic
update instead of leaving a stale restart banner in the admin UI.
Read-time enforcement is the pre-existing `clampPersistedDuration` in
`services/auth_duration_bounds.go`, which stays as-is.

#### Login method invariant (password-login toggle, spec §4.4)

`passwordLoginEnabledAdmin` / `passwordLoginEnabledClient` are the only
config keys that can leave a surface with **no way to sign in at all**, so
turning either off is refused at write time unless OAuth can carry the
surface on its own. `validateLoginMethodInvariant`
(`config_validation.go`) is the second rule `ValidateConfigSnapshot` runs,
after the duration bounds, and therefore judges the target snapshot on
**all three** mutation surfaces — active-profile PATCH,
named-environment PATCH, and environment activation.

Per surface `S ∈ {Admin, Client}`:

```
passwordOn(S)   := strictBool(Values["passwordLoginEnabled"+S],  default true)
providerOn(p,S) := strictBool(Values[p+"Enabled"+S],             default false)
structural(p)   := EffectiveValues[p+"ClientId"]    ≠ "" ∧
                   EffectiveValues[p+"RedirectURL"] ≠ "" ∧ secret(p)
    where secret(google|github|discord) := SecretPresent[p+"ClientSecret"]
          secret(apple)                 := EffectiveValues["appleTeamId"] ≠ "" ∧
                                           EffectiveValues["appleKeyId"]  ≠ "" ∧
                                           (SecretPresent["applePrivateKey"] ∨
                                            readable non-empty applePrivateKeyPath)
oauthOn(S)      := ∃ p ∈ services.WebProviderOrder : providerOn(p,S) ∧ structural(p)
autoLink        := strictBool(Values["oauthAutoLinkByEmail"],    default true)

valid(S)        := passwordOn(S) ∨ (oauthOn(S) ∧ autoLink)
```

- **Only the target snapshot is consulted** — never the active profile,
  never a secret *value*. Booleans come from `snap.Values` (raw, so an
  absent key takes the schema default), the structural strings from
  `snap.EffectiveValues` (EnvVar/`Default` fallback applied), and secrets
  from `snap.SecretPresent`. `providerStructuralFromSnapshot` assembles the
  same `services.ProviderStructuralFields` the runtime's `usableFromView`
  assembles, field-for-field, and hands them to the **same** exported
  predicate the OAuth flow uses, `services.ProviderStructurallyConfigured`,
  so the validator and `OAuthWebProviderUsable` can never disagree about
  what "configured" means. Apple's file leg is probed through `services.ReadableNonEmptyFile`
  (the `KeyFileProbe` seam), so a path naming a missing or empty file is
  not a present secret.
- **`autoLink` is the PR 2 half of the invariant.** An SSO-only surface is
  only survivable if an existing account can still be reached by its
  provider-**verified** email; `oauthAutoLinkByEmail` is the switch that
  allows it (documented on the OAuth Providers row above), so turning it
  off while a surface is password-off is the same lockout and gets the
  same refusal.
- **Malformed booleans are rejected up front.** All eleven participating
  keys — `oauthAutoLinkByEmail` plus, per surface, `passwordLoginEnabled<S>`
  and the four `{provider}Enabled<S>` toggles — are parsed with
  `services.StrictBool` *before* any surface is judged, so an out-of-band
  `"treu"` is refused on **every** write rather than only when its surface
  happens to be the one being switched off. That failure is a
  `*module.ConfigValidationError` naming **that key** ("must be exactly
  true or false") with **no** `Code` — it is a field-shape error, not the
  invariant.
- **Only the cross-field lockout carries a code.** It names
  `passwordLoginEnabled<S>` and sets `errcode.AuthLoginMethodLockout`
  (`auth.login_method_lockout`); the admin API maps the whole envelope to
  **422** before anything reaches `UpdateConfig`, so config *and* enabled
  state are unchanged and the audit row records `outcome=failure` with key
  names only. The message names both ways out: keep the password method
  on, or leave one fully configured, enabled OAuth provider on this
  surface **together with** auto-link.
- **This is why `auth` moved to the snapshot seam.** The legacy value-only
  `HasConfigValidator` sees one key's new value; `structural(p)` needs
  secret *presence* across the whole target profile, which only
  `ConfigValidationSnapshot` carries. `auth` no longer implements the
  legacy hook.

Pinned by `config_validation_test.go`. The staging drill for the refusal
(and for the concurrent-PATCH race that ends in `409
module.config_revision_stale` then this 422 on retry) is spec §7 steps 2–3
and 5.

#### Password-login gate verdicts (spec §4.3)

The rule: **a route is gated iff it would authenticate a NEW session — or
mint a credential-setting token — with the password method.** Routes that
manage or verify the credential *inside an existing flow* stay open:
change-password, reset-password, accept-invite, verify-email,
resend-verification. (Change-password verifies the current password, so
"authenticates with the password" alone would wrongly gate it.) The
credential legitimately continues to exist for the other surface and for a
later re-enable, and deleting it is a different decision this toggle does
not make.

| Route | Verdict | Accessor / notes |
|---|---|---|
| `POST /v1/auth/{tier}/login` | **403** `auth.password_login_disabled` | `PasswordLoginDecision`. Sits after the `loginEnabledAdmin/Client` kill switch and **before** the lockout peek and `GetUserForAuth`, so the attempt counters and the audit trail see nothing and every email — known or unknown — gets the identical answer. Only the operator surface can be rescued |
| `POST /v1/auth/{tier}/register` | **403** | Strict `PasswordLoginEnabled` — break-glass never opens registration. The **operator-only** first-user branch and `RegisterInitialAdmin` (setup wizard) are the two bootstrap exceptions: they are evaluated before the gate and read no policy at all. The client tier has no first-user bypass |
| `POST /v1/auth/operator/me/password` | **403** `auth.password_login_disabled` | Strict `PasswordLoginEnabled`; creating a first credential requires an enabled method even inside an authenticated session. No break-glass or bootstrap exception |
| `POST /v1/auth/{tier}/forgot-password` | **403** | Strict `PasswordLoginEnabled`, evaluated **before** the user lookup, so no reset token is minted and the outcome cannot depend on account state. `ErrPasswordLoginDisabled` and `ErrAuthPolicyUnavailable` are the ONLY errors this service method propagates — every account-specific outcome stays swallowed behind the generic success body, so it is not an enumeration oracle. `PasswordAuthHandler.ForgotPassword` enforces the same contract independently: it maps those two sentinels and lets **any** other error fall through to the generic success body (logged at warn, never with the address), so a future service-side error cannot answer differently for some addresses |
| `POST /v1/auth/{tier}/mfa/login/verify`, `POST /v1/auth/{tier}/mfa/webauthn/login/finish` | **403** when the challenge was password-sourced | `PasswordLoginDecision`, re-evaluated **before** the factor is verified. See "Completion re-check" under HTTP endpoints for the four outcomes (untouched / 403+consume / 503+retain / 401 on an empty audience) |
| `POST /v1/admin/users/{userId}/send-password-reset` **and** `POST /v1/admin/client-users/{id}/send-password-reset` | **409** `auth.password_login_disabled` | Strict `PasswordLoginEnabled` on the target's tier, inside `AdminTriggerPasswordReset`. A reset link for a refused method would also revoke the target's sessions and leave them an unusable password. Break-glass never opens it. Both handlers match `iface.ErrPasswordLoginDisabled` with `errors.Is` |
| `POST …/send-password-reset`, `…/resend-verification` (operator and client-user routes), `…/invite/resend` and `POST /v1/admin/client-users/invite` | **409** `auth.recipient_suppressed` / **503** `auth.suppression_unavailable` | The target's address is on the email suppression list (`iface.ErrRecipientSuppressed`), or the list cannot be read (`iface.ErrSuppressionListUnavailable`). Checked by `checkRecipientNotSuppressed` inside `AdminTriggerPasswordReset` / `AdminResendVerification` / `AdminSendInvite` **before** a token is minted or an older one invalidated, so a refusal changes nothing; the invite route checks before the user row is created. The public forgot-password and resend-verification never read the list |
| `POST /v1/auth/{tier}/me/password-confirm` | **409** `auth.password_confirm_unavailable` | Same 409 branch as "no password hash": a credential the surface refuses cannot prove presence either (§4.6) |
| `POST /v1/auth/{tier}/reset-password` | **open** | Redeems a token only the gated routes can mint; closing it would strand a reset in flight |
| `POST /v1/auth/{tier}/accept-invite` | **open** | Sets the password **and** marks the email verified atomically; auto-link is what lets that account sign in with OAuth later |
| `verify-email`, `verify-email/resend`, `change-password` | **open** | Not a credential, or authenticated credential management |

Every gated path answers **503** `auth.policy_unavailable` instead when
the policy cannot be established — a nil policy service is an outage, never
a legacy allow.

**Decision vs accessor — two methods, and the split is the security
boundary.** `AuthPolicyService.PasswordLoginEnabled(ctx, audience)` is the
strict accessor: absent key → `true` (compatibility applies to the key, not
to the document), present canonical boolean → its value, and a missing
document / repository failure / malformed value / unknown audience / unwired
service → an error wrapping `ErrAuthPolicyUnavailable`. It **never** sees
the break-glass. `PasswordLoginDecision(ctx, audience)` wraps it and is used
by exactly two callers — `Login` and the completion of a challenge `Login`
created: on the **operator** audience only, and only when
`AUTH_OPERATOR_PASSWORD_LOGIN_BREAK_GLASS` is set, it converts a stored
`false` *or* a failed read into `{Allowed: true, BreakGlassUsed: true}`. So
an outage never silently fails open, while the recovery switch still works
when ConfigService itself is the outage. Everything else — registration,
forgot/reset, admin reset, password-confirm, `PasswordReauthAllowed`, the
unlink guard, `AuthMethodsView` — calls the accessor and is blind to the
override by construction.

A rescued authentication emits exactly one `auth.policy.break_glass_used`
audit row (`EmitBreakGlassUsed`, best-effort through the nil-guarded sink):
from `Login` on a direct full-token success, or from the **winning**
MFA/WebAuthn completion when either that completion's own decision or the
challenge's stamped `BreakGlassUsed` was a rescue. The row carries the
audience, the user UUID, the session id and the source IP — never a
password, a token or a full email. A failed credential attempt under the
override claims nothing.

#### Attempt counters (login lockout)

`services/attempt_counter.go` is the module's single "N events per
window" primitive, and `Login` is its first consumer. Two scopes, two
independent admin-managed pairs:

| Scope | Key | Limit pair | Built by |
|---|---|---|---|
| `email` | `auth:attempts:email:<audience>:<normalised email>` | `accountLockoutThreshold` / `accountLockoutDuration` (5 / 15m) | `AttemptKeyEmail(audience, email)`, `accountLimit(ctx)` |
| `ip` | `auth:attempts:ip:<ip>` | `ipLockoutThreshold` / `ipLockoutDuration` (100 / 15m) | `AttemptKeyIP(ip)`, `addressLimit(ctx)` |

- **The address pair is separate and an order of magnitude looser, on
  purpose.** An egress address is not an account: a corporate NAT or VPN
  carries hundreds of people, so locking the address on five wrong
  passwords among them would take the whole office offline. Six failures
  across six accounts from one office lock neither the accounts nor the
  address. `ValidateConfigSnapshot` additionally refuses an
  `ipLockoutThreshold` **below** `accountLockoutThreshold` — an address
  that locks first turns a shared egress into an account-existence
  oracle. An unresolvable client IP produces an **empty key**, which the
  counter skips entirely rather than sharing one bucket among every such
  caller.
- **Both the peek and the increment run the same one-round-trip Lua
  script** (`attemptScript`): count, PTTL and a conditional PEXPIRE
  together, so a key can never be left without a TTL — the failure mode
  of the two-command INCR-then-EXPIRE shape, which for a lockout counter
  is a permanent 429 until someone runs `DEL` by hand. The **threshold
  is not in the script**: `Verdict.Locked` is computed Go-side against
  the pair read on *this* attempt, so lowering `accountLockoutThreshold`
  mid-window locks immediately and raising it unlocks, with no capacity
  frozen into the key.
- **Order inside `Login`, and why it is the order.** `peekLockout`
  (`Locked` on both scopes, **no increment**) runs *before*
  `GetUserForAuth`; a locked scope answers `LockedAfter(retryAfter)` →
  429 `auth.too_many_attempts` with `Retry-After` and records nothing,
  because a lock that extends itself on every probe never expires under
  a running attack. `recordLoginFailure` charges both scopes only on a
  **real** failure. Every non-success branch *after* the peek that does
  not already run a real verify — counter lock, unknown email, inactive
  account, service principal, no password hash, durable lock — pays one
  `dummyVerify` argon2 cost; the wrong-password branch pays the genuine
  `Verify` against the stored hash. So no branch is measurably cheaper
  than a wrong password. (The gates that run *before* the peek — empty
  input, `loginEnabledAdmin/Client`, the password-method gate, the geo
  block — pay nothing on purpose: they must leave counters and audit
  trail untouched.) With the counter available and a burst of guesses, a
  known and an unknown email therefore lock at the same attempt, in the
  same window, with the same status. A run slow enough that no window
  reaches the threshold is the exception, and it is M-7's residual, not
  a second hole: only the known account has a cumulative
  `FailedLoginCount` to lock on — see the two bullets below.
- **They fail OPEN to the durable lock.** A `Locked` error reads as *not
  locked* and a `RecordFailure` error yields the zero verdict, so a
  store outage leaves `User.FailedLoginCount+1 >= LockoutThreshold` — a
  rule `recordVerifyFailure` evaluates on **every** failure, not only
  this one (see the durable-lock bullet below) — as the only rule still
  standing. A fail-closed counter would turn a Redis outage into a
  platform-wide login outage. The consequence to know: with the counter
  down, an **unknown** email is answered 401 throughout — there is no
  document to count against — while an existing account is still capped.
- **⚠️ M-7 is narrowed, not closed: the durable lock outlives the
  counter, and the gap is an account-existence oracle.** The counter
  window is **fixed**, not sliding — `attemptScript` stamps the TTL on
  the FIRST increment and never extends it — so the email key dies at
  `t_first + window`. `User.LockedUntil` is stamped on the
  **threshold-th** failure, so it dies at `t_threshold + window`. Since
  `t_threshold >= t_first` the durable lock always outlives the counter
  by exactly the interval the attacker spent reaching the threshold, and
  that interval is **attacker-scheduled**:

  | When | The attacker does | State |
  |---|---|---|
  | `t=0` | 4 wrong passwords for `victim@example.com` | email key expires at `t=15m` |
  | `t=14m` | the 5th | counter locks; `LockedUntil = t=29m` |
  | `t=15m01s` | one probe | counter key gone → the peek passes → `GetUserForAuth` **succeeds** → the durable-lock branch answers **429** |

  The identical probe for an address with no account passes the peek,
  fails the lookup and answers **401**. For ~14 minutes a single request
  distinguishes the two — and because the durable-lock branch
  deliberately records nothing (a lock must not extend itself), probing
  never burns the window down. Every other property in this section
  holds; this is the residual.

  The same gap has a **second shape with no expiry in it**: an attacker
  pacing `threshold-1` guesses per window never locks the counter, but
  the cumulative `FailedLoginCount` rule (durable-lock bullet below)
  still locks the account, so the 429/401 split opens the same way. Both
  shapes are the one hole — a live `LockedUntil` reachable with no
  counter lock in front of it — and both close, or not, with the same
  spec decision.

  It is **known and deliberately unfixed here.** The obvious fix — make
  a live `LockedUntil` fall through to the same answer an unknown email
  gets — changes the D9 wire contract for a legitimately locked-out
  user from 429 `auth.too_many_attempts` + `Retry-After` to a bare 401,
  which reaches both SPAs, the docs and the sibling PRs. In this project
  a contract change goes into the spec before execution, so it is
  escalated to the spec owner rather than decided in an implementation
  commit. Do not "tidy" the durable-lock branch into silence without
  that decision, and do not read the rest of this section as claiming
  the oracle is gone.
- **The durable lock ORs with the counter, and an expired one is cleared
  *before* the verify.** `User.LockedUntil` is stamped from the same
  `LockoutThreshold`/`LockoutDuration` pair, so with a healthy Redis and
  a burst of guesses the two lock on the same attempt — which is what
  keeps a known and an unknown email indistinguishable there. But
  `recordVerifyFailure` evaluates **both** rules on every failure and
  locks on either: the counter window is fixed, so on its own it only
  catches a burst, and an attacker pacing `threshold-1` guesses per
  window would otherwise run forever. The cumulative `FailedLoginCount`
  is what ends that low-and-slow run, so it is a live rule and not a
  counter-outage fallback — demoting it also leaves the count itself
  growing unbounded on an attacked account, so that the first attempt
  after a Redis blip locks it instantly. A `LockedUntil` already in the
  past runs `ClearFailedLogins` and zeroes the in-memory copy before the
  password is verified — otherwise the first wrong password after a
  lockout expires compares a stale `FailedLoginCount` against the
  threshold and re-locks the account immediately. That heal is also what
  makes the unconditional cumulative check *correct*: an account gets a
  fresh budget after each lockout rather than re-locking on every later
  failure for the rest of its life. `durableLockOrClear` (the
  peek-and-heal half) and
  `recordVerifyFailure` (the record-and-mirror half) are the two shared
  helpers behind this — `Login`, `ChangePassword` and
  `ConfirmPasswordWithSecurity` all call the same two, rather than each
  carrying its own copy. They were extracted after a review round found
  `ChangePassword` and `ConfirmPasswordWithSecurity` had been given
  copies that omitted the expired-lock heal — a caller with the durable
  rule as its only remaining protection (counter store down) could
  re-lock a legitimate user off a stale count on their very first
  attempt after the lock's natural expiry. One shared implementation is
  the guard against that drifting a third time.
- **The durable count is reserved BEFORE the verify, bound to the hash
  read.** `reserveVerify` (the third shared helper, called by all three
  routes between the peeks and `Verify`) counts the attempt with
  `ReserveFailedLogin` of `iface.LoginAttemptReserver` — one atomic `$inc`
  that returns the NEW `FailedLoginCount` only while `passwordHash` is
  still the hash the request read — and `recordVerifyFailure` decides the
  lock on THAT count, not on `user.FailedLoginCount+1`. Counting after the
  argon2 verify let every request of a parallel burst read the same count,
  pass every peek (the counter scopes are peek-then-record too) and be
  verified: one real verification per request, not `LockoutThreshold`,
  repeatable at every lock expiry (`TestPasswordLogin_ParallelBurstIsBoundedByTheThreshold`,
  `TestChangePassword_ParallelBurstIsBoundedByTheThreshold`). Now a burst
  gets at most `LockoutThreshold` verifications between two successes.
  The rest are answered **exactly as a wrong password** (dummy verify,
  both counter scopes charged, 401, audit `attempts_over_threshold`) and
  `LockLogin` puts the lock in place, so an account whose threshold-th
  request never finished cannot stay unverifiable and unlocked; a request
  of the burst that reads the user after that meets the lock (429), as an
  unknown email's burst meets the email scope's. The budget is the
  threshold, never "the count read + 1": the count a request reads
  includes the reservations in flight, so the late readers of a burst
  would each be verified in turn. The price is a serial edge case: a
  count left at or past the threshold with no lock (an administrator
  lowered the threshold mid-run) locks on the next attempt, right
  password included. A reservation the store cannot write is refused
  unverified as a wrong password too (`attempt_not_recorded`, WARN in the
  log): a 503 for known accounts only would tell them from unknown ones,
  which get 401 throughout. The writes that complete a reserved attempt
  (`ReleaseFailedLogin`, `LockLogin`) are detached from the request's
  cancellation, so a client that drops during the verify leaves the count
  as it should be. A password replaced or removed (or the user deleted) since
  the read gets `ErrPasswordChanged`: the attempt is answered as a wrong
  password (`password_changed_during_sign_in`), is never verified against
  the gone hash and counts nothing against the new one. A right password
  takes its reservation back (`ReleaseFailedLogin`), so the serial
  behaviour is unchanged: a right password answered `email_unverified` or
  `ErrPasswordReused` never counts as a failure. Every write is bound to
  the run it belongs to: `LockLogin` needs `failedLoginCount >= attempt`
  (a run a success or a clear ended since is left alone) and never extends
  a live lock. `ReleaseFailedLogin` is bound to the hash and never takes
  the count below zero, but NOT to `attempt`: the releases of a burst land
  in any order, and under `>= attempt` the release of reservation 2 found
  1 after reservation 1's, matched nothing and left a right password
  counted — parallel right passwords answered `email_unverified` or
  `ErrPasswordReused` locked the account
  (`TestLoginRelease_ParallelRightPasswordsLeaveNothingCounted`). The
  price: a release landing after a reset and a new failure takes that
  failure back, which only a holder of the password can cause. And
  `durableLockOrClear` heals an expired lock with
  `ClearExpiredLoginLock`, which matches only the `lockedUntil` the
  request read — of a burst that all read the same expired lock, one
  clears it; an unconditional clear let each of them restart the count at
  zero (`TestPasswordLogin_BurstOnAnExpiredLockIsBoundedByTheThreshold`).
  A provider without the companion (a fork's) keeps the unbound
  count-after-verify, with one WARN at wiring (`tier_bundle.go`). The
  counter scopes (`email`, `ip`) are still peek-then-record: in a burst
  they lock only after it, and the durable reservation is what bounds the
  account.
- **A success resets the EMAIL scope only.** `resetLoginFailures` deletes
  the email key; the address key is deliberately left alone, so one
  correct login cannot launder a credential-stuffing run coming from the
  same address.
- **`Login`, `ChangePassword`, `ConfirmPasswordWithSecurity`,
  `ForgotPassword` and `ResendVerification` are the password-side
  consumers** (the two MFA-verify routes are the bullet after this one).
  `ChangePassword` and `ConfirmPasswordWithSecurity` share `Login`'s own
  `email`/`ip` pair verbatim — same `peekLockout`/`recordLoginFailure`/
  `resetLoginFailures` calls, same durable-lock mirror — so a lock
  earned on any one of the three is honoured by the other two (spec D6,
  closes M-8: both used to verify a password with no throttle and no
  audit trail at all). `ForgotPassword` and `ResendVerification` each
  moved onto their OWN pair of scopes — `reset-email`/`reset-ip` and
  `verify-email`/`verify-ip` (`AttemptKeyResetEmail`/`AttemptKeyResetIP`/
  `AttemptKeyVerifyEmail`/`AttemptKeyVerifyIP`, the `ResetRequestsPer*`/
  `VerifyRequestsPer*` limits) — via the shared
  `overRequestCap`/`chargeRequestCap` helpers next to `peekLockout`:
  peeked without consuming, and charged BEFORE the user lookup so a
  known and an unknown address cost the same. Neither shares a scope
  with `Login` or with the other. `ResendVerification` used to
  pre-check `IsBlocked` on the LOGIN scopes, and `IsBlocked`'s
  underlying `Check` consumes a token on every call — so an anonymous
  caller could pin any address at 429 indefinitely without ever failing
  an authentication (M-6); a verification request is not a login
  failure and must never be able to lock one. `ForgotPassword` used to
  invalidate the previous reset token on every call with no throttle,
  letting an attacker destroy a victim's live reset link at will (M-5);
  over the cap it now mints no token and invalidates nothing, behind
  the same generic success. `ForgotPassword`'s send is handed to the
  bounded `MailDispatcher` (D5) instead of sent inline, so the response
  no longer waits on the relay; `ResendVerification` still sends
  synchronously through `sendVerificationEmail` (see that method's own
  doc comment). `MemoryAttemptCounter`
  is the no-Redis stand-in and ships in a non-`_test.go` file so handler
  tests in other packages can use it without a miniredis.
- **`MFAHandler.Verify` and `WebAuthnHandler.VerifyFinish` are the sixth
  and seventh consumers, on the `mfa-verify` scope** (spec D20, closes
  M-3). Key `auth:attempts:mfa-verify:<audience>:<userUUID>`
  (`AttemptKeyMFAVerify`), limit `MFAVerifyLimit` —
  `MFAMaxAttempts` (5) per `MFAChallengeTTL` (5m), a named pair rather
  than an admin-managed one. It is keyed on the **user**, never an email:
  the caller is already authenticated. Both routes peek before verifying
  (a locked caller answers 429 `auth.too_many_attempts` with
  `Retry-After` through the same `lockoutError` the password lockout
  uses, and costs no user lookup), charge exactly **one** failure per
  request on a rejected credential, and `Reset` on success. This is the
  **outer** bound: `MFAChallengeService`'s per-challenge counter (see "The
  MFA attempt cap is an atomic counter" under Key invariants) bounds one
  challenge, and `verify/begin` hands out a new one on demand, so before
  this a caller could buy a fresh five-guess budget indefinitely — and the
  TOTP route had no challenge at all. ⚠️ **One failure per REQUEST, not
  per comparison**: `VerifyBackupCode` walks the whole hashed backup-code
  list and returns a single `ErrMFAInvalidCode`, so a per-comparison
  charge would lock a user out on their first backup-code attempt. ⚠️
  **Only a rejected credential is charged, and the sentinel differs per
  route.** On the TOTP route it is `ErrMFAInvalidCode`, which every
  wrong-code branch of `Verify`/`VerifyBackupCode` returns (step mismatch,
  replay, a lost CAS race, empty input) — so no wrong guess is free. On the
  **passkey** route it is `ErrWebAuthnAssertion` and *only* that:
  `ErrMFAInvalidCode` there is not a wrong assertion at all but a
  `challenges.Peek` failure — and `Peek` collapses **every** store error, a
  Redis outage included, into `ErrMFAChallengeNotFound` — or a `Consume`
  failure, which happens only after the assertion has already
  cryptographically succeeded. Charging it would let a degraded challenge
  store lock a legitimate user out at five tries and would charge a correct
  proof as a failure, which is exactly what the counter's own fail-open
  contract exists to prevent (spec §5 edge case 2). "Not enrolled", a
  purpose mismatch and a wrapped store error are likewise refusals rather
  than guesses. `ErrMFAMethodDisabled` never appears on either route —
  only `BeginEnrollment` and `BeginRegistration` produce it. The
  counter and the audience are wired **together**
  (`SetVerifyAttemptCounter(counter, audience)`) on all four handler
  instances in `module.go`, each from its own `authTierBundle.policyAudience`
  — derived by `buildAuthTierBundle` from the same `tier` that selects the
  tier's repositories — because the audience is in the key: an operator
  handler wired with the client audience would silently share one lockout
  scope across both tiers. A nil counter leaves the routes uncapped, which
  is the pre-D20 behaviour a fork inherits if it never wires one.
- **`MFAHandler.EnrollConfirm` is the eighth consumer, on its own
  `mfa-enroll` scope.** Key `auth:attempts:mfa-enroll:<audience>:<userUUID>`
  (`AttemptKeyMFAEnroll`), limit `MFAEnrollLimit` — the same
  `MFAMaxAttempts` (5) per `MFAChallengeTTL` (5m) pair as `MFAVerifyLimit`,
  because it is the same judgement, on a **separate key**. D20 capped the
  two verify routes and missed this one, whose only bound was the
  per-challenge counter — and that one *destroys* the challenge at five, so
  every attempt after the fifth failed the challenge lookup and answered
  again rather than stopping. On 2026-09-04 that let an operator's mistyped
  codes produce 26 answers in 13 seconds. Same peek-charge-reset shape as
  `Verify`: peek before the service is touched (a locked caller answers 429
  `auth.too_many_attempts` with `Retry-After` through the shared
  `lockoutError`), charge one failure per request, `Reset` on success, fail
  OPEN on a counter error. It reuses the counter and audience
  `SetVerifyAttemptCounter` already wires — the split is in the key, not in
  a second field, so `module.go` needs nothing new.
  🔴 **Never collapse this onto `AttemptKeyMFAVerify`.** If a failed
  *enrolment* spent the *step-up* budget, a user fumbling their enrolment
  codes would lock themselves out of step-up — and step-up is exactly what a
  user who already holds a factor must pass in order to re-enrol. That is a
  circular lockout, the class this branch has already had to fix twice
  (removal-locks-out-an-obliged-user, and the reconfirm refusal); the two
  budgets stay independent so exhausting one can never close the door the
  other opens. `TestMFAEnrollAndVerifyBudgetsAreIndependent` asserts both
  directions. ⚠️ **The charge cannot key off the sentinel alone here.**
  `ConfirmEnrollment` answers `ErrMFAInvalidCode` both for a wrong code and
  for a challenge it could not read — and `Peek` collapses every store
  failure, a Redis outage included, into that second case. So the service
  tags the lookup branch with `ErrMFAChallengeNotFound` alongside
  `ErrMFAInvalidCode` (the wire answer is unchanged — the caller must not be
  able to tell a lost challenge from a wrong code), and the handler charges
  only `ErrMFAInvalidCode ∧ ¬ErrMFAChallengeNotFound`. Charging the lookup
  branch would let a degraded store spend a user's enrolment budget, which
  is the same defect already fixed one door over on the passkey route.
  ⚠️ **`WebAuthnHandler.RegisterFinish` is deliberately NOT capped.** It has
  the same *structural* shape — no outer bound, and `register/begin` hands
  out a fresh challenge on demand — but nothing there is guessed: the
  attestation is produced by an authenticator over a server-issued
  challenge, so there is no secret to search for, and a failure is a
  hardware or user-verification hiccup rather than a typo (a human cannot
  produce a 26-request burst of them). Capping it would risk locking an
  MFA-obliged user out of adding their only factor over five authenticator
  quirks, for no security gain. If that judgement is ever revisited, give it
  a **third** key — sharing `mfa-enroll` would mean a fumbled TOTP enrolment
  blocks the passkey fallback, which is the circular lockout again.
- **`MFAHandler.LoginVerify` is the ninth consumer, on its own `mfa-login`
  scope.** Key `auth:attempts:mfa-login:<audience>:<userUUID>`
  (`AttemptKeyMFALogin`), limit `MFALoginLimit` — the same
  `MFAMaxAttempts` (5) per `MFAChallengeTTL` (5m) pair. The PUBLIC
  `/v1/auth/{tier}/mfa/login/verify` route was the one factor-verifying
  route D20 missed: its only bound was the per-challenge counter, which
  destroys ONE challenge at five failures — and a correct password mints a
  fresh challenge on demand, while a successful password login clears the
  `email` lockout scope on the way (`resetLoginFailures` runs before
  `completeLogin`). So a caller holding the password could buy five new
  TOTP guesses per login indefinitely, bounded only by the per-IP
  `api:general` bucket. Same peek-charge-reset shape as `Verify`: peek
  **after** the challenge is read (the key needs the challenge's user) and
  after the password-policy recheck, so a disabled login still burns no
  budget; a locked caller answers 429 `auth.too_many_attempts` with
  `Retry-After` through the shared `lockoutError` and spends neither the
  challenge's own budget nor a factor read; charge one failure per
  request on `ErrMFAInvalidCode` only; `Reset` on success; fail OPEN on a
  counter error. **Both counters are charged before the factor is
  verified**: after the peek, `Reserve` on `mfa-login` (the increment of
  `RecordFailure` without the lockout metric, which the handler records
  with `RecordLockout` only once a reserved guess has failed at the
  threshold) and
  `ReserveAttempt` on the challenge each return the count of THIS request,
  and the request is verified only while it is within the budget (outer
  count ≤ 5 → else 429 with `Retry-After`; challenge count ≤
  `MFAMaxAttempts` → else the challenge is discarded and the answer is the
  401 `invalid or expired challenge` a spent challenge gets). Counting
  after the verify let every request of a parallel burst pass both peeks
  and be verified — one TOTP guess per request, on one challenge or spread
  over several (`TestLoginVerify_ParallelBurstOnOneChallengeIsBoundedByItsBudget`,
  `…AcrossChallengesIsBoundedByTheOuterCap`). The outer reservation is
  taken back with `AttemptCounter.Release` when the refusal is not a guess
  (not enrolled, a store error, a spent challenge), so the serial rule
  above is unchanged; a release that brings the key to zero deletes it, so
  the next real failure opens its own window. The release and the success
  `Reset` run detached from the request's cancellation. A serial caller never sees a difference: the peek
  answers 429 before any reservation once the cap is reached. The user is read from the challenge, never from a bearer:
  the caller is not authenticated yet. It reuses the counter and audience
  `SetVerifyAttemptCounter` already wires, so `module.go` needs nothing
  new. 🔴 **A separate key, deliberately** — the same reasoning as
  `mfa-enroll`: a login budget burned by an attacker who holds the password
  must not lock the legitimate user out of step-up, and a fumbled step-up
  must not close the login door. `TestLoginVerifyCap_*` pins the fresh-
  challenge case, the reset, the independence from both other scopes and
  the not-a-guess rule. `WebAuthnHandler.LoginFinish` stays uncapped for
  the same reason `RegisterFinish` does: an assertion is produced by an
  authenticator over a server-issued challenge, so there is no secret to
  search for.

#### Mail dispatcher (transactional auth mail)

`services/mail_dispatcher.go`'s `MailDispatcher` (spec D5) is what
`ForgotPassword` hands its password-reset send to instead of sending it
inline — see "Attempt counters" above for why that matters to the
request-cap timing. It is a bounded worker pool, not a queue with
unlimited backpressure, and every one of its three bounds is a named
constant in that file:

- **Memory** — `MailQueueCapacity` (256) buffered jobs, no more.
- **Concurrency** — `MailWorkers` (16) goroutines against the SMTP
  relay, started fresh by every `Start()`.
- **Request latency** — `Enqueue` never blocks and never spawns a
  goroutine of its own. The whole check-then-send runs under one read
  lock (`sync.RWMutex`), which is what keeps a concurrent `Stop` from
  racing it onto a closed channel — see the type's doc comment for the
  race this shape closes. This bound is a security property as much as
  a performance one: `ForgotPassword` must cost the same wall-clock time
  whether or not the address exists, and a blocking acquire would
  reopen that gap for known addresses exactly when the queue is
  contended.

**A full queue, or a stopped dispatcher, DROPS the job — it never
blocks and never errors back to the caller.** `Enqueue` returns `bool`
only for tests; production callers do not branch on it, because a drop
is a lost password-reset email the user recovers by asking again inside
the D2 request caps (3 per address per 15m), not a failure the request
needs to answer for. Every drop increments
`orkestra_auth_mail_dropped_total`, labelled by template id
(`auth.reset_password` from `ForgotPassword` and `auth.mfa_factor_added`
from every second-factor addition are the two enqueued today;
`auth.verify_email` shares the closed label set for when a future caller
adopts the same dispatcher), and logs one throttled WARN
(`mailDropWarningInterval`, one line a minute) naming the reason
(`queue_full` or `dispatcher_stopped`) and the request id — never the
recipient address, which would make the log itself an enumeration
oracle.

**Operational alert:** `orkestra_auth_mail_dropped_total` moving at all
means the queue or the worker count is undersized for the current send
rate — alert on any sustained non-zero rate, not just on a threshold,
since a healthy dispatcher drops nothing. Pair it with SMTP-relay
latency/error metrics from the `notification` module: a slow or failing
relay is the usual reason 16 workers fall behind and the queue fills.

**Shutdown drains, it does not discard outright.** `Stop(ctx)` closes
the current generation's queue and waits up to `mailDrainTimeout` (10s),
or until `ctx` is done, for in-flight and already-queued jobs to finish;
whichever hits first, it then marks the dispatcher stopped. A timeout
or a cancelled context logs a WARN and abandons whatever is still
queued — same recovery path as a drop, the D2 caps. Each detached send
itself runs on `context.WithoutCancel(context.Background())` (the
request that queued it is long gone by the time a worker picks it up)
bounded by its own `mailJobTimeout` (60s), with a per-job `recover()` so
one panicking send cannot take a worker down.

**Restartable across a module disable/enable cycle.** `started` means
"running since the last `Start`", not "`Start` has ever been called":
`AuthModule.Start`/`Stop` (`maintenance.go`) call
`m.mailDispatcher.Start()`/`Stop(ctx)` unconditionally — ahead of the
refresh-token sweep's own lease/tier checks, since mail serves live
requests regardless of whether this replica sweeps anything — so the
registry's hot `StartModule`/`StopModule` cycle (`/admin/modules`)
actually restarts delivery rather than leaving it off after the first
disable: a `Start` after a `Stop` launches a fresh generation (a new
queue, a new worker pool), never resuming the abandoned one.

#### Absolute session cap (ADR-0017 D1)

The refresh TTL is an **idle** timeout — rotation writes a fresh
`now + refreshTTL` on every use, so an active user is never asked to
re-authenticate no matter how long the session has run. `sessionAbsoluteTTL`
(`services/session_cap.go`) bounds total session age from `session.StartedAt`
instead: default `720h` (30 days), range `[services.MinSessionAbsoluteTTL,
services.MaxSessionAbsoluteTTL]` (1h–89d), enforced at the PATCH boundary via
`authDurationBounds` in `config_validation.go` exactly like `accessTokenTTL`
and `passwordResetTokenTTL`. `MaxSessionAbsoluteTTL` leaves
`services.SessionRetentionSafetyMargin` (24h) below `models.AuthSessionRetention`
(90d) — equality is unsafe, because at exactly the retention boundary
Mongo's TTL monitor can delete the session document before the refresh path
evaluates the cap, presenting an expired session as a missing anchor.
`services/session_cap_test.go`'s `TestSessionAbsoluteTTLLeavesRetentionMargin`
pins the strict inequality so changing either constant breaks the build.

Clearing the field is the supported way for a fork to disable the cap
without patching code — `(*AuthPolicyService).SessionAbsoluteTTL` then
returns `0`. This is the one duration in the module whose *empty* value
means something other than "fall back to a default", so it cannot be
resolved through `ModuleConfigService.GetValue`: that accessor's `ok &&
v != ""` guard makes an absent key and an operator-cleared key
indistinguishable, both falling through to the schema `Default` (`"720h"`).
`ModuleConfigService.GetRawValue(ctx, moduleName, key) (string, bool, error)`
(`pkg/sdk/module/config_service.go`) is the narrow accessor added for this:
it reports the active environment's stored value plus whether the key is
actually present, so "present and empty" (disable) and "absent" (never
configured, use the default) are distinguishable. `configValueReader` in
`services/auth_policy_service.go` was extended with `GetRawValue` to expose
it to `SessionAbsoluteTTL`; `GetValue` itself is unchanged, so no existing
caller's behaviour shifts.

**The third return value is load-bearing, and the reason `SessionAbsoluteTTL`
returns `(time.Duration, error)`.** A failed `module_configs` read is not an
absence — it says *nothing* about the key. Collapsing it into `("", false)`
(which the accessor originally did) made a transient read failure take the
"absent" branch and answer with the 30-day default, so a deployment that had
deliberately cleared `sessionAbsoluteTTL` got the cap **back** for the
duration of the outage — irreversibly signing out every session older than 30
days that refreshed in that window. Every other failure on this path fails
closed to 503; that one silently substituted a different policy. Both layers
now propagate: `GetRawValue` returns the error, `SessionAbsoluteTTL` maps it
to `ErrSessionEnforcementUnavailable`, and `sessionWithinAbsoluteCap`
propagates it to the 503 the handler already emits. Pinned by
`TestSessionAbsoluteTTL_ReadErrorDoesNotApplyTheDefault`,
`TestSessionWithinAbsoluteCap_PolicyReadErrorFailsClosed`, and (at the SDK
layer, hermetically, against an unreachable Mongo)
`TestGetRawValue_ReadFailureIsNotAbsence`. **A `nil` document is still an
absence, not an error** — a module with no config document has genuinely said
nothing.

Enforcement is `(*authService).sessionWithinAbsoluteCap`, called by **both**
`RefreshTokensWithRiskAssessment` and `MintAccessTokenFromRefresh` — see the
"A session has a maximum age" invariant below for why the non-rotating path
is not optional. Reaching the cap runs `expireSessionForMaxAge`: revoke the
session's refresh rows with `models.RevokeReasonSessionMaxAge`, CAS the
session document inactive via `AuthSessionRepository.ExpireSessionForMaxAge`,
push the sid onto the Redis denylist. Only the caller that **wins** the CAS
emits `orkestra_auth_session_cap_expiries_total` and the
`session_max_age_reached` security event, so concurrent refreshes on one
session count once. A repository error at any of those steps returns
`ErrSessionEnforcementUnavailable` (fail closed, never a cap expiry); a
denylist failure *after* durable revocation returns
`SessionRevocationDegradedError`, because the logout did happen and the
caller must still clear the cookie. A clean not-found — or a row with
neither `StartedAt` nor `CreatedAt` — fails **open** under a measured
compatibility window, counting
`orkestra_auth_session_anchor_anomalies_total{kind="missing"|"zero_timestamp"}`;
that rule is to be tightened to fail-closed in the first minor release after
30 consecutive production days at zero, tracked in
[#277](https://github.com/orkestra-cc/orkestra/issues/277). A row with `StartedAt` zero but a
usable `CreatedAt` is **not** an anomaly — it has a perfectly good anchor,
and counting it would poison the observation window.

**The cap outcomes above, and the refresh-path outcomes beside them, surface
as seven distinct HTTP responses**
(`writeRefreshErr`, called from all three refresh-flow handlers —
`RefreshTokensWithHeaderHTTP`, `GetSessionHTTP`, `RefreshTokensHTTP`):
`ErrSessionEnforcementUnavailable` is **503** `session_enforcement_unavailable`
— never a 401, because reporting a storage outage as an authentication
failure would train clients to discard a session that is still perfectly
valid, and the caller may retry once storage recovers. **The same code
covers an unreadable session document on the session-state read below.**
`ErrSessionMaxAgeReached` is **401** `session_max_age_reached` — distinct
from `refresh_token_replay` because "revoked" is inaccurate for a session
that simply aged out.
`ErrRefreshSessionInactive` is **401** `session_revoked` — the presented
row is valid but the session document it belongs to has been terminated.
**Both entry points read the session document on every call**
(`refuseTerminatedSession`, before the cap and before any write), because a
rotation racing a revocation's bulk `UpdateMany` could insert its successor
after the update scanned and keep a dead session alive under a row nothing
would ever look at again; and because a session ended by any path — self
revoke, admin kill, password change, replay verdict, cap — must not be
refreshable from a copy of its cookie. The code is the one `RequireAuth`
emits for the same fact, so both SPAs' terminal-401 handling already covers
it, and the cookie is cleared (the allowlist below). A **missing** session
document is deliberately not this error: that is the ADR-0017 compatibility
window the cap measures (#277), untouched. The read runs whether or not the
cap is enabled — the cap's own "disabled costs nothing" rule is about the
cap's query, not this one. Pinned by `refresh_session_inactive_test.go` and
`refresh_session_inactive_http_test.go`.
`ErrRefreshRotationRaced` is **409** `refresh_rotation_raced` — a sibling
tab won the CAS inside `RefreshRotationGrace` against a healthy family, so
the browser already holds the successor cookie and one retry lands. It is
kept off the 401 path precisely because every client reads a 401 there as
a sign-out; the grace-window rule itself is under **Refresh tokens** below.

`ErrRefreshLookupUnavailable` is **503** `refresh_lookup_unavailable` — the
refresh path could not be *completed* because infrastructure failed: the token
store or user store was unreachable, signing failed, the rotating write
failed, **the picker in front of the rotation could not classify a cookie
candidate** (`PeekRefreshToken`'s lookup), **the rotation-race classifier
could not read the family state** (`benignRotationRetry`'s `FamilyRevoked`, or
the post-CAS re-read), **or the read-only mint behind the picker failed on one
of its own three reads** (`MintAccessTokenFromRefresh`'s `GetByTokenAny`, its
`GetUserByID`, its `GenerateAccessTokenForSessionWithAMR`), **or no verifying
key was loaded at all** (`ErrJWTKeysNotLoaded` at the `ValidateRefreshToken`
call that opens each of those three entry points). The race-classifier
pair is the destructive case: both used to fold
"could not read" into "revoked" and run `handleRefreshReplay`, so a store
hiccup during a legitimate multi-tab race revoked the family the winner had
just renewed and signed every tab out. `benignRotationRetry` now returns
`(benign, err)` — three states, not two — and on the error both callers answer
503 **without** revoking. A replay verdict that *was* reached still answers 401
even if its `RevokeFamily` fails: fail closed denies the current request, it
does not invent a verdict and persist it.
Before this, ELEVEN of those thirteen sites were wrapped
generically and answered as a codeless 401, so a Mongo blip during a refresh
reached the SPA as the same answer a dead refresh token produces and no
client-side rule could separate them. The picker case is the one that
actually answers a browser: the cookie handlers never reach the rotation
until every candidate is classified, so `pickRefreshCandidate` now returns a
lookup error as a third value, and on that input the handlers answer 503
**and suppress the rotated-token replay fallback** — a candidate the store
could not read may have been the valid successor, and revoking that family
is the PR-D D-9 regression in a new shape. A user who is genuinely **gone**
still answers 401 (`errors.Is(err, iface.ErrUserNotFound)`) — the
distinction is what stops this becoming a blanket 503 that never lets a dead
session end. Every emitting site wraps the sentinel *and* the underlying
error (`fmt.Errorf("…: %w: %w", ErrRefreshLookupUnavailable, err)`) so the
cause survives into the log while `errors.Is` still classifies. The cookie
is never expired on this outcome (`clearRefreshCookieOnTerminalRefreshErr`
is an allowlist), and `refreshFailureOutcome` logs it as
`lookup_unavailable`, not `invalid_token`.

**Scope, precisely:** the thirteen sites are the four infrastructure wraps inside
`RefreshTokensWithRiskAssessment` (token lookup, user lookup, mint, rotating
write), `PeekRefreshToken`'s lookup, the two race-classifier reads —
`benignRotationRetry`'s `FamilyRevoked` and the post-CAS re-read in the
`ErrTokenAlreadyRotated` branch — the three inside
`MintAccessTokenFromRefresh` (its own `GetByTokenAny`, its `GetUserByID`, its
`GenerateAccessTokenForSessionWithAMR`), and the three `ValidateRefreshToken`
calls that OPEN those same three entry points — for `ErrJWTKeysNotLoaded`
only. So `POST /v1/auth/{tier}/refresh-cookie`,
`POST /v1/auth/{tier}/refresh` **and** `GET /v1/auth/session` are each covered
end to end. The rule the race-classifier pair
encodes: **an unreadable family state answers 503 and revokes nothing;
replay may fire only on a family state that was actually read.** A readable
state behaves exactly as before — inside the grace window against a healthy
family it is `ErrRefreshRotationRaced` (409), outside it or against a revoked
family it is `handleRefreshReplay` + 401.

The mint's three were the residual, closed by spec v20 (follow-up 9). They are
reachable precisely because Peek and Mint issue **separate** reads: a blip
opening between them gave Peek-OK → Mint-fail → a codeless 401 on session
bootstrap, which is the one status a client reads as the end of the session.
Its user lookup carries the same not-found-first split as the rotation's, so a
genuinely deleted account still ends the session with a 401 — a blanket 503
there would strand it in a retry loop that never resolves. The absolute-cap
return between them stays **unwrapped**: it propagates
`ErrSessionMaxAgeReached` / `ErrSessionEnforcementUnavailable` verbatim and
wrapping it would break `writeRefreshErr`'s branch order (ADR-0017 owns it).
**No handler change was needed:** `GetSessionHTTP` already routes the mint's
error through `writeRefreshErr`, `refreshFailureOutcome` already logs it as
`lookup_unavailable`, and the cookie-clear allowlist already excludes the
sentinel.

The last three (spec v22, follow-up 15) are a different route into the same
misclassification and they need no handler change either. `ValidateRefreshToken`
opens all three entry points, and each used to fold **every** validation
failure into one `invalid refresh token` string — so a boot with no verifying
key answered `/refresh`, `/refresh-cookie` and `/session` exactly the way a
dead session is answered. Only `ErrJWTKeysNotLoaded` splits off to the
sentinel: a malformed JWT, a bad signature, a wrong token type, a wrong
audience and an expired refresh row are **verdicts** and keep their wrap and
their 401, which is what stops the split from becoming a blanket 503. The
signing sites need nothing — `GenerateEnhancedAccessToken` and its two
siblings return the same sentinel, but their callers are the mint wraps
already counted above. The test hook is `breakVerifyingKey()` in
`refresh_orchestration_test.go`, the public-key twin of `breakSigningKey()`:
`validateTokenEnhanced` returns before `jwt.Parse`, so a test seeds a
perfectly valid refresh row and still gets the sentinel
(`refresh_infra_classification_test.go`'s `TestKeysNotLoaded_*`).

> **The same code is also emitted by `shared/middleware.AuthMiddleware`,
> and that is the path that actually reaches a user.** The three refresh
> handlers above are read by machinery, not people: `frontend-admin`'s
> `performRefresh` discards the body on `!res.ok`, and `/v1/auth/session`
> is classified as an auth check whose toast is suppressed. What a
> capped-out user actually hits is their still-live access token meeting
> the denylist on the next protected request — which used to answer the
> generic `session_revoked`. `Revoke` stores the reason as the Redis
> **value**, and `IsRevoked` was already issuing the `GET` and discarding
> it, so the middleware now reads it through the optional
> `services.SessionRevocationReasonReader` extension and maps
> `models.RevokeReasonSessionMaxAge` to `session_max_age_reached`. The
> extension is discovered by type assertion, not added to
> `SessionRevocationService`, so a fork's own implementation keeps
> compiling and simply gets the generic wording. No extra round-trip.
> Covered by `require_auth_test.go`'s `TestRequireAuth_SessionMaxAge_*`
> trio, including the fallback for a reason-blind service.
>
> **The middleware's 401 codes, and the one a client may act on.**
> `RequireAuth`'s credential-rejection path emits exactly three
> top-level codes, all from `shared/middleware/auth.go`:
> `session_revoked` and `session_max_age_reached` (above), and
> **`access_token_expired`** — a well-formed, correctly signed token
> that simply aged out (`sendAccessTokenExpired`, plus
> `WWW-Authenticate: Bearer error="access_token_expired"`). (A fourth,
> `step_up_required`, can come out of `RequireAuth` too, but from
> *after* the credential was accepted: `setUserContext`'s
> impersonation-bypass branch, `sendMFARequired`.) Every other
> rejection on the credential path — missing bearer, malformed, forged
> signature — keeps the **codeless** generic 401 it has
> always had: `sendErrorResponse`
> puts the `AppError`'s code in `errors[0].value`, and for an
> `AuthenticationError` that is `INVALID_CREDENTIALS`, the same value a
> wrong password produces, so it discriminates nothing. That is
> deliberate — the codes are a small, closed set, not a per-branch
> taxonomy. A **wrong-audience** token is not in that list: on every
> mounted router `RequireAudience` runs in FRONT of `RequireAuth` and
> answers it first with `401 audience_mismatch`
> (`shared/middleware/audience.go:102-108`), so `RequireAuth`'s codeless
> 401 is only what a wrong audience would get on a router that mounted
> `RequireAuth` alone.
>
> **A fourth code leaves the same branch and is deliberately NOT a 401.**
> `ErrJWTKeysNotLoaded` — no verifying key loaded — used to fall through to
> `errors.TokenInvalidError()`, so every protected route on both tiers
> answered a boot misconfiguration with the codeless 401 above. It now gets
> **503 `token_verification_unavailable`** from `sendTokenVerificationUnavailable`,
> modelled on `sendPolicyUnavailable` (the middleware's other 503) down to
> omitting both `WWW-Authenticate` and `errors[]` — the header names a scheme
> to retry with and there is none. The status is the point: this is a
> boot-time state, not a blip, so no client-side retry can help and no client
> should read it as its own session ending; "the server cannot authenticate
> anyone" is the true statement. The comparison is `==`, not `errors.Is`,
> because `validateTokenEnhanced` returns the sentinel unwrapped exactly as it
> returns `ErrTokenExpired` — and because in `auth.go` the identifier `errors`
> is the **shared** `internal/shared/errors` package, so `errors.Is` there
> would not compile. Nothing about what is *accepted* changed. Like
> `access_token_expired`, it must keep **exactly one emitter** in `backend/`.
> Covered by `require_auth_test.go`'s
> `TestRequireAuth_KeysNotLoaded_Returns503TokenVerificationUnavailable` and
> the bound `TestRequireAuth_VerifiableRejections_CarryNoUnavailableCode`. The
> refresh path's half of the same fix is the three `ValidateRefreshToken`
> sites above.
>
> `access_token_expired` is the **only non-terminal one of the three**:
> the other two say the session is gone and the client must clear and
> re-authenticate, while this one says the credential aged out and the
> sanctioned recovery (`401` → `POST /v1/auth/{tier}/refresh-cookie` →
> retry, ADR-0020) will work — so it is the only code on this path a
> client should answer by refreshing. It is also the client's proof that the
> retry is *safe*: the middleware rejects before dispatch, so a request
> answered with it provably never reached its handler and cannot have
> consumed anything (the alternative — the client inferring expiry from
> its own reckoning of the token's lifetime — cannot cover a token that
> expired in flight, and a loose inference replays a rejected request
> such as a wrong-current-password `change-password`). Two properties
> keep it honest and must stay true: it has **exactly one emitter** in
> `backend/`, and expiry is decided by `jwt.Parse` **before**
> `validateTokenEnhanced`'s own token-type, issuer and audience checks
> (`jwt_service.go`), so a wrong audience or a wrong token type can
> never acquire it. Adding a second emitter, or moving the expiry
> decision after those checks, silently breaks a client that refreshes
> on it. Nothing about what is *accepted* changed when it shipped —
> only what a rejection says about itself — and `RequireAuth` stays
> bearer-only: it rotates nothing and sets no cookie. Covered by
> `require_auth_test.go`'s `TestRequireAuth_ExpiredBearer_*`,
> `TestRequireAuth_NonExpiredRejections_CarryNoExpiredCode` (the bound)
> and `TestRequireAuth_RevokedSession_StillReportsRevokedNotExpired`
> (the terminal code is not shadowed).

> **One writer builds every coded envelope.** All eleven of the middleware's
> coded errors — `sendSessionRevoked` (two codes), `sendAccessTokenExpired`,
> `sendRiskStepUp`, `sendStepUpRequired`, `sendPasswordConfirmRequired`,
> `sendReauthenticationRequired`, `sendPolicyUnavailable`,
> `sendTokenVerificationUnavailable`, `sendMFAEnrollmentRequired`,
> `sendMFARequired` and
> `sendCapabilityRequiredResponse` — now go through **`writeCodedError`** in
> `shared/middleware/auth.go`, and each `send*` is a thin wrapper that names
> its own envelope. Nothing about the wire changed: the golden table in
> `middleware/coded_error_golden_test.go` pins every byte of every one of
> them — status, the exact header set, and the exact body — against literals
> captured off the hand-built emitters *before* the helper existed. Four
> things vary and each is a field of `codedError`: **status** (401, 402, 403,
> 503), **`scheme`** (`schemeBearer`, `schemeMFA`, or `""` for no
> `WWW-Authenticate` — the header's `error=` token is always the `code`),
> **`item`** (the single `errors[]` entry, or nil), and **`extra`**
> (additional top-level fields: `maxAgeSeconds`; `maxAgeSeconds` + `authTime`;
> `riskScore` + `riskThreshold`; `capability` + `tenantId`). Two rules the helper encodes:
> `item`'s **`value` is a parameter, never derived from `code`** —
> `sendRiskStepUp` emits `HIGH_RISK_SESSION` against a `step_up_required`
> code, and one counter-example settles it; and the **zero value omits
> `errors[]`**, so a forgotten field cannot invent one for
> `sendPolicyUnavailable` or `sendTokenVerificationUnavailable`, where adding
> it would be a wire change. `sendErrorResponse` is deliberately **not**
> behind the helper: it routes through `errorManager` and emits no top-level
> `code` at all, which is the distinction the whole section above rests on.
> The two structural guards
> (`TestAuthMiddleware_Fields_CannotReintroduceCookieRotation`,
> `TestAuthGo_ContainsNoCookieRead`) are untouched — the helper adds no
> struct field and reads no cookie.

> **Both SPAs treat the 503 as "retry later", never as a sign-out.**
> `frontend-admin`'s `performRefresh` returns `{ok:false, retry:true}` and
> `frontend-client`'s `refreshAccessToken` returns
> `{status:'unavailable'}`; neither clears the access token, and the
> client also keeps its `localStorage` session marker (clearing it would
> make the sign-out sticky across the next cold load). Both collapsed the
> 503 into the 401 path before, logging the user out for the exact reason
> the 503 exists to prevent. `SessionRevocationDegradedError` is **401 with no
code**: a generic logout, since a partially degraded cap logout must not
claim a completely recorded cap expiry. The HttpOnly refresh cookie is
expired (`clearRefreshCookieOnTerminalRefreshErr`, called immediately
before `writeRefreshErr` at each of the three call sites) on exactly the
three outcomes where the session is durably gone — cap expiry, a
terminated session (`ErrRefreshSessionInactive`) and the degraded logout —
and deliberately left alone on
`ErrSessionEnforcementUnavailable`, where durable logout is not known to
have completed. Redux state cleanup on the frontend is not a substitute:
without the expiring `Set-Cookie`, the browser keeps presenting a cookie
for a session that is durably dead.

`accountLockoutDuration` and `accountLockoutThreshold` are **deliberately
excluded** from this validator: neither governs an already-issued
credential, and an absurd value there is self-punishing (an operator who
sets a year-long lockout locks out real users, not an attacker) rather
than exploitable.

### OAuth provider credentials (admin-managed)

| Provider | Key | Type | Seed env var |
|---|---|---|---|
| Google | `googleClientId` | string | `OAUTH_GOOGLE_CLIENT_ID` |
| Google | `googleClientSecret` | secret | `OAUTH_GOOGLE_CLIENT_SECRET` |
| Google | `googleRedirectURL` | string | `OAUTH_GOOGLE_REDIRECT_URL` |
| Google | `googleAndroidClientId` | string | `OAUTH_GOOGLE_ANDROID_CLIENT_ID` |
| Google | `googleIOSClientId` | string | `OAUTH_GOOGLE_IOS_CLIENT_ID` |
| Apple | `appleClientId` | string | `OAUTH_APPLE_CLIENT_ID` |
| Apple | `appleTeamId` / `appleKeyId` | string | `OAUTH_APPLE_TEAM_ID` / `OAUTH_APPLE_KEY_ID` |
| Apple | `applePrivateKey` | secret | `OAUTH_APPLE_PRIVATE_KEY` (inline PEM) |
| Apple | `applePrivateKeyPath` | string | `OAUTH_APPLE_PRIVATE_KEY_PATH` (file fallback) |
| Apple | `appleRedirectURL` | string | `OAUTH_APPLE_REDIRECT_URL` |
| Apple | `appleIOSClientId` / `appleAndroidClientId` | string | `OAUTH_APPLE_IOS_CLIENT_ID` / `OAUTH_APPLE_ANDROID_CLIENT_ID` |
| GitHub | `githubClientId` / `githubClientSecret` / `githubRedirectURL` | string / secret / string | `OAUTH_GITHUB_*` |
| Discord | `discordClientId` / `discordClientSecret` / `discordRedirectURL` | string / secret / string | `OAUTH_DISCORD_*` |

### Process-scoped (env vars only)

Every duration value below — env var or admin-managed — is read by the
same parser, `internal/shared/utils.ParseDuration` (ADR-0017): anything
`time.ParseDuration` accepts, plus a bare `<number>d` day suffix
(`30d`, `0.5d`). Before ADR-0017 the env path (`config.parseDuration`)
accepted `d` and the admin/module path (`AuthPolicyService`,
`module.go`'s `parseDurationEnv`) did not — the same string meant two
different things depending on where it was typed, and
`AUTH_DEVICE_TRUST_DURATION=30d` silently fell back to its default.

| Env var | Purpose | Default |
|---|---|---|
| `AUTH_JWT_PRIVATE_KEY` / `AUTH_JWT_PUBLIC_KEY` | RS256 key pair (paths or PEM) | — (required) |
| `AUTH_REQUIRE_EMAIL_VERIFICATION` | Gate signup on successful verification | `true` in prod, `false` otherwise |
| `AUTH_OPERATOR_PASSWORD_LOGIN_BREAK_GLASS` | **Emergency only.** Read once at boot into `cfg.Auth.OperatorPasswordLoginBreakGlass` and handed to `AuthPolicyService.SetOperatorBreakGlass` by `module.go::Init`, which also logs a WARN on **every** boot while it is set. Rescues `POST /v1/auth/operator/login` (and the MFA/WebAuthn completion of a challenge that login created) when `passwordLoginEnabledAdmin` is `false` **or** unreadable — see "Login method invariant" and "Password-login gate verdicts" above. It opens nothing else: not registration, not forgot/reset, not password-confirm, not the unlink guard, not `AuthMethodsView`, not the client surface, and it never bypasses `loginEnabledAdmin` or the MFA / low-risk / RBAC gates on the config repair that follows. There is no unset path short of a restart. `docker/.env.example` carries the five-step drill. | `false` |
| `JWT_ACCESS_TOKEN_EXPIRY` | Access-token TTL — **level 2 of `admin accessTokenTTL → JWT_ACCESS_TOKEN_EXPIRY → 15m`, and on a seeded install it is not the level that governs.** `accessTokenTTL` is declared in `ConfigSchema` with `Default: "15m"` and **no `EnvVar`**, so `buildInitialConfig` seeds it on first boot, `backfillSchemaKeys` back-fills it into older documents, and `GetValue`'s `schemaFallback` returns the same default even for a key an operator has cleared. `AuthPolicyService.AccessTokenTTL` therefore answers with a positive duration on any readable, parsable document — not the `0` that would let `accessTokenLifetime` fall through — and this variable is consulted only when the `module_configs` document is missing, unreadable, **or holding a value the parser rejects** — a malformed persisted value makes `clampPersistedDuration` return its `0` fallback, which is the "warn, fall through to env" row of the ADR-0017 D6 table above, and it needs an out-of-band write because the PATCH validator refuses a malformed value. **Change the TTL at `/admin/modules/auth` (or `PATCH /v1/admin/modules/auth`), not here** — a `60s` set here alone was observed to change nothing until the admin key was PATCHed to `1m`. ADR-0017 D5 repaired this chain at the policy layer, where the policy's own 15m default used to swallow "unset"; the schema default re-forms it one layer down. Documented, not changed: moving the default would alter the effective TTL of every seeded deployment. A value outside `[MinAccessTokenTTL, MaxAccessTokenTTL]` (1m–24h) is **refused with a 422** at the PATCH boundary (`validateAuthDurations`) and **clamped with a warning** at the two levels that cannot surface one — `clampPersistedDuration` on read, and `NewJWTService` for this variable — because below 1m the SPA's proactive refresh would rotate the token on every request (ADR-0020 D3, #317). | `15m` |
| `JWT_REFRESH_TOKEN_EXPIRY` | Refresh-token TTL — and, because rotation writes `now + this` on every use, the **idle** timeout: this many days without a refresh ends the session. The absolute cap is the separate `sessionAbsoluteTTL`. The `refreshTTL <= 0 → 720h` guard in `NewJWTService` is unreachable through configuration. | `7d` |
| `AUTH_DEVICE_TRUST_DURATION` | "Remember this device" trust-grant lifetime (`models.DeviceTrustDuration`), read via `parseDurationEnv` in `module.go`. Accepts the `d` suffix (`30d`); malformed or unset logs a warning and falls back to the default. | `30d` (720h) |
| `COOKIE_NAME_REFRESH` / `COOKIE_SECURE` / `COOKIE_SAME_SITE` / `COOKIE_HTTP_ONLY` | Refresh-token cookie attributes shared across audiences. `COOKIE_NAME_REFRESH` names the refresh cookie (the SPA holds the access token in memory, so there is no access-token cookie); defaults to `COOKIE_NAME_PREFIX` + `cookie`. **`COOKIE_SAME_SITE` is read into `cfg.Auth.Cookie.SameSite` (`config.go:383`) and never read back** — every mint path writes `http.SameSiteLaxMode` as a literal (`utils/http.go:62,77`, `middleware/device.go:75`, `setup/routes.go:440`, `oauth_state_binding.go:69,84`, `password_handler.go:519`), so there is no configuration path to `SameSite=None`. | set in `cfg.Auth.Cookie` |
| `DEVICE_COOKIE_NAME` | Name of the server-minted device-id cookie (`cfg.Auth.Cookie.DeviceName`, passed to `NewDeviceMiddleware`); defaults to `COOKIE_NAME_PREFIX` + `did`. Must be an RFC 6265 token: an invalid value fails `Config.Validate()`. | set in `cfg.Auth.Cookie` |
| `COOKIE_NAME_PREFIX` | Prefix of every cookie name (`cfg.Auth.Cookie.Prefix`), default `orkestra_`: the refresh (`cookie`) and device (`did`) cookies unless their own variable is set, and always the OAuth state cookie (`oauth_state`, `cfg.Auth.Cookie.OAuthStateName`, read through `oauthStateCookieName`). Cookies ignore the port, so two stacks on one host set distinct prefixes; the console's `cookiePrefix` carries the same value. Letters, digits, `.`, `_` and `-` only (the set the console accepts too): any other value fails `Config.Validate()`. | set in `cfg.Auth.Cookie` |
| `OPERATOR_COOKIE_DOMAIN` | Refresh-cookie `Domain=` for tokens minted on the operator host (`console.*`). ADR-0003 PR-D D-9 — keep this distinct from `CLIENT_COOKIE_DOMAIN` so a session minted on one surface can't be replayed on the other. An empty value mints the cookie without a `Domain` attribute (scoped to the minting host), which is the default in **every** environment since `bdcbb7ab` (`defaultOperatorCookieDomain` / `defaultClientCookieDomain` in `config.go`) because a fixed `*.localhost` domain broke LAN-IP access. | **empty** (all envs; operator-set for a cross-subdomain deployment) |
| `CLIENT_COOKIE_DOMAIN` | Refresh-cookie `Domain=` for tokens minted on the client API host. Same empty default and same reasoning. **It is not a lever for a cross-site SPA/API layout**: the cookie is `SameSite=Lax`, and SameSite is computed from the request's site, never from the cookie's `Domain` — put the client SPA and the client API on the same site instead (in dev both are `client.localhost`; see `docker/AGENTS.md` → "Client tier: the SPA and the client API must be same-site"). | **empty** (all envs; operator-set for a cross-subdomain deployment) |
| `FRONTEND_URL` | Legacy single-host SPA origin. Used to build `verify-email` / `reset-password` links in transactional email and as the fallback when the per-tier values below are empty. | `http://localhost:8080` |
| `OPERATOR_FRONTEND_URL` | Operator-tier SPA origin (`console.*`). Verification + reset links minted by the operator-tier `PasswordAuthService` use this host. Empty falls back to `FRONTEND_URL`. | empty |
| `CLIENT_FRONTEND_URL` | Client-tier SPA origin (`app.*`). Set this so signups landing on the client API host get verify links pointing at the client SPA, not the operator console. Empty falls back to `FRONTEND_URL`. | empty |
| `APP_NAME` / `SUPPORT_EMAIL` | Rendered into verification/reset email templates. `APP_NAME` is also the base of the TOTP issuer (below). The compose files do not pass it to the backend. | `Orkestra` / empty |

### Resolver API

`OAuthConfigResolver` is the single entry point handlers use to read OAuth settings. Never read `cfg.Auth.Google/Apple/GitHub/Discord` directly — those fields are still populated from env vars for the Load path but are effectively dead code for the OAuth handlers.

| Method | Returns |
|---|---|
| `OAuthWebProviderUsable(ctx, audience, provider)` | `(*OAuthProviderConfig, bool, error)` — **the web path.** ONE `ActiveConfigRequiredModule` read; strict toggle (`{provider}Enabled{Admin,Client}`: absent → schema default `false`, malformed → unusable + WARN naming the key) then `ProviderStructurallyConfigured` over the same view, then the config the provider is built from — no check-then-reread. `(nil, false, nil)` is a per-provider defect; a non-nil error (missing document, repository error, undecryptable stored secret) is document-level and maps to **503 `auth.policy_unavailable`** |
| `UsableWebProviders(ctx, audience)` | `([]models.OAuthProvider, error)` — the above over `WebProviderOrder` (google, apple, github, discord) from one read; served by `GET /v1/auth/{tier}/providers` |
| `Get(ctx, provider)` | `(*OAuthProviderConfig, bool)` — **legacy per-key path, mobile only**; `false` means client ID is empty. Every key is a separate `module_configs` read and a decrypt failure silently falls back to the env var — which is why the web flow does not use it |
| `RedirectURL(ctx, provider)` | Web callback URL, or `""` (legacy) |
| `MobileAudience(ctx, provider, platform)` | The native client ID (`ios_client_id` / `android_client_id`) for mobile ID-token validation. `""` — a refusal — for any other platform, an unset native ID, or a native ID equal to the web one; **never** the web client ID |
| `ConfiguredProviders(ctx)` | Legacy "has a client ID" list; no longer serves `/providers` |

`services.OAuthResolver` is the interface `AuthHandler` holds (the concrete resolver satisfies it; tests inject a fake). `ProviderStructurallyConfigured(p, fields, probe)` is the single exported pure predicate — `clientId ≠ "" ∧ redirectURL ≠ "" ∧ secret present` (apple: `teamId ∧ keyId ∧ (inline key ∨ readable non-empty key file)`) — and receives secret **presence** only; the PR 3 validator reuses it against the target snapshot.

### OAuth state-encoded tier dispatch (ADR-0003 PR-D D-6)

The OAuth `state` parameter is a **signed HS256 JWT** carrying the audience tier the flow was started for:

```json
{ "tier": "operator" | "client" | "", "csrf": "<32-byte-base64url>", "exp": <now + 10min>, "iat": <now> }
```

- **HMAC secret** is derived deterministically from `cfg.Auth.JWT.PrivateKey` (`SHA-256("orkestra-oauth-state-secret-v1\x00" || PKCS8(privateKey))`). Every replica reaches the same secret without an env var; rotation is implicit when JWT keys rotate.
- **CSRF nonce doubles as the Redis key** that holds the per-flow side data (provider, redirectUri, deviceInfo, securityContext). The Redis row also stores `tier`; the callback cross-checks `state.tier == redis.tier` to defeat any tamper that touches only one half.
- **Per-audience start endpoints** mount under `/v1/auth/{operator,client}/{providers,oauth/login,google/mobile/begin,google/mobile,apple/mobile/begin,apple/mobile}` via `RegisterOAuthStartRoutes(api, mount)`. Each tier-bound `AuthHandler` instance has `tier` set so its start endpoints stamp the matching value into the JWT. Legacy `/v1/auth/...` start endpoints stamp `tier=""` so callbacks self-handle on the legacy `authService` (preserves any in-flight pre-cutover flows).
- **Single shared callback** stays at `/v1/auth/oauth/{provider}/callback` (one redirect URI per provider, no IdP-side duplication). **What the IdP receives is the auth module config `auth.<provider>RedirectURL`** — read per request by `services.OAuthConfigResolver` and handed to the authorization URL and the code exchange alike; an operator edits it at `/admin/modules/auth`, and `OAUTH_*_REDIRECT_URL` only *seeds* it — **it is not inert after first boot**. The schema field carries no `Default`, so on a stock install (`docker/.env.example` ships all four commented out) the key is **absent** from the document: `GetValue`'s `schemaFallback` and `ActiveConfigView.Effective` both answer from `os.Getenv(EnvVar)` while it is absent or empty, and every boot's `SeedFromModules` → `backfillSchemaKeys` persists that value into the active profile. Only a **stored non-empty** value makes the variable inert — the admin key then wins, and editing the env var changes nothing until the field is cleared. With neither set the value resolves empty and `ProviderStructurallyConfigured` refuses the provider. Two **compiled** lists also name that path — `shared/config/config.go`'s four `OAUTH_*_REDIRECT_URL` fallbacks and `utils.NewRedirectURIConfig`'s four backend `AllowedRedirectURIs` entries — but neither is on the OAuth path: `cfg.Auth.<Provider>.RedirectURL` has no reader outside a test, and `ValidateRedirectURI` has no production caller. They carried the pre-`/v1` path until spec §8 #13's fix. `handlers/oauth_redirect_defaults_test.go` pins all eight against the routes `RegisterOAuthRoutes` actually mounts (walked with `chi.Walk`, not a second hand-written list) and against each other — with no runtime read to fail loudly, that test is the *only* thing holding either list to the mount; the allow-list's three non-backend entries — the frontend route and the two mobile deep links — are out of scope by host. The host stays `localhost:3000` because `orkestra_oauth_state` is host-only and `SameSite=Lax`, so the login-POST host and the callback host must be the same host. Mounted exclusively on the operator host mux by the legacy `AuthHandler`. On every callback `dispatchTarget(state.tier)` returns either the legacy handler itself (empty/unknown tier) or the matching tier-bound `AuthHandler` from the `tierDispatch` map; that target's `authService` mints the tokens and that target's `config.Auth.Cookie` controls the refresh-token cookie. Tier-aware mobile ID-token endpoints follow the same mount pattern but bypass state — they invoke their handler instance's `authService` directly.

Wiring (in `module.go::Init`):
- `m.authHandler.SetStateSecret(secret)` + `SetTierDispatch(map[string]*AuthHandler{operator: m.operatorAuthHandler, client: m.clientAuthHandler})` — the dispatcher.
- `m.operatorAuthHandler.SetTier("operator")` + `SetStateSecret(secret)` — operator-tier start endpoints.
- `m.clientAuthHandler.SetTier("client")` + `SetStateSecret(secret)` — client-tier start endpoints (also wired to the client-audience JWT service so minted tokens carry `aud=client`).

### OAuth callback contract (spec §4.10)

Every provider callback runs `completeOAuthCallback` (`handlers/oauth_callback_flow.go`), whose order is **trust before destination**: `resolveStateForCallback(ctx, raw, provider)` checks signature/expiry → browser binding → atomic one-shot take → `tier` → `provider` → link-mode pair, and any failure is a terminal generic **400 with no redirect** — no trusted tier exists yet, so there is no SPA to send anyone to. Only then does the handler dispatch to the tier-bound instance, clear the `orkestra_oauth_state` cookie (if it lives on this host), interpret the IdP's `error`, require the code, resolve the provider **strictly from one config read** (`OAuthWebProviderUsable`, so a provider disabled mid-flow is refused and the provider is built from the value that answered the check) and exchange. Every failure from that point redirects to the **configured tier SPA** (`spaURL()` — `OPERATOR_FRONTEND_URL` / `CLIENT_FRONTEND_URL` → `FRONTEND_URL`, handed to the handler by `module.go` via `SetSPAURL`; the `Origin` header is never read) with a coarse allowlisted code; raw IdP/error text stays in sanitized log fields.

**Where a flow completes depends on who owns the cookie.** Every provider callback is mounted on the operator host, and a response from `console.*` cannot set a cookie for `api.*` (RFC 6265 §5.3; the cross-tier isolation model has no shared parent domain). So an operator/legacy login completes inline (`finishOAuthCompletion`: application half, refresh cookie with the target tier's domain and TTL, redirect), while a **client-tier login is relayed — every terminal outcome of it**: the callback stores an encrypted one-shot `OAuthRelayRecord` (tier, provider, the state's CSRF nonce, then either the user-info map + provider tokens + security context + device info, or the allowlisted `FailureCode` of a flow that already failed; `OAuthRelayTTL` 60 s) and redirects to `{CLIENT_API_URL}/v1/auth/client/oauth/complete?relay=<id>`. `HandleOAuthRelayCompleteHTTP`, on the client host mux, takes the record atomically, **requires** the state cookie its own host set at start to equal the nonce (`verifyRelayBinding`) — the browser binding the operator host had to defer (`verifyOAuthStateBinding` decides on `StartHost` first, so an unrelated operator nonce on `console.*` neither blocks nor binds a client flow) — refuses a missing/foreign cookie, a replay, a link-mode or wrong-tier record with 400 and no redirect, clears the cookie, then either redirects with the recorded failure code or runs the same `finishOAuthCompletion` and sets the client refresh cookie on its own host. A client-tier state with no client surface configured, or whose relay record cannot be stored, is a terminal 400 on the operator host — safe (no token, state consumed) but the only two shapes that cannot clear the start-host cookie, which then expires on its own ten-minute `Max-Age`. A login-CSRF attempt reaches the relay without the attacker's nonce and is refused before any token exists. The relay id is a single-use, browser-bound handle like the IdP code, never a credential.

The wire shape is **closed** and lives in `handlers/oauth_callback_redirect.go`, the only file allowed to build these URLs:

- success: `{spa}/auth/callback?success=true&provider=<google|apple|github|discord>` — the refresh cookie is the only credential; the operator/legacy SPA bootstraps through `GET /v1/auth/session` (operator mux only), while a client-tier SPA bootstraps through `POST /v1/auth/client/refresh-cookie` — mounted per tier by `RegisterTierMountableRoutes` — since `/v1/auth/session` does not exist on the client host;
- failure: `{spa}/auth/callback?success=false&error=<oauth_access_denied | oauth_signup_disabled | oauth_link_disabled | auth.oauth_email_unverified | oauth_provider_unavailable | oauth_login_failed | oauth_identity_unlinked | oauth_identity_conflict | oauth_store_unavailable>` — anything else collapses to `oauth_login_failed`; the last three are the D32 identity codes (`ErrOAuthIdentityUnlinked`, `ErrOAuthIdentityClaimedByOther`, `ErrOAuthStoreUnavailable`; both SPAs map them to `identityUnlinked` / `identityConflict` / `storeUnavailable`), plus `oauth_provider_already_linked` (`ErrOAuthLinkAlreadyExists`: the matched account already has a different identity of this provider — SPA key `providerAlreadyLinked`). The JSON surfaces (mobile completion) map the same sentinels through `oauthErrorResponseFor` to `auth.oauth_store_unavailable` 503, `auth.oauth_identity_unlinked` 403, `auth.oauth_identity_conflict` 409 and `auth.oauth_provider_already_linked` 409; account status and lookup results are never encoded; config uncertainty on this surface is `oauth_provider_unavailable`;
- MFA continuation: `{spa}/auth/callback#requiresMfa=true&mfaToken=<one-shot id>&webauthnAvailable=<bool>` — in the **fragment**, so the five-minute challenge id never reaches a server log, a proxy or a Referer; **no cookie is written** on a partial;
- link mode: `{spa}/user/security?tab=oauth&link=success|failed&provider=<p>[&code=already_linked|duplicate_provider|invalid_userinfo|access_denied|provider_unavailable|internal]` — its own builder, never the login state machine, operator-only.

Every callback and relay response — redirects **and** terminal 400s, whose request URLs carry `state`, `code` or `relay` — sets `Referrer-Policy: no-referrer` and `Cache-Control: no-store` (`writeCallbackRejection` is the only 400 writer). **No callback URL may carry `access_token`, `refresh_token`, `email` or `user_id`** — `TestCallbackURLBuilders_StructuralScan` fails the build on a literal outside the builder file or a forbidden `url.Values` key inside it, and `oauth_callback_flow_test.go` checks every `Location`'s exact parameter names and values. The legacy `success=true&user_id=…&email=…` and the unregistered Huma Apple callback's `access_token=…` are gone.

## HTTP endpoints

Registered from two handlers — `auth_handler.go` for OAuth/session/refresh, `password_handler.go` for password flows.

After the ADR-0003 PR-D D-8 hard cutover tier-aware auth routes are mounted under `/v1/auth/operator/...` (operator host mux) or `/v1/auth/client/...` (client host mux). Use `{tier}` below as a stand-in for `operator` or `client`; mirrored routes issue audience-correct tokens and cookies. Initial-password enrollment is operator-only and has no client counterpart.

The OAuth provider callbacks (`/v1/auth/oauth/{google,apple,discord,github}/callback`) and the OAuth-side session poll (`/v1/auth/session`) stay un-prefixed — the IdP has a single registered redirect URI per provider, and the operator AuthHandler dispatches the resulting flow to the matching tier's authService via the signed-state JWT's `tier` claim.

### Public (no auth required)

| Method | Path | Purpose |
|---|---|---|
| GET | `/v1/auth/{tier}/providers` | List OAuth providers **usable** on this audience — from one strict config read (`OAuthConfigResolver.UsableWebProviders`): the per-surface toggle parsed strictly (absent → `false`, malformed → omitted + WARN naming the key) AND `ProviderStructurallyConfigured` (client ID, redirect URL, secret present; Apple team/key + inline key or readable key file). A document-level failure (missing auth document, repository error, undecryptable stored secret) is **503 `auth.policy_unavailable`**, never an empty list. The unauthenticated login pages drive their social-login buttons off this endpoint; edits resolve on the next request. |
| GET | `/v1/auth/{tier}/policy` | Public slice of admin-managed auth policy: `{registrationEnabled, loginEnabled, passwordMinLength, ...}`. Read by the SPA login + signup pages so kill switches hide the CTA instead of surfacing as a 403 on submit. The pre-existing fields keep their permissive nil-safe reads (deviation 12) — a policy-read failure never affects them. **§4.9 pair:** `passwordLoginEnabled` is the strict, non-null persisted per-surface value on an OK read; it is `null` **only** in the operator emergency case — the policy store is unreadable AND the operator break-glass override is active. `passwordLoginBreakGlassEffective` is **operator-endpoint only** (always `false` on the client tier) and is `true` exactly when the override is configured AND the persisted value is `false` or unreadable, telling the console to render the labelled emergency login form. A read failure **without** the override answers **503** `auth.policy_unavailable` for the whole response — the strict pair must never mask a failure the permissive pair is allowed to shrug off |
| POST | `/v1/auth/{tier}/login/pin` | PIN sign-in: `{username, pin, deviceId?, deviceSecret?, platform?}`. 403 `auth.pin_login_disabled` while the surface toggle is off (nothing counted), 401 `auth.invalid_credentials` for every failure before the PIN is proven right, 429 `auth.too_many_attempts` on a lock, 403 `auth.pin_not_allowed` only after a correct PIN. Refresh token in the HttpOnly cookie only; `platform` is recorded on the session and decides nothing about delivery (ADR-0025 D3) |
| POST | `/v1/auth/{tier}/login/pin/device` | Redeem a one-time enrollment code: `{username, code, deviceId, deviceName?, platform?}` → `{deviceSecret}` once. Own attempt scope (`pin-enroll`); a wrong guess never burns the real code |
| POST | `/v1/auth/{tier}/oauth/login` | Start an OAuth flow. The signed-state JWT carries `tier` so the shared callback dispatches to the matching authService. Refuses with 403 `auth.login_disabled` (kill switch), 403 `auth.oauth_provider_disabled` (per-provider defect) or 503 `auth.policy_unavailable` (document-level), and builds the provider from the same resolved config the check answered with. The stored `RedirectURI` is the configured tier SPA + `/auth/callback`, never the `Origin` header. |
| POST | `/v1/auth/{tier}/google/mobile/begin` | Commit a PKCE S256 `code_challenge`; answers the `nonce` the app hands to Google Sign-In (D35) |
| POST | `/v1/auth/{tier}/apple/mobile/begin` | Same for Sign in with Apple; the app passes the SHA-256 hex of the nonce to the SDK |
| POST | `/v1/auth/{tier}/google/mobile` | Complete: `{id_token, code_verifier}` — the ID token minted with that nonce, plus the verifier; the record is taken once, every miss is one opaque 401; mints tokens with `aud=tier` — or, for a user who holds a second factor, answers `requires_mfa: true` + `mfa_token` (+ `webauthn_available`) and no token, to complete on `/v1/auth/{tier}/mfa/login/verify` |
| POST | `/v1/auth/{tier}/apple/mobile` | Same for Apple |
| GET | `/v1/auth/oauth/google/callback` | Web OAuth callback (raw HTTP). Single shared callback per provider — dispatches to operator or client via `state.tier`; operator/legacy flows complete here, client-tier flows are **relayed** to the client API host under the closed contract below |
| GET | `/v1/auth/oauth/discord/callback` | Web OAuth callback (raw HTTP) |
| POST | `/v1/auth/oauth/apple/callback` | Apple returns form-post, not a redirect (raw HTTP). No dev-only "missing state" fallback: a missing state is a terminal 400 everywhere |
| GET | `/v1/auth/oauth/github/callback` | GitHub web OAuth callback (raw HTTP since PR 2 — the former Huma operation never set the refresh cookie) |
| GET | `/v1/auth/client/oauth/complete` | **Client host mux only.** The relay endpoint that completes a client-tier web login: takes the one-shot relay record, requires the state cookie this host set at start, sets the client refresh cookie, redirects to the client SPA. Not in OpenAPI |
| GET | `/v1/auth/session` | Poll for session after OAuth redirect finishes |
| POST | `/v1/auth/{tier}/register` | Email+password signup. Refuses with 403 `auth.password_login_disabled` when `passwordLoginEnabled{Admin,Client}` is off for **this** surface (strict read; the operator break-glass is invisible here — it never opens registration), and 503 `auth.policy_unavailable` when the policy cannot be established. The very first operator account and `RegisterInitialAdmin` (setup wizard) are the two bootstrap exceptions and bypass the method gate entirely, with no policy read at all |
| POST | `/v1/auth/{tier}/login` | Email+password login. Refuses with 403 `auth.password_login_disabled` per surface, and 503 `auth.policy_unavailable` on an unestablishable policy (a nil policy is an outage, never a legacy allow). The gate sits **after** the `loginEnabledAdmin/Client` kill switch and **before** the lockout peek and `GetUserForAuth`, so the attempt counters and the audit trail see nothing and every email — known or unknown — gets the identical answer. Operator-surface only, the boot-time break-glass converts a stored `false` or a failed read into a rescued login; a direct full-token success then emits the `auth.policy.break_glass_used` audit event (audience, user UUID, session id, source IP — never an email) |
| POST | `/v1/auth/{tier}/verify-email` | Consume a verification token |
| POST | `/v1/auth/{tier}/verify-email/resend` | Request a new verification email |
| POST | `/v1/auth/{tier}/forgot-password` | Send a password reset email. Gated the same strict way (403 `auth.password_login_disabled` / 503 `auth.policy_unavailable`), evaluated **before** the user lookup so the outcome cannot depend on account state, and no reset token is minted. Those two policy errors are the ONLY ones the service returns — every account-specific outcome stays swallowed behind the unchanged generic success body, so propagating them is not an enumeration oracle |
| POST | `/v1/auth/{tier}/reset-password` | Consume a reset token and set a new password. **Not** gated by the password-login toggle — redeeming an already-issued token stays open so a reset in flight when the method is turned off can still complete |
| POST | `/v1/auth/{tier}/accept-invite` | Consume an `admin_invite` token: set the user's password **and** mark email verified atomically. Issued by the operator-side admin invite flow (see user AGENTS.md). Redemption, like `reset-password` and `verify-email`, is **not** gated by the password-login toggle. |
| POST | `/v1/auth/{tier}/refresh` | **Deprecated (ADR-0025 D5), removed in the minor after 0.14.0.** Same renewal as `/refresh-cookie` (`rotateFromRequest`), access token in `X-New-Access-Token`; since 0.14.0 a body-sourced token's successor goes to the cookie too (it used to be returned nowhere). Not in the OpenAPI document |
| POST | `/v1/auth/{tier}/refresh-cookie` | The renewal route: from the `Cookie:` header (consoles), or from `{"refreshToken"}` in a JSON body with no cookie (native apps, ADR-0025 D2). The response body (`refreshCookieBody`) carries the access token, `expiresIn`, the user and provider list — **never the rotated refresh token**, which travels only in the HttpOnly cookie **whatever the source** (`writeRotatedRefresh`, D1). Encoding the whole `TokenResponse` used to echo it in the body, which handed a seven-day rotating credential to any script able to call the endpoint with `credentials: 'include'` and defeated HttpOnly; until 0.14.0 a body-sourced caller still got it there. Pinned by `refresh_cookie_body_test.go` and `refresh_token_channel_test.go` |
| POST | `/v1/auth/{tier}/logout` | Revoke refresh cookie, invalidate session. Public route — identity comes from `resolveLogoutIdentity`, which requires a **signature-verified** refresh cookie or, without one, a verified bearer access token of this tier whenever the request context is anonymous (see Key invariants) |
| POST | `/v1/auth/token` | OAuth2 client-credentials grant for service accounts (machine principals). Un-prefixed — operator-tier only, no client-tier equivalent. `{grantType: client_credentials, clientId, clientSecret}` → `{accessToken, tokenType: Bearer, expiresIn}`, no refresh token. Lockout-capped by the same `AttemptCounter` login uses, on the `client`/`ip` scopes (spec §4.1 D7). See "Service accounts" below |

### Protected (bearer access token required)

| Method | Path | Gate | Purpose |
|---|---|---|---|
| GET | `/v1/auth/{tier}/me` | bearer | Return the current authenticated user. The response `avatar` field is resolved server-side via `blob.ResolveAvatarURL` from `User.AvatarSource`: a fresh presigned GET for `uploaded`, the matching `OAuthLinks[i].OAuthData["picture"]` for `oauth_*`, empty for `initials`. The same resolution runs on every other response builder (login, refresh-cookie session-poll, MFA partial responses) so the SPA sees a stable shape regardless of code path |
| PATCH | `/v1/auth/{tier}/me` | bearer | Self-service preference patch. Strictly allowlisted: `language` (BCP-47, oneof=en/it) and `fullName` (1..100 chars). Response mirrors GET /me so the SPA can replace its cached user document without an extra round-trip. Adding a new mutable preference requires extending `UpdateCurrentUserInput` AND honoring it in `UpdateCurrentUser` — the underlying SDK `UpdateUserInput` shape is wider but NOT pass-through |
| POST | `/v1/auth/{tier}/change-password` | `RequireGlobal()` | Self-service password change |
| GET | `/v1/auth/{tier}/me/pin` | `RequireGlobal()` | Own PIN state (the aggregators' `pin` slice) |
| PUT | `/v1/auth/{tier}/me/pin` | `RequireGlobal()` + `RequireStepUp(5m)` + `RequireSystemPermission("auth.pin_login")` | Set or change the own PIN; 403 `auth.pin_session_forbidden` from a PIN session |
| DELETE | `/v1/auth/{tier}/me/pin`, `/v1/auth/{tier}/me/pin/devices/{deviceId}` | `RequireGlobal()` + `RequireStepUp(5m)` | Remove the own PIN (and devices) / revoke one device |
| POST | `/v1/auth/{tier}/me/pin/enrollment-code` | `RequireGlobal()` + enrolment-proof gate + `RequireSystemPermission("auth.pin_login")` | Mint a device enrollment code for oneself |
| GET | `/v1/admin/{users,client-users}/{userId}/auth-methods/pin` | `user.read` | Another user's PIN state (operator host, both tiers' users) |
| PUT, DELETE | `/v1/admin/{users,client-users}/{userId}/auth-methods/pin` | `user.update` + `RequireStepUp(5m)` | Set / remove another user's PIN; target-tier guard → 403 `user.target_tier_forbidden` |
| POST | `/v1/admin/{users,client-users}/{userId}/auth-methods/pin/enrollment-code` | `user.update` + `RequireStepUp(5m)` | Mint a device enrollment code for the user |
| DELETE | `/v1/admin/{users,client-users}/{userId}/auth-methods/pin/devices/{deviceId}` | `user.update` + `RequireStepUp(5m)` | Revoke one of the user's PIN devices |
| POST | `/v1/auth/operator/me/password` | `RequireGlobal()` + `RequireEnrolmentProof(5m)` | Tier-1 human: atomically add the first password for the verified account email. Body `{newPassword}` only; 200 on creation, 403 when email is unverified or password login is disabled, 409 `auth.password_already_set` on an existing hash or a lost creation race, 503 on unavailable policy/capability. No client route; see "Initial-password enrollment" below |
| POST | `/v1/auth/{tier}/mfa/enroll/begin` | `RequireGlobal()` + `RequireEnrolmentProof(5m)` | Start TOTP enrollment — returns `{challengeId, secret, provisioningUri}` |
| POST | `/v1/auth/{tier}/mfa/enroll/confirm` | `RequireGlobal()` + `RequireEnrolmentProof(5m)` | Confirm enrollment with a TOTP code, receive 10 one-shot backup codes. Gated **as well as** `begin` — the factor set can change between the two halves. When it **replaces** an existing TOTP secret it is a removal too, and carries a removal's consequences (D16); a first enrolment carries none. Either way it emits a security event and the `auth.mfa_factor_added` email. Capped per (audience, user) by the **`mfa-enroll`** attempt scope — its own budget, never the step-up one — so 5 rejected codes in 5 minutes answer 429 `auth.too_many_attempts` with `Retry-After`; a wrong code answers 401 `auth.mfa_code_invalid` |
| GET | `/v1/auth/{tier}/me/mfa` | `RequireGlobal()` | Return `{status, type, backupCodesRemaining}` |
| POST | `/v1/auth/{tier}/me/mfa/remove` | `RequireGlobal()` + `RequireStepUp(5m)` | Remove every enrolled factor (TOTP row + WebAuthn row, D15) — step-up middleware demands a <5min MFA proof; request body is empty. Also bumps the MFA epoch, revokes every device-trust grant, revokes every session but the caller’s own, and **restarts the enrolment grace clock** — without which an MFA-obliged caller could never enrol again (D16 — see "One rule for every credential change" below) |
| POST | `/v1/auth/{tier}/mfa/verify` | `RequireGlobal()` | Verify TOTP or backup code; mint a stepped-up access token with `amr:["pwd","otp"]` + `last_otp_at=now`. Capped per (audience, user) by the `mfa-verify` attempt scope — 5 failures in 5 minutes answers 429 `auth.too_many_attempts` with `Retry-After` (D20); a backup-code attempt costs exactly one failure however many hashes it compares |
| POST | `/v1/admin/users/{userId}/mfa/reset` | `RequireSystemPermission("system.users.mfa_reset")` + `RequireStepUp(5m)` | Admin: delete every MFA factor (TOTP row + WebAuthn row) an **operator** user holds, bump their MFA epoch, revoke their device trust, terminate **every** session they hold (no session is spared — the caller is not the target), and restart their enrollment grace — `RemoveFactor` (D15) no longer 404s a passkey-only target. Mounted on the operator host; targets `operator_mfa_factors`. A failed termination is recorded as `sessions_terminated: false` and does **not** fail the reset; a failed *removal* is audited as **`admin_mfa_reset_failed`** (→ `auth.mfa.reset_failed`) before the 500 — and, because it may have destroyed one row of two, it still terminates the target’s sessions and still restarts their grace clock, so a 500 never leaves a half-reset account with live MFA-authorised sessions; see "A failed reset is audited under its own event type" below |
| POST | `/v1/admin/client-users/{userId}/mfa/reset` | same gates | Tier-aware companion of the above. Same operator-host mount, but routed through `clientMFAHandler` so the reset operates against `client_users` + `client_mfa_factors` |
| POST | `/v1/auth/{tier}/mfa/webauthn/register/begin` | `RequireGlobal()` + `RequireEnrolmentProof(5m)` | Begin enrolling a passkey — returns `{challengeId, publicKey}` (W3C `PublicKeyCredentialCreationOptions`) |
| POST | `/v1/auth/{tier}/mfa/webauthn/register/finish` | `RequireGlobal()` + `RequireEnrolmentProof(5m)` | Finish enrolling a passkey — body `{challengeId, name, attestationResponse}`, returns the public credential metadata. Gated as well as `begin`, same reason as the TOTP ceremony. An addition: the epoch does **not** move, but it emits `self_passkey_registered` and the `auth.mfa_factor_added` email |
| GET | `/v1/auth/{tier}/me/mfa/webauthn/credentials` | `RequireGlobal()` | List the user's enrolled passkeys (id, name, transports, createdAt, lastUsedAt) |
| DELETE | `/v1/auth/{tier}/me/mfa/webauthn/credentials/{credentialId}` | `RequireGlobal()` + `RequireStepUp(5m)` | Remove one passkey by base64url-encoded credential id. Carries the full removal rule (D16) on **every** removal, not only the last factor — with the enrolment grace clock as the sole exception: it restarts only when the removal took the user’s **last** factor (no surviving passkey, no TOTP row). See "One rule for every credential change" below. A 404 (no such credential) changes nothing and triggers none of it |
| POST | `/v1/auth/{tier}/mfa/webauthn/verify/begin` | `RequireGlobal()` | Begin a step-up assertion using a passkey |
| POST | `/v1/auth/{tier}/mfa/webauthn/verify/finish` | `RequireGlobal()` | Finish a step-up assertion; mints a stepped-up access token with `amr:[..., "otp", "webauthn"]` + `last_otp_at=now`. Under the same `mfa-verify` cap as the TOTP route (D20) — the outer bound the per-challenge counter is not, since `verify/begin` hands out a fresh challenge on demand |
| GET | `/v1/auth/{tier}/me/auth-methods` | `RequireGlobal()` | Self-service: aggregate password / MFA / OAuth state of the calling user. Same `models.AuthMethodsView` shape the admin route returns. Drives the `/user/security` page header |
| GET | `/v1/auth/{tier}/me/sessions` | `RequireGlobal()` | Self-service: list active sessions for the caller. `IsCurrent` flag stamped from JWT `sid` |
| DELETE | `/v1/auth/{tier}/me/oauth/{provider}` | `RequireGlobal()` + `RequireStepUp(5m)` | Self-service: unlink one of the caller's OAuth identities. Service-layer last-credential safeguard rejects with 409 `last_credential` when removing would leave the user with no **usable** login — usable links and a usable password only; 503 `auth.policy_unavailable` when usability cannot be established; 409 `credential_change_in_progress` while another removal holds the account; 503 `auth.oauth_store_unavailable` when the identity store or the lock store cannot answer |
| POST | `/v1/auth/{tier}/me/oauth/link/{provider}` | `RequireGlobal()` + `RequireStepUp(5m)` | Self-service: start the OAuth flow that adds a new sign-in provider to the caller's account. Returns `{authUrl, state}` — the SPA navigates to `authUrl`; the shared callback redirects back to `/user/security?tab=oauth&link=success\|failed&provider=<x>[&code=already_linked\|duplicate_provider\|invalid_userinfo\|access_denied\|provider_unavailable\|internal]`. The signed-state JWT carries `mode=link` + `linkUserUUID` so the callback binds the new identity to the authenticated user without trusting any query-string parameter. Provider usability is checked the same strict way as the login start. Operator-only: link mode never relays. |
| DELETE | `/v1/auth/{tier}/me/sessions/{sessionId}` | `RequireGlobal()` + `RequireStepUp(5m)` | Self-service: revoke one session by UUID. Returns 409 `cannot_revoke_current` when the target sid matches the caller's JWT — logout is the right tool for that |
| DELETE | `/v1/auth/{tier}/me/sessions` | `RequireGlobal()` + `RequireStepUp(5m)` | Self-service: revoke every active session except the calling one. Returns `{revoked: int}` |
| POST | `/v1/auth/{tier}/me/mfa/backup-codes/regenerate` | `RequireGlobal()` + `RequireStepUp(5m)` | Self-service: replace the user's TOTP backup-code list with a fresh set. Old codes stop working immediately. Returns `{codes: string[]}` exactly once |
| POST | `/v1/auth/{tier}/me/password-confirm` | `RequireGlobal()` | Self-service: reconfirm password to satisfy `RequireStepUp` when no MFA factor is enrolled. Returns a fresh access token with `amr += "reauth"` + `last_otp_at = now`. Refuses with 409 `auth.password_confirm_unavailable` for users with any MFA factor (must use the MFA path), no password (pure-OAuth account), or a surface whose password method is disabled; **403 `mfa_enrollment_required` when the caller's ROLE obliges a second factor and they have not enrolled one** (D19); 503 `auth.policy_unavailable` when that policy can't be read |
| GET | `/v1/admin/users/{userId}/auth-methods` | `RequireSystemPermission("system.users.admin")` | Admin: aggregate password / MFA / OAuth state of an operator user. Drives the Authentication Methods card on `/admin/user/profile/:userId`. Read-only |
| POST | `/v1/admin/users/{userId}/send-password-reset` | `RequireSystemPermission("system.users.password_reset")` | Admin: trigger the standard password-reset email for an operator user. Operator-side companion of the existing client-user route. Answers **409** `auth.password_login_disabled` when the target's surface rejects the method — minting a reset link there would revoke the target's sessions and leave an unusable password — and 503 `auth.policy_unavailable` on an unestablishable policy. Break-glass never opens it |
| POST | `/v1/admin/users/{userId}/resend-verification` | `RequireSystemPermission("system.users.email_verify_resend")` | Admin: re-emit the email-verification message. Idempotent — already-verified users return 200 with no action |
| DELETE | `/v1/admin/users/{userId}/oauth/{provider}` | `RequireSystemPermission("system.users.oauth_unlink")` + `RequireStepUp(5m)` | Admin: unlink a Google/Apple/GitHub/Discord identity. Service-layer safeguards reject self-action (409 `self_action`) and last-**usable**-credential lockout — sole usable link with no usable password returns 409 `last_credential`; uncertainty returns 503 `auth.policy_unavailable`; 409 `credential_change_in_progress` while another removal holds the account; 503 `auth.oauth_store_unavailable` when the identity store or the lock store cannot answer |
| GET | `/v1/admin/service-accounts` | `RequireSystemPermission("auth.service_accounts.read")` | List service accounts with live active-credential counts. Never returns secrets |
| GET | `/v1/admin/service-accounts/{id}` | `RequireSystemPermission("auth.service_accounts.read")` | Get one service account plus its full credential history (active and revoked) |
| POST | `/v1/admin/service-accounts` | `RequireSystemPermission("auth.service_accounts.manage")` + `RequireStepUp(5m)` | Create a service account (`{name}`) — mints the `kind=service` user row plus its first credential. Response carries `clientId` + `clientSecret` exactly once. `201` |
| PATCH | `/v1/admin/service-accounts/{id}` | `RequireSystemPermission("auth.service_accounts.manage")` + `RequireStepUp(5m)` | Rename and/or enable/disable a service account. Only non-nil fields are applied |
| POST | `/v1/admin/service-accounts/{id}/credentials` | `RequireSystemPermission("auth.service_accounts.manage")` + `RequireStepUp(5m)` | Issue a rotation credential. Enforces the max-two-active cap (409 on a third). Response carries the plaintext secret exactly once. `201` |
| DELETE | `/v1/admin/service-accounts/{id}/credentials/{credentialId}` | `RequireSystemPermission("auth.service_accounts.manage")` + `RequireStepUp(5m)` | Revoke a credential. Not idempotent — revoking an already-revoked credential surfaces the same not-found outcome as an unknown id. `204` |

And a public endpoint that completes a login after a partial response:

| Method | Path | Gate | Purpose |
|---|---|---|---|
| POST | `/v1/auth/{tier}/mfa/login/verify` | none (uses `challengeId`) | Complete a login by validating TOTP/backup; mints full token pair with `amr:[source,otp]`. Re-checks the password policy first — see the completion re-check below. Refresh token in the HttpOnly cookie only, whoever opened the challenge (`MFAChallenge.NativeClient`, which used to put it in the body for challenges the mobile route opened, was removed by ADR-0025 D4) |
| POST | `/v1/auth/{tier}/mfa/webauthn/login/begin` | none (uses `loginChallengeId`) | Begin a passkey assertion to satisfy a paused login |
| POST | `/v1/auth/{tier}/mfa/webauthn/login/finish` | none (uses both challenge ids) | Finish a passkey assertion; mints full token pair with `amr:[source, otp, webauthn]`. Same completion re-check, and the same refresh-token rule (cookie only) |

**Completion re-check (both endpoints).** A login paused for MFA must still be an *allowed* login when its second factor lands — otherwise turning `passwordLoginEnabled{Admin,Client}` off leaves every in-flight password login able to complete for the next five minutes. `MFAChallenge` therefore carries `Audience` (`"operator"`/`"client"`, stamped by both producers) and `BreakGlassUsed` (whether the *initial* check was rescued by the operator break-glass — audit context only, never a standing permission), and `recheckPasswordChallenge` (`handlers/mfa_handler.go`, shared by `LoginVerify` and `LoginFinish`) re-evaluates `PasswordLoginDecision` **before** the factor is verified — so a disabled login can neither burn attempt budget nor probe factor state:

- a challenge that is not password-sourced (`LoginMethod == "password"` ∨ `SourceAMR ∋ "pwd"`) is **untouched** — OAuth-sourced logins complete regardless of the password toggle;
- **disabled** → the challenge is atomically consumed, **403** `auth.password_login_disabled`;
- **policy outage** (read failure, or a nil policy service — missing wiring is an outage, never a pass) → **503** `auth.policy_unavailable` with the challenge **retained**, so a transient failure is retryable inside the original TTL;
- **empty or unknown `Audience`** → a pre-toggle in-flight challenge: consumed, **401** with the generic "invalid or expired challenge" wording. Rollout therefore waits one 5-minute challenge TTL after deploy before exposing the switch;
- **allowed** → the flow proceeds unchanged; the one-winner `Consume` stays where it was. The completion that wins it emits exactly one `auth.policy.break_glass_used` when either this decision or the challenge's stamped `BreakGlassUsed` was a rescue.

`change-password` and the self-service MFA routes are deliberately global (no org context) because they're user-level flows.

### MFA implementation notes

- **Privilege policy** lives in `services/mfa_policy.go`. `RoleRequiresMFA(user, memberships)` returns true for `super_admin`, `administrator`, and any org membership carrying `org_owner`/`org_admin`. `developer` is intentionally excluded — its prod downgrade to read-only covers the risk.
- **Grace period defaults to 7 days** (legacy `MFAEnrollmentGraceWindow` constant; runtime value comes from `mfaEnrollmentGraceDays` on the MFA policy tab). A privileged user logging in without a factor has `User.MFAGraceStartedAt` stamped on that login (idempotent via `UserProvider.StartMFAGraceIfUnset`). Past the window, login returns 403 `mfa_enrollment_required`. Granting a privileged role via authz `CreateBinding` also eagerly starts the clock so the configured window begins at promotion, not next login. The master `mfaEnabled` flag short-circuits the obligation entirely without deleting existing enrollments — and without ever stopping a held factor from being asked at sign-in.
- **Login state machine** (`PasswordAuthService.completeLogin`; OAuth mirrors via `AuthService.evaluateMFAForOAuth`). 🔴 **The factors are read FIRST, the obligation second**, and a held factor is asked whatever the role and the `mfaEnabled` switch — `MFARequired` decides who must hold one, never whether a held one is asked. `readLoginFactors` (`services/login_factors.go`) is the one read: the TOTP **and** the webauthn rows through `MFAFactorRepository` (the rows `ConfirmPassword` reads), plus `HasWebAuthnCredentials` when it is wired, which returns `(bool, error)` precisely so an outage can never read as "no passkey". A failed read answers an error wrapping `ErrAuthPolicyUnavailable` (503) and mints nothing. A stored passkey counts even when the WebAuthn checker is not wired (a misconfigured relying party): it is then not offered (`PasskeyOffered`), and a user whose ONLY factor it is gets 503 (`Askable` false, `errNoAskableFactor`) rather than a sign-in on the first factor. The mobile ID-token sign-ins (`/v1/auth/{tier}/{google,apple}/mobile`) answer the pause as `requires_mfa` + `mfa_token` (+ `webauthn_available`) with no token, completed on `/v1/auth/{tier}/mfa/login/verify`. The SDK seam `IssueLoginTokensExternal` (an addon's OIDC bridge) cannot ask a factor, so it refuses a user who holds one with `ErrSecondFactorRequired`. (a) factor held → device trust (password path only) mints the full pair with `device_trust` in `amr`, otherwise a partial 200 `{requiresMfa: true, mfaToken: <challengeId>}` and no access token — client must call `/v1/auth/mfa/login/verify`; a held factor with no challenge service wired is an error, never a full token; (b) no factor, not obliged → full token with `amr:["pwd"]`/`["oauth"]`; (c) no factor, obliged, within grace → full token + `mfaEnrollmentRequired:true` + `mfaGraceExpiresAt`; (d) no factor, obliged, past grace → `ErrMFAEnrollmentRequired` → 403. `GetUserAuthMethods`' `mfaRequired` reports the same obligation (`policy.MFARequired`, switch and role list included). Pinned by `services/mfa_enrolled_factor_login_test.go`.
- Factor secrets are AES-256-GCM encrypted with `MFA_SECRET_ENCRYPTION_KEY` (falls back to `OAUTH_TOKEN_ENCRYPTION_KEY` for single-key dev setups). Backup codes are argon2id hashed via the existing `PasswordService`.
- Challenge state lives in Redis under `mfa:challenge:<uuid>` with a 5-minute TTL; after 5 failed verifications the challenge is deleted. Login challenges additionally carry `DeviceID`/`Platform`/`IPAddress`/`Fingerprint`/`SourceAMR` so the public login-verify endpoint can mint a token pair without re-posting the user's password, plus `Audience` + `BreakGlassUsed` for the completion re-check above.
- **TOTP issuer** (`resolveMFAIssuer`, `mfa_issuer.go`) — the name an authenticator app shows for an entry, next to the email; also the WebAuthn `RPDisplayName`. It is `<APP_NAME or "Orkestra">[ <ENV> outside production][ (<host of FRONTEND_URL>)]`, e.g. `Orkestra staging (orkestra-staging.example.com)`, with no colon (it would split the `otpauth://` label). It is derived from what every backend receives, so a staging needs no setting: with a fixed «Orkestra» a person enrolled with one email in production, staging and another product had identical entries, and on 2026-12-17 used the wrong one. The issuer is a label only — `Verify` checks the code against the secret — so entries enrolled under an earlier issuer keep working (`TestVerify_IndependentOfIssuer`). The console's enrolment dialog reads it back from the provisioning URI and names the entry (`MfaEnrollWizard`, `otpauthIssuer`).
- **TOTP replay guard** — `MFAFactorDoc.LastUsedStep` advances via an atomic `AdvanceLastUsedStep` CAS in the repo (`$or: lastUsedStep < step OR $exists:false`). A captured code cannot be used twice within its 30-second window, whether by the same caller or a concurrent one.
- `JWTClaims.AuthTime` (wire `auth_time`, the OIDC name) and `JWTClaims.MFAEpoch` (wire `mfae`) are the two claims that qualify the markers above. Both are `omitempty` and both read as zero when absent, so a token minted before they shipped is well defined under each: no `auth_time` reads as stale (one re-login for a user who needs it), and no `mfae` matches a user document with no `mfaEpoch`, so a deploy downgrades nobody.
  - **`auth_time` is written by exactly two mint sites** and by nothing else: `PasswordAuthService.issueTokensForSession` — the funnel behind password login, MFA login completion, passkey login completion, `IssueLoginTokens`/`IssueLoginTokensExternal` and `RegisterInitialAdmin` — and `AuthService.GenerateEnhancedTokenPair` (`auth_service.go`, an **exported** interface method — `HandleOAuthCallbackWithLinking` delegates to it, and grepping that method for `AuthTime` finds nothing). Every OAuth completion funnels through it: the web callback, the client-tier relay (`HandleOAuthRelayCompleteHTTP` → `finishOAuthCompletion` → `HandleOAuthCallbackWithLinking` → here) and the mobile Google/Apple ID-token logins. Its `now()` is unconditional, so a future caller that is *not* an interactive authentication would inherit a stamp it should not have. It is **carried unchanged**, never re-stamped, by refresh rotation, `MintAccessTokenFromRefresh`, `ConfirmPasswordWithSecurity` and both step-up mints: a refresh is not an authentication, and re-stamping would make freshness unfalsifiable for any client that refreshes on a timer. The carrier for the step-up trio is `handlers.currentSessionSecurity`, which copies the caller's `claims.AuthTime` into the `SecurityContext` it builds; the carrier across a refresh is the **refresh token itself** (`GenerateEnhancedRefreshToken` stamps it from the same `SecurityContext`), because the refresh row has no such column and the session row is only read when the absolute session cap happens to be enabled. It is deliberately **not** written by `GenerateAccessToken` / `buildTenantScopedClaims` — the client-credentials grant and the dev-token endpoint both mint through there, and a rolling freshness window on a machine token would satisfy an enrolment gate no interactive presence ever backed.
  - **`mfae` is stamped centrally**, in `GenerateEnhancedAccessToken`, off the `*iface.User` every mint already holds, and — because `buildTenantScopedClaims` is a **second** signer that does not route through it — stamped there as well, so the tenant-scoped dev-token path is not the one place the claim goes missing. Those are the only two sites. Both machine mints therefore carry `mfae`, because an epoch is a fact about the subject rather than a proof of presence, and neither carries `auth_time`. It must be the value current when the token was signed; nothing may re-read it at validation time, or the claim asserts nothing. `SecurityContext.AuthTime` is the transport for the first (the mint seams take a `SecurityContext`, not a claims struct, exactly as they do for `AMR`/`LastOTPAt`); `mfae` needs no transport.
  - `shared/middleware.parseClaims` — the sidecar validator, an independent parser — reads both under the same keys. Drift between the two parsers is how a gate ends up reading a claim the minter writes under a different name.
  - **`auth_time` now has exactly one consumer: `RequireEnrolmentProof`'s no-factor branch** (see "Enrolment proof gate" below). Nothing else reads it. `mfae` now has **both halves**: every removal and replacement bumps `User.MFAEpoch` (see "One rule for every credential change" below), and `AuthMiddleware.resolveMFAAuthority` compares `claims.MFAEpoch` against the user's current epoch on every request whose token carries an epoch-governed marker. A token behind the user loses every one of those markers on its **next request**, in the session it was minted for, without a refresh and without depending on a revocation write succeeding. The comparison is **equality**, not "behind": a token claiming an epoch the user never reached is as unbacked as one claiming an epoch they have left.
- `JWTClaims.AMR` (RFC 8176) and `JWTClaims.LastOTPAt` are emitted `omitempty` so pre-Block-A tokens still validate. Password login sets `amr:["pwd"]`, OAuth `amr:["oauth"]`, MFA verify sets `amr:[source,"otp"]` + `last_otp_at=now`, and the password-confirm bypass sets `amr:[source,"reauth"]` + `last_otp_at=now`. ⚠️ **In all three of those, `source` is the caller's claim with every epoch-governed marker stripped** (`priorAMRWithOTP`, `priorAMRFromCtx` — both over `models.WithoutEpochBoundAMR`), because each re-mints under the user's CURRENT epoch with `last_otp_at=now`. Copying the raw claim would launder a removed factor's authority back to life the moment the user reconfirmed a password or verified a different factor — D16's headline property, undone one endpoint over. What each mint stamps is the factor it actually verified, nothing more. The local `"reauth"` marker is accepted by `amrSatisfiesStepUp` (the freshness gates, via `hasFreshSecondFactor`) and **refused** by `amrSatisfiesMFA` (the session-long `RequireMFA` gate) — M-1 closed the drift. A password the caller already typed is a proof of PRESENCE, which is what `RequireStepUp` and `RequireEnrolmentProof` ask for, and not a SECOND FACTOR, which is what `RequireMFA` and Cedar's `principal.mfa_enrolled` ask for. The old argument for accepting it everywhere — `ConfirmPassword` refuses to mint a `reauth` token for a user with any enrolled factor — only ever covered the enrolled population; it said nothing about a no-factor operator walking through `RequireMFA`, or through the personal-tenant impersonation bypass, on a reconfirm alone. ⚠️ **The intended consequence**: an operator who satisfied step-up with a password reconfirm can **no longer impersonate a personal tenant** (`setUserContext`'s bypass) or pass any `RequireMFA()` route — only a real second factor opens those. The marker vocabulary and both predicates are defined once, in `auth/models/amr.go` (`IsSecondFactorAMR` / `IsEpochBoundAMR`), because the middleware and the refresh path are in different packages and had drifted on `device_trust`.
- `RoleMiddleware.RequireMFA()` is applied to the routes whose abuse MFA exists to prevent: authz role + binding mutations (create/update/delete-role, create/delete-binding), tenant scoped mutations (update/delete-org, update-plan, remove-member, create-invite), and module config writes (`update-module`, `update-module-environment`, `set-active-environment`). Read paths stay open. **The gate honours the `mfaEnabled` master switch**: when MFA is globally off (`AuthPolicyService.MFAEnabled` → false) `RequireMFA()` passes through, mirroring `MFARequired`. Without this a never-enrolled operator on an MFA-off install is deadlocked — their password-only token (`amr=["pwd"]`) can never satisfy the gate, so they can't perform the very module/config writes (e.g. enabling an addon, configuring SMTP) needed to run the platform. The switch is read via the wired `StepUpPolicy` (nil-tolerant: when no policy is wired, the gate keeps its legacy unconditional behaviour). `RequireStepUp` is **not** relaxed this way — it keeps demanding a fresh proof and instead offers the `password_confirm_required` reauth fallback for no-factor users.
- `RoleMiddleware.RequireStepUp(maxAge)` is a stricter variant applied to catastrophic / irreversible actions (currently `POST /v1/auth/me/mfa/remove`, `DELETE /v1/auth/{tier}/me/mfa/webauthn/credentials/{id}`, `POST /v1/admin/{users,client-users}/{id}/mfa/reset`, the self-service OAuth link/unlink + session revoke/revoke-all, backup-code regeneration, and the service-account mutations). It checks both that the caller's **resolved MFA authority** contains an MFA-or-reauth marker AND that `last_otp_at` is within `maxAge` of now — a session-long MFA proof is not enough. "Resolved" is the epoch's doing: `hasFreshSecondFactor` reads `mfaAuthorityFrom(r.Context(), claims)`, not `claims.AMR`, so a second factor removed since the token was minted fails freshness even inside `maxAge`. `"reauth"` is unaffected — the epoch governs MFA credentials, and a password is not one. The check itself lives in `hasFreshSecondFactor`, shared with `RequireEnrolmentProof` so the two freshness gates cannot drift. The middleware emits **four** distinct envelopes so the frontend can pick the right modal without a second round-trip:
  - **`code="step_up_required"`** (401) — user has an MFA factor; ask for a fresh OTP / passkey. The global `StepUpModal` drives the user through `/mfa/verify` (or WebAuthn assertion) and replays.
  - **`code="password_confirm_required"`** (401) — user has **no** MFA factor enrolled, the policy doesn't require them to, the password is still an accepted credential for the token's audience, AND the user has a password set (`PasswordSetLookup`; a lookup error keeps this answer, since the reconfirm endpoint still verifies the password). The `PasswordConfirmModal` posts the password to `/v1/auth/{tier}/me/password-confirm`; the response mints a fresh access token with `amr += "reauth"` + `last_otp_at = now`, which the middleware then accepts via `amrSatisfiesStepUp` (the `"reauth"` marker is treated as a satisfied proof).
  - **`code="mfa_enrollment_required"`** (403) — the user's role obligates MFA but they haven't enrolled, **or** the per-surface password method is disabled (`passwordLoginEnabled{Admin,Client}` = false), **or** the account has no password (OAuth-only: `PasswordSetLookup`, registered as `module.ServicePasswordSetLookup` by `newPasswordSetLookup` from both tiers' user providers and wired in `cmd/server/main.go`; its detail names the missing password), so no reconfirm can be offered. No bypass — the SPA nudges them to enroll a factor.
  - **`code="auth.policy_unavailable"`** (503) — the password-method policy could not be evaluated on the no-factor branch: no `StepUpPolicy` is wired, or `PasswordReauthAllowed` returned an error. Retryable, and deliberately **not** a step-up prompt — an outage must never be dressed up as a user obligation (`mfa_enrollment_required`) or as a modal the user cannot satisfy.

  **The `service` audience reaches this 503, and that is a real behaviour change — not an unreachable case.** The operator mux is mounted for **both** `operator` and `service` audiences (`cmd/server/main.go`), the enrollment lookup falls back to the operator `mfa_factors` repo for any audience that isn't `client` and so answers "no factor" for a service principal (`auth/module.go`), service-account tokens are minted by `GenerateAccessToken` with **no** `amr` and **no** `last_otp_at` (`services/service_account_service.go`) so `amrSatisfiesMFA` is always false and the gate always dispatches, and the service user's role is `guest` so `roleRequiresMFA` is false. Control therefore reaches `PasswordReauthAllowed(ctx, "service")`, which the adapter refuses as an unknown audience → 503. A service account hitting a `RequireStepUp` route (`POST`/`PATCH /v1/admin/service-accounts`, credential issue/revoke, `/v1/admin/users/{id}/mfa/reset`, …) used to get **401 `password_confirm_required`** and now gets **503 `auth.policy_unavailable`**. Neither outcome ever succeeded — service accounts carry no password hash, so the reconfirm endpoint would refuse them anyway — so this is not a capability or security regression, but it *is* reachable and the status code did change. There is **no** service-kind short-circuit in `internal/shared/middleware/`: giving non-`operator`/`client` audiences a definitive 4xx ("step-up is not available to this principal") is a contract decision the spec has not made, tracked as a follow-up for the spec owner rather than invented here.

  The branching is fed by `SetMFAEnrollmentLookup` (per-tier `MFAFactorRepository.FindByUserAndType` for TOTP + WebAuthn), `SetStepUpPolicy` (the live `*AuthPolicyService`), and `SetUserProvider` (so a stale role on the JWT doesn't shadow a fresh policy check). `SetMFAEpochLookup` is the fourth, and unlike `SetUserProvider` it is **tier-dispatching**: `newMFAEpochLookup(operatorUser, clientUser)` (`auth/module.go`, registered under `module.ServiceMFAEpochLookup`) picks the collection from the token's `aud`, exactly as the enrollment lookup does. `SetUserProvider` receives the **operator** provider only, so reusing it for the epoch would resolve every client UUID against `operator_users`, miss, fail closed, and strip MFA authority from the entire client tier on every request. Wired in `cmd/server/main.go` post-InitAll. Any **enrollment-lookup** error fails closed to the legacy `step_up_required` path — a degraded Mongo must never silently weaken the gate; a **policy** error fails closed to the 503 above. `middleware.StepUpPolicy.PasswordReauthAllowed(ctx, audience string)` is the seam (`*AuthPolicyService.PasswordReauthAllowed` adapts strict `PasswordLoginEnabled` onto the middleware's string audience); its doc comment on the interface is the contract — there is no `middleware/AGENTS.md`. The operator break-glass is **invisible** to it: a temporary override is not a durable login method, so it must not keep the password modal on offer.

- **`module.EnrolmentProofGate.RequireEnrolmentProof(maxAge)` — the enrolment proof gate** (audit findings H-2 / H-3, spec §4.2 D11/D12). It is **not** a method on `RoleMiddleware`: it lives on its own additive sub-interface, reached by type assertion with a fail-closed fallback (see the wiring paragraph below). Applied to the **four** endpoints that create or replace a second factor: TOTP `enroll/begin` + `enroll/confirm` and passkey `register/begin` + `register/finish`, on **both** tiers. Before it, those sat under `RequireGlobal()` alone, so a stolen session-only bearer could attach a passkey to the victim's account — or **replace** their TOTP secret, since `EnrollConfirm` deletes the existing factor after validating a code for the *new* one — and then own the account outright.

  Both halves of each ceremony are gated, not just the first: the factor set can change between `begin` and `confirm`/`finish`, so a `begin` that cleared the gate must not license a `finish` that would not. `/me/mfa`, `/mfa/verify`, `/me/mfa/webauthn/credentials` and `webauthn/verify/*` are unaffected — they read or assert an existing factor, they do not add one.

  **Two shapes of proof, because the two populations have different ones available:**
  - **Caller WITH a factor** → a fresh second factor, exactly what `RequireStepUp` demands (the shared `hasFreshSecondFactor` predicate, so the two gates cannot drift). There is one right answer for them, so this branch emits **`step_up_required` and nothing else** — never `password_confirm_required` (they hold something stronger) and never `mfa_enrollment_required` (they are already enrolled). A fresh `auth_time` does **not** substitute here.
  - **Caller WITHOUT a factor** → a fresh second factor *or* an `auth_time` within `maxAge`, i.e. a recent interactive sign-in. Otherwise the new **401 `reauthentication_required`** (`WWW-Authenticate: Bearer error="reauthentication_required"`, body carrying `maxAgeSeconds` and `authTime`). Deliberately **not** `password_confirm_required`: the users most in need of a *first* enrolment are MFA-obligated accounts inside their grace window, whom the reconfirm endpoint refuses outright, and an OAuth-only account has no password to reconfirm at all. A re-login is the one answer that works for every population.

  **Fail closed, with an answer the caller can act on.** The fresh-second-factor check runs **before** the lookup, because that proof is carried in the signed token and needs no database at all. Everything after it does need one — `auth_time` is only acceptable for a caller who has *no* factor, and that question is unanswerable without the read — so an unwired (`nil`) or erroring `MFAEnrollmentLookup` refuses with `step_up_required`. A degraded Mongo must never be the reason a factor can be added without proof.

  The ordering is what makes that refusal honest (spec §5 edge case 9): a caller who holds a factor can step up and retry, and the retry is honoured off the token while the lookup is still down. Checking the lookup first would have handed an enrolled user a challenge they had already satisfied and could never clear. On a **healthy** lookup the hoist changes nothing — a caller with a fresh factor passes either way — it only stops a token that already carries proof from paying for a read.

  Consumers reach the gate through the additive **`module.EnrolmentProofGate`** sub-interface (`pkg/sdk/module`), type-asserted off the surface's `RoleMiddleware` by `enrolmentGate` in `auth/module.go` — the `iface.OAuthLinkDataUpdater` / `iface.MFAEpochBumper` precedent, so a fork that implements `RoleMiddleware` itself keeps compiling. A **failed** assertion is not a pass-through: it substitutes `middleware.RefuseEnrolmentProof`, which answers `step_up_required` to everyone (delegating to `sendStepUpRequired`, so the envelope cannot drift), and logs one WARN per surface at wiring time naming the interface and the consequence — a fork's missing implementation should surface at boot, not at a user's 401.

  **It deliberately does NOT honour the `mfaEnabled` master switch**, unlike `RequireMFA`. That switch exists to avoid a bootstrap deadlock — a never-enrolled operator must still be able to perform the admin writes that turn MFA on — and no such deadlock exists here: "did you prove presence" is answerable, and meaningful, whether or not MFA is enforced, and a fresh login satisfies the no-factor branch. One consequence to know: on a fresh install the setup-wizard admin holds `amr:["pwd","reauth"]` with `last_otp_at=now`, so they can enrol within five minutes of finishing the wizard and must re-login after that. They hold a password, so they can.

  **A token minted before this shipped carries no `auth_time`**, reads as stale, and costs its holder one re-login. Safe by construction — the failure mode of a missing claim is a re-authentication, never a bypass.

  ⚠️ **The four enrolment endpoints are unreachable with a dev token.** `scripts/devtoken.sh` / `POST /dev/token` mint synthetic users with no `amr`, no `last_otp_at` and — deliberately — no `auth_time`, so they take the no-factor branch and get `reauthentication_required`, and a synthetic user cannot re-login. **MFA enrolment on a dev stack is exercised with a real login, not a dev token.** This is a chosen trade, not an oversight: the alternative, stamping `auth_time` in `buildTenantScopedClaims` / `GenerateAccessToken`, is the same code path the service-account client-credentials grant mints through, and would hand every **service token** a rolling five-minute window that satisfies this gate. A PR whose purpose is to stop tokens from enrolling factors must not hand that ability to machine principals. Exempting the gate outside production was also rejected — a gate that behaves differently in dev is how "worked in dev" reaches production.

  **Residual, stated honestly.** The window is not "a bearer stolen inside `maxAge`" — it is **a party holding the refresh cookie, within `maxAge` of the victim's own interactive login**. `MintAccessTokenFromRefresh` is reachable with that cookie alone and carries `auth_time` forward unchanged (correctly — a refresh is not an authentication, and re-stamping would make freshness unfalsifiable for any client that refreshes on a timer). That is inherent to a refresh cookie being a session credential and is no worse than any other session-bound action, but it is the real bound. Enrolment notification + the audit row make it visible, and the admin MFA reset recovers.

- **Password reconfirm endpoint** — `POST /v1/auth/{tier}/me/password-confirm` lives on `PasswordAuthHandler` (`handlers/password_handler.go`) and is mounted under `RequireGlobal()` only (no step-up gate; it's the bypass). **The `amr` it carries forward is stripped of every epoch-governed marker first** (`priorAMRFromCtx`). Without that, the endpoint reopens the exact hole D16 closes and the enrolled-factor refusal below does **not** cover it, because the refusal fires on callers who *have* a factor: a user self-removes their factor (epoch moves, their own session is spared, the resolver correctly strips `otp` on the next request), then one reconfirm returns `["pwd","otp","reauth"]` at the current epoch — passing `RequireMFA`, `RequireStepUp`, the enrolment gate, Cedar and the personal-tenant impersonation bypass. Stripping is independently right anyway: a `reauth` token is minted only for callers who hold no second factor, so it has no business carrying a second-factor marker. The service-layer `PasswordAuthService.ConfirmPassword` refuses with `ErrPasswordConfirmUnavailable` → 409 `auth.password_confirm_unavailable` when the user has no password (pure-OAuth account), when the per-surface password method is disabled (`passwordLoginEnabled{Admin,Client}` = false — a credential the surface refuses cannot prove presence either, so it takes the *same* 409 branch as "no password hash"), or when the user has any MFA factor enrolled (defensive — a crafted direct call must not be able to downgrade an MFA-required user). **A caller whose ROLE obliges a second factor is refused separately**, with `ErrPasswordConfirmEnrollmentRequired` → **403 `mfa_enrollment_required`** (spec §4.3 D19, M-1's second half): the enrolled-factor refusal above cannot catch them, because the population it exists for has no factor *yet* — an MFA-obligated account inside its grace window could otherwise mint `reauth` and walk every freshness gate on a password alone, which is precisely what the obligation exists to prevent. The obligation is read through `AuthPolicyService.MFARequired`, so the `mfaEnabled` master switch and the `mfaRequiredForRoles` override both apply and an MFA-off install obliges nobody; memberships are resolved through the same `loadMembershipsAsAuthModel` helper `completeLogin` uses for its own MFA decision, so the two cannot disagree about who is obliged. ⚠️ **The GATE can disagree, briefly and on purpose.** `middleware.roleRequiresMFA` re-reads the user (so a changed *system role* is honoured immediately) but passes `claims.Memberships` — the `mbr` claim frozen at mint — while this endpoint reads memberships live. So a user granted `org_owner` since their token was minted is offered `password_confirm_required` by the gate and refused 403 here until their next refresh. It fails safe (the stricter of the two answers wins, and it is the live one), and the `PasswordConfirmModal` falls through to `data.detail` so they read a real message rather than a dead end — but the drift window is now user-visible, where before D19 the endpoint simply served them. Closing it means the middleware reading memberships live on every step-up dispatch, which is a per-request tenant lookup the gate deliberately does not make today. The code is the **middleware's** unprefixed envelope code, not an `errcode` const (`internal/shared/errcode/codes.go` is untouched) — the SPA switches on one value for one situation whether it meets it at the gate or here. The method-policy read is **strict**: the operator break-glass is invisible here, and a policy that cannot be read returns `ErrAuthPolicyUnavailable` → 503 `auth.policy_unavailable` via `mapPasswordError` rather than guessing. A `PasswordAuthService` built without `Policy`+`Audience` therefore 503s this endpoint — production wiring always supplies both, and a consumer-package test can use `services.NewAuthPolicyServiceForTest`. Like `Login` and `ChangePassword`, the password verify itself is now behind the `email`/`ip` attempt-counter lockout (spec D6, M-8) — a locked scope answers `LockedAfter` before the verify runs, and a wrong password charges the counters, mirrors the durable `LockedUntil` lock, and emits `auth.password.reconfirm_failed`. Audit: emits `auth.password.reconfirmed` on success (and resets the email scope), `auth.password.reconfirm_failed` on a wrong password.
- **Session revocation list** — Redis-backed set at `auth:revoked:session:<sid>` checked on every authenticated request by both `AuthMiddleware` and the lightweight public-key-only `JWTValidator` (both satisfy `module.RoleMiddleware`). Populated on logout + change-password; payload is the reason string for operator debugging. Entries auto-expire after a **fixed** 24h + 1min — the maximum access-token lifetime the platform permits, plus clock skew — never a value derived from the live `accessTokenTTL`. Sizing the entry from the current policy value strands tokens on both sides of a policy change: raising the TTL leaves long tokens uncovered, lowering it expires the entry while tokens minted under the old value are still valid. `NewJWTService` clamps every effective access-token lifetime to 24h so the window is always sufficient. ADR-0017 D5. Fails open on Redis errors — a degraded Redis must not lock every user out. Logout invalidates the current sid only; `allDevices=true` still relies on refresh-token revocation (per-user-generation counter is a follow-up).
- **Grace countdown on `/v1/auth/me/mfa`** — response now carries `requiresMfa` + `graceExpiresAt` computed from the user record + JWT memberships, so the frontend banner/countdown can render without relying on the one-shot login response.
- **WebAuthn / passkeys** — second-factor enrollment under `services/webauthn_service.go` + `handlers/webauthn_handler.go`. Library: `github.com/go-webauthn/webauthn`. Configuration: `WEBAUTHN_RP_ID` (eTLD+1 host, no scheme/port) + `WEBAUTHN_RP_ORIGINS` (comma-separated full URLs). Both env vars are optional — if either is missing the module derives them from `FRONTEND_URL` (eg. `http://localhost:8080` → `rpId=localhost`, `origins=[http://localhost:8080]`); if neither resolves, WebAuthn is disabled and the endpoints don't mount. Credentials live as an embedded `webauthnCredentials[]` array on the same `*_mfa_factors` row (one row per user with `type=webauthn`); the (userUuid,type) unique index naturally allows a user to enroll both TOTP and passkeys. Login/step-up via passkey sets `amr=[..., "otp", "webauthn"]` so existing step-up middleware accepts the proof. The partial login response carries `webauthnAvailable: bool` so the verify page can offer the passkey button alongside the code field.

### One rule for every credential change (spec §4.2 D13, §4.3 D16)

Removing or replacing a second factor used to leave every session
MFA-satisfied: the `amr` markers live **in the token** until it expires, so
the caller's own token kept passing `RequireMFA` for its whole lifetime
(audit finding M-2). Four paths change a credential set, and all four now
do the same things — differing only in who the caller is, and in the one
consequence that is deliberately conditional (the grace clock):

| Path | Epoch | Device trust | Sessions | Grace clock | Security event |
|---|---|---|---|---|---|
| self `POST /me/mfa/remove` | bump | revoke (`mfa_factor_removed`) | every one **but the caller's** | **restart** | `self_mfa_removed` |
| admin `POST /v1/admin/{users,client-users}/{id}/mfa/reset` | bump | revoke (`admin_mfa_reset`) | **every** one | **restart** | `admin_mfa_reset` (the handler's own row) |
| `POST /mfa/enroll/confirm` **that replaces** a TOTP row | bump | revoke (`mfa_factor_replaced`) | every one but the caller's | untouched — a factor still exists | `self_mfa_factor_replaced` |
| `DELETE /me/mfa/webauthn/credentials/{id}` — **any** passkey | bump | revoke (`mfa_factor_removed`) | every one but the caller's | restart **only if it took the last factor** | `self_passkey_removed` |

**Why the grace clock is in that table at all.** `MFAGraceStartedAt` is
stamped at a privileged user's first login without a factor and **nothing in
the tree ever clears it** (`ClearMFAGrace` has zero callers). So for a
long-standing administrator the enrolment window lapsed months ago, and
without a restart, removing their last factor is a **one-way door**:
`enroll/begin` answers `reauthentication_required` once their `auth_time`
goes stale, `/me/password-confirm` refuses an MFA-obliged caller (D19), and
the fresh sign-in the SPA sends them to take is itself refused —
"privileged, no factor, grace expired" → `mfa_enrollment_required`
(`PasswordAuthService.completeLogin`). A **sole** administrator would have
no way back in. `AdminReset` has always restarted the clock; the self paths
never did, and now do (`resetMFAGraceClock`,
`handlers/credential_change_sessions.go`).

⚠️ **A spec amendment to §4.3 D16 is OWED for this** — and it is the one on
the list most likely to bite. D16 as written describes **four** unconditional
consequences; the grace restart is a **fifth**, it applies only to the self
paths, and on the passkey route it is the only consequence in the whole rule
that is **conditional**. A future task briefed off the spec verbatim would
implement the four, leave the clock alone, and **reintroduce this exact
lockout** — silently, because nothing in the epoch's own test surface fails
when it is missing. Two smaller amendments are owed alongside it: D16's "at
destruction, not at success" wording has to name the **session** half (the
services' epoch bump alone satisfied it, which is how both handlers kept
success-gating their revocations), and D16 says nothing about what a
**failed** admin reset owes the target, which is why `AdminReset`'s failure
branch stamps the clock on its own authority. Full list in the PR body.

**The passkey path is the one that must ask first.** "Last factor" is the
same disjunction `completeLogin` uses to decide whether a privileged user is
enrolled at all — a surviving TOTP row **or** at least one surviving passkey
— re-read *after* the delete (`WebAuthnHandler.lastFactorGone`, over
`WebAuthnService.HasCredentials` + `MFAService.Status`, the latter wired per
tier via `SetMFAStatusReader`). Restarting it for a user who still holds a
factor would silently move a deadline they are already meeting. The
predicate answers "gone" unless it can positively confirm a survivor: a
needless restart moves a countdown, a missed one costs an administrator
their account. Note this is the **opposite** fail-direction from the epoch
resolver, which reads a failed lookup as "not current" — the two questions
have opposite worst cases.

**Additions never bump the epoch.** A first TOTP enrolment
(`self_mfa_enrolled`) and a passkey registration (`self_passkey_registered`)
emit their event and their email and stop there: authority proven by a
factor that still exists stays valid, and invalidating it would sign a user
out for improving their own security.

**Why the two mechanisms are both needed, and which one is load-bearing.**
The epoch answers "is this token's MFA proof still backed by a factor the
user holds?" on the caller's **current** token — the one no revocation can
reach, and the one an attacker who just enrolled would be holding. Session
revocation answers the different question of whether the *other* bearers of
the account may keep using it. That is why a failed revocation is logged
rather than surfaced (the security-critical half already happened) and why
the admin reset still returns success with `sessions_terminated: false` in
its audit row. The reader is `AuthMiddleware.resolveMFAAuthority`, resolved
once per request in `setUserContext` and consumed by all five gates that read
an MFA marker — `RequireMFA`, `RequireStepUp`, `RequireEnrolmentProof`'s
factor branch, the personal-tenant impersonation bypass, and Cedar's
`principal.mfa_enrolled` via `IsMFAEnrolled`. A token with no epoch-governed
marker costs **no** lookup (the common path), the answer is memoised on the
request context so several gates on one route cost one read, and a lookup
error — including "no such user" — reads as **not current**: a degraded store
must never be the reason a removed factor keeps its authority. An **unwired**
lookup is the one permissive case and restores the exact pre-epoch behaviour,
so a deployment that has not wired it is no weaker than it was before — but
it is **not silent**: `main.go` logs at **ERROR** when
`ServiceMFAEpochLookup` is absent from the registry, naming the consequence.
Louder than `resolveMFAEpochBumper`'s WARN on purpose: that one reports a
fork's `iface.UserProvider` predating the seam, which is supported, while a
missing *lookup* can only mean the auth module did not register the key it
always registers — a wiring regression whose sole symptom would otherwise be
that a removed factor keeps its authority, with every test still green.

⚠️ **The sidecar `JWTValidator` enforces no epoch** — a declared residual. Its
`RequireMFA`/`RequireStepUp` read `claims.AMR` raw, because it never runs
`setUserContext` and so has no resolved authority to consult. `parseClaims`
*does* read `auth_time` and `mfae` (keeping the two parsers from drifting on
the key names), the validator simply does not act on the epoch. Nothing in
this repo constructs one — `NewJWTValidator` exists so a fork's sidecar can
satisfy `module.RoleMiddleware` — so the gap is unreachable in the base, but
a fork that mounts it gets pre-D16 semantics on those two gates.

**The consequences follow the DESTRUCTION, not the success of the call.**
Both write paths can fail part-way, and both apply the epoch bump and the
device-trust revoke anyway:

- `ConfirmEnrollment` deletes the old TOTP row and then has three ways to
  fail before the new one lands (encrypt, backup codes, `Insert`). It
  applies the consequences at the moment of deletion and **returns
  `replaced=true` alongside the error**, which `EnrollConfirm` acts on
  *before* it maps that error — otherwise the flag would be dead on exactly
  the path that needs it, and the caller's retry would find no existing row,
  report `replaced=false`, and never bump at all.
- `RemoveFactor` tracks a `destroyed` flag across its two deletes and
  applies the consequences from a `defer`, so returning the WebAuthn
  delete's error cannot leave a half-reset account — TOTP gone, epoch
  unmoved, trust intact, every session fully MFA-authorised — which is the
  exact state the admin path's failure audit row exists to make visible.
- **The handler halves obey the same rule.** Both `MFAHandler.Remove` and
  `MFAHandler.AdminReset` used to end sessions only on the *success* of
  `RemoveFactor`, so a part-way failure bumped the epoch (correctly, via the
  defer) and yet left every other session alive. They now branch on
  `ErrMFANotEnrolled` alone — that is "nothing existed, so nothing was
  destroyed" — and apply session termination *and* the grace restart on any
  other outcome, before returning the error. The admin failure branch is in
  fact the **only** pass that can still stamp the grace clock: the
  operator's retry answers 404 once the last factor row is gone.

The rule, stated once: **if a credential was destroyed, the epoch moves, the
trust grants go and the sessions end, success or not.** Over-bumping is harmless by
construction (the counter is monotone, and no addition depends on its
value), while under-bumping is M-2 all over again. A delete that itself
failed destroyed nothing and therefore applies nothing —
`applyRemovalConsequences` (`mfa_service.go`) is the single call both paths
make, so they cannot drift on which halves they remember.

**Passkey removal is uniform, not last-factor-only** — for the epoch, the
trust revoke, the sessions and the event. A removed credential is one the
user no longer trusts — a lost or compromised device — and it may have
*created* sessions through the passkey login flow. Neither the session
document nor `amr` records which credential minted which session, so the
rule cannot be narrower than "every other session". **The grace clock is the
single exception**, for the reason given above. A DELETE that matched
nothing changes no credential set and triggers none of it — grace included;
otherwise any bearer could strip its own MFA authority, or restart its own
enrolment deadline, by looping on an unknown id.

**Where each half lives, and why.** The epoch bump, the device-trust revoke
and the security event are in the services (`mfa_service.go`,
`webauthn_service.go`); **session termination is on the handlers**
(`MFAHandler.sessions` / `WebAuthnHandler.sessions`, typed
`services.AuthService`, wired per tier in `module.go` from that tier's own
`authService`). Two reasons it cannot be a service: `iface.SessionTerminator`
declares only `TerminateAllSessionsByUUID` while three of the four paths need
`RevokeAllUserSessionsExcept`, and neither service can learn the caller's
session id — it lives on the request claims, reachable only through
`middleware.GetSessionID(ctx)`. `ConfirmEnrollment` therefore **reports the
replacement outward** (`(codes, replaced, err)`) and `EnrollConfirm` acts on
it. The shared helper is `revokeSessionsExceptCurrent`
(`handlers/credential_change_sessions.go`).

**The epoch seam is optional and degrades, never fails.**
`iface.MFAEpochBumper` is resolved per tier with `module.GetTyped` against
`ServiceOperatorUserProvider` / `ServiceClientUserProvider`
(`resolveMFAEpochBumper`, `module.go`). A fork's `iface.UserProvider` may
predate it — that provider is additive-only by contract — so a missing
implementation logs one WARN per tier at boot, the services log again on
each removal that could not bump, and the platform falls back to session
revocation alone: exactly what it had before the epoch existed. Refusing to
boot, or refusing removals, would be strictly worse. A bump that *errors* is
the same contract: the credential is already gone, and failing the caller
would report a completed removal as not having happened.

**A failed reset is audited under its own event type.** The failure branch
emits **`admin_mfa_reset_failed`**, mapped by `authEventComplianceAction` to
`auth.mfa.reset_failed`, rather than `admin_mfa_reset` with a metadata flag.
The reason is a pre-existing pipeline defect, not a stylistic choice:
`recordAuthEvent` (`auth_service.go`) hardcodes `Success: true` on the
`auth_security_events` row **and** `Outcome: "success"` on the compliance
`iface.AuditEvent`, so **no auth event in the tree can currently record a
failure outcome**. A failure filed under the success type is therefore
indexed as a successful reset, and a SOC2 evidence query — which filters on
`Outcome`, not on a metadata key — would never surface the one row an
operator most needs. Until that hardcoding is fixed (a residual owed to the
spec owner, wider than this module), the **type** is the only field that can
carry the truth. Its metadata carries a classified `error_kind`, never
`err.Error()`: `Metadata` is serialised to `GET /v1/admin/audit-events`, and
an unbounded Mongo driver string can echo namespaces, filter fragments and
server addresses into an API response — the detail goes to `slog.Error`
instead, the same split `revokeSessionsExceptCurrent` uses.

**Every change is announced.** Before this, only backup-code regeneration
emitted anything at all, so an enrolment performed with a stolen bearer
token was invisible. Additions (including a replacement, which adds a new
secret) also send the `auth.mfa_factor_added` email — category
`auth.security`, template id `auth.mfa_factor_added`, seeded EN + IT in
`notification/services/default_templates.go`, data `AppName` / `UserName` /
`FactorType` (`totp`|`passkey`) / `Replaced` / `RequestIP` / `At` /
`SupportEmail`. It goes through the bounded `MailDispatcher`
(`services.MailEnqueuer`), never inline, so a slow relay cannot add latency
to an enrolment. Removals are not emailed: they already end every other
session, which is louder.

### Initial-password enrollment (Tier-1 only)

`POST /v1/auth/operator/me/password` is registered separately by
`PasswordAuthHandler.RegisterInitialPasswordRoute`, under the operator
bearer/audience middleware, `RequireGlobal()`, and the same
`operatorEnrolmentGate` used for MFA enrollment. The five-minute proof gate
requires fresh MFA for a caller with an enrolled factor; a caller without a
factor may use a recent interactive `auth_time`, including OAuth login.
Stale no-factor proof answers 401 `reauthentication_required`; missing fresh
factor proof answers 401 `step_up_required`; unresolved proof fails closed.
Refresh and dev-token issuance do not establish a new interactive proof.

`PasswordAuthService.SetInitialPassword` strictly reads
`passwordLoginEnabledAdmin` through `PasswordLoginEnabled`, never
`PasswordLoginDecision`: disabled answers 403 `auth.password_login_disabled`,
unreadable policy answers 503 `auth.policy_unavailable`, and operator
break-glass cannot create a credential. The caller must be an active,
non-deleted human with `EmailVerified=true` and no password hash. The
account email stays unchanged; the request accepts only `{newPassword}`,
with no email, current password, target UUID, or confirmation field.
Validation and argon2id hashing reuse the live `PasswordService` policy.

The additive `iface.InitialPasswordSetter` capability is resolved from the
**operator** user provider at Init; `iface.UserProvider` is unchanged. A
missing capability in a fork fails closed to 503 `auth.unavailable`. Its
`SetPasswordHashIfUnset` operation is create-only: the Mongo update matches
the non-deleted caller UUID and an absent/empty `passwordHash`, then writes
the hash and both timestamps together. Existing-password and concurrency
losers answer 409 `auth.password_already_set`, without overwriting the
winning credential. Password replacement still uses `change-password`.

After persistence, credential teardown runs unconditionally, independent
of `revokeSessionsOnPasswordChange`: preserve the current SID, revoke every
other refresh credential and active session, denylist their SIDs, and revoke
all device-trust grants with reason `password_added`. Unexpired refresh
history (including revoked/rotating predecessors) is snapshotted before
teardown so the CAS-to-successor-insert gap cannot hide a family. Every
non-current non-empty family is fenced with `RevokeFamily` before session
cleanup; the current SID's families are preserved. Families and SIDs are
deduplicated. Orphan and legacy empty-family SIDs are still revoked and
denylisted. A lineage read or family-fence failure reports incomplete
teardown while the remaining cleanup stages continue. Post-write teardown is best effort; a
failure neither rolls the password back nor turns successful creation into
a retryable failure. The success security event `self_password_added` maps
to compliance action `auth.password.added`, carrying operator audience,
current SID, conservative `otherSessionsRevoked` count and
`teardownComplete` status, with actor/resource UUID and source IP in the
audit envelope. Passwords, hashes, tokens, account email and OAuth profile
data are absent from event metadata.

Tier-2 enrollment, changing the account email, and adding a second password
are explicit non-goals. OAuth links, user UUID, role and memberships remain
intact; the user can subsequently sign in with the verified account email
and password or an active linked OAuth provider.

### Self-service security surface

`handlers/self_user_auth_handler.go` hosts six routes under
`/v1/auth/{tier}/me/...` that power the **`/user/security`** page on
`frontend-admin`. Reads (`auth-methods`, `sessions`) are gated by
`RequireGlobal()` only; destructive endpoints (OAuth unlink, session
revoke, revoke-all, backup-codes regenerate) are gated by
`RequireGlobal()` + `RequireStepUp(5m)` so a fresh MFA proof is
required for credential / session removal. Backup-codes regeneration
lives on `MFAHandler` for cohesion with the rest of the MFA surface.

The service layer reuses the lockout helper extracted from
`AdminUnlinkOAuth` — same usable-credential arithmetic, same
`SetProviderUsability` prelude, same 503 on uncertainty — so a
self-unlink that would leave the user with no usable login method is
rejected with 409 `last_credential`. The
companion **link** endpoint (`POST /me/oauth/link/{provider}`) mints a
signed-state JWT with `Mode=link` + `LinkUserUUID=caller` so the
single shared OAuth callback can bind the returning identity to the
authenticated user without minting fresh tokens. The callback rejects
identities already claimed by another account (`ErrOAuthLinkClaimedByOther`)
or duplicates of an existing provider on the same user
(`ErrOAuthLinkAlreadyExists`); both surface as
`/user/security?tab=oauth&link=failed&code=<reason>` redirects.
Session revocation is the same three-step coordinated op the admin
paths use:
`refreshTokenRepo.RevokeTokensBySession` → flip
`AuthSession.IsActive=false` → push the sid into the Redis revocation
set (`auth:revoked:session:<sid>`) so middleware kills in-flight
access tokens on the next request. The "revoke all except current"
endpoint exists so the caller's response can complete without a
mid-flight 401. Each successful action emits
`slog.Info("self_auth_action", event=..., userUUID=...)`. Persistent
audit rows are tracked under the same `RecordSecurityEvent` follow-up
as the admin paths.

### Admin user-auth surface

`handlers/admin_user_auth_handler.go` hosts four operator-tier admin endpoints under `/v1/admin/users/{userId}/...` that power the **Authentication Methods** card on `/admin/user/profile/:userId`. Each route is in its own router group with its own permission gate; only the unlink route adds `RequireStepUp(5m)`.

- `GET .../auth-methods` — aggregates `User.PasswordHash` presence + `PasswordUpdatedAt`, MFA factor rows from `operator_mfa_factors`, OAuth identities from the provider collection (`activeOAuthLinks` — the source of truth since D32, tombstoned rows excluded; `User.OAuthLinks` is a derived read-model and decides nothing), and email-verification + last-login state into one `models.AuthMethodsView`. Backed by `AuthService.GetUserAuthMethods`. Read-only — gated by `system.users.admin` rather than a new permission since reading is incidental to user administration. **The view splits the password concept:** `hasPasswordSet` is hash presence only, `passwordUsableForLogin` is `hasPasswordSet ∧` the strict per-surface `passwordLoginEnabled{Admin,Client}` policy for this user's tier. "Set / change / last updated" UI reads `hasPasswordSet`; unlink and reset decisions read `passwordUsableForLogin`. `hasUsablePassword` survives one release as a **deprecated alias of `hasPasswordSet`** (not of usability) for wire compatibility. The policy read is strict and fails the whole call with 503 `auth.policy_unavailable` — an outage must not render an unlock the backend would refuse.
- `POST .../send-password-reset` — proxies to `iface.AdminAuthInviter.AdminTriggerPasswordReset` on the operator-tier `*PasswordAuthService`. No step-up — the action emits a notification, it does not read or mutate a credential. `mapAdminInviterError` maps the per-surface method gate to **409** `auth.password_login_disabled` and an unestablishable policy to **503** `auth.policy_unavailable`. An address on the email suppression list is **409** `auth.recipient_suppressed` and an unreadable list **503** `auth.suppression_unavailable` (sentinels `iface.ErrRecipientSuppressed` / `iface.ErrSuppressionListUnavailable`, returned by the service before any token is minted; `PasswordAuthConfig.Suppressions` is `ServiceEmailSuppressionManager`, nil = no check). Without this the route answered `200 "password reset email sent"` for a message the notification module then suppressed. The client-user twin (`POST /v1/admin/client-users/{id}/send-password-reset`, user module `mapInviteErr`) answers identically, matching the **`iface`** sentinels (`iface.ErrPasswordLoginDisabled` / `iface.ErrAuthPolicyUnavailable`) with `errors.Is` — by identity, never by message, and the user module must not import `auth/services`. The auth package's `services.Err*` names are aliases of those same vars, so both halves are one identity.
- `POST .../resend-verification` — same pattern via `AdminResendVerification`. Idempotent (200 with no action when already verified).
- `DELETE .../oauth/{provider}` — backed by `AuthService.AdminUnlinkOAuth`. Service-layer safeguards: rejects `actorUUID == targetUUID` (`ErrAdminSelfAction` → 409 `self_action`) and rejects the operation when it would leave the user with no **usable** login method (`ErrLastCredentialRemoval` → 409 `last_credential`). The guard counts usable credentials, not active rows: `locked := targetUsable ∧ (¬passwordUsable ∨ PasswordHash == "") ∧ remainingUsable == 0`, where `targetUsable` is the target link being active **and** its provider usable, `remainingUsable` counts the other active links whose provider is usable, and `passwordUsable` is the strict per-surface `passwordLoginEnabled{Admin,Client}` read (break-glass invisible). Consequences: a link whose provider is disabled or structurally unconfigured is **removable** and never satisfies the guard on its own; a password hash the surface refuses does not rescue a sole usable link. Both `AdminUnlinkOAuth` and `SelfUnlinkOAuth` precompute usability for every active link through `usableProvidersForLinks` **before** mutating — it calls the `SetProviderUsability` seam (wired in `module.go` over `OAuthConfigResolver.OAuthWebProviderUsable`, one closure shared by both tier bundles). Missing wiring or any policy/provider-config uncertainty refuses with `ErrAuthPolicyUnavailable` → 503 `auth.policy_unavailable` rather than counting a link it cannot vouch for. Step-up gated because the action removes a credential.

**Not-found is classified by identity, not by message.** `mapAdminUserAuthError`, `mapAdminInviterError` and `mapSelfAuthError` (`handlers/self_user_auth_handler.go`) match `errors.Is(err, iface.ErrUserNotFound)` — they used to compare `err.Error() == "user not found"`, which worked only because the sentinel's text is literally that and `user/services` returns it unwrapped, so the next `fmt.Errorf("...: %w", …)` anywhere on the path would have turned a 404 into a 500 with nothing to catch it. `mapAdminInviterError`'s neighbouring `"notifications disabled — cannot send email"` compare became `errors.Is(err, services.ErrNotificationDown)` in the same change. Two consequences worth knowing: `AuthService.SelfLinkOAuthFromCallback`'s nil-user branch had to stop returning a *fresh* `fmt.Errorf("user not found")` — a different error value that only ever matched by text — and now returns `fmt.Errorf("self link: %w", iface.ErrUserNotFound)`; and a **look-alike** error (same message, different identity) now surfaces as a 500 rather than a 404. That is the intended narrowing — but it was **reachable in-tree**, and closing it was part of the same work: `user/services` translated `repository.ErrUserNotFound` (a *different* value with the same message) into the SDK sentinel on its **lookups** only, while eight thin **delegations** returned it raw. `AdminUnlinkOAuth` / `SelfUnlinkOAuth` pass `RemoveOAuthLinkFromUser`'s error straight to these mappers, so a user soft-deleted between the read and the `$pull` would have flipped from 404 to 500. Both the lookups **and** the delegations now translate (`asUserNotFound` in `user/services/user_service.go`), and these two auth methods are pinned to propagate the sentinel rather than rewrite it into an unlink verdict. What is left is a fork obligation: a fork's `iface.UserProvider` must return the SDK sentinel (the same obligation the refresh path and the service-account gate already place on it) rather than its own error with a matching message. Covered by `handlers/error_mapping_test.go`'s `TestMappersClassifyWrappedUserNotFound` / `…ClassifyBareUserNotFound` / `…DoNotClassifyLookalikeNotFound` / `…KeepUnrelatedErrorsAt500` and `TestMapAdminInviterErrorClassifiesWrappedNotificationDown`, plus `services/auth_service_self_link_test.go`'s `TestSelfLinkOAuth_NilUserReturnsTheSDKSentinel`, `services/auth_service_unlink_race_test.go`'s `TestUnlinkRace_*` (the two unlink methods propagate the sentinel; a store failure on the same write does not acquire it), and — in the user module — `user/services`' `TestDelegationsTranslateRepositoryNotFound` / `TestDelegationsLeaveOtherErrorsAlone`. The three modules cannot import one another's services packages, so the chain is established by composition rather than by one end-to-end test.

Each successful action emits three audit lanes in parallel: (1) `slog.Info("auth_security_event", event=…)` for log shipping; (2) one row into `auth_security_events` via `securityEventRepo.Insert` (the auth-private audit collection — Phase 2.1); (3) one row into `compliance_audit_events` via the compliance `iface.AuditSink` when the compliance addon is enabled (Phase 6 of the /admin/users hardening). The compliance lane is driven by `authEventComplianceAction` (`services/auth_service.go`), which maps the internal event-type strings (`admin_password_reset_sent`, `admin_verification_resent`, `admin_oauth_unlink`, `admin_mfa_reset`, `admin_mfa_reset_failed`, plus `self_oauth_unlink` / `self_oauth_link` / `self_session_revoke[_all]`, plus the five credential changes `self_mfa_enrolled` / `self_mfa_factor_replaced` / `self_passkey_registered` / `self_passkey_removed` / `self_mfa_removed`) onto the dotted compliance vocabulary (`auth.password.reset_requested` / `auth.email.verify_resend` / `auth.oauth.unlinked` / `auth.mfa.reset` / `auth.mfa.reset_failed` / `auth.oauth.unlinked.self` / `auth.mfa.enrolled` / `auth.mfa.replaced` / `auth.mfa.passkey_registered` / `auth.mfa.passkey_removed` / `auth.mfa.removed` / …). Unmapped event-types still hit slog + `auth_security_events` but don't get duplicated to compliance — adding an event to the SOC2 view is a deliberate opt-in via the mapping function.

## PIN sign-in

A weak, opt-in username + PIN method for field staff. One `services.PINAuthService` per tier (`pin_wiring.go::buildPINService`), built on the tier's `PasswordAuthService` so a PIN session is minted, counted and audited exactly like every other session. Invariants, each pinned in `services/pin_auth_service_test.go` unless noted:

- **Storage.** The hash lives on the user row (`iface.User.PINHash`, argon2id via `PasswordService`), reached only through `iface.PINCredentialStore` (type assertion on the tier's user provider; absent → the method answers `auth.pin_login_disabled` everywhere). Failure counter and durable lock are separate fields from the password's.
- **Who.** `checkEligible` is the one rule: unique, non-empty username (`CountUsersByUsername == 1`); not a service principal; a **field role** — system role `operator` or `guest`, never `manager`/`developer`/admin, whatever their permission set holds (the seed gives `auth.pin_login` to managers and to non-production developers through their suffix filters; the ceiling is what keeps a PIN session within read + self-service); no privileged membership — memberships read with `loadMembershipsStrict`, so a failed tenant lookup refuses (`ErrAuthPolicyUnavailable`) instead of reading as "none" — `RoleRequiresMFA` (built-in list, even with `mfaEnabled=false`) **or** `policy.MFARequired` (configured roles); **no second factor held** — `readLoginFactors`, the sign-in factor read: a PIN is a whole sign-in on its own, so a user who enrolled a TOTP or a passkey cannot hold or use one (refusing instead of prompting keeps the PIN one credential on an enrolled device and leaves the user password + factor; a failed read refuses with `ErrAuthPolicyUnavailable`, and because `CheckPINSession` runs the same rule, a PIN session of a user who enrolls a factor stops refreshing, pinned by `services/pin_enrolled_factor_test.go`); and, **on the operator tier only**, `auth.pin_login` through `AuthzProvider.HasPermission(user, "", key)` (no evaluator → refused). The authz evaluator resolves system roles from operator users, so a client user's permission is unanswerable: on the client tier the grant is the administrator setting the PIN, and the client self routes carry no permission gate. Evaluated on every set, every enrollment code, every redemption and after every correct PIN.
- **New PINs** have exactly `pinLength` digits and are not a repeated digit or a ±1 run (`validateNewPIN`). Existing PINs keep their length.
- **Admin actions** pass the target-tier guard (`loadAdminTarget`: the actor's database role — read from the **operator** provider (`PINAuthConfig.Actors`) on both tiers, since administrators are operator users — vs the target's, the user module's ladder, `pinRoleTier` kept in step by `TestPIN_AdminCannotReachAboveTheirRole`). The surface toggle is not consulted: a PIN can be prepared before the method is turned on.
- **A PIN session never manages a credential.** `ChangeOwnPIN`, `RemoveOwnPIN` and the self enrollment code refuse any `amr` containing `pin` (403 `auth.pin_session_forbidden`), independently of the route gates. `RequireEnrolmentProof`'s `auth_time` branch refuses a PIN session too (`middleware/step_up_test.go`); `RequireStepUp` already refuses it (no second factor, `last_otp_at` 0).
- **Devices are not device trust.** `{tier}_pin_devices` is a separate registry: an `auth_device_trust` grant lets a password login skip MFA, which a tablet enrolled for a PIN must never do. Binding (`pinRequiresTrustedDevice`, default on) means `deviceId` **and** the server-issued secret (`hashPINSecret` = SHA-256, constant-time compare). A device gets its secret by redeeming a one-time code (`PINEnrollmentCodeStore`, Redis `auth:pin:enroll:<aud>:<user>`, 15 min, one per user, `Peek` then `TakeIf` so a wrong guess never destroys the real code and exactly one redemption wins). Codes are minted by an admin, or by the user from a fresh strong session (enrolment-proof gate).
- **Sign-in order** (`Login`) mirrors the password path: empty input / kill switch / surface toggle / policy read first (nothing counted), then the peek on the shared IP scope + `ScopePIN` (`auth:attempts:pin:<aud>:<username>`, account pair), lookup, live PIN lock (not recorded), device check, verify. Every failure after the peek costs one argon2 verify; a wrong or missing device secret costs a **dummy** verify (the PIN is never checked without the device) and is charged to the attempt **counters only** — it is not a PIN guess, and charging the durable count would let anyone who knows a username walk it to the cap and wipe the worker's PIN and devices. Once the device is proven, the attempt is **reserved before the verify** (`ReserveFailedPIN` of `iface.PINAttemptReserver` is an atomic `$inc` returning the new count, **bound to the PIN hash the sign-in read**): a parallel burst gets distinct counts, so at most `PINMaxConsecutiveFailures` (10) real verifications happen between two successes (`TestPIN_ParallelBurstIsBoundedByTheCap`). A PIN removed (the cap reached by a concurrent request, an administrator) or replaced after the read gets `ErrPINChanged` from the reservation: the attempt is answered as a wrong PIN (dummy verify, counters charged, `pin_changed_during_sign_in`), is never verified against the gone hash and never restarts the counter the removal cleared or the new PIN reset (`TestPIN_AttemptOnAPINRemovedMeanwhileIsNotVerified`, `…ReplacedMeanwhileSpendsNothing`). A user deleted after the read gets the same wrong-PIN answer (`pin_user_deleted_during_sign_in`), not a 503 (`TestPIN_AttemptOnAUserDeletedMeanwhileIsAWrongPIN`). A store without the extension falls back to the unbound `RecordFailedPIN`, with one WARN at wiring (`pin_wiring.go`). A reservation past the cap is refused unverified and **removes the PIN** and its devices (`pin_disabled_after_failures`); a wrong PIN locks on the counter or on every `threshold`-th reservation; a success clears the run. Only after a correct PIN may an answer be specific (403 `auth.pin_not_allowed`).
- **The session** carries `amr ["pin"]`, `last_otp_at` 0, `LoginMethod pin` on the session row **and on the refresh row**, the PIN access lifetime and the PIN idle timeout (`SecurityContext.AccessTTL/RefreshTTL`, clamped in the JWT service). The refresh JWT carries no amr, so `RefreshTokensWithRiskAssessment` and `MintAccessTokenFromRefresh` re-assert `["pin"]` and the lifetimes from the row (`pinSessionMint`) and copy `LoginMethod` forward (`services/pin_refresh_test.go`); the refresh cookie's Max-Age follows `TokenResponse.RefreshExpiresIn`. A re-mint that only adds a marker (MFA/passkey step-up, password reconfirm) keeps the PIN access lifetime too: the JWT service applies it to any access token whose `amr` contains `pin` when the caller set no lifetime (`applyPINLifetime`), and those responses report `expiresIn` from the token's own `exp`.
- **A PIN session is re-validated on every refresh** (rotation and the `/session` mint): `authService.checkPINSession` → `PINAuthService.CheckPINSession` (wired by `buildPINService` through `SetPINSessionChecker`; unset refuses) requires the surface toggle on, the user active and still holding a PIN, the session's device still enrolled when `pinRequiresTrustedDevice` is on, and `checkEligible` to pass — a user promoted or given a privileged membership after signing in stops refreshing (`ErrRefreshSessionInactive`; a store outage is `ErrSessionEnforcementUnavailable`, retry). `Login` re-reads the PIN hash and the device just before issuing tokens and once more right after (`credentialStillCurrent`): a removal or replacement that landed during verification issues nothing, and one that landed during issuance — whose revocation could not see the session yet — has that one session revoked (`RevokePINSession`, `pin_changed_during_sign_in`) — only on a proven change, never on a failed re-read. The device re-read compares the secret hash too, so a re-enrollment during the sign-in counts as a change. `EnrollDevice` likewise re-reads the user after writing the device and, if the code's PIN is no longer the user's, deletes only the row it wrote (`DeleteIfSecret`), never a newer enrollment of the same device.
- **The account-level sign-in rules apply to the PIN too.** The geo block (`PasswordAuthService.countryBlocked`, before any counter, `403 auth.country_blocked`) and the inactive-account auto-disable (`autoDisableIfInactive`, before the `IsActive` check) are the password route's helpers, called by `Login` as well: a dormant field account is disabled, not let in, and its `lastLogin` is not refreshed past the threshold.
- **The admin view carries `canManage`** (`PINAuthService.CanManage`: the caller's `user.update` at global scope), so the console renders a read-only panel for a caller who may only read the user.
- **Enrollment codes are bound to their PIN.** A code records a fingerprint of the PIN hash it was issued for (`PINEnrollmentCode.PIN`); redemption refuses it once that PIN has been removed or replaced, so an outstanding code never enrolls a device for a newer PIN.
- **Toggles**: an explicitly empty `pinLoginEnabled*` / `pinRequiresTrustedDevice` reads as its default (`strictBoolKey`), as `validatePINSettings` accepts it at save time; only a non-empty non-boolean value is the fail-closed `ErrAuthPolicyUnavailable`.
- **Failure writes are bound to the verified hash.** `LockPIN(user, hash, until)` and the failure cap's `ClearPIN(user, hash)` match the hash the attempt was checked against (`iface.ErrPINChanged` otherwise, ignored): an attempt that began before an administrator replaced the PIN never locks or removes the new one. Admin and self removal pass `""` (unconditional).
- **Every credential change ends PIN sessions only** (`authService.RevokePINSessions`, filtered on `LoginMethod`, optionally per device): set, change, remove, device revoke, a device re-enrollment (its old secret's sessions), the failure cap. The MFA epoch is **not** bumped — it governs MFA markers and a PIN session carries none.
- **Audit**: `admin_pin_set`, `admin_pin_removed`, `self_pin_changed`, `self_pin_removed`, `admin_pin_enrollment_code` / `self_pin_enrollment_code`, `pin_device_enrolled`, `admin_pin_device_revoked` / `self_pin_device_revoked`, `pin_disabled_after_failures` — all mapped to `auth.pin.*` compliance actions. GDPR: the auth PII producer exports and purges the devices (`PINDeviceAware`); the hash is never exported.
- **Cedar** (authz): `platform.operator.global_pin_login` mirrors the operator grant; `abac.pin_session_no_destructive` / `abac.pin_session_no_system` forbid a PIN session every delete/admin/manage and `system.*` action. Like every ABAC forbid they are **shadow-only** unless the action is listed in `CEDAR_ENFORCE_ACTIONS`, so the same rule is enforced on the role-table path too: `RequirePermission` and `RequireSystemPermission` refuse a PIN session (`amr` contains `pin`) any key with a `delete`/`admin`/`manage` suffix or under `system.` (403, `reason: pin_session`, `middleware.pinSessionForbidden`) before asking authz — a custom tenant role granting `tenant.delete` to an operator never reaches a PIN session.
- **Config**: six `login` keys (`pinLoginEnabledAdmin/Client` default off — absent means **off**, unlike the password toggle; `pinLength` 4–8; `pinRequiresTrustedDevice` default on; `pinAccessTokenTTL` 1m–24h; `pinRefreshTokenTTL` 15m–7d), validated by `validatePINSettings` + `authDurationBounds`. The PIN does not count towards the login-method invariant: it cannot carry a surface.

## Service accounts

Machine principals (CI jobs, integrations, and other automated callers) are
Tier-1 operator user rows with `Kind: iface.UserKindService` — see
[ADR-0014](../../../../docs/adr/0014-service-accounts-client-credentials.md)
for the design rationale. `services/service_account_service.go` owns the
account + credential lifecycle and the client-credentials grant;
`handlers/service_account_admin_handler.go` (the six admin routes) and
`handlers/service_token_handler.go` (`POST /v1/auth/token`) are thin HTTP
bindings over it.

Invariants:

- **Interactive flows reject `Kind == "service"`.** Password login
  (`services/password_auth_service.go`), every OAuth flow
  (`services/auth_service.go::GenerateEnhancedTokenPair`), and all three
  refresh read paths (`RefreshTokensWithRiskAssessment`,
  `PeekRefreshToken`, `MintAccessTokenFromRefresh`, all in
  `services/auth_service.go`) fail closed on a service principal. The
  `POST /v1/auth/token` client-credentials grant is the **only** path that
  mints a token for a service account.
- **Privileged system roles are unassignable to service accounts.** The
  `user` module's `serviceAccountRoleAllowed` guard
  (`internal/core/user/handlers/user_handler.go`) refuses
  `super_admin`/`administrator` for any `Kind == "service"` user, on both
  create and update, and fails closed — refuses the assignment — even when
  the pre-read needed to classify the target account is unavailable.
- **Secrets are argon2id-hashed via the existing `PasswordService`, shown
  exactly once, capped at two active credentials per account.** The
  plaintext client secret (`sas_`-prefixed) is returned only in the
  create/issue response body and is never persisted or logged. A third
  `IssueCredential` call against an account already holding two active
  credentials returns 409 — the count-then-insert cap is documented
  best-effort (not atomic), not a security boundary.
- **Tokens carry `aud: "service"`; the operator mux accepts
  `{operator, service}`.** `RequireAudience` is variadic set-membership
  (`shared/middleware/audience.go`); the client host mux is unchanged
  (`{client}` only) — service accounts act on the Tier-1 operator surface
  exclusively.
- **`X-Tenant-ID` picks among the account's memberships; anything else is
  403.** A service token is minted like an
  operator token (every membership, `ActingTenantID` = the fallback), and
  `shared/middleware/auth.go::resolveCurrentTenant` applies the operator
  header rule to `aud: service` too: a member tenant is served, a tenant the
  account does not belong to (or that does not exist) resolves nothing and
  `setUserContext` answers 403 `tenant.not_member`. `setUserContext` never
  sends a service token to the impersonation bypass, opt-in or not. Before,
  the header was ignored for service tokens and the fallback tenant was
  served under any header. Pinned by
  `shared/middleware/impersonation_member_test.go`
  (`TestSetUserContext_ServiceAccountTenantHeader`, status and code). Two
  residuals, neither mounted by any route today: `OptionalAuth` resolves no
  tenant for a non-member header and lets the request continue without one
  (as for operators) instead of answering 403; and the sidecar
  `JWTValidator` (`jwt_validator.go`, no non-test caller) never parses `aud`,
  so it treats every token like a client token and serves the acting tenant
  whatever the header says. Mount either and this rule must be carried
  there first.
- **The lifecycle gate classifies its directory read; it does not collapse
  it.** `requireServiceAccount` (`services/service_account_service.go`) is the
  first thing all four `{id}` lifecycle methods run, and it used to fold
  **every** `iface.UserProvider.GetUserByID` error into
  `ErrServiceAccountNotFound` → **404**, so a Mongo outage told an operator
  their service account had been deleted. It now answers 404 only for
  `iface.ErrUserNotFound` (the SDK sentinel `user/services.ErrUserNotFound`
  aliases) and for a non-`service` or nil user; anything else becomes
  `ErrServiceAccountLookupUnavailable`, wrapped `%w: %w` with the cause, which
  `mapServiceAccountAdminError` answers with **503**
  `service_account_lookup_unavailable` (the token lands in `detail` — huma's
  `ErrorModel` has no top-level `code` field). This is
  `ErrRefreshLookupUnavailable`'s class one module over; it is a follow-up
  rather than part of that work only because it is not on the refresh path and
  cannot sign anyone out. A fork's own `UserProvider` **must** return or wrap
  `iface.ErrUserNotFound` for a deleted account, or every unknown id here
  becomes a 503. Deliberately **not** folded in: the Grant path's own user
  lookup still collapses both conditions into `ErrInvalidClientCredentials`
  (401) so a caller cannot learn why it was rejected — changing that is a
  security decision, not a classification one.
- **Disabling an account stops new grants instantly; permissions still
  resolve per request.** `Grant` refuses a disabled account's credentials
  immediately. A token already minted before the disable remains valid for
  up to its access-token TTL (default 15m — see "JWT payload shape"
  above), but because permissions are never embedded in the token,
  unbinding or disabling a service account takes effect on its
  authorization immediately regardless of the bearer token's remaining
  lifetime.

## Service contract

No single interface is exposed from this module — its concrete services are consumed from the registry by type. The one published interface is:

- **`iface.JWTProvider`** (`pkg/sdk/iface/interfaces.go:56-62`) — just `GenerateAccessToken(user *User) (string, error)`. Consumed by the dev module to mint test tokens.

- **`iface.SessionActivityReader`** (`pkg/sdk/iface/push.go`) — `ActiveSessions(ctx, sessionIDs) (map[string]bool, error)`, implemented by **both** tier `authService`s (`ServiceAuthService`, `ServiceClientAuthService`) and consumed by `notification` for the push session filter and the `push_tokens_cleanup` job. A session id maps to `true` only when its session document is `isActive` and unexpired **and** the sid is not in the Redis revocation set. The document is authoritative: a Redis lookup error is logged at Warn and ignored, so push never hard-depends on Redis. Unknown ids are absent (read as false); empty input returns an empty map without a query. Invariant that keeps this honest: every session-ending path flips the document **and** pushes the sid to Redis. `TerminateCurrentSession(ctx, userUUID, sessionUUID)` is the bearer-only logout (no verifiable refresh cookie; user and sid come from the verified bearer, see "Logout identity" below): it ends that one session (refresh rows, document, Redis sid), an unknown or foreign session is a silent no-op. A logout with neither a verifiable bearer nor a verifiable cookie ends nothing, so the session stays active until it is revoked or expires (push clients also unregister with `DELETE /v1/notifications/push/devices/{deviceId}`).
- **`sid` in the request context.** `AuthMiddleware` stamps the JWT `sid` claim (stable across refresh rotation) so handlers read it with `ctxauth.GetSessionID(ctx)`; the notification device registry binds each push token to it.

Everything else (`services.AuthService`, `services.JWTService`, `services.PasswordService`, `services.PasswordAuthService`) is fetched with `MustGetTyped[*services.X]` by `cmd/server/main.go` or by middleware. This is intentional — the surface is too broad to pin as an interface today.

## Key invariants

- **One OAuth identity, one owner — and the boot check that guards it (spec §4.8 D32 item 1).** Both provider collections declare the ordered unique index `(provider, providerId)` (`provider_1_providerId_1`). On an existing install `ensureCollections` cannot be relied on (create-only, non-fatal), so **migration 0010** (`backend/migrations/20260903_oauth_provider_identity_unique.js`, runbook `docs/migrations/0010_oauth_provider_identity_unique.md`) creates it — and *never* decides ownership: every duplicate on that pair is one identity claimed by two different users, which it reports and refuses until an operator names the keeper per identity through a `RESOLVE` map; every deletion is printed. It ends a conflict with `quit(1)`, not `throw`: piped on stdin (the runbook recipe) mongosh swallows a thrown error and exits 0 — measured, and the reason the whole body sits in one `try/catch` that quits. `Start` runs `verifyOAuthIdentityIndex` (`indexLister` seam — `ListIndexes` reads each index's **name and `unique` option**, Mongo-backed by default) on **every** Start: a missing index on either collection — or one that merely carries the name without `unique: true`, which a plain `createIndex` on the same keys auto-generates and `ensureCollections` only logs as drift — sets `oauthIndexMissing`, logs at ERROR, and — never a boot failure, auth is a core module — `HealthCheck` reports degraded while **every OAuth entry point** (`HandleOAuthCallbackWithLinking`, `SelfLinkOAuthFromCallback`) answers `ErrOAuthStoreUnavailable` *before any lookup*, through the `SetOAuthStoreGate` probe `module.go` wires on both tier services (nil = open, so a fork that never wires it keeps today's behaviour). A module restart after the migration lifts the degradation without a redeploy. Pinned by `module_oauth_identity_index_test.go`, `maintenance_oauth_index_test.go`, `maintenance_oauth_index_integration_test.go` (live Mongo) and `services/oauth_store_gate_test.go`; the migration by `20260903_oauth_provider_identity_unique.test.js` (`node --test`, see its header).
- **Credential removal is serialized per account.** `SelfUnlinkOAuth` and `AdminUnlinkOAuth` run the lockout guard *and* the removal inside `withAccountLock`: a Redis `SETNX` on `auth:credential-change:<audience>:<userUuid>` (10 s TTL, released by script only while still ours — `leaseReleaseScript`, on its own clock so a cancelled request cannot strand it), through the `UnlinkLockRedisClient` seam `module.go` wires on both tier services (`SetUnlinkLock`; an adapter without SETNX/EVAL is a boot failure, like the attempt counters). Without it two concurrent unlinks on one account (Google and GitHub, no usable password) each read both links, each pass `wouldLockOutOAuthUnlink` on the *other's* link, and each delete a different row — no way in. The account is what is serialized, not the caller: admin and self contend for the same key. A held lock answers `ErrCredentialChangeInProgress` → 409 `credential_change_in_progress` (retry); a lock store that cannot answer refuses with `ErrOAuthStoreUnavailable` → 503 `auth.oauth_store_unavailable` rather than running the guard unserialized — and `mapSelfAuthError` / `mapAdminUserAuthError` now carry that 503 code for every provider-store outage on the auth-methods and unlink routes instead of a bare 500. Nil lock = unserialized (a fork that never wires it keeps today's behaviour). Pinned by `services/oauth_unlink_serialization_test.go` and `handlers/error_mapping_test.go`.
- **A link flow releases only the row it created.** `claimIdentity` returns `created`: `true` for the insert that won, `false` for the benign duplicate it hands back (two tabs, the same user and identity). `SelfLinkOAuthFromCallback`'s read-model compensation deletes the ownership row only when `created` — the duplicate belongs to the concurrent flow that wrote it, and deleting it would undo that flow's successful link. The signup reservation always creates (a fresh UUID owns nothing), so its `releaseReservation` is unchanged. Pinned by `TestSelfLinkOAuth_ReadModelFailureKeepsARowThisCallDidNotCreate` and `…ReleasesTheRowThisCallCreated`.
- **The first-admin claim is operator-tier only on BOTH signup paths (spec §4.7 D30).** The claimer is wired into both tier bundles, so each path guards by audience itself: the password path through `isOperatorBootstrap`, the OAuth signup branch of `HandleOAuthCallbackWithLinking` through `s.audience != PolicyAudienceClient`. A claim **error** is fatal on both (`claim first admin: %w`) — swallowing it is how a lost race becomes a silent guest and how a broken sentinel store silently stops minting super_admins on an install that looks fresh — while a **lost** race is not an error and falls back to the tier default. The sentinel is claimed with the uuid the account is about to be created with, and `CreateUserFromOAuth` honours that `CreateUserInput.UUID` (as `CreateUserWithPassword` does), because the rollback `Release` deletes only a matching uuid. Pinned by `services/oauth_first_admin_test.go` and `user/services/user_service_oauth_uuid_test.go`.
- **The first-admin sentinel is backfilled on upgraded installs (spec §4.7 D31).** D30's guard protects a *fresh* install; an install upgraded from before the sentinel existed has an administrator and an **unclaimed** sentinel, so the next operator-tier OAuth signup would still win it. `Start` (`maintenance.go::backfillFirstAdminSentinel`) claims it for the oldest existing super_admin on every boot — one deterministic query through `iface.SystemRoleHolderFinder` (resolved at Init via `module.GetTyped` against `ServiceOperatorUserProvider`; `createdAt` then `uuid`, deleted excluded, **deactivated included** because a deactivated super_admin still proves the install was bootstrapped) and one `$setOnInsert` upsert, so replicas converge and a backfill racing a live first signup leaves whoever upserted first. A provider that predates the seam falls back to `GetUserCount` and the placeholder uuid `legacy-backfill`, safe by the sentinel's own contract: nothing reads its userUUID back and `Release` deletes only a matching uuid. A fresh install (zero super_admins) claims nothing. Errors log at ERROR and `Start` still returns nil — auth is a core module, the client tier is already closed by D30, the next boot retries. No migration script. Pinned by `sentinel_backfill_test.go` and `user/services/user_service_finder_test.go`.
- **The provider collection is the source of OAuth identity; every reader is tombstone-aware (spec §4.8 D32 items 3, 6, 7).** `*_oauth_providers` answers "who owns this identity" and "what does this user have"; `user.oauthLinks` is a **derived read-model that decides nothing** — it is repaired lazily on login (`repairEmbeddedOAuthLink`, best-effort, WARN on failure) and never consulted for a decision. Repository: `GetByProviderAndID` and `GetByUserUUID` exclude rows with `unlinkedAt`; `GetByProviderAndIDIncludingUnlinked` is for the one caller that must tell *unlinked* from *never seen*. Service: `activeOAuthLinks` feeds `GetOAuthLinks`, `GetUserAuthMethods`, the admin/self unlink lockout calculation (`wouldLockOutOAuthUnlink` counts provider rows, so a login-created link counts and a tombstoned one does not) and the self-link already-linked check; a store error there is `ErrOAuthStoreUnavailable`. The web callback looks the identity up *including* tombstones and answers `ErrOAuthIdentityUnlinked` **before** the email branch — otherwise auto-link (matched by verified email) would silently re-create the link an operator just removed, and the signup branch would mint a second account for it; a lookup error now fails closed as `ErrOAuthStoreUnavailable` instead of being swallowed into a signup. The account itself is unaffected by a tombstone: the user signs in another way and re-links from Security. **This release reads tombstones and writes none.** An unlink (admin and self) **hard-deletes the provider row** (`deleteProviderRow`, by document uuid — never `UnlinkProvider`, whose last-provider rule would second-guess the lockout calculation) *before* the embedded `$pull`, so the listing and the lockout calculation drop it and the identity stops signing in, exactly as an unlink meant before; no tombstone is written, so an older binary sees what it always saw after an unlink — no row — and the rollback floor holds. D2 replaces the delete with the tombstone write. Pinned by `services/oauth_tombstone_test.go` (the existing unlink / auth-methods fixtures read through `mirrorOAuthRepo`, which presents the seeded embedded links as the provider collection).
- **Ownership is written first, and nothing is minted without it (spec §4.8 D32 items 5 and 8, D33).** `claimIdentity` (`auth_service.go`) is the first durable step of every link path — the web callback's auto-link and signup branches and `SelfLinkOAuthFromCallback` — and the outcome of that one insert decides the flow: success continues; a duplicate key (`repository.ErrOAuthIdentityDuplicate`, the unique `(provider, providerId)` index — the repository no longer read-then-inserts, that was the race the index closes) is re-read *including* tombstones and either continues (same owner — a benign double callback), answers `ErrOAuthIdentityUnlinked` (tombstoned; D2 revives), or answers `ErrOAuthIdentityClaimedByOther` → `oauth_identity_conflict` (self-link maps it to `ErrOAuthLinkClaimedByOther`); any other error is `ErrOAuthStoreUnavailable` → `oauth_store_unavailable`. No session on either refusal. **Signup is a reservation with backwards compensation**, two writes in two modules sharing no transaction: (1) reserve the identity with the uuid the user will be created with, (2) claim the first-admin sentinel when the tier allows, (3) `CreateUserFromOAuth` with that uuid (and the OAuth fields, so the embedded read-model link lands with the account), (4) on failure delete the reservation and release the sentinel — a claim error compensates too. The compensation runs on `context.WithoutCancel` with its own 5 s timeout — a client that disconnects mid-signup must not strand the reservation. A compensation that itself fails is logged and counted in `orkestra_auth_oauth_compensation_failures_total` (unlabelled), never hidden. The signup display name is `signupDisplayName`: the IdP's name, else the email's local part (Apple never carries a name; a type assertion on the missing key would have panicked after the reservation and the sentinel claim). An empty `provider_id`/`sub` is refused before any lookup — it would resolve to whoever holds `(provider, "")`. **Orphan healing (item 8):** a provider row whose `userUuid` names an account `GetUserByID` cannot find is *possibly* a crashed reservation — but "not found" alone proves nothing: a **soft-deleted owner** answers not found too (`GetByID` filters `deletedAt`), and so does an **in-flight signup** whose user row is not written yet. `orphanDisposition` decides through `iface.UserLifecycleStateProvider` (`UserLifecycleState`): `missing` **and** the row older than `oauthOrphanGrace` (60 s) → heal (delete the row, continue as unlinked, the same person completes their signup on that attempt); `deleted` → refuse with `ErrInvalidCredentials`, the row stays with the account; `missing` but young, an `active`/`inactive` answer (inconsistent), a probe error, or a user provider without the probe → `ErrOAuthStoreUnavailable`, retryable, nothing deleted. An **outage** on the user lookup itself is likewise never an absence. A `(userUuid, provider)` duplicate on the insert is classified by `repository.duplicateKeySentinel` as `ErrOAuthProviderAlreadyLinked` → `ErrOAuthLinkAlreadyExists` (the account already has a different identity of this provider; D2 must decide what a tombstoned row on that index means for a re-link), never mistaken for an outage. **D33:** the identity lookup and the email lookup both fail closed on a non-not-found error instead of falling through into auto-link or signup. The self-link path compensates the reverse way: if the embedded append fails after the ownership row is written, the row is deleted (counted on failure) and the call errors. Existing-link logins are unchanged: token refresh, last-used and metadata updates stay best-effort, they are not ownership. Pinned by `services/oauth_ownership_test.go`, `handlers/oauth_callback_redirect_test.go` (the code mapping and the allowlist) and `pkg/sdk/metrics/oauth_compensation_test.go`.
- **PKCE is sent to the providers proven to accept it (spec §4.9 D34).** Both start endpoints (`InitiateOAuthLogin`, `InitiateOAuthLink`) construct the provider first and ask `OAuthProviderInterface.SupportsPKCE()`: when true, `pkceForProvider` (`handlers/oauth_callback_flow.go`) mints a verifier (`internal/shared/utils/pkce.go`, RFC 7636 unreserved set), stores it in the state row (`StoreOAuthStateRequest.CodeVerifier` / `CodeChallenge`) and hands the S256 challenge to `GetAuthURL`; the callback threads `res.info.CodeVerifier` into `oauthExchange` and both closures put it on `CodeExchangeRequest.CodeVerifier`. **`SupportsPKCE` means *proven at the token endpoint*, not *documented***: a provider that ignores `code_challenge` but rejects `code_verifier` breaks the exchange entirely (edge case 24), so Google and Discord are `true` and GitHub and Apple stay `false` — they get neither, exactly the pre-D34 request — until the staging round-trip of spec §7 proves them; promoting one is a one-line change. The dead `ValidateOAuthCallback` and the duplicate PKCE helpers in `shared/utils/crypto.go` are gone; `internal/shared/utils/pkce.go` is the only implementation (moved out of `auth/utils` so the llm module's Sign in with ChatGPT flow shares it). Pinned by `handlers/oauth_pkce_test.go`, `services/oauth_pkce_support_test.go` and `internal/shared/utils/pkce_test.go`.
- **Mobile ID tokens are bound to a server-issued, single-use challenge (spec §4.10 D35).** The mobile routes used to accept an ID token with no nonce, no `iss` check, an `aud` check that was *skipped* when `MobileAudience` answered `""`, and a client-supplied `access_token` stored unverified. Now: `begin` (`handlers/mobile_auth.go`) validates a 43-char base64url `code_challenge`, mints a 32-byte nonce and stores `services.MobileNonceRecord{Provider, Tier, CodeChallenge}` under `oauth:mobile:nonce:` + sha256hex(nonce) for `MobileNonceTTL` (10 min, the web state's lifetime) through `OAuthStateService.StoreMobileNonce`; `complete` validates the token, requires its `nonce` claim (Google carries the nonce verbatim → hash it for the key; Apple carries the SHA-256 hex the SDK was given → use it as is), **takes** the record (`TakeMobileNonce`, a GETDEL — one winner, a failed completion burns it), checks `Provider` and `Tier` against the route, compares `S256(code_verifier)` to the stored challenge in constant time, and only then runs `HandleMobileOAuthCallback` with **no** provider tokens. Every miss — no record, wrong verifier, wrong provider, wrong tier, expired, bad token — is the same `401 Invalid ID token or challenge`; the outcome is logged, never answered. The platform comes from `deviceInfo` for both providers (Google hardcoded `android`). **Both validators** go through `services/idtoken_validation.go::validateIDTokenClaims`: a non-empty expected audience (empty = error, never a skip), signing key by `kid`, signature with `exp` required, `iss` ∈ the provider's canonical set (`GoogleIDTokenIssuers`, `AppleIDTokenIssuers`; `IDTokenValidationRequest.Issuers` overrides, empty means the canonical set — never unchecked), `aud`, and `ExpectedNonce` when set; the caller gets the opaque `ErrInvalidIDToken` and the detail goes to the log (L-27). `UserInfo.Nonce` carries the claim verbatim. What this does NOT defeat: an attacker who observes the completion request itself holds both token and verifier — the same boundary the web flow's cookie binding has. The in-tree Flutter app has no OAuth code, so nothing shipped breaks; a shipped app must target this release or later. Pinned by `handlers/mobile_flow_test.go` and `services/mobile_idtoken_test.go`.
- **The mobile routes accept only a native audience — no web fallback.** `MobileAudience` used to answer the **web** client ID whenever the platform `deviceInfo` reports (from `X-Platform` or the User-Agent, both caller-declared) was not `ios`/`android`, or the native client ID was unset. Since the route then answered the refresh token in the body (and, through `MFAChallenge.NativeClient`, so did the second-factor finishes it opened), a script in a page able to obtain a web ID token — Google Identity Services or Sign in with Apple JS on an origin registered for that client ID — could take a renewable session in JSON. Now the expected audience is the native client ID of the platform, **trimmed and distinct from the web one**; anything else is `""` and `completeMobileAuth` refuses with the one opaque 401 (log outcome `native_audience_unset`) **before** parsing the token or reaching `HandleMobileOAuthCallback`, so no session and no challenge is opened. A native ID equal to the web one counts as unset and is WARNed by provider and platform, never by value. 🔴 Do not reintroduce a fallback, and do not "fix" Google on Android by setting `googleAndroidClientId` to the web client ID or to a second web-type client: the Android SDK mints its ID token for the web (server) client ID, so **Google Sign-In on Android is not supported by this route**. ADR-0025 took the refresh token out of every body, so accepting the web client ID would give a page nothing the web sign-in does not — but that was **not adopted** (ADR-0025, decided on acceptance, point 3): it needs an ADR of its own, after the login-CSRF check. What it needs per installation: `googleIOSClientId` and `appleIOSClientId` (seed env `OAUTH_{GOOGLE,APPLE}_IOS_CLIENT_ID`) and the app sending `X-Platform: ios|android`; `googleAndroidClientId` and `appleAndroidClientId` (seed env `OAUTH_{GOOGLE,APPLE}_ANDROID_CLIENT_ID`) are read the same way but have no working case yet (Google's Android SDK mints for the web client ID, Apple on Android is a web flow), so they stay empty; with them unset the route answers 401, which is what an installation without a native app sees. The equal-to-web check catches only *equality*: a second Google Web-application client or an Apple Services ID in a native field mints tokens for scripts on its registered origins just the same, so the native fields take platform-type clients only — which leaves Google on iOS with `GIDServerClientID` and Apple on Android (a web flow under a Services ID) unsupported too, and the docs say so. **A native client renews from `POST /v1/auth/{tier}/refresh-cookie`** with `{"refreshToken"}` in the body, a JSON media type and no refresh cookie, and reads the successor from that answer's `Set-Cookie` (see the next entry). Pinned by `services/mobile_audience_test.go` (every platform × native setup, against the real Google and Apple validators) and `handlers/mobile_flow_test.go::TestMobileFlow_NoNativeAudienceIsRefusedBeforeAnySignIn`.
- **JWT payload shape.** Access tokens carry: `sub`, `email`, `srole` (the global system role), `memberships` (an array of `{orgId, orgName, orgSlug, roles[]}` fetched via `TenantProvider.ListUserMemberships` at issue time). **Permissions are not embedded** — they are resolved per-request by middleware calling `authz.HasPermission`. This is the most important thing to remember about the authentication architecture: roles are coarse-grained and cached in the JWT, permissions are fine-grained and resolved fresh.
- **Tenant fallback selection.** `jwt_service.go::loadMemberships` picks `TenantFallbackID`/`ActingTenantID`/`ActingTenantKind` — the token's fallback tenant, stamped into both claims together — in this order:
  1. The **operational platform default** (`iface.DefaultTenantProvider`, the tenant module's `tenant_defaults` pointer — see [tenant/AGENTS.md](../tenant/AGENTS.md#default-tenant-invariants)), when `s.defaultTenants` is wired AND it names one of the memberships just loaded. The default grants nothing by itself — it is only ever considered among memberships already validated for this user; a non-member never receives it. Membership sourcing and the operator (and service-account) `X-Tenant-ID` override still apply downstream in middleware exactly as before.
  2. Otherwise, the first **owned** membership (`IsOwner`), in the deterministic order `tenant/repository.go::ListMembershipsByUser` returns (`joinedAt` ascending, then the membership's tenant identifier — persisted field `tenantId` — ascending as a stable tie-break; this fixed the pre-6.2 bug where the fallback depended on MongoDB's undefined natural order).
  3. Otherwise, the first membership in that same deterministic order.
  The embedded `memberships` claim (`mbr` on the wire) uses that identical repo order and is never re-sorted in `loadMemberships` — selection and the embedded list can never disagree about ordering. **Failure never blocks issuance**: a nil provider, a "no default assigned" `(nil, nil)` response, or a provider error all fall straight through to rule 2 — a transient platform-default read must never stop a user from logging in. Only the **operator-audience** JWT service is wired with the provider (`auth/module.go`, right after `operatorJWT.SetTenantProvider(...)`) — the service-audience and client-audience services never consult it, so a Tier-2 client-portal token can never be influenced by the internal platform default. **The JWT is a snapshot**: transferring the platform default does not revoke or rewrite already-issued tokens — they keep whatever fallback was selected at issuance until refresh, reauthentication, or expiry; only a newly minted or refreshed token sees the new default. **Naming**: the Go field is `models.JWTClaims.TenantFallbackID` (legacy name: `DefaultTenantID`, renamed to disambiguate the per-token fallback from the global platform-default pointer), but the wire claim key stays `dtid` for backward compatibility with already-issued tokens and existing clients — `claimsToMap`/`mapToClaims` (`jwt_service.go`) are the only two places that translate between them.
- **First-user heuristic.** `password_auth_service.go::Register` (`:116-121`), `RegisterInitialAdmin` (`:177`), and `auth_service.go::OAuth register` all check `GetUserCount(ctx, nil) == 0` and assign `super_admin` to the first account created on a fresh install. The setup wizard's `POST /v1/setup/admin` uses `RegisterInitialAdmin` which also bypasses email verification. The setup wizard's `POST /v1/setup/admin` creates the admin only — it no longer bootstraps an internal tenant (ADR-note: zero-tenant installs are supported).
- **Email verification is gated by `AUTH_REQUIRE_EMAIL_VERIFICATION`.** `true` in production, `false` elsewhere. When true, signup returns 503 with `ErrNotificationDown` if the notification sender is missing or reports `iface.IsConfiguredForCategory(ctx, notifier, "auth.verify_email") == false` — every auth pre-flight asks for the category it is about to send (ADR-0019 D7); a fork's sender without the companion interface falls back to `IsConfigured`. `RegisterInitialAdmin` (setup wizard path) bypasses verification entirely because the wizard runs before SMTP is configured. Verification and reset sends carry `auth.verify_email` / `auth.reset_password` as their category (aligned in ADR-0019 PR 2; before that they carried the bare token-purpose strings).
- **A provider-verified email is mandatory before any email lookup.** Every provider populates `OAuthUserInfo.EmailVerified` from its own signal (Google `email_verified`; Apple `email_verified`, which Apple types as **String or Boolean** — read by `getBoolOrStringClaimFromMap`, which accepts a JSON bool *and* `"true"`/`"false"`, since reading the string shape as false would lock every unlinked Apple identity out of signup and linking; Discord `verified`; GitHub **only** from `/user/emails` — primary verified first, then any verified). A failing `/user/emails` — transport error, non-200 (401 on a revoked token, 403/429 on rate limits), unreadable or non-JSON body — is a **provider error** (`ProviderError` operation `user_emails`, carrying the HTTP status where there is one), never a silent downgrade: only a 200 that carries no verified address falls back to the public-profile `email`, which is a free-text field and is therefore never marked verified by assumption. The handlers forward it as `email_verified` in the `userInfoMap`. `HandleOAuthCallbackWithLinking` decides three things **before** `GetUserByEmail` for an identity with no existing `(provider, providerID)` link, in this order: the bit must be `true` (else `ErrOAuthEmailUnverified` → 403 `auth.oauth_email_unverified` / web `error=auth.oauth_email_unverified`, identically whether or not a local account exists — it must not become an account-existence oracle); the auto-link policy must be establishable (strict `OAuthAutoLinkByEmailEnabled`: read failure, missing document or malformed value → `ErrAuthPolicyUnavailable` → 503 before lookup, link or token issuance; a nil policy is the same outage, never the legacy "always link"); only then the lookup, after which a found account auto-links only when the policy is on, and a new account lands `EmailVerified=true` without re-asking. An existing provider-ID link logs in as today regardless of the bit (`oauth_inactive_user_test.go` pins it). Regression tests: `gates_test.go` `TestOAuthCallback_NewUser_RequiresVerifiedEmail`, `_UnverifiedEmail_SameAnswerForKnownAndUnknownAccount`, `_AutoLinkPolicyUnavailable_FailsClosedBeforeLookup`, `github_oauth_service_test.go`.
- **A refresh token leaves the server only in the HttpOnly `Set-Cookie` (ADR-0025, 0.14.0).** No response body carries one, on any route, for any client: password and PIN sign-in, `/{google,apple}/mobile` (which sets the cookie as the web callbacks do — `MobileGoogleAuthResponse.SetCookie`), the second-factor finishes, the web OAuth callback and relay, the setup wizard, `/refresh-cookie` and `/refresh` (successor in the cookie whatever the source). A page script can read a body but never `Set-Cookie` (a forbidden response-header name in the Fetch Standard), so this is what keeps the token from a script whatever the client declares; a native app reads the header itself (contract in `mobile/README.md`). Nothing the client declares decides delivery: the PIN route's `platform` is only recorded (D3), and `MFAChallenge.NativeClient` is gone (D4; a stored pre-upgrade challenge still decodes). 🔴 Do not add a refresh-token field to any response type, and do not set the cookie from a new place without adding it to the walk: `handlers/refresh_token_channel_test.go` drives every issuing route (exactly one non-empty HttpOnly `SameSite=Lax` refresh cookie, no token in body or `Location`), scans every wire struct of `handlers/` and `shared/setup/` for a refresh-token field — by JSON tag, or by Go name when untagged — and for a field that embeds or references `TokenResponse`/`TokenPair` (only `RefreshTokenRequest` and `LogoutRequest`, both requests, may carry the token), and fails when a function that calls `buildRefreshCookie`, `SetRefreshTokenCookie`, `SetSecureCookie` or `http.SetCookie` is missing from `refreshCookieIssuers`. Password and PIN sign-in are covered by the scans only (their concrete services have no handler-level fake). A fork route that issues refresh tokens must follow the same rule; the walk covers only the base's routes.
- **Raw handlers read a JSON body only when the parsed media type is `application/json` (ADR-0025 D2) — a login-CSRF control.** `requestBodyIsJSON` (`handlers/auth_handler.go`) is the one check `rotateFromRequest` (both refresh routes) and `LogoutHTTP` use: exactly one `Content-Type`, `mime.ParseMediaType` without error, type `application/json` (parameters such as `; charset=utf-8` accepted, case-insensitive). A missing type, `text/plain`, a form encoding, a list, a `+json` suffix or a malformed parameter leave the body unread — the refresh routes answer `401 No refresh token provided`, logout ignores `allDevices` (it is not refused: the consoles' ordinary logout sends no body, and the operator console's all-devices logout sends `application/json`, which still works). 🔴 Do not widen it: a page on another site can make a browser send `text/plain` or a form without a CORS preflight, and since a body-sourced renewal now sets the refresh cookie, a wider parser would let it plant the attacker's session in a victim's browser. `application/json` is never CORS-safelisted, so a cross-site `fetch` with it is preflighted and refused by the allowed-origins list. Pinned by `handlers/refresh_media_type_test.go`, `handlers/login_csrf_test.go` (the three form encodings as a cross-site top-level navigation, on both refresh routes and both mobile routes, where Huma refuses non-JSON bodies with 415) and `cmd/server/login_csrf_preflight_test.go` (the real CORS middleware refuses the preflight of a foreign origin). **The Huma routes that set the refresh cookie apply the same rule** (maintainer decision, 2026-12-20, recorded in ADR-0025): `jsonbody.Require` (`internal/shared/jsonbody`, which `requestBodyIsJSON` also delegates to) is an operation middleware on password and PIN sign-in, `/{google,apple}/mobile`, `mfa/login/verify`, `mfa/webauthn/login/finish` and `/v1/setup/admin`, answering `415` before the body is read. Huma alone refuses text/plain and the forms but reads a body with **no** `Content-Type` as JSON — the shape a cross-site no-cors `fetch` with an untyped Blob produces — and only `SameSite=Lax` used to stand in the way (not at all for a same-site page on a sibling subdomain). It is per operation on purpose: no route that does not set the cookie changes. The web OAuth callbacks (Apple's is a `form_post` from the identity provider) do not carry it: their trust is the signed one-shot state plus the state-cookie binding. 🔴 A new operation that sets the refresh cookie from a body carries `Middlewares: huma.Middlewares{jsonbody.Require(api)}`; `handlers/login_json_only_test.go` fails otherwise — it closes the set of functions that reach a cookie writer over the call graph of `handlers/` and `shared/setup/` and checks every `huma.Register` of one — and drives the refusal and the JSON control on each route. Not closed by any of this: a page on a sibling subdomain can set an `orkestra_cookie` for the parent domain itself (the cookie has no `__Host-` prefix), and the refresh routes try every candidate — do not host untrusted content on a sibling subdomain of the API.
- **Refresh tokens rotate on every use with family detection.** Each login mints a fresh `FamilyID`; every subsequent rotation preserves it via `RotateWithFamily` (atomic CAS on `{isRevoked:false}`). Old rows are marked `revokedReason="rotated"` with `succeededBy` pointing at the successor so the chain is walkable. Reuse of a rotated token — or CAS-loss on concurrent rotation — triggers `RevokeFamily`: every active row in the lineage is revoked with `revokedReason="replay_detected"`, **the session the row belonged to is terminated** (`revokeSessionInternal`: its refresh rows, the session document, the sid denylist — the same three steps every other revocation runs), a `refresh_token_replay` security-event row names the user with the presenting address, a structured `slog.Warn` fires (outcome classifiers only — no identifier, address or error text, pinned by `refresh_replay_logging_test.go`), and callers get `ErrRefreshTokenReplay` → 401 with body `{code:"refresh_token_replay"}`. The session half is what ends the access token the replayer already holds: without it the family died but their bearer stayed valid until `exp`, the session still read "active" in `/me/sessions`, and no durable record existed. Each consequence is independent and best-effort after the verdict — a failed session step or a degraded denylist is logged as `session_outcome`, never surfaced, because the verdict is the answer and the family is already dead (`refresh_replay_session_test.go`). **Except inside `RefreshRotationGrace` (10s).** Several tabs of one app share a login, so their access tokens expire at the same instant and each posts the same cookie; exactly one wins the CAS. Answering every loser with replay revoked the family — the winner's fresh successor included — and forced a full re-login about once per access-token lifetime. So when the presented row is `rotated`, was revoked within the grace window, **and the family carries no revocation fence** (`FamilyRevoked`), the refresh returns `ErrRefreshRotationRaced` → **409** `{code:"refresh_rotation_raced"}` and touches nothing: no family revocation, no credentials. The family fence is the discriminator — a racing sibling runs against a healthy family, a replay that already tripped detection does not. The trade is deliberate: an attacker replaying inside the window gets a retry hint instead of tripping the kill, but gains nothing, since progress still needs the successor cookie only the legitimate client holds. Outside the window, or once the fence exists, detection is unchanged. Clients retry **once** on 409 — `frontend-admin` additionally serialises rotation across tabs with a Web Lock (`orkestra:auth-refresh`), which prevents most races from reaching the backend at all. Pre-Block-C rows have empty `FamilyID`; `RevokeFamily("")` is a no-op guard so a stray pre-Block-C replay doesn't wipe unrelated sessions. No refresh row may be deleted while its token could still pass temporal validation, regardless of revocation state — an unexpired rotated row is exactly what replay detection matches against. Once `expiresAt` is past, replaying it cannot mint credentials and the row may be swept. `CleanupRevokedTokens` was deleted in ADR-0017 D7: revocation age alone is never a safe deletion criterion, and it was wrong across a `JWT_REFRESH_TOKEN_EXPIRY` change between restarts.
- **Every refresh token is a unique string (`jti`).** `GenerateEnhancedRefreshToken` stamps a random 128-bit `jti`. Without it a refresh token held only second-resolution timestamps and RS256 signatures are deterministic, so two rotations of one session inside the same second (several console tabs refreshing in turn under the Web Lock, or a refresh right after login) minted a successor **identical** to its predecessor. Both rows then shared one hash, the lookup returned the predecessor just marked `rotated`, the browser — which held the successor — was answered 409 for the grace window and then `refresh_token_replay`, and the session was killed (seen in production: every replay-revoked family had its last two tokens issued in the same second). `GetByTokenAny` additionally sorts `{isRevoked:1, issuedAt:-1}` so the duplicates already stored before the claim resolve to the active row. Pinned by `services/refresh_token_uniqueness_test.go` and `repository/refresh_token_duplicate_hash_test.go`. Never remove the claim, and never replace it with something derived from the session or the clock.
- **Refresh-token retention is an elected, self-draining sweep.** `AuthModule.Start` runs one loop covering both tiers. A Redis lease (`auth:maintenance:token-sweep`, 2m TTL, renewed every 30s with Lua compare-and-expire) elects **one scheduler across replicas** — held across the idle wait too, so 5,000 rows/tier/cycle is a cluster-wide bound, not a per-replica multiplier. The cadence adapts to the `hasMore` bit the previous batch reported: 5 minutes while draining, 6 hours once dry. Watch `orkestra_auth_token_sweep_backlog_estimate{tier}` reach zero; no manual intervention or interval change is expected. **Every lease failure is a step-down, never an exit.** A failed acquire, a failed renew, and a renew that reports someone else owns the key all land in the same follower state: log one bounded warning, sweep nothing, re-contend in five minutes. Exiting the loop on any of them would end retention for the life of the process — nothing calls `Start` again — and the most ordinary instance of that is a Redis restart, which comes back *healthy* and answers the next renew with `not_owner` rather than an error. Authentication is never affected on any of these paths. The next pass is scheduled as an **absolute deadline**, not a duration recomputed each time the loop wakes: the renew ticker wakes it every 30s, so rebuilding the timer from the full interval on each wake would starve the sweep forever while every log line still looked healthy.
- **A refresh recomputes the MFA markers; it never copies them forward.** Both mint-from-refresh paths — `RefreshTokensWithRiskAssessment` (rotating) and `MintAccessTokenFromRefresh` (`/session`, non-rotating) — run `carryAMR(prior, priorLastOTPAt, tokenEpoch, user.MFAEpoch)` instead of handing `claims.AMR`/`claims.LastOTPAt` straight to the signer (spec §4.3 D17, the second half of M-2). `"reauth"` is **always** dropped — a five-minute presence proof is not a property of a session, and a refresh is not a reconfirm; the epoch-governed markers (`otp`, `webauthn`, `mfa`, `device_trust`) survive **only** under a matching epoch; `LastOTPAt` is carried only when at least one of them survived, because a freshness stamp with nothing to be fresh about is a timestamp a gate would believe; the base markers (`pwd`, `oauth`) always survive, since they describe how the session began. The new token is stamped with the user's **current** epoch (the mint reads `user.MFAEpoch`), so it is never stale the moment it is signed. ⚠️ On the paths as they stand this is **behaviour-neutral**: refresh tokens deliberately carry no `amr` at all (`GenerateEnhancedRefreshToken` omits it), so `prior` is empty at both call sites. The rule is stated in the one place that mints from a refresh so it holds the day that changes, rather than being rediscovered as a second M-2.
- **Refresh-family replay fencing is durable.** The tier-scoped `*_refresh_token_families` row records a family revocation independently of the token rows. It closes the standalone-Mongo race where replay revocation lands after a rotation CAS but before its successor insert: the late successor is fenced and cannot remain active. Do not replace this with process-local coordination.
- **A session has one canonical SID.** Token issuance generates one random session UUID *before* either JWT is signed. The access JWT `sid`, refresh JWT `sid`, `RefreshTokenDoc.SessionUUID`, `AuthSessionDoc.UUID`, and returned `TokenResponse.SessionID` must all equal it. Refresh rotation and MFA/WebAuthn login completion preserve that SID; never derive it from time or device data, and never mint a second SID while completing a paused login.
- **A session has a maximum age, and both refresh paths enforce it.** `sessionAbsoluteTTL` (default 30d, empty disables) bounds total session age from `session.StartedAt`, independently of activity — the refresh TTL is the *idle* timeout, not the cap. `RefreshTokensWithRiskAssessment` **and** `MintAccessTokenFromRefresh` both call `sessionWithinAbsoluteCap`: `/session` mints without rotating, so enforcing on the rotation endpoint alone would let a bootstrap-only client hold a session open forever. Reaching the cap is a **logout** — refresh tokens revoked, session inactive, sid denylisted — not a denial, because a denial would leave the in-flight access token valid until its natural expiry. Repository failures fail closed to 503 `session_enforcement_unavailable`; only a clean not-found fails open, under a measured compatibility window counted by `orkestra_auth_session_anchor_anomalies_total`.
- **An inactive user receives no credentials.** Password login, web OAuth, mobile OAuth, MFA completion, refresh rotation, and read-only session bootstrap all validate token eligibility / `IsActive` before returning credentials. Disabling an account therefore blocks every issuance path; session termination additionally invalidates active refresh/session state and Redis revocation makes access tokens fail on their next request when Redis is available.
- **MFA and WebAuthn challenges have exactly one winner.** A successful TOTP/backup-code or WebAuthn assertion atomically consumes its short-lived challenge. Invalid WebAuthn assertions do not burn the challenge, but concurrent or replayed valid assertions cannot both complete or mint credentials. TOTP timestep and backup-code consumption are likewise atomic.
- **Redis revocation degradation is deliberately bounded.** Failed Redis lookup/write operations increment `orkestra_auth_session_revocation_store_failures_total` with `operation="lookup"` or `operation="write"`. Lookup failures fail open: persisted refresh/session revocation still blocks reauthentication, while an already-issued access token may remain usable only until its configured access-token expiry (rather than causing a platform-wide lockout).
- **Legacy SID migration.** Deployments upgrading from builds affected by non-canonical session IDs must revoke all active refresh-token rows, then allow already-issued access tokens to expire within the configured access-token TTL. No refresh row may be deleted while its token could still pass temporal validation, regardless of revocation state — replay detection depends on the rotated/revoked rows surviving until `expiresAt`, not on a fixed retention window past revocation.
- **Cookie iteration is picker-first, never first-error-wins.** Refresh handlers (`RefreshTokensHTTP`, `RefreshTokensWithHeaderHTTP`, `GetSessionHTTP`) call `pickRefreshCandidate` over every `orkestra_cookie` value the browser sent before any mutating call. The picker uses `AuthService.PeekRefreshToken` (pure read, no rotation, no replay handling) to classify each candidate, then returns either a valid candidate to refresh on OR — only if every candidate is rotated/expired/unknown — the first rotated one to surface a genuine replay. This shape exists because the browser sends EVERY cookie sharing the name on every request (RFC 6265): a stale parent-domain cookie left over from before the PR-D D-9 cookie-domain split (e.g. `.orkestra.cc` value frozen at a long-rotated token) used to be processed first by the old first-error-wins loop and would nuke the family behind the current `.staging-api.orkestra.cc` cookie. The picker isolates that stale sibling so genuine replay detection still fires when there is no valid candidate, but a leftover cookie next to a healthy one no longer logs the user out every 15 minutes. On successful refresh with `len(candidates) > 1`, the handlers also emit `Set-Cookie ...; Max-Age=0` for each meaningful parent of the current cookie domain (via `clearStaleParentDomainCookies`) so the browser evicts the leftover.
- **Session bootstrap is read-only — rotation lives only in the explicit refresh endpoints (`/refresh-cookie`, `/refresh`).** `GET /v1/auth/session` (handler: `GetSessionHTTP`) MUST NOT rotate the refresh row. It calls `AuthService.MintAccessTokenFromRefresh` which validates the row (non-expired, non-revoked — any reason including `rotated` disqualifies) and mints an access token without touching the refresh row's state. The TokenResponse it returns carries an empty `RefreshToken`; the caller's existing cookie stays authoritative. The split exists because the SPA had TWO independent refresh paths (`useGetSessionQuery` → `/session` AND `baseQueryWithRetry`'s 401-handler → `/refresh-cookie`) and both used to rotate. When they fired concurrently (typical on app boot / tab focus / 401 race) one would win the rotation and the other would land with a now-rotated cookie, tripping replay detection on the legitimate session holder. Keeping rotation confined to the explicit refresh endpoints — and out of `/session` — means any number of `/session` calls can coexist idempotently. The `pickRefreshCandidate` helper is still useful here for the multi-cookie-from-domain-split case, but the rotated-fallback path is intentionally unused in `GetSessionHTTP` — read-only mint never fires replay. ⚠️ "Read-only" means **does not rotate**, which is the whole anti-replay claim — it does **not** mean side-effect-free. `MintAccessTokenFromRefresh` also enforces the absolute session cap (see "A session has a maximum age" below), and reaching the cap is a logout: a `/session` call can revoke the session's refresh rows, flip the session document inactive and denylist the sid. That is deliberate — a bootstrap-only client must not be able to hold a session open past the cap — and it is still not a rotation, so no `/session` call can ever invalidate a cookie another tab is about to present.
- **`RequireAuth` is bearer-only — it never reads the refresh cookie, and rotation happens only through the explicit refresh endpoints (ADR-0020, #317).** `shared/middleware/auth.go` used to carry an *implicit* third refresh path: on any protected request whose bearer was missing/expired/invalid it called `RefreshTokensWithRiskAssessment`, wrote the successor cookie and returned the minted token in `X-New-Access-Token` / `X-Token-Refreshed`. It was not serialised, no client consumed those headers on ordinary responses (`frontend-admin` withholds an expired bearer, so *every* request after the access TTL rotated again), and a parallel burst had one winner and N−1 generic 401s whose `/refresh-cookie` retries could meet a superseded cookie — operators were signed out hours into a session. The branch, `SetAuthService` and `NewAuthMiddlewareWithConfig` are gone; the middleware answers a missing/expired/invalid bearer with a plain 401 and clients recover through `401 → refresh-cookie → retry`. `X-Token-Refreshed` left the contract; `X-New-Access-Token` survives **only** as `POST /v1/auth/{tier}/refresh`'s response channel (`RefreshTokensWithHeaderHTTP`) and stays CORS-exposed for it. `require_auth_test.go`'s three `*_NeverRotates` tests (cookie-only, expired bearer + cookie, tampered bearer + cookie) pin the *observable* contract — no `Set-Cookie`, no `X-New-Access-Token` — for a request built through the bearer-only middleware; they cannot by themselves catch the branch coming back, since a test built via `NewAuthMiddleware` never has a seam to wire in the first place. Two structural tests in the same file cover what the behavioural tests cannot, and each covers a different reintroduction shape — neither alone is the whole guard. `TestAuthMiddleware_Fields_CannotReintroduceCookieRotation` reflects over `AuthMiddleware`'s field names and fails the moment one is added or removed, so a resurrected `authService`/`cookieName`/`config` field trips it before any behaviour is written against it — but it says nothing about a rewrite that adds no field. `TestAuthGo_ContainsNoCookieRead` closes that specific gap: it parses `auth.go` with `go/ast` and fails if the file contains any `.Cookie(`/`.Cookies()` call, catching a **mint-only** rewrite — reading the refresh cookie and minting from the already-injected `jwtService` needs no new struct field, so the field-diff test alone would stay green while it happened. It is deliberately scoped to `auth.go`, not the whole package, because `device.go` legitimately reads the device-id cookie; the residual gap is a helper placed in a *different* file of the package, which neither test would catch — reviewers still carry that. Do **not** reintroduce a cookie branch here, not even a mint-only one: it keeps cookie-only auth on mutating routes and hides a refresh-row + user read behind every request from a client that ignores the header.
- **Logout identity must be signature-verified.** `POST /v1/auth/{tier}/logout` is mounted on the raw tier mux (`module.go` → `ri.Router` / `ri.ClientRouter`), so no auth middleware ever populates `ctx["userUUID"]`; the refresh cookie and, failing it, the `Authorization: Bearer` access token are the only identity sources. `handlers/auth_handler.go::resolveLogoutIdentity` is the single place that resolves it, and it uses `jwtService.ValidateRefreshToken` for the cookie — **never** `ParseUnverifiedClaims`. The bearer fallback (`bearerLogoutIdentity`, the mobile path: no cookie) verifies the token as `RequireAuth` does: `ValidateAccessToken` (signature, issuer, expiry, access type, issued audience), then the audience must equal the handler's own tier (the JWT service does not pin it and the operator mux also admits `service`), then a sid already in the revocation set is refused. User and sid come from those verified claims and drive `TerminateCurrentSession` plus the sid revoke; an invalid, expired, revoked or other-tier bearer is ignored and the logout answers the usual 200. The unverified parse is legitimate in the audience gate (cheap routing ahead of a real verifier) but catastrophic here: there is no verifier downstream, so an unverified claim would let an anonymous caller hand-roll a JWT naming any `userUUID` and drive `TerminateAllSessionsByUUID` against it (`allDevices=true`) — an unauthenticated forced-logout of any user whose UUID is known. The `deviceId` used for single-session termination comes from the same verified claims; the request body's `refreshToken` field is not consulted (no client populates it, and a body-supplied token carries no proof of ownership). An unresolvable request still clears the cookie and returns 200 — logout is idempotent and must not become an account-existence oracle. Regression tests: `handlers/logout_identity_test.go`, and `handlers/logout_bearer_http_test.go` through a tier mux built like `main.go`'s (bearer-only, unverifiable bearers, cookie path).
- **Client IP is never read from a request header in this module.** `utils.GetClientIP(r)` returns `r.RemoteAddr`, which `shared/middleware.RealIP` has already resolved under the deployment's trusted-proxy policy. This matters here because the login flow uses the IP for the `ip` lockout scope (`AttemptKeyIP(in.IP)`), the geo-block (`CountryBlocked`), the risk score, and every audit row — all of which were caller-controlled while `GetClientIP` trusted `X-Forwarded-For`. See [backend/AGENTS.md](../../../AGENTS.md#client-ip-resolution-trusted-proxies) for the policy and its env vars.
- **A deactivated account cannot refresh.** `RefreshTokensWithRiskAssessment` and `MintAccessTokenFromRefresh` both reject `user.IsActive == false` with `ErrInvalidRefreshToken`. `Login` has always checked this, but login is the one path an already-signed-in attacker never revisits — without the refresh-side check, disabling an account (offboarding, compromise response, the `inactiveAccountAutoDisableDays` sweep) had no effect until the refresh row expired, up to 7 days later. The user module additionally calls `iface.SessionTerminator` on deactivate/delete so existing sessions die immediately rather than after one access-token TTL; auth satisfies that interface via `AuthService.TerminateAllSessionsByUUID` under `ServiceAuthService` / `ServiceClientAuthService`.
- **A credential change must close all four pathways.** `revokeSessionsAfterCredentialChange` (`password_auth_service.go`) is the single implementation behind both password flows. It revokes **refresh tokens**, terminates **session docs**, pushes every **sid into the Redis revocation set** (so access tokens already in flight die on their next request), and drops **device-trust grants** (so the holder of the old password stops skipping the MFA prompt). Closing only some of those is close to worthless: before this, `ResetPassword` — the recovery flow for a *compromised* account — revoked refresh tokens alone, leaving the attacker's access token, session doc, and MFA-skip grant intact. `ChangePassword` passes `CurrentSID` so the caller's own session survives (they just proved the current password; evicting them achieves nothing) and every other device is signed out; `ResetPassword` passes `""` so nothing is spared and a by-user refresh sweep runs on top. Still gated by `revokeSessionsOnPasswordChange` for the change path. ⚠️ The pre-fix behaviour was the exact inverse — the handler revoked the **caller's own** sid and left every other device running. Regression tests: `services/password_credential_revocation_test.go`.
- **Device identity is server-minted, never header-derived.** `deviceId` used to be MD5(User-Agent | IP | Accept-* headers) for every browser — all caller-chosen inputs, so anyone replaying a victim's header signature *was* the victim's device as far as this system was concerned. It is now 32 random bytes issued in an HttpOnly `orkestra_did` cookie (`shared/middleware/device.go`), with `X-Device-ID` still honoured for native apps and the query-string source removed. The header-derived value survives only as `Fingerprint` — a **risk signal**, now SHA-256, never an identity and never the thing a trust decision is keyed on. ⚠️ **Device trust is currently unreachable end-to-end**: grants are only created from an OAuth-originated login challenge (`MarkTrusted` refuses an empty deviceId), grants are only consumed in `PasswordAuthService.completeLogin`, and the password handler never populates `LoginInput.DeviceID`. Wiring a device id into the password login path is the missing piece — do **not** add it without confirming the id is the cookie value, or the MFA-skip becomes reachable with a guessable key.
- **Session per device.** `AuthSession` binds a session to a `deviceId` + fingerprint. Refresh tokens link back to their session — revoking a session cascades to every token issued from it.
- **Email token TTL is 24 hours** by default — verification tokens use 24h, password reset tokens 30min, **admin-invite tokens 7 days**. Enforced by the `expiresAt` TTL index on each tier's `*_email_tokens` collection. The service also compares expiry on read in case the TTL sweeper is behind. Token purposes (`EmailTokenPurpose*` in `models/email_token.go`): `verify_email`, `reset_password`, `admin_invite` (the last sets password AND marks email verified on redemption — admin vouched for the inbox by sending the invite).
- **OAuth state is 10 minutes in Redis and ONE-SHOT.** `ValidateOAuthState` consumes the row with the store's atomic `Take` (Redis `GETDEL`); a `Get` followed by a deferred delete — the shape it had until v4.3 — let two concurrent callbacks both read one state. Exactly one presentation proceeds; a replay is a generic 400. `oauth_state_service_test.go` pins the one-winner race on the in-memory store.
- **OAuth state is bound to the endpoint's provider, the tier, the link-mode pair and the browser, in that order after the signature.** `resolveStateForCallback(ctx, raw, provider)` runs signature/expiry → browser binding → atomic take → `tier` → `provider` (`stateInfo.Provider` must equal the callback's provider — a Google state presented to the Discord callback is a 400) → `mode`/`linkUserUUID`, every mismatch the same generic error, all before the IdP `error`, the code or any profile is read.
- **The browser binding is verified where the cookie lives.** The signed state + one-shot row prove a callback belongs to a flow *we* started, not that it belongs to *this browser*: without a binding, login CSRF (an attacker-started flow finished by a victim's browser lands the victim in the attacker's session; in `mode=link` it attaches the victim's IdP identity to the attacker's account) is open. Both start endpoints therefore also drop the CSRF nonce into an HttpOnly `orkestra_oauth_state` cookie (SameSite=Lax — Strict would suppress the top-level redirect back from the IdP) and the callback requires the two to match (`handlers/oauth_state_binding.go`). `StartHost` is checked first: a cross-host callback is **deferred** whatever cookie the operator host holds (an unrelated operator flow's nonce must not block a client login); on the starting host the cookie is required and a mismatched or absent one, like a state with no `shost` claim, is rejected. The ADR-0003 tier split puts client-tier starts on `api.*` while every provider callback lands on `console.*`, so that cookie cannot reach the callback — such a callback is deferred, never accepted: the operator host does the IdP half only and hands the flow to `GET /v1/auth/client/oauth/complete` on the client API host through a one-shot relay record; the relay endpoint **requires** the cookie (`verifyRelayBinding`) and fails closed without it. The SPA must call the start endpoint with `credentials: 'include'` or the cookie is never stored — `frontend-admin`'s `socialAuthUtils.ts` and RTK `baseApi` both do.
- **OAuth link reuse refreshes the cached `picture` URL.** Every successful OAuth callback updates two places on link reuse (`auth_service.go` ≈ line 1612): the provider doc's `metadata.picture` (drives `UserManagementResponse.Providers[].Avatar`) AND the embedded `User.OAuthLinks[i].OAuthData["picture"]` (drives `blob.ResolveAvatarURL` for `AvatarSource=oauth_*`) via the additive `iface.OAuthLinkDataUpdater` sub-interface. Without this, users who linked Google before the embedded-picture field existed would never see their avatar populate until they manually re-linked.
- **Token lifetimes come from config, never from literals.** `JWTService.AccessTokenTTL(ctx)` resolves `admin accessTokenTTL → JWT_ACCESS_TOKEN_EXPIRY → 15m`, with the effective value clamped into 1m–24h so it can never outlive its revocation-denylist entry. **In practice the first level always answers**, and the chain is documented rather than exercised: `accessTokenTTL` is a schema field with `Default: "15m"` and no `EnvVar`, so it is seeded on first boot and `GetValue` re-supplies that default even when the stored value is empty — the policy returns a positive duration and nothing falls through, so `JWT_ACCESS_TOKEN_EXPIRY` is reached only when the `module_configs` document is missing, unreadable, **or holding a value the parser rejects** (`clampPersistedDuration`'s `0` fallback — the D6 table's "malformed value already in DB" row, which takes an out-of-band write since the PATCH validator refuses one). Change the TTL at `/admin/modules/auth`; the env-var table above has the detail and the live observation. `JWTService.RefreshTokenTTL()` resolves `JWT_REFRESH_TOKEN_EXPIRY → 7d` (the unreachable 720h zero-guard in `NewJWTService` is not a configured default). They drive every `expiresIn` in a response, the `expiresAt` on each persisted refresh row, and the `Max-Age` on every refresh cookie. Because rotation rewrites the refresh row's expiry on every use, the refresh TTL is the session's **idle** timeout, not its total lifetime; the total is bounded separately by `sessionAbsoluteTTL` (ADR-0017 D1). The lifetime deliberately kept separate from all three is `models.AuthSessionRetention` (90d): the session **document** is audit and device history that the risk scorer reads, and nothing authenticates off it.
- **The MFA attempt cap is an atomic counter.** `IncrementAttempts` moves a dedicated Redis key via `OAuthStateStore.Incr`, not a read-modify-write over the challenge JSON. With RMW, concurrent verifies all read the same value and wrote back the same value, so N parallel guesses cost one attempt — "5 tries" held only against a serial attacker. `Incr` runs the same one-round-trip Lua script the `AttemptCounter` primitive uses (`services/attempt_counter.go`'s `attemptScript`): INCR, PTTL and a conditional PEXPIRE in one `EVAL`, so count and TTL move together and a key found with no TTL — the orphan the old two-command INCR-then-EXPIRE shape could leave behind on a failure between them, or on a key some other path created — is healed on the next increment rather than living forever. `Peek` reports the live counter; `Consume`/exhaustion/expiry delete challenge and counter together so a recycled id cannot inherit a spent budget. A counter that cannot be advanced fails closed (the challenge is destroyed). The increment goes through `OAuthStateStore.IncrWhileExists` with the challenge key as the guard (one `EVAL`: `EXISTS` on the challenge, then the same INCR/PTTL/PEXPIRE), so a guess that lands after a concurrent request consumed or destroyed the challenge gets `ErrMFAChallengeNotFound` and recreates no counter for it (`TestIncrementAttempts_DoesNotRecreateTheCounterOfAConsumedChallenge`). `ReserveAttempt` is the same increment without the destroy-at-five, for a caller that counts the guess **before** verifying it (`LoginVerify`): it verifies only up to `MFAMaxAttempts` and `Discard`s the challenge after the last allowed guess fails or past the budget.
- **Account lockout reads the admin policy.** The branch that stamps `User.LockedUntil` uses `AuthPolicyService.LockoutThreshold`/`LockoutDuration` — the same pair the `email` attempt scope is read against, so the durable lock and the counter lock at the same attempt. It previously compared against a hardcoded `5` with a hardcoded 15-minute window, so tightening `accountLockoutThreshold` moved the in-memory bucket but not the persisted lock.
- **Password character classes are Unicode-aware.** `checkCharacterClasses` classifies with `unicode.IsUpper/IsLower/IsDigit/IsPunct/IsSymbol`. The old ASCII-range switch put *everything* non-`[A-Za-z0-9]` in the symbol bucket: a plain space satisfied `requireSymbol`, and `ПАРОЛЬ` / `passwörd` satisfied `requireSymbol` while satisfying neither `requireUpper` nor `requireLower`. Whitespace now counts as no class at all.
- **`aud` must name an audience the platform issues.** `validateTokenEnhanced` rejects anything outside `{operator, client, service}` — it used to accept any non-empty string. It deliberately does **not** pin `aud` to the minting audience: one `AuthMiddleware` with one JWT service guards both muxes, so equality would lock out a whole tier. Pinning a request to its surface is `RequireAudience`'s job at the mux.
- **Rate limiting.** No auth flow reads or writes `shared/errors.RateLimiter` any more (Task 10, spec §4.1 D7; the type itself was shrunk to the `api:general` middleware only in Task 11, spec §4.1 D8, closing H-1): `ServiceAccountService`'s `Grant`/`recordFailed` was the last consumer before Task 10 — `Grant`'s lockout pre-check peeks `AttemptCounter` on `AttemptKeyIP`/`AttemptKeyClient` exactly like `Login`'s `email`/`ip` pair, and `recordFailed` charges the same two keys instead of calling the now-deleted `RecordFailedAuth`. `Grant`'s own lockout branch always has a live `Verdict`, so it answers `LockedAfter(v.RetryAfter)` — the same sentinel identity (`ErrAccountLocked`) the password-login lockout uses. The module's own `ErrClientRateLimited` has no producer left — a counter-store error must fail OPEN rather than answer anything — and is kept, with its `mapServiceTokenError` arm, only for tolerance now that the shared limiter's auth-facing surface is gone; `mapServiceTokenError` answers 429 `auth.too_many_attempts` on either. `module.go` no longer constructs a `RateLimiter` at all — `PasswordAuthConfig` has no `RateLimiter` field, and `SetAuthFailedConfig`/`IsBlocked`/`IsLockedOut`/`RecordFailedAuth`/`CheckMultiple`/`AuthMiddleware` and the five dead configs (`auth:login`, `auth:refresh`, `auth:failed`, `security:sensitive`, `global:ip`) are deleted from `shared/errors/rate_limiter.go` outright; the surviving `RateLimiter` serves only the per-IP `api:general` middleware mounted in `cmd/server/middleware.go`, and every remaining config/token read takes a lock (`configFor`, `TokenBucket.remaining`) — see `shared/errors/rate_limiter.go`'s type doc comment. `Login`, `ChangePassword`, `ConfirmPasswordWithSecurity` and the service-account grant all lock through the `AttemptCounter` (see "Attempt counters" under Runtime configuration); `ForgotPassword` and `ResendVerification` use their own `AttemptCounter` request-cap scopes (`reset-*`/`verify-*`) in that same section.
- **Notification idempotency.** Verification and reset emails always carry an idempotency key like `verify:<userUUID>:<tokenUUID>` and `reset:<userUUID>:<tokenUUID>` so retries don't dispatch duplicates.
- **Password policy.** Length bounds, complexity requirements, and the HIBP toggle are admin-managed via the Password Policy tab; defaults match the legacy hardcoded values (10..128 chars, no complexity, HIBP on). The service still rejects `"password has appeared in a known data breach"` — observed in dev when the initial admin used a common test string.

## What this module does NOT do

- User profile CRUD or the system-role field → **user** module
- Self-service avatar (upload / OAuth picker / reset to initials) → **user** module's `/v1/me/avatar/*` surface
- Org membership, invite lifecycle, plan entitlements → **tenant** module
- Permission evaluation, role bindings, system role seeding → **authz** module
- Rendering and sending emails → **notification** module (auth just passes `TemplatedNotificationRequest`)
- WebAuthn passwordless (discoverable / usernameless) login — the current flow requires password login first, then offers passkey as the second factor. Full passwordless would need a discoverable credential entry point and a `BeginDiscoverableLogin` wiring; not built yet.
- OAuth token refresh against the provider — only the user's Orkestra session is refreshed; provider access tokens are not persisted long-term.

## Rules

- **Never carry `claims.AMR` into a mint without stripping the epoch-governed markers.** Every step-up mint (`/me/password-confirm`, `/mfa/verify`, `/mfa/webauthn/verify/finish`) re-issues under the user's CURRENT `mfae` with `last_otp_at=now`, so a marker copied from the raw claim comes back with authority the epoch had just withdrawn. Use `models.WithoutEpochBoundAMR` and append only the factor the mint actually verified. The login-completion path is the one exception, and it is safe by construction rather than by a strip: `MFAChallenge.SourceAMR` is stamped at login as exactly `["pwd"]` or `["oauth"]`.
- **Never store a plaintext refresh or email token.** Always hash-and-compare. Tokens are returned to the caller exactly once per issue.
- **Never embed permissions in the JWT.** If you find yourself wanting to, you need a faster `HasPermission` — not a fatter token. Revocation must be instant.
- **Never call `notification.EmailSender.Send` directly.** Every auth-triggered email must go through `SendTemplated` with a `TemplateID` that exists in `notification/services/default_templates.go`.
- **Never read `cfg.Auth.JWT.PrivateKey` outside the JWT service.** Key material stays inside one package.
- **Never bypass the lockout on login / change-password / password-confirm / forgot-password / resend-verification endpoints.** `Login`, `ChangePassword` and `ConfirmPasswordWithSecurity` must all peek the attempt counters (`peekLockout`) — after the durable-lock check, before the verify — and record on every real failure (`recordLoginFailure` + the mirrored `LockedUntil` write), so a lock earned on one of the three is honoured by the other two; `ForgotPassword` and `ResendVerification` must peek `overRequestCap` and charge `chargeRequestCap` BEFORE the user lookup instead — together these are the only protection against credential stuffing, unthrottled password-guessing, and reset-flood.
- **Never answer a submitted credential with a codeless 401.** A 401 that is the handler's *verdict* on something the caller sent — a wrong TOTP or backup code, a rejected assertion, a wrong password — must carry an `errcode` (`auth.mfa_code_invalid`, `auth.webauthn_challenge_invalid`, `auth.webauthn_assertion_failed`, `auth.invalid_credentials`). The operator console reads a **codeless** 401 as the one 401 that is not a verdict — a JWT signing-key rotation, after which every unexpired bearer validates as plain "invalid" — and answers it by rotating the refresh cookie once (`frontend-admin/AGENTS.md`, `baseQueryWithRetry`). So a codeless verdict rotates the session on every wrong credential; typed quickly they race, and the family's reuse detection kills the session. That is the 2026-09-04 incident: 26 codeless 401s in 13 seconds, 44 `409 refresh_rotation_raced`, then a dead session. The block comment above `AuthInvalidCredentials` in `internal/shared/errcode/codes.go` is the canonical statement. **A 401 about the BEARER stays codeless on purpose** — "authentication required", "user not found", a missing or forged token: those really are the session's own state, and a rotation is the right answer to them.
- **When you add a new OAuth provider**, add its fields to `ConfigSchema()`, extend the switch in `oauth_config_resolver.go`, and wire the factory case in `services/oauth_provider_factory.go`. Never hardcode provider config inside a handler — everything flows through the resolver so admin edits are live.
- **Never read `cfg.Auth.{Google,Apple,GitHub,Discord}` from handlers.** Those struct fields still load from env vars for backward compatibility, but OAuth config is owned by the resolver. Handlers must call `h.oauthResolver.Get/RedirectURL/MobileAudience` so the admin panel stays authoritative.
- **Never build a `/auth/callback` or `/user/security` URL outside `handlers/oauth_callback_redirect.go`**, never put a token, an email or a user id in one, and never set a client-tier cookie from the operator host — relay instead. The structural scan and `oauth_callback_flow_test.go` are the guards.
- **Every new auth-adjacent collection needs a deliberate TTL decision.** Email tokens have TTLs because they're user-initiated. Sessions have one because `expiresAt` *is* the retention deadline (`models.AuthSessionRetention`) — a TTL index expresses that intent exactly. Refresh-token rows do not: a row may be deleted only once its own `expiresAt` is past, and the first cleanup of an upgraded install needs bounded per-cycle progress plus backlog telemetry that Mongo's TTL monitor cannot provide — they're swept by the elected scheduler in `maintenance.go` instead. Don't copy-paste one pattern into the other.

## Related

- [`../user/AGENTS.md`](../user/AGENTS.md) — consumed via `UserProvider` for every flow
- [`../tenant/AGENTS.md`](../tenant/AGENTS.md) — consumed via `TenantProvider` for membership embedding in JWTs
- [`../authz/AGENTS.md`](../authz/AGENTS.md) — consumed via `AuthzProvider` for permission checks in middleware
- [`../notification/AGENTS.md`](../notification/AGENTS.md) — optional dependency for verification + reset emails
- [`../../shared/middleware/auth.go`](../../shared/middleware/auth.go) — JWT validation, `RequirePermission`, `RequireGlobal`
- [`../../../../docs/site/architecture/authentication-flow.mdx`](../../../../docs/site/architecture/authentication-flow.mdx) — high-level walkthrough of the flows

- **DSR dry-run count.** The auth `piiProducer` (both tier instances) implements `iface.PIIProducerCounter`: one `CountByUser` per repository and on the security-event service, all built on `repository.ByUserFilter`, the same filter `DeleteAllByUser` uses (`repository/count.go`). The methods are optional interfaces, not part of the repository contracts; a wired repository without one makes the count fail instead of under-report. Device-trust grants and security events are shared by the operator and client instances, so each instance reports them, as each purge deletes them.
