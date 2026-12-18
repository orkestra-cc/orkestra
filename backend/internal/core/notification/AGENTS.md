# Module: Notification — Email and push delivery, templates, preferences

_Path: `/backend/internal/core/notification`_
_Parent: [../../../AGENTS.md](../../../AGENTS.md)_

<!-- Navigation -->

[← Backend](../../../AGENTS.md) | [☰ Module Map](../../../../AGENTS.md#module-map)

<!-- /Navigation -->

## Purpose

Core module that owns all outbound email for Orkestra. Exposes a single narrow interface (`iface.NotificationSender`) so any other module can deliver mail without caring about transport, rendering, preferences or suppressions.

Primary consumer today is the auth module (verification, password reset). Designed multi-channel from the ground up. Email is the original channel; **push** (FCM) is the second, published as `iface.PushSender` (see [Push channel](#push-channel)). SMS and webhook are not implemented.

## What it owns

| Concern                | Where                                      |
| ---------------------- | ------------------------------------------ |
| Sender profiles + resolver | `services/sender_profile.go`, `services/sender_resolver.go`, `services/sender_loader.go` |
| Driver seam + registry (`noop`, `smtp`, `mailup`, `smtp2go`) | `services/email_driver.go`, `services/driver_noop.go`, `services/driver_smtp.go`, `services/driver_mailup.go`, `services/driver_smtp2go.go` |
| Send error contract     | `services/send_error.go`                   |
| Template rendering     | `services/template_service.go`             |
| Default system templates | `services/default_templates.go`           |
| Per-user preferences   | `services/preference_service.go`           |
| Unsubscribe tokens     | `services/unsubscribe_service.go`          |
| Orchestration + idempotency | `services/notification_service.go`   |
| Delivery log           | `repository/notification_repository.go`    |
| HTTP endpoints         | `handlers/notification_handler.go`         |
| Push: device registry, drivers, send, cleanup | `repository/device_token_repository.go`, `services/push_driver*.go`, `services/push_service.go`, `services/push_cleanup.go`, `handlers/push_handler.go` |

## MongoDB collections

Declared in `module.go::Collections()` and auto-created on boot:

| Collection                          | Indexes                                           | TTL  |
| ----------------------------------- | ------------------------------------------------- | ---- |
| `notification_messages`             | `uuid` unique, `recipientUserUuid`, `category`, `idempotencyKey`, `senderSlug` (sparse) | 90 days on `createdAt` |
| `notification_templates`            | `uuid` unique, compound `ownerTenantId+templateId+locale` unique | — |
| `notification_preferences`          | compound `userUuid+category+channel` unique       | — |
| `notification_suppressions`         | `address` unique                                  | — *(written only through `EmailSuppressionManager`, see [Email suppression list](#email-suppression-list))* |
| `notification_unsubscribe_tokens`   | `uuid` unique, `tokenHash` unique                 | 30 days on `expiresAt` |
| `operator_unsubscribe_tokens`       | same shape as above                               | 30 days on `expiresAt` |
| `client_unsubscribe_tokens`         | same shape as above                               | 30 days on `expiresAt` |
| `notification_marketing_optouts`    | `address` unique                                  | **none — an opt-out never expires** (lifted only through `MarketingOptoutManager`) |
| `notification_device_tokens`        | `uuid` unique, `tier+userUuid+deviceId` unique, `token` unique **partial on `active:true`**, `tier+userUuid+active`, `lastSeenAt`, `disabledAt` (sparse) | none — the cleanup job deletes (see Push channel) |

`operator_unsubscribe_tokens` and `client_unsubscribe_tokens` are ADR-0003 PR-B placeholders for a future tier-split cutover — declared and indexed so the migration has nothing to create later, but nothing in this module (or this branch's one-click work) reads or writes either one today; `notification_unsubscribe_tokens` stays the sole authoritative token collection until that cutover.

## Lifecycle

- **Init**: constructs repositories, builds the `SnapshotLoader` over `ConfigService.GetConfig` (**one** document read per send, so values and secrets always come from the same active environment — see [ADR-0019](../../../../docs/adr/0019-notification-multi-sender.md) D4 — while admin UI changes still propagate without a restart), registers the core drivers (`noop`, `smtp`) and the resolver, wires the `NotificationService` and registers it as `ServiceNotificationSender`.
- **Start**: calls `TemplateService.SeedDefaults(ctx)` which inserts every `auth.*` system template (`verify_email`, `reset_password`, `suspicious_login`, `new_device_login`, `admin_suspicious_login`, `admin_invite`) into the DB if they are missing. Source strings live in `services/default_templates.go` as Go constants.
- **Stop / HealthCheck**: inherit base no-op from `BaseModule`.
- **GDPR/DSR** (`services/pii_producer.go`): registers an `iface.PIIProducer` (subject `"notification"`) on `ServicePIIProducerRegistry` at Init. Exports the subject's delivered-message history (`notification_messages`) + per-category delivery preferences (`notification_preferences`); purge deletes both under **either** erase mode. Suppressions are keyed by email address (not `userUUID`) and no DSR request erases them, under either erase mode (see [Email suppression list](#email-suppression-list)). Consumed by the [compliance module](../compliance/AGENTS.md)'s DSR pipeline (ADR-0009). **`notification_marketing_optouts` is address-keyed the same way, and no DSR request erases it, under either erase mode** (the only removal is the audited, consent-driven `LiftMarketingOptout`, see "Marketing opt-out and RFC 8058 one-click unsubscribe"). This is a position, not an oversight: the opt-out is retained past erasure **by design**, the same reasoning that already applies to a suppression row — deleting the fact that an address asked to stop receiving marketing would let a future marketing send to that same address go out again, exactly the outcome the opt-out exists to prevent. `pii_producer.go`'s own doc comment now names both — suppressions and the marketing opt-out — as the module's address-keyed exclusions from this producer, with the same "retained by design" reasoning stated briefly there and pointing back at this section for the fuller argument.

## Settings (loaded lazily per send)

All settings live in the `module_configs` collection under the `notification` module name (AES-256-GCM for `email.smtp.password`). Env vars act as bootstrap fallbacks.

| Config key                    | Env var                        | Default   |
| ----------------------------- | ------------------------------ | --------- |
| `email.provider`              | `NOTIFICATION_EMAIL_PROVIDER`  | `noop`    |
| `email.from_address`          | `NOTIFICATION_EMAIL_FROM`      | —         |
| `email.from_name`             | `NOTIFICATION_EMAIL_FROM_NAME` | `Orkestra` |
| `email.reply_to`              | `NOTIFICATION_EMAIL_REPLY_TO`  | —         |
| `email.senders`               | — *(record list, see Sender profiles)* | —         |
| `email.senders.<slug>.mailup_user`   | — *(element sub-field)*        | —         |
| `email.senders.<slug>.mailup_secret` | — *(element sub-field, secret)* | —        |
| `email.senders.<slug>.smtp2go_api_key` | — *(element sub-field, secret)* | —      |
| `email.senders.<slug>.smtp2go_region` | — *(element sub-field)*        | `global` (options: `global`, `eu`, `us`, `au`) |
| `email.smtp.host`             | `SMTP_HOST`                    | — *(required when provider is `smtp`)* |
| `email.smtp.port`             | `SMTP_PORT`                    | `587`     |
| `email.smtp.username`         | `SMTP_USERNAME`                | —         |
| `email.smtp.password`         | `SMTP_PASSWORD` *(secret)*     | —         |
| `email.smtp.tls_mode`         | `SMTP_TLS_MODE`                | `starttls` (options: `starttls`, `tls`, `none`) |
| `public_api_base_url`         | `NOTIFICATION_PUBLIC_API_BASE_URL` | — *(bare https origin; marketing refused without it — see below)* |
| `unsubscribe_page_url`        | `NOTIFICATION_UNSUBSCRIBE_PAGE_URL` | — *(optional; falls back cleanly to the API link — see below)* |
| `require_one_click_unsubscribe` | `NOTIFICATION_REQUIRE_ONE_CLICK_UNSUBSCRIBE` | `true` |
| `app.name`                    | `APP_NAME`                     | `Orkestra` |
| `app.support_email`           | `SUPPORT_EMAIL`                | —         |
| `app.default_locale`          | `NOTIFICATION_DEFAULT_LOCALE`  | `en` (options: `en`, `it`) |

`app.default_locale` is the fallback for callers that pass no `Locale` — it must name a locale that has seeded templates, because `Get(templateID, locale)` has no fallback and a miss only logs. Callers that resolve a locale per recipient and pass it explicitly are unaffected by it.

`public_api_base_url`, `unsubscribe_page_url` and `require_one_click_unsubscribe` are the exception to "loaded lazily per send": they are not captured into `NotificationService.Options` at `Init` at all. `module.go` wires `Options.OneClickSource` to `m.livePolicy`, which re-reads `OneClickPolicy` (`services/sender_validation.go`) fresh on every marketing decision instead of a value snapshotted once — this module declares `HotReloadConfig() == true`, and an operator who flips the requirement on, or edits either URL, must see the very next marketing send honor it, never the next restart. See "Marketing opt-out and RFC 8058 one-click unsubscribe" below for what each field does.

**That read is not cached.** `ModuleConfigService.GetConfig` goes to MongoDB on every call — `pkg/sdk/module/config_service.go` caches only the module's *enabled flag* in Redis (30s TTL), never the config document. So `livePolicy` costs one Mongo read per marketing decision, plus one per TEMPLATED send of any type (`UnsubscribePageURL` rides the same struct and the footer link renders on transactional templates too). A non-templated transactional `Send` pays nothing. This is the same cost model the sender snapshot already has, and it is the price of `HotReloadConfig() == true`: an operator who flips the requirement on must be honored by the very next send, not the next restart.

`/admin/modules/notification` renders as a **four**-group rail declared via `ConfigGroups()` (`module.go`): **Delivery** (`email.provider`, the five `email.smtp.*` fields, and the three RFC 8058 one-click fields — `public_api_base_url`, `unsubscribe_page_url`, `require_one_click_unsubscribe`, see "Marketing opt-out and RFC 8058 one-click unsubscribe" below), **Sender profiles** (`email.senders`, the record list — see "Sender profiles and drivers" below), **Sender** (`email.from_address`, `email.from_name`, `email.reply_to`), **Branding & templates** (`app.name`, `app.support_email`, `app.default_locale`). `email.provider`, `email.smtp.tls_mode` and `app.default_locale` are `FieldEnum` — selects, not free text. The five `email.smtp.*` fields carry `DependsOn: email.provider in [smtp]`, so a default `noop` install shows **one** visible Delivery field (`Email provider`) until it's switched to `smtp`, which reveals the SMTP connection settings.

The `noop` provider logs rendered mail to the backend stdout instead of dialing an SMTP server — use it in dev and CI. The module reports `IsConfigured() = true` for `noop` so consumers can still make send calls without failing.

## Sender profiles and drivers (ADR-0019)

`dispatchEmail` no longer talks to a single transport. Per send it runs
**resolve → validate → send**:

1. `SenderResolver.Resolve({Category, Type, TenantID})` picks a `SenderProfile`
   (transport **and** identity). `TenantID` is read from the request context and
   passed through; the resolver ignores it (D4).
2. `DriverRegistry.Get(profile.Provider)` → `EmailDriver`; `ValidateProfile(driver,
   profile, RuntimeView)` checks the driver's `Requires()`.
3. `driver.Send(ctx, profile, msg)`; `msg.Category` carries the routing category.

Each row records the profile that carried it: `logDoc.SenderSlug = profile.Slug`
(empty when no profile resolved).

Every failure is **fail-closed** and still writes a `failed` log row whose `error`
names the profile and the reason (`sender=default driver=smtp err=not_configured
missing=smtp_host`). Nothing is silently rerouted.

Profiles are declared in the `email.senders` record list (`FieldRecordList`,
group **Sender profiles**). Storage is the flat map every setting uses:
`email.senders.__items` (roster), `email.senders.<slug>.provider`,
`.categories`, `.from_address`, `.from_name`, `.reply_to`, `.smtp_host`,
`.smtp_port`, `.smtp_tls_mode`, `.smtp_username`, `.smtp_password` (secret,
AES-256-GCM at its ordinary key), `.mailup_user`, `.mailup_secret` (secret),
`.smtp2go_api_key` (secret), `.smtp2go_region`, `.allowed_types` (ADR-0021, below). Element sub-fields carry **no `EnvVar`** by
construction, so the flat `email.*` keys stay as the environment-bootstrap
path: **until some profile declares a pattern** — the roster is empty, or holds
only drafts — the resolver synthesizes `slug=_legacy`, pattern `*`, from them
(D6). The leading underscore is outside the slug grammar, so a roster profile
named "Default" can never collide with it; `BySlug` searches the roster first
and answers `_legacy` only while the legacy profile carries mail. Creating a first draft, or removing the last pattern, therefore never
strands mail; the cutover is the existence of a routing map, the same predicate
the validator uses. No migration, no boot-time write.

**Routing.** A pattern is exactly `*`, an exact category `foo.bar`, or a prefix
`foo.*` (matches `foo.` + ≥1 char at any depth, never bare `foo`). Entries are
trimmed, lowercased, empties dropped, within-profile duplicates collapsed. The
most specific match (longest required literal) wins; `*` last. No match ⇒ the
send **fails closed** (`ErrNoSenderForCategory`). A profile with no patterns is a
draft: never selected, never validated beyond grammar. Once a routing map
exists the category is inspected strictly: an empty or untrimmed category
matches nothing, not even `*`.

**Validation** (`config_validation.go` → `services.ValidateSenderConfig`, both
`HasConfigValidator` and `HasConfigActivationValidator`). Rules apply only once
the roster is non-empty **and** ≥1 profile declares a pattern; below that they
are vacuous (a legacy install's PATCH to `app.name` must pass; the first save of
the first profile carries no patterns). Then: every declared pattern is
well-formed (`notification.sender_pattern_invalid`), exactly one profile declares
`*` (`_no_default` / `_duplicate_default`), no pattern is claimed twice
(`_pattern_conflict`), and — for profiles declaring ≥1 pattern only — the
provider is a registered driver (`_unknown_driver`) and its **non-secret**
requirements are present (`_incomplete`). The gate never sees secrets; a `mailup`
profile missing only its secret saves and fails at send — `IsConfiguredFor`
and the explicit-sender test send cover that gap.

**Driver requirements** (`Requires()`): `noop` nothing; `smtp` `smtp_host`,
`smtp_port`, `from_address` and **never credentials** — an anonymous relay is a
supported configuration; `sendSMTP` authenticates only when a username is set.
`mailup` `from_address`, `mailup_user`, `mailup_secret` (secret). Sends
`POST https://send.mailup.com/API/v2.0/messages/sendmessage` with the SMTP+
credentials in the body's `User` field — never an `Authorization` header — and
`CampaignCode = Category` (empty falls back to the SMTP+ user's console
default). **Success ⇔ 2xx ∧ body ≤ 64 KiB ∧ parses ∧ `Status=="done"` ∧
`Code=="0"`** — anything else fails with `http=<n> status=<tok> code=<tok>`,
`body=too_large`, or `body=unparseable bytes=<n> type=<media>`; the vendor's
`Message` is never read. A success means *accepted*, not delivered. A
`reply_to` differing from `from_address` must be enabled on the account by
MailUp support, or the vendor rejects the message.
`smtp2go` `from_address`, `smtp2go_api_key` (secret); `smtp2go_region`
(`global` | `eu` | `us` | `au`, default `global`) picks the API host —
`api.smtp2go.com` or `<region>-api.smtp2go.com`. The config plane does not
enforce enum options, so the driver also implements the optional
`ProfileChecker` companion (`Unusable(p) []string`), which `ValidateProfile`
runs in **both** views: an unknown region is reported like a missing field
(`notification.sender_incomplete` on `smtp2go_region` at save, not-ready in
preflight, `missing=smtp2go_region` at send, before any request), never
falling through to another region. Sends `POST https://<host>/v3/email/send`
with the key in the `X-Smtp2go-Api-Key` header — never in the body.
`reply_to` rides in `custom_headers` (the API has no field for it); `Category`
is not put on the wire (no documented per-message campaign field). SMTP2GO
answers **200 for a send whose recipient failed**, so **success ⇔ 2xx ∧ body ≤
64 KiB ∧ parses ∧ no `data.error_code` ∧ `data.succeeded==1` ∧
`data.failed==0`** — anything else fails with `http=<n> status=error
code=<error_code>` or `status=not_accepted code=`; `data.error` and
`data.failures` (which names recipients) are never read. The sender domain
must be verified in the SMTP2GO account.

**Error contract.** `NotificationDoc.Error` is served to operators and rides the
GDPR export, so **no string produced by a remote peer is ever persisted or
logged**. Drivers return `*SendError`; it has no free-text field, and the diagnostic is rendered from its typed fields with
allowlisted tokens (`[A-Za-z0-9._-]`, ≤64 chars; ≤512 overall). An SMTP
rejection keeps only `smtp op=<step> code=<nnn>` — the server's text is dropped
because a broken MTA can echo the `AUTH` argument (`base64(\0user\0pass)`) into
its 5xx line. A local failure keeps a kind from a fixed set
(`dial|tls|timeout|canceled|io`). An error of unknown shape (a fork's driver
returning `fmt.Errorf` with a vendor body) is recorded as `err=unknown`.
The SMTP driver bounds the exchange with the context deadline or 30 s.

`IsConfigured(ctx)` means exactly what it did: the default (`*`) profile resolves
and its driver accepts it.

## Explicit sender selection (ADR-0021)

Category routing answers *"which sender serves this workload class"*. It cannot
answer *"which of the several senders eligible for `marketing` should **this**
campaign use"* without collapsing them into one pattern or growing an unbounded
per-campaign routing table. ADR-0021 amends ADR-0019 **D1 only** — a caller's Go
code still must not hardcode which sender carries a category — and adds a path
for an *operator* choosing, per send, from a policy-bounded list.

**`allowed_types` is the policy.** A profile's `allowed_types` (`FieldStringList`,
constrained to `{marketing, transactional}`) declares which send types may name
it **by slug**. Empty — the default, and every profile that predates this — means
**never explicitly selectable**: the profile still serves category routing exactly
as before, and no caller can pick it. An unknown value is rejected at save with
`notification.sender_bad_allowed_type`.

A **non-empty** `allowed_types` makes the profile load-bearing at save time: the
same completeness check ADR-0019 D5 runs for a pattern-routed profile (registered
driver, required non-secret fields present) now also runs for a selectable one.
This is why `ValidateSenderConfig` is split into two scopes — routing rules
(`_no_default`, `_duplicate_default`, `_pattern_conflict`, pattern grammar) stay
gated on `hasRoutingMap`, while driver/completeness rules run for **any** profile
that either mechanism can reach. A roster of one selectable, pattern-less profile
does **not** trip `sender_no_default`: nothing routes, so legacy still carries mail.

**Dispatch re-enforces; it never trusts the caller.** `NotificationRequest` and
`TemplatedNotificationRequest` gained `Sender string`. Empty is byte-identical to
today. Non-empty runs, in order: slug grammar + a ≤64-char bound → `BySlug` →
`Type ∈ AllowedTypes` → the resolved driver reports usable. This is enforcement,
not a second opinion on `PreflightDelivery` — a caller that skipped pre-flight, or
whose list went stale between pre-flight and send, gets the same guarantee.

**`AttemptedSenderSlug` on the failed row.** `NotificationDoc` gained it: the
validated slug verbatim when the guard passed, and the **constant marker
`"invalid"`** when it did not. Deliberately not a hash of the input — an unsalted
digest of attacker-controlled text names no profile and buys no correlation the
bounded failure reason does not already give, while risking exactly the free-text
leak the driver-error contract closed.

**`SenderDirectory`** is an *optional companion*, asserted from the same
registered `ServiceNotificationSender` object — the `CategoryConfiguredChecker`
idiom of ADR-0019 D7, no new `ServiceKey`:

```go
ListEligibleSenders(ctx, typ) ([]iface.SenderInfo, error) // identity only + Ready
PreflightDelivery(ctx, sender, category, typ) error       // nil or an iface sentinel
```

Both evaluate the **whole** delivery path, so one answer covers "would this send
go out" whichever path it takes: `sender == ""` preflights category routing
(`ErrNoSenderForCategory` when nothing matches), non-empty preflights the explicit
chain. `SenderInfo` is `Slug, Label, Provider, FromAddress, Ready` — **never** a
secret, host, or username; a picker must not receive the transport side of a
profile. A read that cannot reach config returns `ErrSenderUnavailable`, never an
empty list, which a caller would misread as "no senders configured".

**Six sentinels** live in `pkg/sdk/iface` so a consumer matches them with
`errors.Is` without importing this module: `ErrSenderInvalid` (grammar/length),
`ErrSenderNotFound`, `ErrSenderNotEligible` (`Type ∉ AllowedTypes`),
`ErrSenderNotConfigured` (driver unregistered or fields incomplete),
`ErrNoSenderForCategory` (empty sender, nothing routes), `ErrSenderUnavailable`
(the config plane itself is unreadable — nothing about the choice was evaluated).

**Tenancy (D8).** Profiles stay installation-global; the resolver's `TenantID` is
still reserved and ignored. Explicit selection widens the *choice* and the
*visibility* (label, `From:`) available to a campaign sender — it grants no send
capability category routing did not already grant implicitly. **A
multi-internal-tenant deployment that needs identity segregation MUST NOT set
`allowed_types` on a profile that needs segregating** until the named
`allowed_tenants` follow-up lands; leaving it empty keeps the profile reachable
only through category routing, which is today's behavior.

## Templates

System templates live as Go string constants in `services/default_templates.go`. On first boot they are seeded into the DB; afterwards the DB is the source of truth. Admins can override them via `PUT /v1/notifications/templates/{id}` which flips `isSystem` to `false`. Deleting an override with `DELETE` calls `SeedDefaults` again and the default comes back.

Rendering uses Go's `text/template` for the subject and plain-text body, and `html/template` for the HTML body (contextual escaping). The orchestrator automatically injects three variables into every templated send:

- `{{.UnsubscribeURL}}` — absolute URL to `/v1/notifications/unsubscribe?token=<raw>` with a fresh per-send token
- `{{.PreferencesURL}}` — absolute URL to `/account/notifications`
- `{{.AppName}}`, `{{.SupportEmail}}` — from module config, if not already provided by the caller

Each system template documents its expected variables in the `variables` array of the seeded document. For `auth.verify_email`: `AppName`, `UserName`, `VerifyURL`, `ExpiresIn`, `SupportEmail`, `UnsubscribeURL`, `PreferencesURL`. For `auth.reset_password`: the same set plus `ResetURL` and `RequestIP`. For `auth.admin_invite`: `AppName`, `UserName`, `InviteURL`, `ExpiresIn`, `InviterName` (optional), `SupportEmail`, `UnsubscribeURL`, `PreferencesURL`. For `auth.mfa_factor_added`: `AppName`, `UserName`, `FactorType` (`totp`|`passkey`), `Replaced` (bool), `RequestIP`, `At`, `SupportEmail` — and **not** `UnsubscribeURL`/`PreferencesURL`, unlike its six siblings: the orchestrator still injects them, but neither body renders one, because a security notice cannot be turned off and offering the link would say otherwise.

`auth.mfa_factor_added` is the one seeded template whose **id is not its category**. Every other one doubles as its own category constant; this one is sent under `models.CategoryAuthSecurity` (`auth.security`) because the category is the routing family — sender-profile patterns like `auth.*` match it — while the template is one specific notice inside it. Both constants live in `models/collections.go`; use `models.TemplateAuthMFAFactorAdded` for the `TemplateID` and `models.CategoryAuthSecurity` for the `Category`, never one for the other.

## Preferences and transactional mail

`PreferenceService.CanDeliver(userUUID, category, channel, type)` returns `true` unconditionally when `type == "transactional"`. Marketing mail respects the opt-out stored in `notification_preferences`, defaulting to opted-in when no preference exists.

This is deliberate: verification and password-reset mail are required for the product to function and cannot legitimately be opted out of. The unsubscribe footer still links to the preferences page where the user can opt out of *marketing* categories, with a clear note that security mail will continue to arrive.

## Idempotency

Every `Send` and `SendTemplated` call accepts an `IdempotencyKey`. Before dispatching, the orchestrator looks up the `notifications` collection for a row with the same key created within the last hour (configurable via `Options.IdempotencyTTL`). If found, the prior result is returned unchanged — no duplicate send, no duplicate log row. Auth uses keys like `verify:<user_uuid>:<token_uuid>` and `reset:<user_uuid>:<token_uuid>` so retries are safe.

## Attachments and `failureReason`

`iface.NotificationRequest.Attachments` is honored by `Send` only (`SendTemplated` ignores it). `dispatchEmail` runs them through `prepareAttachments` (`services/attachments.go`) **after** the suppression-list, preference and marketing opt-out checks — a suppressed recipient is logged `suppressed`, never `failed` — and **before** the sender is resolved: only `application/pdf`, total ≤ `MaxAttachmentBytes` (5 MiB **raw**, pre-base64), filename re-sanitized by `SanitizeAttachmentFilename` (base name, no control chars / Unicode format chars `Cf` / `"` / `:`, stem ≤ 150 runes, an extension over 10 runes is folded into the stem). A driver whose `Capabilities().Attachments` is false fails the send closed instead of dropping the files. The row keeps only `attachments[]{filename,contentType,sizeBytes}` — never the bytes; the noop driver logs the same metadata.

Every refusal — pre-driver, or a driver returning `ErrAttachmentRejected` (bare, or as the `Cause` of a `SendError`) — sets `failureReason: "attachment_rejected"` (`iface.FailureAttachmentRejected`) on the row and on `NotificationResult.FailureReason`. The persisted `error` stays bounded: `err=attachment_rejected`, except that a typed `SendError` keeps its own diagnostic (`code=552`). The idempotent replay of `Send` and `SendTemplated` returns `FailureReason` from the stored row, so a consumer keys its reaction on it rather than on the fresh-send error (which a replay does not return).

**SMTP wire shape.** `smtp` reports `Attachments: true`: with attachments `buildMIMEMessageAt` wraps the unchanged body (the `multipart/alternative` pair, or bare `text/plain`) as the first part of a `multipart/mixed`, then one base64 part per file (76-char lines) whose `Content-Disposition` reuses `blob.ASCIIFilenameFallback` + `blob.RFC5987Encode` (`filename=` fallback + `filename*=UTF-8''…`, RFC 2231 continuations past 60 encoded chars so no line nears 998 octets). Without attachments the bytes are pinned by `mimeGolden`. A 552 or 554 reply to `DATA` or to the end-of-data `.` on a message **with** attachments becomes `ErrAttachmentRejected` wrapping the `SendError` — coarse by design (SMTP gives no finer signal; a content-filter 554 is classified the same); without attachments the same code stays a plain rejection.

**MailUp wire shape.** `mailup` also reports `Attachments: true`: `msg.Attachments` become the request body's `Attachments: [{Filename, Body}]`, `Body` a plain base64 string (not the `.NET`-style byte array some third-party clients use — confirmed against MailUp's own transactional API by a real send). The vendor never returns an attachment-specific error code, so the driver classifies coarsely, the same trade as the SMTP 552/554 mapping: a 4xx response to a send that carried attachments becomes `ErrAttachmentRejected` wrapping the vendor envelope error — **except 401/403/408/429**, which are credential, timeout and throttling conditions rather than a verdict on the attachment and keep their normal (retryable) classification, since callers treat `ErrAttachmentRejected` as final; a 4xx without attachments, any 5xx, or a 200 carrying MailUp's own error envelope, is not — that shape has no attachment-specific signal to key off. MailUp's own documented attachment ceiling sits above this module's 5 MiB raw cap, so the cap never depends on the vendor.

**SMTP2GO wire shape.** `smtp2go` reports `Attachments: true`: `msg.Attachments` become `attachments: [{filename, fileblob, mimetype}]`, `fileblob` standard base64 — the shape SMTP2GO's API reference and its official Go client both declare. The classification is **narrower than MailUp's**: SMTP2GO answers 400 to every refused request (an unverified sender, a malformed field) and documents no attachment-specific error code, so a 4xx says nothing about the attachment. Only a **413** on a send that carried attachments becomes `ErrAttachmentRejected` — whatever its body, since a proxy in front of the API answers it with an HTML page or nothing; every other status keeps its normal (retryable) classification, because a false positive would make a fixable configuration error final.

## HTTP endpoints

Registered in three groups with different middleware:

### Public (no auth)

- `GET /v1/notifications/unsubscribe?token=<raw>` — consumes an unsubscribe token and opts the user out of the bound category (or `marketing` if the token has no category). Always returns a generic success message.
- `POST /v1/notifications/unsubscribe` — RFC 8058 §3.2 one-click: the body a mail provider POSTs (`List-Unsubscribe=One-Click`, any content type) is captured via a Huma `RawBody []byte` field and never parsed — only `?token=` (or, failing that, a `{"token":...}` JSON body) matters. Same handler code path as the GET (`consumeUnsubscribe` in `handlers/notification_handler.go`), so the same generic answer. `RegisterPublicRoutes` explicitly sets `MaxBodyBytes: 4096` and `BodyReadTimeout: 5s` on this operation and turns `RequestBody.Required` back off after registering it — declaring `RawBody` opts a route out of Huma's own per-operation defaults (`ensureMaxBodyBytes`/`ensureBodyReadTimeout` only run on the typed `Body` branch) and forces a non-empty body by default, neither of which is what a public, unauthenticated, RFC-governed endpoint should inherit silently.

### User (`guest`+ role)

- `GET /v1/notifications/preferences` — list current user's preferences
- `PUT /v1/notifications/preferences` — update one `{category, channel, optedIn}` tuple
- `PUT|DELETE /v1/notifications/push/devices/{deviceId}`, `GET /v1/notifications/push/devices` — the caller's push registrations; also mounted on the client tier (operation ids prefixed `client-`). See Push channel.

### Admin (`administrator` role)

Every route here sits behind the group gate `notification.log.read` (a system key). The writes need their own system key **on top**: `notification.template.manage` for `PUT`/`DELETE` on a template, `notification.test` for the test email and the test push. The read key alone must not open them: a production `developer` holds the `.read` system keys only (D9), so with the group gate alone they could rewrite the platform's templates (`TestRegisterRoutes_AdminWritesNeedTheirOwnKey`, `module_push_routes_test.go`).

- `GET /v1/notifications` — the delivery log, newest first (`createdAt` then `_id`, stable across pages): `{items, total}`, `total` = rows the filters match. Paging `skip` + `limit` (default 100, at most 500). Filters: `category` (exact), `status` (`queued|sent|failed|suppressed`), `type` (`transactional|marketing`), `sender` (profile slug), `address` (literal, case-insensitive substring of `recipientAddress`, ≤ 254 chars; `regexp.QuoteMeta`, never a pattern). Repository: `NotificationRepository.Page` (`List` stays for in-process callers). The indexes `{createdAt: -1, _id: -1}` and `{status: 1, createdAt: -1, _id: -1}` serve the sort unfiltered and by status, so a page reads only its own rows (`TestMongo_NotificationLogPageUsesTheIndexes` pins it with `explain`); `skip` is capped at `MaxPageSkip` (10 000); `total` is `EstimatedDocumentCount` without filters and a `CountDocuments` bounded to 10 s with them (the address filter is a scan). Every row carries `provider` and `senderSlug`, so *which* profile sent or refused a message is answerable per row; a suppressed row carries the cause in `error` (`address_invalid`, `marketing_optout`, `user opted out of category`). Platform-wide (spans every tenant): the console page «Registro delle consegne» (`/admin/delivery-log`, nav item **Delivery Log** declared by this module's `NavItems()`, `MinRole: administrator`, route guarded by `notification.log.read`) reads it and shows fewer fields than it returns.
- `POST /v1/notifications/test` (`notification.test`) — `{to, subject?, bodyText?, sender?}`; `sender` names a profile slug (default: the `*` profile). Bypasses preferences, idempotency, the durable marketing opt-out and the delivery log — it calls the driver directly, so an address on `notification_marketing_optouts` still receives a test send. 404 `notification.sender_not_found`, 422 `notification.sender_incomplete` (driver unknown or a required field — secret included — missing), 502 `notification.send_failed` with the bounded diagnostic. This is the only way to prove a profile whose gap is a secret.
- `POST /v1/notifications/push/test` — test push to one user; needs `notification.log.read` (group gate) **and** `notification.test`. See Push channel.
- `GET /v1/notifications/templates` — list all templates
- `GET /v1/notifications/templates/{templateId}?locale=en` — fetch a single template
- `PUT /v1/notifications/templates/{templateId}` (`notification.template.manage`) — override a template (sets `isSystem=false`)
- `DELETE /v1/notifications/templates/{templateId}?locale=en` (`notification.template.manage`) — delete an override; next `Start()` reseeds the system default

## Push channel

`iface.PushSender` (`pkg/sdk/iface/push.go`) is implemented by the same object registered as `ServiceNotificationSender`: resolve it with `module.GetTyped[iface.PushSender](services, module.ServiceNotificationSender)`. Addons never import this module. A push is addressed to **user UUIDs of one tier** (`operator` or `client`); the module fans out to every active device of each user.

**`PushRequest` limits** (`Validate`, every failure wraps `ErrPushInvalidRequest`): 1..500 users, `Title` required ≤ 200 runes, `Body` ≤ 1000 runes, `Data` ≤ 3 KiB (sum of key+value bytes) with FCM-reserved keys (`from`, `notification`, `message_type`, prefixes `google.` / `gcm.`) refused, `Type` transactional|marketing, `Priority` ""|high|normal. Driver unavailable → `ErrPushUnavailable`. The result carries one `PushUserResult` per requested user: `delivered | partial | failed | skipped_preference | skipped_no_device | skipped_duplicate`.

**Pipeline (`services/push_service.go::SendPush`), per user:** idempotency check, then `CanDeliver(user, category, "push", type)` (transactional is never opted out; marketing honours the channel-`push` preference), then active device tokens of the tier, then the **session filter**, then one driver call for the whole request, then permanent failures disable the token, then one delivery-log row per user (`channel: "push"`, `NotificationDoc.Push` carries attempted/delivered/disabled counts; the title is the subject; body, data and token are never stored). The dead-token disables and the log rows written after the driver call run on `context.WithoutCancel(ctx)` bounded to 5 s per write, so a caller that gives up once the provider has answered does not lose the idempotency row or keep a dead token active.

**Failure reasons.** A `failed` or `partial` user's `Error` (in the result and on the log row) lists its undelivered devices by driver reason code, sorted: `delivery failed: fcm_auth ×2, transient ×1`, `partially delivered: fcm_unregistered ×1`. Each send also logs one Warn `notification: push delivery failed` per distinct reason with `reason`, `count` (devices) and `driver`. Neither carries a token or the provider's own text (the Error contract above); this is what the admin test push shows when FCM is misconfigured. The self-service device routes log the cause of a store failure (`notification: push device store failed`, `op`, `tier`, the error with any quoted token cut to 8 characters) and answer the client a generic 500.

**Fail-closed rules.**
- Idempotency lookup error: that user is `failed` (`idempotency check unavailable`), nothing is sent.
- Preference lookup error: `failed`, nothing is sent.
- Session filter: a token is sent to only if its auth session is active. No `SessionActivityReader` for the tier, or a reader error: the user is `failed` (`session check unavailable`), nothing is sent and **nothing is disabled**. A token whose session is ended (or that has no session id) is disabled with reason `session_ended`.
- The idempotency key (`push:<key>:<userUuid>`) is stored **only on `delivered` and `partial` log rows**, so a `failed` or `skipped_no_device` attempt can be retried with the same key.

**Deferred behaviours (known, accepted in review).**
- The delivery-log write is **best-effort**: a failed write is logged at Warn and the result is still returned. A push can therefore be delivered without a log row, and then a retry with the same key is not deduplicated.
- The idempotency check is **not atomic across concurrent identical requests**: it is a read of the log, and the row is written after delivery, so two requests with the same key racing each other can both deliver. It protects sequential retries, not concurrent duplicates. Callers that need that must serialise on their side.

**Drivers** (`services/push_driver*.go`; the active one is resolved per send from `push.provider`): `noop` (default; logs the first 8 characters of the token only) and `fcm` (HTTP v1, OAuth2 service-account JWT flow). The FCM driver marks a token **permanent** (device row disabled) only on error code `UNREGISTERED` (`fcm_unregistered`) or on `INVALID_ARGUMENT` whose detail concerns the token (`fcm_invalid`). A bare HTTP 404 without an `UNREGISTERED` errorCode is `fcm_not_found`, **transient** (project or endpoint misconfiguration must not wipe the device table). Every other failure is transient and leaves the token active. **A token is never logged beyond its first 8 characters.**

**Config group "Push"** (`push.provider` noop|fcm, `push.fcm.service_account_json` secret via `FCM_SERVICE_ACCOUNT_JSON`, `push.fcm.project_id` optional, defaults to the `project_id` of the JSON). The FCM fields show only when the provider is `fcm`.

**Collection `notification_device_tokens`** (`models/device_token.go`): one row per `tier + userUuid + deviceId`, bound to the auth session id (`sessionId`, the JWT `sid`). The push token belongs to the device: registering it for another user/device disables the previous active owner with reason `reassigned` (partial unique index on active `token`). `disabledReason` is one of `logout`, `reassigned`, `fcm_unregistered`, `fcm_invalid`, `session_ended`, `stale`, `erased`. `Token` is `json:"-"`.

**Routes.** Self-service on both tiers, gated by `RequireGlobal()`; the tier comes from the mount and is never read from the request (a `tier` in the body is rejected 422). `PUT /v1/notifications/push/devices/{deviceId}` registers or refreshes (needs a `sid` in the token, else 401 `notification.push_session_missing`; refresh sets `lastSeenAt`, reactivates and rebinds the session). `DELETE …/{deviceId}` is **idempotent**: 204 whenever the row exists for this user and tier in any state (an already disabled row stays disabled with its original reason), 404 `notification.push_device_not_found` only when the id was never registered. `GET …/devices` lists the caller's rows (no token). `POST /v1/notifications/push/test` (operator router, `notification.log.read` + `notification.test`) sends a test push to one user of either tier.

**Session binding.** Auth implements `iface.SessionActivityReader` on both tier services (`ActiveSessions`): true only for a session doc that is active and unexpired and not in the Redis revocation set (Redis errors are logged and ignored; the doc is authoritative). The handler reads the session id with `ctxauth.GetSessionID`. Consequence: pushes to a device stop, without the app having to unregister, when its session ends: on `POST /v1/auth/{tier}/logout` carrying a valid bearer access token of that session (auth terminates the bearer's `sid`) or a valid refresh cookie (auth terminates the cookie device's sessions); on any revocation (password change, admin or self revoke, refresh replay); and on expiry (idle TTL, max age). They also stop on the app's `DELETE /v1/notifications/push/devices/{deviceId}`. A logout that carries neither a valid bearer nor a valid cookie (for example an expired access token and no cookie) ends nothing, so the app must still call DELETE at logout.

**Cleanup job `notification.push_tokens_cleanup`** (jobs framework, declared by `Jobs()`, every 24 h, `services/push_cleanup.go`): pages active tokens in batches of 500 (`ListActiveBatch`), disables those whose session is not active (`session_ended`), then `DisableStale(now-60d)` on `lastSeenAt`, then `DeleteDisabledBefore(now-90d)`. Run details: `sessionEnded`, `stale`, `deleted`. With no session reader at all it returns an error and changes nothing; if only one tier's reader is missing, that tier's tokens are skipped and the run ends with an error after pruning.

**GDPR.** The PII producer exports the user's device rows (both tiers, no token) as `pushDevices` and erases them in both erase modes.

**Not here:** per-device channel preferences, topics/segments, scheduled push, receipts/analytics beyond the log row, web-push (VAPID), APNs without FCM, an async queue.

## Service contract for consumers

Consumers depend on `iface.NotificationSender` from `pkg/sdk/iface`, not on any package inside this module. The interface has three methods:

```go
IsConfigured(ctx) bool
Send(ctx, NotificationRequest) (*NotificationResult, error)
SendTemplated(ctx, TemplatedNotificationRequest) (*NotificationResult, error)
```

Get the service via `module.GetTyped[iface.NotificationSender](deps.Services, module.ServiceNotificationSender)`. A consumer that needs to list or pre-flight senders (ADR-0021) type-asserts `iface.SenderDirectory` off that **same object** — there is no second `ServiceKey`, and a fork whose `NotificationSender` does not implement it simply gets `ok == false`. Auth treats it as optional — if the lookup returns `(nil, false)`, the auth module still works but signup returns `503` when `AUTH_REQUIRE_EMAIL_VERIFICATION=true`.

## Email-tracking rewriter seam (module extension point)

`*NotificationService` exposes a nil-by-default **`iface.EmailTrackingRewriter`**
seam so an optional module can rewrite the rendered HTML of an outbound email just
before transport — **without this core module importing it** (the same
`SetAuditSink`/`SetKMSProvider` setter precedent the compliance module uses).

- `iface.EmailTrackingRewriter.RewriteOutboundEmail(ctx, OutboundEmail) string`
  receives the rendered `BodyHTML`, the recipient address, the per-send
  `MessageUUID` (= the delivery-log `logDoc.UUID`), and an **opaque** `ContactRef`
  the producer set on the request; it returns the (possibly) modified HTML.
- `NotificationRequest` and `TemplatedNotificationRequest` carry an optional
  `TrackingContactRef string` — opaque to core; ignored when no rewriter is wired.
- `SetEmailTrackingRewriter(r)` wires the rewriter post-construction (satisfying
  `iface.EmailTrackingRewriterSetter`). `dispatchEmail` invokes it **only when** a
  rewriter is set **and** the body is HTML **and** the ref is non-empty, inside a
  `recover()` guard — so a nil rewriter / empty ref / a panicking rewriter all
  leave the sent body byte-identical to the un-rewritten path.

The typical implementation injects an open-pixel and rewrites click links for
consenting recipients of marketing mail. The base ships **no** rewriter; the seam
is inert until one is registered.

## Marketing opt-out and RFC 8058 one-click unsubscribe

`notification_marketing_optouts` (`models.MarketingOptoutDoc`, `repository/optout_repository.go`) is **not** the suppression list. `notification_suppressions` blocks *every* email to an address, transactional included (see [Email suppression list](#email-suppression-list)). `notification_preferences` is per-user, per-category, and consulted for marketing only. `notification_marketing_optouts` sits between them: address-keyed like suppression, but it blocks **only marketing** — the RFC 8058 fact that "this address does not want commercial mail," not "this recipient does not want anything from us." It carries no TTL: an opt-out does not expire. Two audited, programmatic paths touch it, both through `iface.MarketingOptoutManager` (below): lift and record. The suppression list is never touched by either.

**The consult is fail-closed, deliberately.** `dispatchEmail` calls `s.optouts.IsOptedOut(address, category)` only when `Type == models.TypeMarketing` — a transactional send never pays the lookup and can never be blocked by it. Within that branch, an unwired seam (`s.optouts == nil`, i.e. before `SetOptouts` ran) and a lookup error both refuse the send (`ErrOptoutLookupUnavailable`), exactly like a positive opt-out result would, rather than defaulting to "send." A nil repository reads as "ignore consent," never as "no opt-outs exist" — an email withheld on a false positive costs far less than one delivered against a real opt-out.

**RFC 8058 headers are built at one chokepoint.** `dispatchEmail` is the only place that constructs `List-Unsubscribe` and `List-Unsubscribe-Post`, downstream of both `Send` and `SendTemplated` — a header built in one entry point and not the other would be a marketing path that silently ships with no unsubscribe. Both headers always point at this API's own `POST /v1/notifications/unsubscribe` (built from `public_api_base_url`), **never** at `unsubscribe_page_url` — the one-click button is a mail client's own automatic action, with no browser and no human in the loop, so there is nothing on a hosted page for it to reach. `unsubscribe_page_url` is exclusively for `{{.UnsubscribeURL}}`, the link a person clicks in a template's footer (`unsubscribeURL` in `notification_service.go`), and rides the raw token in the URL **fragment** (`<page>/u#<token>`) rather than the query string, so it never reaches the page's access logs, a proxy, or a `Referer` header. A page a fork hosts there must not call the API on load — the token is single-use and mail scanners follow links the moment a message arrives — and must POST to `/v1/notifications/unsubscribe` only when a visitor presses a button; this repository does not build that page (see the docs-site operator guide for the contract a fork's page must honor).

**A link prefetch now costs a durable opt-out, and the only way to undo one is the programmatic lift below.** The default footer link — with `unsubscribe_page_url` unset — is the API's own `GET /v1/notifications/unsubscribe?token=…`, and that `GET` runs the *same* `Consume` sequence as the RFC 8058 `POST` (the design requires it: a person who clicks the footer link must actually be unsubscribed). A corporate link scanner, a mail-client prefetch, or an anti-malware proxy that follows links the moment a message arrives therefore writes a `notification_marketing_optouts` row for that address — with no human involved. That row has no TTL, nothing in this module removes it except the audited lift below, and DSR erasure deliberately preserves it (see the GDPR/DSR note above). Before this work the same prefetch cost a per-user `notification_preferences` row an operator could flip back; now it costs a durable, address-level block on all marketing with **no operator path to reverse it** — not through the admin API, not through the console. A consumer that collects explicit consent can lift it through the manager; operators still cannot.

This is a known, accepted consequence of the specified `GET` behaviour, not a defect to be fixed by weakening it, and it is written down here so an operator does not first learn about it from a customer asking why they stopped receiving mail. The admin endpoint is still a follow-up. The natural shape is an **admin endpoint that removes a marketing opt-out row** (administrator-only, audited, address-keyed) so a false positive can be undone deliberately; the repository already exposes the collection, so it is a handler and a permission rather than a redesign. Until that exists, the only remedies are operational: prefer `unsubscribe_page_url` (a hosted page that does NOT call the API on load — the token is single-use and scanners follow links immediately — and POSTs only on a real button press), and treat a sudden cluster of opt-outs from one recipient domain as a scanner, not as churn.

**A driver's capability is a promise, not an acceptance.** `EmailDriver.Capabilities().ListUnsubscribeHeaders` answers whether the driver *guarantees* the two headers reach the wire, not whether it merely accepts them. `noop` and `smtp` report `true` (`smtp` writes the MIME message itself, so it controls every header it emits). `mailup` reports `false`: it converts `EmailMessage.Headers` into its API payload's `ExtendedHeaders` field, but the vendor's own docs say only approved headers are honored, so accepting the field is not proof of delivering it — and RFC 8058 additionally requires the headers be covered by the DKIM signature, which no automated test in this repository can prove (see the docs-site DKIM release gate). Flipping `mailUpDriver.Capabilities()` to `true` is the outcome of a release-gate test against a real mailbox, never a config field an operator can set. `smtp2go` reports `true` since 2026-11-06, and only because that gate was run: it maps `EmailMessage.Headers` into `custom_headers`, and the API accepting them was not proof on its own. Real marketing messages delivered to Gmail through this driver each carried exactly one `List-Unsubscribe` (this API's endpoint) and one `List-Unsubscribe-Post`, the sender domain's own `DKIM-Signature` (`d=` the From domain, SMTP2GO-hosted selector) listed both in `h=`, Gmail reported `dkim=pass` and `dmarc=pass`, and the one-click `POST` recorded the opt-out (evidence in `driver_smtp2go.go`, `Capabilities`). SMTP2GO signs both names even on mail that does not carry them, so they cannot be added after signing. What the capability cannot promise stays the deployment's, per sender domain: the From domain must be verified in SMTP2GO (otherwise only SMTP2GO's own `d=` signature is present and DMARC does not align), and the account's own unsubscribe/footer features must be off, or the message carries a second, vendor-owned header. `smtp2go_one_click_test.go` pins the code side: a marketing profile on smtp2go saves with the requirement on, preflights clean, and its message carries both headers once.

**The preflight is fail-closed, and on by default.** `require_one_click_unsubscribe` defaults to `true`. While it is on, `ValidateSenderConfig`'s `oneClickAdmissible` (`services/sender_validation.go`) refuses to *save* a profile whose `allowed_types` includes `marketing` unless its driver's capability and a usable `public_api_base_url` together satisfy `OneClickPolicy.gap` — the same gate `dispatchEmail` applies at send time, so the two agree on what "one-click is guaranteed" means. Turning the requirement off does not merely skip a check: marketing then sends **without** an unsubscribe header, a trade an operator takes explicitly.

**The refusal has its own sentinel.** `iface.ErrOneClickUnsubscribeUnavailable` wraps `iface.ErrSenderInvalid`; the module's `ErrOneClickUnsubscribeUnavailable` is the same value. `PreflightDelivery`, `Send` and `SendTemplated` all answer `errors.Is` true for **both**: `trustedSentinels` lists the one-click sentinel **before** `iface.ErrSenderInvalid`, and `DispatchError.Is` follows the recorded sentinel's own chain (`errors.Is(e.sentinel, target)`). A consumer that only knows `ErrSenderInvalid` keeps refusing the send; one that matches the new sentinel first can tell the operator that the https `public_api_base_url` is missing (or the driver cannot carry the headers) instead of "malformed sender slug".

**Save and dispatch do not judge the same thing, and the asymmetry is deliberate.** The save-time gate can only judge `allowed_types` — the one declaration that says "marketing may be sent through this profile by explicit selection" (ADR-0021). A category *pattern* (`auth.*`, `crm.*`, `*`) carries no type, so no save-time rule can tell which pattern-routed profile a marketing send will land on. `dispatchEmail` judges the **send**, not the profile, so a routing-only profile with an empty `allowed_types` saves cleanly and still has every category-routed marketing message through it refused if the gap check fails at send time. A profile passing validation never implies its marketing sends are admissible — those are answered by different checks at different times, and nothing in this module should be read as saying save and send agree.

**Two known error-mapping gaps this branch did not fix.** `iface.ErrSenderNotConfigured` and `iface.ErrNoSenderForCategory` are unreachable from `Send`/`SendTemplated` — and this is an *absence*, not a race `Send`/`SendTemplated` loses. `trustedSentinels` (`notification_service.go:658-661`) lists the module-local `ErrNoSenderForCategory` and `ErrSenderNotConfigured`, plus four `iface` sentinels (`ErrSenderInvalid`, `ErrSenderNotEligible`, `ErrSenderNotFound`, `ErrSenderUnavailable`) — but `iface.ErrSenderNotConfigured` and `iface.ErrNoSenderForCategory` are simply **not members of that slice, at any position**. `newDispatchError` can only ever set `DispatchError.sentinel` to a value drawn from `trustedSentinels`, so `errors.Is(err, iface.ErrSenderNotConfigured)` or `errors.Is(err, iface.ErrNoSenderForCategory)` can never be true for a `Send`/`SendTemplated` failure, whatever local sentinel the dispatch arm actually produced — there is no local-vs-`iface` ordering to fix, because the `iface` pair was never a candidate.

`PreflightDelivery` reaches the two differently from each other, and not both through a mapper. Its default (category-routing) arm's `Resolve` failure goes through `mapResolveErr`, which *can* return `iface.ErrNoSenderForCategory` — so that one sentinel is reachable, but only from `PreflightDelivery`, never from `Send`/`SendTemplated`. `iface.ErrSenderNotConfigured` is reachable from `PreflightDelivery` too, but not via any mapper: both of its arms hardcode it as a literal argument the moment `usableDriver` fails — `preflightFail(profile, iface.ErrSenderNotConfigured)` at `notification_service.go:933-934` (default arm) and `:950-951` (explicit arm). `mapResolveErr` and `mapBySlugErr` never produce `iface.ErrSenderNotConfigured` themselves.

This is pre-existing behavior this branch inherited and deliberately left alone to keep this branch's scope to the one-click work, not a general sentinel-mapping cleanup.

A follow-up that wants `Send`/`SendTemplated` to honor these two `iface` sentinels must clear a precondition `newDispatchError`'s own loop imposes: `trustedSentinels` has to gain `iface.ErrSenderNotConfigured` and `iface.ErrNoSenderForCategory` as members, because the loop can only ever select a value it finds **inside that slice** by `errors.Is`. Mapping the raw error before it reaches `failSend`, without also adding the mapped-to value to `trustedSentinels`, leaves the loop unable to match it — the error falls through to the generic `ErrSendFailed` fallback instead, which is the outcome this paragraph is warning about, not a fix for it.

That addition is necessary but does not by itself decide how the change should behave. `iface.ErrSenderNotConfigured`/`iface.ErrNoSenderForCategory` are plain `errors.New` values (`pkg/sdk/iface/interfaces.go`) with no `Unwrap` link to their local namesakes `ErrSenderNotConfigured`/`ErrNoSenderForCategory`, so `errors.Is` treats the two families as unrelated: whichever single value the dispatch arm hands to `failSend` decides which family matches, never both — unless the error is deliberately built to satisfy `errors.Is` against both, the way `ErrOneClickUnsubscribeUnavailable` (now `iface.ErrOneClickUnsubscribeUnavailable`, aliased in `notification_service.go`) wraps `iface.ErrSenderInvalid` via `%w` so both match. A follow-up therefore has an open decision to make, which this document does not make for it: keep the local sentinel matchable on `Send`/`SendTemplated` alongside the new `iface` one (which means the dispatch arm's error must be built to carry both, not merely swapped for the `iface` value), or accept that matching the local sentinel on these two causes, from the dispatch path specifically, is deliberately given up in exchange for the `iface` one. That question is live, not academic: `trustedSentinels` is the same slice `SendTest`'s own error handling shares, and `handlers/notification_handler.go:90` matches the local `ErrNoSenderForCategory`/`ErrSenderNotConfigured` today to choose the admin test-send endpoint's response — a fix confined to `dispatchEmail`'s own error-producing arms (as opposed to also changing how `SendTest` builds its errors) leaves that consumer's behavior unaffected either way, so it does not settle the question above; it only shows the question has a real, currently-working consumer on one side of it.

**`SendTemplated` mints an unsubscribe token on every templated send, unconditionally.** `IssueToken` runs before any type check — including for a transactional template like `auth.mfa_factor_added` that never renders `{{.UnsubscribeURL}}` in its body (see "Templates" above). This predates this branch and is not something it introduced; it means every templated send, marketing or not, writes one `notification_unsubscribe_tokens` row even when nothing will ever read it back.


### `MarketingOptoutManager` (audited lookup / lift / record)

`services/optout_manager.go` implements `iface.MarketingOptoutManager`, registered under `module.ServiceMarketingOptoutManager` (`notification.marketing_optout_manager`) and meant to be resolved lazily by consumers (the CRM consent-request flow).

- `LookupMarketingOptout(address)` returns `{At, TenantID, SourceContext}` or `nil, nil`. `SourceContext` comes from the opt-out row (`Consume` copies the token's `Context` onto it as `sourceContext`), else from the source token (`GetByUUID(sourceTokenUuid)`) while that token still exists; tokens TTL at 30 days, so old opt-outs may have none.
- `LiftMarketingOptout(address, expectAt, ev)` deletes the row only if its latest instant still equals `expectAt` (`DeleteIfAt` matches `lastAt`, or `at` on a legacy row without one), so a lift never removes an opt-out recorded again in the meantime. `expectAt` must be the `At` that `Lookup` returned (it is `lastAt`, else `at`). Audited only when a row was deleted.
- `RecordMarketingOptout(address, ev)` is an `Upsert` (`category` empty = all marketing). On a new row `at` = now; on an existing one the first `at` is kept, `lastAt` advances (`$max`) and `tenantId`/`sourceContext` follow "agree or unknown": kept only if both incoming values equal the stored ones, else both cleared to "" (the row becomes unattributable, never relabelled to the later writer; applied atomically by an update pipeline). `Consume` follows the same rule. Attribution only — the opt-out stays platform-wide. Repository failures come back wrapped in `ErrOptoutOperationFailed` with the address scrubbed. It **never** fires the `MarketingUnsubscribeSink`.
- Audit: `notification.optout.lifted` / `notification.optout.recorded`, `ResourceType: marketing_optout`, `ActorType: system`, metadata `{source, reference, address}`. The sink is resolved from the registry on every emission (compliance registers it after this module); none registered means no audit, not an error. The address appears in the audit metadata only, never in a log line.
- **Suppressions are never touched.** The manager has no suppression dependency by construction: lifting an opt-out does not un-suppress an address that bounced or complained.

## Email suppression list

`notification_suppressions` (`models.SuppressionDoc`, `repository/suppression_repository.go`) is the list of addresses that receive **no email at all**: marketing, transactional, templated or not. It is what an addon writes when an operator marks an address invalid (a hard bounce, by hand or from an imported list).

- **Enforced at the chokepoint.** `dispatchEmail` calls `checkSuppressed` **first**, before the preference, opt-out, attachment and sender steps, for every `Type`. A hit writes a `suppressed` log row with `error: address_invalid` and returns `NotificationResult{Status: "suppressed", Error: iface.SuppressedAddressInvalid}` (the only suppressed result that carries an `Error`, so a consumer can tell it from an opt-out). An unreadable list refuses the send: `failed`, `err=suppression_lookup_unavailable`, `FailureReason: transient`. `SendTest` (`POST /v1/notifications/test`) is not exempt: an address on the list answers 422 `notification.address_suppressed`, an unreadable list 503 `notification.suppression_unavailable`. Push is a different channel and is not affected.
- **No exception for access mail.** Verification, password reset, invitations and security notices are blocked too: a user whose address is on the list cannot reset a password by email until someone lifts it. That is the literal reading of "no email of any kind" the BDFL asked for (2026-11-12); revisit it here if an exemption for `auth.*` is ever wanted.
- **Operator actions say so.** The auth module reads `ServiceEmailSuppressionManager` at Init and its operator-initiated sends (`AdminTriggerPasswordReset`, `AdminResendVerification`, `AdminSendInvite`, on both tiers) call `LookupSuppressions` **before** minting a token: a hit answers 409 `auth.recipient_suppressed` (`iface.ErrRecipientSuppressed`), an unreadable list 503 `auth.suppression_unavailable` (`iface.ErrSuppressionListUnavailable`), and nothing is minted, invalidated or sent. The public forgot-password and resend-verification flows never read the list: their answer stays the same for every address (no account enumeration), and this chokepoint suppresses their send as before. See auth's AGENTS.md. In the console the three surfaces that send (users table, user profile, organisation members) translate the code and render, under the message, the contributions to the frontend slot `notification.suppression.manage` (`components/notification/suppressedSend.tsx`, props `{address?}`): a module that manages the suppression list contributes the link to where an address is made valid again.
- **Platform-wide.** The key is the normalized address (`NormalizeSuppressionAddress`: trimmed, lowercased, `Name <a@b>` reduced to `a@b`); `tenantId`, `source` and `actorUuid` on the row are attribution only. A bounce is a fact of the mailbox, so a row written while acting in one tenant stops sends from every tenant, and a lift lifts it for all.
- **Nil seam = no check.** `SetSuppressions` wires the repository; a service built without it (most tests) does not check. `module.go` always wires it and `TestInit_WiresTheSuppressionSeam` pins it — the opposite trade-off from the opt-out seam, because a fail-closed nil here would stop every password reset.
- **Manager.** `services/suppression_manager.go` implements `iface.EmailSuppressionManager`, registered under `module.ServiceEmailSuppressionManager` (`notification.email_suppression_manager`): `LookupSuppressions(addresses)` → rows by normalized address; `SuppressAddresses(addresses, ev)` inserts only the addresses without a row (`$setOnInsert`: an existing row keeps its first reason and date) and returns them; `LiftSuppressions(addresses, ev)` deletes and returns the addresses that had a row. `ListSuppressions(q)` pages through the whole list in address order (keyset on the unique `address` index: `AfterAddress` = last address of the previous page; `Limit` 1..1000; `Contains` a literal, case-insensitive substring; `Reason` exact): it is the only read not keyed by address, it audits nothing, and since the rows are platform-wide **the consumer decides what a tenant may see** (for example, only the rows on addresses the tenant holds or written in that tenant). At most `iface.MaxSuppressionBatch` (1000) addresses per call. `ev.Reason` is `hard_bounce` or `manual` (default); `ev.ActorUUID`/`ev.TenantID` default to the ctx. Errors are `ErrSuppressionOperationFailed` without the store's text (which can quote an address).
- **Audit.** One event per address actually changed: `notification.suppression.added` / `notification.suppression.lifted`, `ResourceType: email_suppression`, `ActorType: user` when an actor is known (else `system`), metadata `{address, source, reason}`. Sink resolved per emission, as for the opt-out manager.
- **Idempotent replays.** A send refused as suppressed writes a `suppressed` row under its idempotency key, so a retry with the same key inside `IdempotencyTTL` (1 h) replays `suppressed` even if the address was made valid meanwhile — the same behaviour as the marketing opt-out. A caller that wants the new state sooner uses a new key.
- **Erasure.** A row survives a DSR erasure, for the same reason the opt-out does: deleting it would let mail reach the address again.
- **Bounce webhooks (not built).** Automatic marking belongs in a driver-level webhook handler (one per provider: SMTP2GO, MailUp) that resolves the manager and calls `SuppressAddresses(addrs, SuppressionEvidence{Reason: hard_bounce, Source: "notification.webhook.<driver>"})`; nothing else in the send path needs to change.

## Unsubscribe consume sequence

`UnsubscribeService.Consume(ctx, raw)` is the ordered, crash-safe replacement for
the old read → apply → mark-used → fire sequence. It is deliberately **not** a
transaction: each step is placed so that a crash right after it leaves a state the
recipient's next click heals.

1. **Record the durable opt-out** (`notification_marketing_optouts`, idempotent
   upsert, keyed by the address on the token). Crash here and the opt-out is a
   fact while the token is still unused, so a second click replays the same
   upsert. If this write fails, **nothing else runs** — the token is left unspent
   rather than burned for nothing.
2. **Claim the token atomically** — `ClaimToken` is a single `FindOneAndUpdate` on
   `{tokenHash, usedAt: nil, expiresAt > now}` that stamps `usedAt` **and** raises
   the pending flags for everything below it: `sinkPending` always, `prefPending`
   when the caller says the token names a user. Two concurrent one-click POSTs
   therefore produce exactly one consume; the loser gets `(nil, nil)`, which is not
   an error. A used, expired or unknown token takes the same path — the opt-out is
   already recorded, so `Consume` returns without error.
3. **Apply the preference** (`notification_preferences`), only when the token
   carries a `userUuid`. Success calls `ClearPrefPending`.
4. **Fire the sink** inline (`FireMarketingUnsubscribe`). Success calls
   `ClearSinkPending`.

Steps 3 and 4 may fail without failing the request, because the fact that actually
stops the mail is already durable. The flags go up **at the claim, before the work
runs** — not on failure — because a process that dies between the claim and the
write has no failure to react to and no later moment at which it could mark
anything; only the success lowers a flag, since one left up after a success would be
retried forever. `Attempts` / `DeadLetteredAt` on the token belong to that
reconciler.

**Two branches deliberately leave work that nothing will pick up**, and the rule
above does not cover them, because neither one ever claimed the token:

- `ClaimToken` itself failing, and
- a token that is expired or already used (the claim returns `(nil, nil)`).

Both write the opt-out row — with a `sourceTokenUuid` pointing at a token that was
never claimed — and then return generic success without a preference write, a sink
fire, or a pending flag. This is an accepted limit, not an oversight: core stops
sending to that address either way, so the recipient is protected; what can lag is a
downstream consent store, for a link clicked after the token's 30-day TTL (or during
a database blip). A recipient's second click heals the first branch only if they
happen to click twice, which is not a mechanism.

**The reconciler deliberately does NOT sweep these rows today** — a deferred
decision, not a closed one; see "Unsubscribe reconciler" below. The obstacle is
that the opt-out collection records no marker for "this row still owes downstream
work", so a sweep starting from the opt-out side has no candidate set of its own to
narrow to:

- Token rows TTL at 30 days while opt-out rows are permanent, which looks like it
  makes "the sink never ran" indistinguishable from "the sink ran and the token
  aged out" — and left unbounded, it would. But bound the sweep to opt-out rows
  whose `at` is inside a recent window shorter than the token TTL, and the source
  token row is guaranteed to still exist for every row the sweep considers.
  `usedAt` absent on that still-live token is itself proof the claim never
  succeeded downstream, so firing now is provably a first fire, not a re-fire of
  history — both objections fall to the same bound.
- What the bound does not remove: the sweep still has to walk from token rows and
  correlate back via `sourceTokenUuid`, since the opt-out row itself carries
  nothing to filter or join on, and it still has to claim the token before firing
  to avoid double-firing the rare row whose claim actually succeeded despite the
  earlier error — which is the only branch a sweep like this could heal; an expired
  token never claims, and an already-used one already fired on its first click.
- The actual fix, if a fork needs this closed rather than deferred, is a pending
  marker written on the **opt-out row** by the same upsert that creates it, lowered
  when the mirror succeeds. That belongs to the opt-out collection's own contract,
  so it is a spec decision the reconciler cannot bolt on by itself — which is why
  this stays deferred.

The error contract is narrow on purpose: **`Consume` returns an error only when the
durable opt-out could not be written** (`ErrOptoutNotRecorded` — including an
unwired opt-out seam, which fails closed, and a token row carrying no address,
since `Upsert` reports success for an empty address without writing). Everything
else is a `nil` error, because the public response is generic either way. Nothing
in the sequence logs the raw token or a full address — the token's **uuid** is the
only identifier that reaches a log line. Every message that can carry an address back
— a driver error quoting the document or filter it failed on, a preference-service
error quoting the row it was asked to update, a sink's error quoting the address
core just handed it, a sink's panic value — goes through `scrubAddress` before it is
logged or returned.

`Consume`'s collaborators are wired in `Init` through `NewUnsubscribeService`'s
options (`WithOptouts`, `WithPreferences`, `WithUnsubscribeSink`,
`WithUnsubscribeLogger`); the sink is a function rather than an interface because
the notification service takes the unsubscribe service as a constructor argument,
so the reference can only be resolved at call time.

Both HTTP endpoints (`GET` and the RFC 8058 `POST`, `handlers/notification_handler.go`)
call `Consume` through the same `consumeUnsubscribe` helper — neither reads the token
document or orchestrates the preference/sink calls itself any more. `Consume` spends the
token itself through `repository.ClaimToken`. The earlier `ConsumeToken` + `MarkUsed`
pair (on `UnsubscribeService`, and `MarkUsed` on `UnsubscribeRepository`) was **removed**
rather than left in place: it had no production callers left, and its doc comment told a
caller to apply the preference change and then call `MarkUsed` — a sequence that skips
the durable opt-out, the pending flags and the reconciler, i.e. exactly the pre-branch
behaviour this design replaced. A dead orchestration API that documents the wrong order
is a trap, not a convenience. Nothing outside this repository could depend on it:
`internal/core/notification/...` is unimportable beyond `github.com/orkestra/backend`,
and neither type is re-exported through `pkg/sdk/iface` or the `ServiceRegistry`.

**Residual limit: a write-side outage during `Consume` is a real-vs-fake-token oracle.**
An unknown token short-circuits before any write (`GetByHash` misses, `Consume` returns
immediately) and answers 200; a valid, already-used or expired token reaches the opt-out
`Upsert` and — only while the write path itself is failing — answers 500 instead. So for
the duration of a database outage on the opt-out collection, the response code splits
tokens that were ever issued from tokens that never existed. This is deliberate, not an
oversight: the alternative is flattening a failed write to 200, which the endpoint must
not do (a database that cannot record an opt-out must not report success — see the error
contract above). Two things keep this out of "the disclosure the whole endpoint exists to
prevent": it is not attacker-inducible (nobody chooses when the opt-out write is failing),
and even a successful probe during an outage learns only "a token you already hold was
issued at some point" — never an address, and never anything about a token nobody handed
the prober. The 500 body itself carries none of `Consume`'s error text (see
`handlers/notification_handler.go`'s `consumeUnsubscribe` — a public, unauthenticated
route must not echo an internal error, e.g. a token UUID, to an anonymous caller), so the
only channel is the status code, not the body.

## Unsubscribe reconciler

`services.OptoutReconciler` (`services/optout_reconciler.go`) is what makes the
pending flags mean something. Consume marks what it could not finish rather than
rolling it back, so without this job the marks are litter. It is wired in `Init`
next to the other services, started in the module's `Start` and stopped in its
`Stop`; `module_optout_wiring_test.go` guards that wiring, because a missing
reconciler fails silently — nothing errors, replays just stop.

- `RunOnce(ctx) (ReconcileStats, error)` replays one bounded batch. It returns an
  error **only** when the scan itself failed: one row that cannot be replayed is
  that row's problem and must not abort the pass for the rest.
- `Start(ctx)` / `Stop()` run it on a ticker (default one minute, matching the
  first backoff step). Both are idempotent: a second `Start` is a no-op (a second
  loop would double every downstream call) and `Stop` is safe before any `Start`
  and safe twice. `Stop` closes the channel and nothing else — **the running state
  is cleared in the loop's own `defer`**, so a `Stop` that raced the goroutine's
  scheduling cannot mark a live loop as stopped and leave the reconciler
  unstartable for the rest of the process.
- `Now` is injectable, so the backoff is asserted by reading the instant a row was
  deferred to, never by sleeping.

### The state machine

Two rules shape every branch, and both are the kind a passing test suite can hide:

1. **Every row the scan returns makes progress (a flag comes down) or moves toward
   the budget (`attempts` grows).** A row that could come back and be left exactly
   as it was is an infinite loop costing a downstream system one call per tick.
   This is why a *failed* `ClearSinkPending` counts as a failed attempt: the work
   succeeded but the row will be scanned again, so the replay is not free.
2. **A flag comes down only when the thing it marks actually succeeded** — anything
   else is consent core recorded and silently dropped. The two flags are
   independent: a written preference says nothing about the sink, and a row can owe
   both.

| Row | Outcome | After the pass |
|---|---|---|
| `sinkPending` | sink accepted | `sinkPending` unset; `attempts` unchanged |
| `sinkPending` | sink failed (attempt < 8) | flag stays up, `attempts`+1, `nextAttemptAt` = now + backoff |
| `sinkPending` | sink failed, 8th attempt | `deadLetteredAt` set, **both flags cleared**, `error` log |
| `sinkPending` | no sink registered (the base ships none) | `sinkPending` unset on the first pass — nothing to mirror |
| `prefPending` | preference written | `prefPending` unset; `attempts` unchanged |
| `prefPending` | preference failed, or no preference service wired | flag stays up, `attempts`+1 (undone work, not absent work) |
| `prefPending` with no `userUuid` | malformed — nothing to write | `prefPending` unset, no budget spent |
| both | preference ok, sink failed | `prefPending` unset, `sinkPending` up, `attempts`+1 |
| no address | cannot ever succeed | dead-lettered immediately, `error` log |
| nothing pending, or `deadLetteredAt` set | — | never returned by the scan at all |

`ReconcileMaxAttempts = 8`, backoff doubling from one minute and capped at two
hours — roughly two hours of retrying before a row is given up on. **Dead-lettering
clears the pending flags**; that is load-bearing, not tidiness, since a
dead-lettered row that stayed pending is a row the scan returns for ever.

### The scan

`UnsubscribeRepository.ListPending(ctx, now, limit)` returns claimed tokens that
still owe work, are not dead-lettered, and are **due now** — the backoff lives in
the query, so every row the reconciler sees is one it acts on. Two clauses match
documents where the field is absent (both are `omitempty`): `deadLetteredAt`
`$exists: false`, and `nextAttemptAt` `$not: {$gt: now}` ("not scheduled for
later", true for a row that has never failed).

`RecordFailedAttempt` (`$inc` on `attempts`, so two hosts cannot lose one between
them, plus the new `nextAttemptAt`) and `MarkDeadLettered` are the only other
writes. Both are addressed by `tokenHash`, like every other method here.

`UnsubscribeTokenDoc.NextAttemptAt` is the field that lets the backoff be a query
rather than an in-memory skip. Two **partial** indexes on the token collection
(`module.go` `Collections()`) cover the two `$or` branches — partial rather than
sparse because a completed flag is `$unset`, so a settled row leaves the index
entirely, and the ticker never reads 30 days of tokens to find the few pending
ones. The scan is deliberately **unsorted**: the `$or` plans as two index scans
merged, which no single index can order, so a sort would be an in-memory sort over
the whole pending set — precisely when that set is a backlog after an outage. Each
branch already returns its rows oldest-due-first, since `nextAttemptAt` is the
second key of its index.

The reconciler fires the sink through the same `FireMarketingUnsubscribe` firer the
live path uses (`MarketingUnsubscribeFirer` carries an `OnMarketingUnsubscribe`
method for exactly this), so both paths share one set of nil-sink and panic guards
rather than two copies that drift. Nothing it logs carries the raw token, the token
hash or a full address: the token **uuid** identifies the row, and every message
that might quote a recipient goes through `scrubAddress` first.

## Unsubscribe context seam (module extension point)

`NotificationRequest` and `TemplatedNotificationRequest` carry an optional opaque
`UnsubscribeContext string` — ignored by core, passed through to the unsubscribe
token store. `UnsubscribeTokenDoc` gained a matching `Context string` (omitempty).
`UnsubscribeService.IssueToken` accepts `context string` and stores it on the doc at
mint; on consume the handler hands `doc.Context` to the
`MarketingUnsubscribeSink` (see below). The field is opaque to core: a producer
encodes whatever attribution payload it needs (e.g. a reference carrying the
contact, campaign and run ids) and decodes it in its own sink impl. Same
`SetAuditSink`/`SetKMSProvider` / email-tracking-rewriter precedent: core stores and
forwards an opaque string; the producer owns the codec. URL length is unaffected — the
context lives server-side on the token doc, not in the unsubscribe link.

## Marketing unsubscribe sink seam (module extension point)

`pkg/sdk/iface` gains `MarketingUnsubscribeSink` + `MarketingUnsubscribeSinkSetter`:

```go
type MarketingUnsubscribeSink interface {
    OnMarketingUnsubscribe(ctx context.Context, address, category, context string) error
}
```

`*NotificationService` exposes `SetMarketingUnsubscribeSink(s)` (satisfying
`MarketingUnsubscribeSinkSetter`) and `FireMarketingUnsubscribe(ctx, address,
category, refContext) error`, which invokes the sink `recover()`-guarded and
**reports the outcome**: a nil sink is `nil` ("nothing to mirror"), a returned
error is passed through, and a panic is recovered *and* converted into an error
rather than swallowed. A panicking sink therefore still cannot break an
unsubscribe, but its failure is no longer invisible — the caller needs it to
decide whether the opt-out must be replayed downstream. The gate for whether a given category
warrants a marketing consent revocation lives in the sink's impl, not in a
category-string test in core. The base ships **no** sink; the seam is inert until a
module registers one — the intended use is mirroring the opt-out into a consent
store and attributing it to the run that sent the mail.

## Template read/write capability

`*NotificationService` also exposes `CreateTemplate` / `UpsertTemplate` / `GetTemplate` /
`DeleteTemplatesByPrefix`, wrapping `TemplateService`'s `CreateOwned` / `UpsertOwned` /
`GetOwned` / `DeleteOwnedByPrefix` — together "the template port" below. An empty locale falls back to the configured
`app.default_locale`, and a write always sets `IsSystem: false` — operator content,
never a system default.

**The tenant in the ctx is the owner.** There is no "global" mode: a ctx with no
tenant yields `iface.ErrTemplateOwnerRequired` on every method, because an
ownerless document lands in the system scope, where every tenant and the
operator template admin can read it. `CreateTemplate` is insert-only
(`iface.ErrTemplateExists` on a collision).

**One id grammar, `^[a-z]+(:[a-z0-9-]+)*:[0-9a-f-]{36}$`, governs both ends** —
the id you write (`CreateTemplate`, `UpsertTemplate`) and the prefix you delete
by — with `iface.ErrTemplateIDInvalid` on a miss. Ending in a UUID keeps a
delete from sweeping a whole family; enforcing it on the **write** is what makes
"every owned row is deletable" an invariant, because `DeleteTemplatesByPrefix`
is the only way to remove an owned template (the admin surface is system-only
and there is no single-document owned delete), so an id it cannot name would be
an undeletable row — a retention/erasure hazard beside the compliance module's
DSR duties. The delete check lives both at the port (it is a port contract) and
in the repository (defence in depth).

Every port sentinel lives in `iface` (`ErrTemplateOwnerRequired`,
`ErrTemplateExists`, `ErrTemplateIDInvalid`, `ErrTemplateNotFound`), never in
this module's `services` package — the same rule ADR-0021 set for the sender
family, so a consumer can classify a failure without importing core.

**`GetTemplate` reads ONLY the ctx tenant's own documents** — a system template
is *not* reachable through the port. The single place the two scopes meet is
`TemplateService.Resolve(ctx, owner, templateID, locale)`, used exclusively by
`SendTemplated`: the owner's own snapshot first, then the system template. So a
send of `auth.verify_email` works for every tenant (and for a ctx with no
tenant), while a per-tenant snapshot shadows no **other** tenant's document and
**does** override the system template of the same id for its own tenant — the
per-tenant override a consuming module builds on. A repository error that is not
"not found" is returned as-is rather than falling back, so a transient store
failure can never deliver the wrong body. A consumer that previews a core
`auth.*` template through `GetTemplate` therefore gets "template not found"; its
**sends** are unaffected.

`TemplateService`'s unqualified methods (`Get` / `List` / `Upsert` / `Delete`) are
the SYSTEM surface the operator template admin drives and never see an owned
document; the `*Owned` ones are the per-tenant surface behind the port.

There is **no** separate service key: the concrete service is already registered
under `module.ServiceNotificationSender`, so a consumer resolves that key and
**type-asserts** to an interface it declares itself — the same "resolve
`ServiceNotificationSender`, then narrow to the capability you need" pattern the
rewriter and unsubscribe-sink seams use. `iface.TemplateView` is the read
projection (`TemplateID`, `Locale`, `Subject`, `BodyHTML`, `BodyText`). This lets a
module compose and preview notification templates without importing this module's
`services/` package.

## What's NOT in this module

- SMS and webhook channels — interface is designed for them, no implementations yet (push is implemented, see Push channel)
- Async delivery via NATS JetStream — all sends are synchronous in v1; `NotificationResult.Status` reserves `"queued"` for a future async upgrade
- Marketing automation, segmentation, A/B testing — transactional only
- Bounce and complaint ingestion — the suppression list is written through `EmailSuppressionManager` (by an addon, from an operator's action or an imported list); no provider webhook marks addresses automatically yet (see [Email suppression list](#email-suppression-list))
- Digital signature or DKIM — relies on the configured SMTP relay to handle signing

## Rules

- **Never bypass the orchestrator.** Don't call `EmailDriver.Send` directly from another module — always go through `NotificationSender.Send` or `SendTemplated` so preferences, suppressions, idempotency and the delivery log all fire.
- **Never hardcode templates in consumers.** Add a new `TemplateID` constant, a seed entry in `default_templates.go`, and document the variable contract. Consumers pass a `map[string]any` and the module renders.
- **Secrets stay encrypted.** `email.smtp.password` is a `FieldSecret` — ConfigService encrypts it at rest with AES-256-GCM. Never read it from plain env after bootstrap; always go through `deps.GetSecret`.
- **Transactional and marketing are different types.** Set `Type: "transactional"` for mail the user cannot opt out of (auth flows, invoices, legal notices). Marketing mail must set `Type: "marketing"` or preferences won't be honored.
- **Idempotency keys are the caller's responsibility.** Include one whenever a retry could legitimately happen — it's the only protection against duplicate sends.
- **`Sender` is an operator's choice, never a caller's constant.** Setting
  `Sender` from a value a *person* selected (a campaign's `senderSlug`) is the
  supported use. Hardcoding a slug in Go to route a category is exactly what
  ADR-0019 D1 forbids and ADR-0021 did **not** reopen — route it with a pattern.
- **Never pre-check and skip the guard.** `PreflightDelivery` is advisory: it can
  go stale between the check and the send. Dispatch re-validates in full, and a
  consumer must treat a send failure as authoritative even after a green pre-flight.

## Related

- [Root AGENTS.md](../../../../AGENTS.md) — module map and architecture
- [`pkg/sdk/iface/interfaces.go`](../../../pkg/sdk/iface/interfaces.go) — `NotificationSender` + `SenderDirectory` interface definitions and the sender sentinels
- [ADR-0019](../../../../docs/adr/0019-notification-multi-sender.md) — sender profiles, category routing, the driver seam
- [ADR-0024](../../../../docs/adr/0024-core-jobs-module.md) — jobs framework that runs `push_tokens_cleanup`
- [ADR-0021](../../../../docs/adr/0021-explicit-sender-selection.md) — explicit sender selection under operator policy
- [`docs/site/architecture/authentication-flow.mdx`](../../../../docs/site/architecture/authentication-flow.mdx) — how auth consumes this module

- **DSR dry-run count.** `piiProducer` implements `iface.PIIProducerCounter`: messages and preferences with the filters (`messagesFilter`, `preferencesFilter`) its export and purge use, push registrations through `DeviceTokenRepository.CountForUser` (`userTierFilter`, both tiers).
