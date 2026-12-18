package errcode

// Code constants. Every code is <module>.<situation> in snake_case;
// the module owns its namespace, the situation names the failure
// semantically (not the HTTP status). Adding a code is additive — the
// SPA falls back to `detail` when an unknown code arrives — but
// renaming or removing one is a wire-contract break. codes_test.go
// pins every const here against a golden snapshot so a silent rename
// fails CI loudly.
//
// Grouping below is by module to make it easy to scan ownership.
// Insert new entries inside the matching block; one-off codes that
// don't belong to a module (rare) go at the bottom.

// --- auth ---

// AuthEmailInUse signals that a sign-up or invite was rejected because
// the email already maps to a live user in this audience tier. 409.
const AuthEmailInUse = "auth.email_in_use"

// AuthJWTNotConfigured signals that the server cannot read its RS256
// signing keys, so no token can be issued or verified. This is a
// deployment fault, never the caller's: it answers 503, and the detail
// names the cause so an operator reading the response alone can act on
// it without tailing container logs.
const AuthJWTNotConfigured = "auth.jwt_not_configured"

// AuthUnavailable is the honest fallback for an unrecognized error on
// any auth mapper (password, MFA, WebAuthn). An error the handler
// cannot name is a server fault, so it answers 500 — never a 4xx,
// which would blame the caller for the server's own gap.
const AuthUnavailable = "auth.unavailable"

// AuthEmailNotVerified signals that credentials were valid but the
// account's email address has not been verified yet — the caller must
// check their inbox (or request a new verification email) before
// retrying. 403.
const AuthEmailNotVerified = "auth.email_not_verified"

// AuthRegistrationDisabled signals that self-service registration is
// turned off for the surface (operator or client) the request came in
// on. 403.
const AuthRegistrationDisabled = "auth.registration_disabled"

// AuthEmailDomainNotAllowed signals that a registration was rejected
// because the email's domain is not on the surface's allow-list. 403.
const AuthEmailDomainNotAllowed = "auth.email_domain_not_allowed"

// AuthLoginDisabled signals that login (password or OAuth) is turned
// off for the surface the request came in on. 403.
const AuthLoginDisabled = "auth.login_disabled"

// AuthCountryBlocked signals that the request's resolved country is on
// the surface's block-list. 403.
const AuthCountryBlocked = "auth.country_blocked"

// AuthPasswordConfirmUnavailable signals that the step-up
// "confirm with your password" endpoint cannot be used by this
// account — it has an MFA factor enrolled, or no password at all — so
// the caller must use MFA or reauthenticate via OAuth instead. 409.
const AuthPasswordConfirmUnavailable = "auth.password_confirm_unavailable"

// AuthPasswordAlreadySet signals that initial enrollment cannot replace an
// existing password; the authenticated change-password flow must be used.
const AuthPasswordAlreadySet = "auth.password_already_set"

// AuthOAuthProviderDisabled signals that the requested OAuth provider
// is not enabled for the surface the request came in on. 403.
const AuthOAuthProviderDisabled = "auth.oauth_provider_disabled"

// AuthOAuthStoreUnavailable signals that the OAuth identity store could
// not answer (migration 0010 not run here, or the store is unreachable).
// Retryable; never a fall-through into auto-link or signup. 503.
const AuthOAuthStoreUnavailable = "auth.oauth_store_unavailable"

// AuthOAuthIdentityUnlinked signals that the presented OAuth identity was
// unlinked from its account: sign in another way and re-link it. 403.
const AuthOAuthIdentityUnlinked = "auth.oauth_identity_unlinked"

// AuthOAuthIdentityConflict signals that the presented OAuth identity is
// owned by a different account. 409.
const AuthOAuthIdentityConflict = "auth.oauth_identity_conflict"

// AuthOAuthProviderAlreadyLinked signals that the account already has a
// different identity of this provider linked. 409.
const AuthOAuthProviderAlreadyLinked = "auth.oauth_provider_already_linked"

// AuthPolicyUnavailable signals that an admin-managed sign-in policy — or
// the auth configuration document it lives in — could not be read or
// parsed. The decision fails closed, never open, so the caller retries
// later rather than being granted a permissive default. 503.
const AuthPolicyUnavailable = "auth.policy_unavailable"

// AuthOAuthEmailUnverified signals that an OAuth identity with no existing
// link presented an email the identity provider did not mark verified, so
// it may neither auto-link to a local account nor sign up. Returned before
// any local email lookup and identically whether or not such an account
// exists — it must not become an account-existence oracle. 403 on JSON
// surfaces; the same string is the web callback's `error=` code.
const AuthOAuthEmailUnverified = "auth.oauth_email_unverified"

// AuthPasswordLoginDisabled signals that the email/password method is
// administratively disabled for the surface the request came in on
// (auth module keys passwordLoginEnabled{Admin,Client}). 403 on the
// self-service routes (login, register, forgot-password, password-
// sourced MFA completion); 409 on the two admin send-password-reset
// routes, where the operator asked to mint a reset for a method the
// target's surface refuses.
const AuthPasswordLoginDisabled = "auth.password_login_disabled"

// AuthRecipientSuppressed signals that an operator-initiated email
// (password reset, verification, invite) was not sent because the user's
// address is on the email suppression list: nothing was minted or sent.
// 409 on the admin user and client-user routes only; the public
// forgot-password answer never changes.
const AuthRecipientSuppressed = "auth.recipient_suppressed"

// AuthSuppressionUnavailable signals that the email suppression list could
// not be read, so an operator-initiated email was not sent. 503.
const AuthSuppressionUnavailable = "auth.suppression_unavailable"

// AuthLoginMethodLockout signals that a module-config mutation would
// leave a surface with no way to authenticate: password off with no
// structurally configured OAuth provider, or with verified-email
// auto-link off. Emitted by the auth module's snapshot validator on
// every mutation surface. 422.
const AuthLoginMethodLockout = "auth.login_method_lockout"

// AuthTooManyAttempts signals that a per-IP, per-email or per-client
// attempt counter reached its threshold inside its window, or that the
// account carries a durable lock that has not yet expired. Always 429,
// always accompanied by a Retry-After header carrying the remaining
// life of the window (never below 1 second).
//
// It deliberately covers BOTH the unknown-address and the known-address
// case: answering 429 for one and 401 for the other would be an
// existence oracle, which is the defect (M-7) the counters close.
const AuthTooManyAttempts = "auth.too_many_attempts"

// AuthPINLoginDisabled signals that the PIN method is switched off for the surface the request came in on (auth keys pinLoginEnabled{Admin,Client}, default off), or the deployment cannot store PINs. 403 on the PIN routes.
const AuthPINLoginDisabled = "auth.pin_login_disabled"

// AuthPINInvalid signals that a new PIN is not exactly auth.pinLength digits. 422.
const AuthPINInvalid = "auth.pin_invalid"

// AuthPINTooWeak signals that a new PIN is a repeated digit or an ascending/descending run (1111, 12345, 98765). 422.
const AuthPINTooWeak = "auth.pin_too_weak"

// AuthPINUsernameRequired signals that the target user has no username, which is the PIN sign-in identifier. 409.
const AuthPINUsernameRequired = "auth.pin_username_required"

// AuthPINUsernameNotUnique signals that another live user of the same tier carries the target's username, so a username + PIN sign-in could not tell them apart. 409.
const AuthPINUsernameNotUnique = "auth.pin_username_not_unique"

// AuthPINNotAllowed signals that the user may not hold or use a PIN: a privileged role (super_admin, administrator, or any role MFA is required for), a service principal, or no auth.pin_login permission. 409 on the management routes, 403 at sign-in after a correct PIN.
const AuthPINNotAllowed = "auth.pin_not_allowed"

// AuthPINNotSet signals that the operation needs an existing PIN (device enrollment code, removal) and the user has none. 409.
const AuthPINNotSet = "auth.pin_not_set"

// AuthPINDeviceNotFound signals that the user has no registered PIN device with that id. 404.
const AuthPINDeviceNotFound = "auth.pin_device_not_found"

// AuthPINSessionForbidden signals that a session that began with a PIN tried to manage a credential (its own PIN, a device enrollment code). A PIN never vouches for a credential change. 403.
const AuthPINSessionForbidden = "auth.pin_session_forbidden"

// The four codes below all ride on a 401, and the reason they exist is
// the same for each: a 401 that carries NO top-level code is the one
// 401 shape the operator console does not read as a verdict. Its error
// interceptor (`baseQueryWithRetry`, frontend-admin/AGENTS.md) treats a
// codeless 401 as a JWT signing-key rotation — after which every
// unexpired bearer validates as plain "invalid" — and answers it by
// running `performRefresh` once. So a *verdict* 401 that stays codeless
// rotates the caller's refresh cookie on every wrong credential; typed
// quickly they race, and the family's reuse detection eventually kills
// the session. That is not theoretical: on 2026-09-04 an operator
// mistyping enrolment codes produced 26 codeless 401s in 13 seconds, 44
// `409 refresh_rotation_raced` answers, and a dead session.
//
// The rule that follows: **a 401 a handler returns as a verdict on a
// credential the caller submitted must name itself.** A 401 about the
// BEARER (missing, expired, or a user row that no longer exists) is not
// one of these — that one really is the session's own state, and the
// console's rotation is the right answer to it.

// AuthInvalidCredentials signals that a submitted password was rejected:
// at login (unknown address or wrong password — deliberately one code
// for both, never an existence oracle) and at the authenticated
// reconfirm (`/me/password-confirm`, `change-password`). 401.
const AuthInvalidCredentials = "auth.invalid_credentials"

// AuthMFACodeInvalid signals that a submitted TOTP or backup code was
// rejected, or that the challenge it named is gone. The two are one code
// on purpose: `mfaService` answers both with `ErrMFAInvalidCode`, and
// telling a caller which of the two happened tells an attacker whether a
// challenge is still live. 401.
const AuthMFACodeInvalid = "auth.mfa_code_invalid"

// AuthWebAuthnChallengeInvalid signals that the passkey ceremony's
// challenge could not be read — lost, expired, spent, or its store is
// unreachable (`challenges.Peek` collapses all four). It is NOT a
// rejected assertion; see AuthWebAuthnAssertionFailed for that. 401.
const AuthWebAuthnChallengeInvalid = "auth.webauthn_challenge_invalid"

// AuthWebAuthnAssertionFailed signals that the authenticator's signed
// assertion (or registration attestation) did not validate. 401.
const AuthWebAuthnAssertionFailed = "auth.webauthn_assertion_failed"

// AuthIPThresholdBelowAccount signals a refused module-config write:
// ipLockoutThreshold must be >= accountLockoutThreshold. A source
// address that locks BEFORE the account does turns a shared egress into
// an existence oracle — the caller learns "an account is being attacked
// behind this NAT" from the early 429.
const AuthIPThresholdBelowAccount = "auth.ip_threshold_below_account"

// --- authz ---

// AuthzPermissionUnknown signals that a role create or update named a
// permission key that no module has registered. The catalog is the union
// of every module's Permissions(), collected once at boot; a key outside
// it can never be checked by anything, so a role carrying it is at best
// dead weight and at worst a typo hiding a real grant. The detail names
// the offending key. 422.
const AuthzPermissionUnknown = "authz.permission_unknown"

// AuthzSystemPermissionForbidden signals that a role create or update
// tried to put a platform-reserved key (or the wildcard "*") into a
// tenant-scoped custom role. Platform permissions are granted through
// platform system roles and global bindings only — a tenant role
// carrying one would be an escalation path out of its own tenant. Binds
// every caller, super_admin included: the wildcard governs what an ACTOR
// may grant, not what a TENANT role may carry. The detail names the
// offending key. 422.
const AuthzSystemPermissionForbidden = "authz.system_permission_forbidden"

// AuthzPlatformAdminRequired signals that a role patch tried to enable or
// disable a SYSTEM role — a global catalog row, every one of them seeded at
// tenantId="" — from a caller whose own system role does not administer the
// platform (anything but super_admin or administrator).
//
// It is the one field a system role still exposes to an edit, and it is the
// largest revocation the role editor can make: the evaluator skips bindings
// whose role is inactive, so disabling `administrator` empties it for every
// holder on the platform. The tenant-scope guard does not reach these rows
// (they belong to no tenant), so before this code existed an org_owner —
// org_owner and org_admin both carry authz.role.update — could do it from
// inside their own tenant.
//
// Deliberately a question of WHO the caller is, not of what they hold: an
// org_owner holds exactly the permissions the org_owner row carries, so a
// cascade rule would have let them disable that row platform-wide. A caller
// whose system role cannot be read is refused with this code too — an
// unreadable role is not a proven administrator. 403.
const AuthzPlatformAdminRequired = "authz.platform_admin_required"

// AuthzCacheUnavailable signals that a permission GRANT was REFUSED
// because the effective-permission cache could not be retired. A grant
// retires the cached verdicts it invalidates before it writes; a counter
// the store cannot bump means the change's effect could not be
// guaranteed, so nothing was written and the caller may retry once the
// cache store recovers. It is the server's own transient fault, never
// the caller's request — 503, never a 4xx, and never the codeless 500
// the role-update path answered before.
//
// REVOCATIONS never carry this code. A stale verdict after a grant is a
// DENY (harmless, late); after a revocation it is an ALLOW, and refusing
// the revocation would leave the privilege held indefinitely instead of
// for at most the cache's 60s TTL. Revocations therefore write first and
// report an invalidation failure through logs and metrics.
//
// A deployment with NO cache configured is a different thing entirely:
// there are no cached verdicts to retire, so those mutations succeed and
// this code is never emitted.
const AuthzCacheUnavailable = "authz.cache_unavailable"

// AuthzBindingNotRevocable signals that a caller tried to revoke another
// member's role binding whose role carries permissions the caller does not
// hold in the tenant: the cascade rule read backwards (whoever could not
// grant a role cannot take it away). Revoking one's own binding stays
// allowed; a platform tenant administrator (system.tenants.admin) may revoke
// anything. Emitted by DELETE /v1/tenants/{tenantId}/authz/bindings/{id}.
// 403.
const AuthzBindingNotRevocable = "authz.binding_not_revocable"

// AuthzRoleNotChangeable signals that a caller tried to change what a
// custom tenant role confers — drop a permission, disable or re-enable it,
// delete it — while the role carries permissions the caller does not hold
// in the tenant: whoever could not grant the role cannot lower it for its
// holders, nor hand it back. A rename or a new description is not checked;
// a platform tenant administrator (system.tenants.admin) may change any
// custom role. Emitted by PATCH and DELETE
// /v1/tenants/{tenantId}/authz/roles/{roleId}. 403.
const AuthzRoleNotChangeable = "authz.role_not_changeable"

// AuthzTenantAdminGrantReserved signals that, inside a tenant, a caller
// without authz.binding.admin tried to grant a role, or to create or widen a
// custom role, that runs the tenant's members and roles (it carries a key to
// create, change or delete roles, grant or revoke them, invite or remove
// members): only the tenant owner names an org_admin. Revoking such a role,
// changing it or removing its holder is refused with
// AuthzBindingNotRevocable, AuthzRoleNotChangeable and
// TenantMemberNotRemovable, an invite with such a role with
// TenantRoleNotGrantable. Emitted by POST
// /v1/tenants/{tenantId}/authz/bindings and POST/PATCH
// /v1/tenants/{tenantId}/authz/roles. 403.
const AuthzTenantAdminGrantReserved = "authz.tenant_admin_grant_reserved"

// AuthzPlatformRoleNotGrantableInTenant signals that a role binding inside
// a tenant named a platform role (super_admin, administrator, developer,
// manager, operator, guest): those are granted only globally, never in a
// tenant. Emitted by POST /v1/tenants/{tenantId}/authz/bindings. 400.
const AuthzPlatformRoleNotGrantableInTenant = "authz.platform_role_not_grantable_in_tenant"

// AuthzTenantRoleNotGrantableGlobally signals that a global role binding
// named a tenant-scope role (org_* or a custom role): those are granted
// only inside a tenant. No route creates global bindings today; the code
// keeps the twin of the rule above stable. 400.
const AuthzTenantRoleNotGrantableGlobally = "authz.tenant_role_not_grantable_globally"

// --- tenant ---

// TenantSlugAlreadyInUse signals that a tenant create or update would reuse an
// existing organization slug. 409.
const TenantSlugAlreadyInUse = "tenant.slug_already_in_use"

// TenantProvisioningLocked signals that the active provisioning policy
// refused to create or assign a tenant. Two distinct call sites share this
// one stable code with two different fixed details, never a shared string:
//   - Tier-1 (internal): the `single` provisioning mode blocks occupying a
//     second Tier-1 provisioning slot.
//   - Tier-2 (external): `external.mode == manual` blocks lazy
//     personal-tenant provisioning for a caller with no admin-assigned
//     tenant. `single` is not a valid external mode, so this branch must
//     never reuse the Tier-1 wording. 409.
const TenantProvisioningLocked = "tenant.provisioning_locked"

// TenantInternalModeInvalid rejects a Tier-1 provisioning policy that is
// not manual or single (open was removed from Tier-1). 422.
const TenantInternalModeInvalid = "tenant.internal_mode_invalid"

// TenantSingleModeConflict rejects selecting `single` while more than one
// Tier-1 tenant occupies a provisioning slot. 422.
const TenantSingleModeConflict = "tenant.single_mode_conflict"

// TenantDefaultReassignmentRequired blocks suspending, archiving, purging,
// or deleting the platform default tenant before the default is
// transferred. 409.
const TenantDefaultReassignmentRequired = "tenant.default_reassignment_required"

// TenantPurgeIncomplete signals that a purge is recorded — the tenant is
// purged and stays so — but at least one module kept rows of the tenant
// (an owner under legal hold, a failed delete). Repeating the purge re-runs
// the module purges only. 409.
const TenantPurgeIncomplete = "tenant.purge_incomplete"

// TenantPrimaryOwnerProtected signals that a caller acting with tenant
// permissions alone tried to remove the tenant's primary owner
// (tenant.ownerUserUUID) from its members, or to revoke the primary owner's
// org_owner binding. Only a platform tenant administrator
// (system.tenants.admin) may do either. Emitted by the tenant member route
// and by the authz binding route. 403.
const TenantPrimaryOwnerProtected = "tenant.primary_owner_protected"

// TenantPrimaryOwnerRequired signals that a caller holding tenant.delete or
// tenant.plan.update through a tenant role tried to archive an INTERNAL
// tenant or change its plan without being its primary owner
// (tenant.ownerUserUUID). Only the primary owner and a platform tenant
// administrator (system.tenants.admin) may; an org_owner given the role to
// work does neither. External tenants are not concerned. Emitted by DELETE
// /v1/tenants/{tenantId} and PATCH /v1/tenants/{tenantId}/plan. 403.
const TenantPrimaryOwnerRequired = "tenant.primary_owner_required"

// TenantMemberNotRemovable signals that a caller tried to remove from a
// tenant a member holding a tenant role the caller could not grant: the
// cascade rule read backwards (an org_admin cannot remove an org_owner).
// A member may always remove themselves; a platform tenant administrator
// (system.tenants.admin) may remove anyone. Emitted by the tenant member
// route. 403.
const TenantMemberNotRemovable = "tenant.member_not_removable"

// TenantRoleInvalid signals that an invite, a member attach or a member role
// change named something that is not an assignable tenant role: a platform
// role such as super_admin, free text, or (on an invite) more than one role.
// A membership may only carry a role a binding can back. 422.
const TenantRoleInvalid = "tenant.role_invalid"

// TenantInviteEmailMismatch signals that the caller redeeming a tenant invite
// is not the person it was issued to (their email differs from the invite's).
// 403.
const TenantInviteEmailMismatch = "tenant.invite_email_mismatch"

// TenantOwnerFlagRequiresOwnerRole signals that a member attach asked to
// flag the member as an owner (isOwner) with a role other than org_owner.
// The flag is only ever carried alongside org_owner, and a role change away
// from org_owner turns it off. 422.
const TenantOwnerFlagRequiresOwnerRole = "tenant.owner_flag_requires_owner_role"

// TenantRoleNotGrantable signals that an invite names a tenant role carrying
// permissions the inviter does not hold in that tenant. Accepting an invite
// binds its role as the platform granter, so the authz cascade rule ("you
// cannot grant what you do not hold") is checked against the inviter, at
// creation and again at acceptance. A platform tenant administrator
// (system.tenants.admin) may invite with any tenant role. 403.
const TenantRoleNotGrantable = "tenant.role_not_grantable"

// TenantInviteExpired signals that a tenant invite token is past its expiry.
// 410.
const TenantInviteExpired = "tenant.invite_expired"

// TenantInviteAlreadyAccepted signals that a tenant invite token was already
// redeemed. 409.
const TenantInviteAlreadyAccepted = "tenant.invite_already_accepted"

// TenantNotMember signals that the request's X-Tenant-ID names a tenant the
// caller's token holds no membership in, and the caller may not impersonate
// it (no system.tenants.admin). Emitted by the auth middleware before any
// handler runs; the console reads it as "the workspace I am sending is no
// longer mine" and re-checks its workspace against GET /v1/tenants. 403.
const TenantNotMember = "tenant.not_member"

// --- user ---

// UserSelfDeleteForbidden signals that an admin tried to delete (or
// soft-delete) their own user row. The /admin/users surface must never
// let the caller wipe themselves — they'd lock themselves out and the
// audit trail loses its source. 403.
const UserSelfDeleteForbidden = "user.self_delete_forbidden"

// UserLastAdminForbidden signals that a delete, deactivate, or
// role-demote would leave zero live, active users with a
// platform-administrating system role (super_admin or administrator).
// The check is best-effort under concurrent edits; a follow-up may
// promote it to a Mongo transaction. 403.
const UserLastAdminForbidden = "user.last_admin_forbidden"

// UserRoleEscalationForbidden signals that the requested role change
// would assign a system role with a tier higher than the caller's own
// — i.e. an administrator trying to promote another user (or
// themselves) to super_admin. The cascade rule that protects
// authz.CreateBinding does NOT apply to the User.Role field because
// it's not a binding; this guard is the user module's own version of
// the same invariant. 403.
const UserRoleEscalationForbidden = "user.role_escalation_forbidden"

// UserRoleLookupUnavailable signals that a role a guard on the admin user
// routes had to read was unavailable, so the request could not be
// reasoned about and was refused. Raised by the operator-tier routes
// (POST /v1/users, PUT /v1/users/{id} — the operator tier is NOT under
// /v1/admin) and, since spec §4.6 D29, by the client-tier PATCH
// (/v1/admin/client-users/{id}) as well. Two lookups can raise it, both
// on a patch that names a role:
//
//   - The CALLING user's row, needed for the tier comparison. The guards
//     take the caller's role from the database, not from the `srole` JWT
//     claim (spec §4.6 D28): the claim can be a whole access-token
//     lifetime stale, which is exactly the window the role-change
//     propagation exists to close. Falling back to the claim here would
//     make it authoritative again precisely when the database cannot
//     contradict it. On the client-tier PATCH that row is read from the
//     OPERATOR provider — the actor of that route is an operator, the
//     target a client user — and an unregistered provider raises this
//     code too rather than letting the guard run on an empty role.
//   - The TARGET's current role, needed to know whether the role actually
//     changes. Only a change retires the authz permission cache and ends
//     the sessions minted under the old role (§4.6 D27), so writing
//     through an unreadable pre-read would apply the new role while
//     silently skipping both. A "no such user" is not this case — nothing
//     is written, and the request gets its ordinary 404.
//
// Either way the request fails closed. 500.
const UserRoleLookupUnavailable = "user.role_lookup_unavailable"

// UserTargetTierForbidden signals that the caller tried to update or
// delete a user whose CURRENT system role sits higher in the tier ladder
// than the caller's own (a developer editing an administrator). Companion of
// UserRoleEscalationForbidden, which guards the role being ASSIGNED; this
// one guards the target itself, so that holding user.update never lets a
// lower tier rename, deactivate, re-email or delete a higher one. Wire
// code "user.target_tier_forbidden"; HTTP 403.
const UserTargetTierForbidden = "user.target_tier_forbidden"

// UserTargetChanged signals that the target's system role changed between
// the target-tier guard's read and the write it guarded (a concurrent
// promotion or demotion): the write is refused rather than applied to a
// user the guard did not check. Wire code "user.target_changed"; HTTP 409.
// The caller reloads the user and retries.
const UserTargetChanged = "user.target_changed"

// UserPreferencesModuleUnknown signals a GET/PUT on /v1/me/preferences/{module}
// for a module that declares no per-user preferences (module.HasUserPreferences)
// or is currently disabled: there is no schema to validate against, so the
// store holds nothing for it. HTTP 404.
const UserPreferencesModuleUnknown = "user.preferences.module_unknown"

// UserPreferencesInvalid signals that a PUT /v1/me/preferences/{module} body
// did not satisfy the module's declared fields: an undeclared key, a missing
// required field, or a value outside its type, options, min/max or pattern.
// The detail lists every problem. HTTP 422.
const UserPreferencesInvalid = "user.preferences.invalid"

// --- marketing ---

// MarketingCardCodeCollision signals that the card-emit path
// generated a code that collides with an existing card in the same
// tenant. The fail-safe (tenantId, code) unique index catches the
// collision; the handler maps the underlying duplicate-key error
// onto this code. Callers may retry — a hot card type that races
// on {seq:N} normally widens away from collision after one bump.
// 409.
const MarketingCardCodeCollision = "marketing.card_code_collision"

// MarketingCardInvalidTransition signals that the card lifecycle
// service was asked to move a card to a status it cannot legally
// reach from the current one — for example, reinstating a revoked
// card. The transition matrix is documented in
// docs/plans/marketing-addon/IMPLEMENTATION_PLAN_PHASE_4.md §3.6.
// 422.
const MarketingCardInvalidTransition = "marketing.card_invalid_transition"

// --- logging ---

// LoggingLogProviderUnavailable signals that no trusted Loki query base is
// configured for the optional Tier-1 preview. 503.
const LoggingLogProviderUnavailable = "logging.log_provider_unavailable"

// LoggingLogPreviewInvalid signals a filter outside the closed module,
// window, level, search-length, or limit contract. 400.
const LoggingLogPreviewInvalid = "logging.log_preview_invalid"

// LoggingLogProviderTimeout signals that Loki exceeded the three-second
// preview deadline. 504.
const LoggingLogProviderTimeout = "logging.log_provider_timeout"

// LoggingLogProviderFailed signals a non-timeout upstream, response-size, or
// response-shape failure. 502.
const LoggingLogProviderFailed = "logging.log_provider_failed"

// LoggingMutationInvalid signals malformed or unsupported durable/diagnostic
// log-level input. Details intentionally do not echo request content. 400.
const LoggingMutationInvalid = "logging.mutation_invalid"

// LoggingConfigConflict signals that a durable editor token is stale or a
// bounded Mongo CAS retry could not win. The caller must reload and retry. 409.
const LoggingConfigConflict = "logging.config_conflict"

// LoggingPersistenceFailed signals an internal repository failure. The
// underlying cause is logged server-side and never enters the response. 500.
const LoggingPersistenceFailed = "logging.persistence_failed"

// --- jobs ---

// JobsNotFound signals that no registered job has the requested key. 404.
const JobsNotFound = "jobs.not_found"

// JobsRevisionConflict signals that the job changed since the caller read it
// (another operator edit, or a run that finished): reload and retry. 409.
const JobsRevisionConflict = "jobs.revision_conflict"

// JobsAlreadyRunning signals a run request for a job that is running now. 409.
const JobsAlreadyRunning = "jobs.already_running"

// JobsAlreadyRequested signals a run request for a job that already has one
// waiting for a free replica. 409.
const JobsAlreadyRequested = "jobs.already_requested"

// JobsModuleStopped signals a run request for a job whose module is not
// started: a stopped module runs no jobs. 409.
const JobsModuleStopped = "jobs.module_stopped"

// JobsInvalidSchedule signals a schedule override or preview that does not
// parse or is out of bounds; the detail names the offending cron field. 422.
const JobsInvalidSchedule = "jobs.invalid_schedule"

// JobsManualScheduleLocked signals a schedule override on a job its module
// declares manual-only. 422.
const JobsManualScheduleLocked = "jobs.manual_schedule_locked"

// JobsInvalidTimezone signals a timezone that is not an IANA name. 422.
const JobsInvalidTimezone = "jobs.invalid_timezone"

// JobsInvalidQuery signals a run-history filter outside the contract: an
// unknown status or a malformed cursor. 400.
const JobsInvalidQuery = "jobs.invalid_query"

// JobsPersistenceFailed signals that the job state or run history could not
// be read or written. The cause is logged server-side. 500.
const JobsPersistenceFailed = "jobs.persistence_failed"

// --- llm ---

// LLMNotConfigured: the organization has no active model at all. 503.
const LLMNotConfigured = "llm.not_configured"

// LLMProviderUnavailable: the provider could not be reached or returned a
// transient failure; the circuit breaker may be open. 503.
const LLMProviderUnavailable = "llm.provider_unavailable"

// LLMNoEligibleModel: models exist but none matches purpose, capabilities
// and the caller's grants. 403.
const LLMNoEligibleModel = "llm.no_eligible_model"

// LLMModelAccessDenied: the pinned ModelUUID is not among the caller's
// candidates. 403.
const LLMModelAccessDenied = "llm.model_access_denied"

// LLMCapabilityMismatch: the request asks for something the model or the
// credential kind cannot do. 422.
const LLMCapabilityMismatch = "llm.capability_mismatch"

// LLMInvalidRequest: size limits, message role or option rejected before
// any provider is resolved. 422.
const LLMInvalidRequest = "llm.invalid_request"

// LLMNotFound: credential, model or grant UUID unknown in this org. 404.
const LLMNotFound = "llm.not_found"

// LLMNameInUse: a credential or model with this name already exists in
// this org. 409.
const LLMNameInUse = "llm.name_in_use"

// LLMCredentialInUse: delete refused because an active model references
// the credential. 409.
const LLMCredentialInUse = "llm.credential_in_use"

// LLMSecretKeyMissing: neither a KMS provider nor LLM_SECRET_ENCRYPTION_KEY
// is available, so no secret can be stored. 503, a deployment fault.
const LLMSecretKeyMissing = "llm.secret_key_missing"

// LLMEndpointNotAllowed: baseUrl rejected by the anti-SSRF validation in a
// production-like environment. 422.
const LLMEndpointNotAllowed = "llm.endpoint_not_allowed"

// LLMHostedDisabled: a cloud provider was requested while allow_hosted is
// false. 422.
const LLMHostedDisabled = "llm.hosted_disabled"

// LLMMockNotAllowed: the mock provider is only selectable outside
// production-like environments. 422.
const LLMMockNotAllowed = "llm.mock_not_allowed"

// LLMGrantNotMember: a grant names a user who is not a member of this
// org. 422; the grant list is not written at all.
const LLMGrantNotMember = "llm.grant_not_member"

// LLMBudgetExceeded: the org's monthly token budget (action block) has no
// room for the call's reservation; nothing was sent to a provider. 429
// with Retry-After.
const LLMBudgetExceeded = "llm.budget_exceeded"

// LLMPlanQuotaExhausted: the provider reports the account's or plan's
// quota exhausted (not a transient rate limit); no fallback is tried. 429.
const LLMPlanQuotaExhausted = "llm.plan_quota_exhausted"

// LLMUserAccountRequired: the model bills the caller's linked account and
// there is no user or no linked account. 409.
const LLMUserAccountRequired = "llm.user_account_required"

// LLMUserAccountReauthRequired: the linked account's refresh failed; the
// user must sign in again. 409.
const LLMUserAccountReauthRequired = "llm.user_account_reauth_required"

// LLMPlanUsageDisabled: the linked identity lacks the scope that allows
// direct plan usage. 409.
const LLMPlanUsageDisabled = "llm.plan_usage_disabled"

// LLMCredentialRejected: the provider refused the credential (401/403):
// wrong, revoked or under-privileged key. 422.
const LLMCredentialRejected = "llm.credential_rejected"

// LLMRateLimited: an llm admin operation (credential test, model
// discovery, prompt test) exceeded its per-minute limit. 429 with
// Retry-After.
const LLMRateLimited = "llm.rate_limited"

// LLMPartialOutput: the provider failed after output had already reached
// the caller; the call is not retried on another model. 502.
const LLMPartialOutput = "llm.partial_output"

// LLMSIWCConfigInvalid: the Sign in with ChatGPT settings are contradictory
// or unsupported on this deployment (422 on the module settings surface,
// 503 when a user-facing flow trips over it).
const LLMSIWCConfigInvalid = "llm.siwc_config_invalid"

// LLMSIWCDisabled: Sign in with ChatGPT is off on this installation
// (siwc_mode disabled). 404.
const LLMSIWCDisabled = "llm.siwc_disabled"

// LLMSIWCUnsupportedDeployment: loopback_local while the operator API is
// not reached as http://127.0.0.1:<port>. 409.
const LLMSIWCUnsupportedDeployment = "llm.siwc_unsupported_deployment"

// LLMSIWCCallbackInvalid: the pasted callback URL is malformed or does not
// match the attempt's redirect URI (scheme, host, port, path). 422.
const LLMSIWCCallbackInvalid = "llm.siwc_callback_invalid"

// LLMSIWCStateInvalid: the authorization attempt is unknown, expired,
// already used, or belongs to another user, org or installation. 409.
const LLMSIWCStateInvalid = "llm.siwc_state_invalid"

// LLMSIWCDenied: the user declined the authorization at OpenAI. 409.
const LLMSIWCDenied = "llm.siwc_denied"

// LLMSIWCExchangeFailed: the authorization code could not be exchanged
// for a usable token set. 502.
const LLMSIWCExchangeFailed = "llm.siwc_exchange_failed"

// LLMSIWCIDTokenInvalid: the ID token did not validate, or a reauth came
// back under another registration or identity. 409.
const LLMSIWCIDTokenInvalid = "llm.siwc_id_token_invalid"

// LLMRequestCanceled: the caller hung up (or its context was cancelled)
// while a live check or a model call was running. Neither a server fault
// nor a rejection on the request's merits: 499 Client Closed Request, so
// an abandoned request never counts as a 5xx.
const LLMRequestCanceled = "llm.request_canceled"

// --- retrieval ---

// RetrievalNotConfigured: the vector engine is not configured on this
// installation. 503 (FeatureNotConfigured).
const RetrievalNotConfigured = "retrieval.not_configured"

// RetrievalUnavailable: the vector engine or the principal resolver is
// down. 503.
const RetrievalUnavailable = "retrieval.unavailable"

// RetrievalCorpusNotFound: no corpus of that name is declared, or it has
// no retrieval state. 404.
const RetrievalCorpusNotFound = "retrieval.corpus_not_found"

// RetrievalCorpusRegistered: the corpus is still registered, or another
// replica re-registered it while a drop ran. 409.
const RetrievalCorpusRegistered = "retrieval.corpus_registered"

// RetrievalCorpusUnavailable: the module that owns the corpus is not
// running. 503.
const RetrievalCorpusUnavailable = "retrieval.corpus_unavailable"

// RetrievalForbidden: the caller may not search or administer this
// corpus. 403.
const RetrievalForbidden = "retrieval.forbidden"

// RetrievalInvalidFilter: the filter does not fit the corpus. 422.
const RetrievalInvalidFilter = "retrieval.invalid_filter"

// RetrievalInvalidRequest: the search request is malformed. 422.
const RetrievalInvalidRequest = "retrieval.invalid_request"

// RetrievalLocalityViolation: an inference endpoint breaks the corpus
// locality rule. 409.
const RetrievalLocalityViolation = "retrieval.locality_violation"

// RetrievalVisibilityCheckFailed: the source visibility check could not
// run. 503.
const RetrievalVisibilityCheckFailed = "retrieval.visibility_check_failed"

// RetrievalInternal: any other retrieval fault. The cause is logged by
// the handler, never sent. 500.
const RetrievalInternal = "retrieval.internal"

// --- navigation ---

// NavigationOverrideUnknownParent signals that a PATCH against the
// navigation ordering admin referenced a parentKey the registry does
// not recognise — either a stale key for a renamed/removed item or a
// malformed synthetic root. 404 from the write endpoints; 400 when
// the field is missing entirely.
const NavigationOverrideUnknownParent = "navigation.override_unknown_parent"

// NavigationOverrideChildNotFound signals that an entry in the
// orderedChildren payload is not an actual child of the referenced
// parentKey. Includes the empty-string sentinel. 422.
const NavigationOverrideChildNotFound = "navigation.override_child_not_found"

// NavigationOverrideDuplicateChild signals that the same itemKey
// appeared twice in the orderedChildren list. 400.
const NavigationOverrideDuplicateChild = "navigation.override_duplicate_child"

// --- setup (shared bootstrap infrastructure, not a module) ---

// SetupStatusUnavailable: the authoritative setup phase cannot be read;
// the response carries Retry-After and no inferred phase. 503.
const SetupStatusUnavailable = "setup.status_unavailable"

// SetupFinalizerStateUnavailable: coordinator or bound-user state cannot be
// read; never treated as recovery eligibility. 503.
const SetupFinalizerStateUnavailable = "setup.finalizer_state_unavailable"

// SetupFinalizerBoundToAnotherAdmin: the finalize POST caller is not the
// usable bound administrator. 403.
const SetupFinalizerBoundToAnotherAdmin = "setup.finalizer_bound_to_another_admin"

// SetupRecoveryRequiresSuperAdmin: recovering an empty or unusable binding
// requires an active super_admin. 403.
const SetupRecoveryRequiresSuperAdmin = "setup.recovery_requires_super_admin"

// SetupFinalizationAlreadyStarted: a different normalized finalization
// request is already reserved. 409.
const SetupFinalizationAlreadyStarted = "setup.finalization_already_started"

// SetupAlreadyCompleted: setup is complete and the payload does not match a
// replayable finalized request. 409.
const SetupAlreadyCompleted = "setup.already_completed"

// SetupTenantNameRequired: the initial organization name is empty once
// normalized (the schema's minLength constrains the raw string only). 422.
const SetupTenantNameRequired = "setup.tenant_name_required"

// SetupTenantSlugRequired: the initial organization slug is empty once
// normalized. 422.
const SetupTenantSlugRequired = "setup.tenant_slug_required"

// --- notification ---

// NotificationSenderPatternInvalid: a sender profile declares a category
// pattern outside the grammar (exact "foo.bar", prefix "foo.*", or "*"). 422.
const NotificationSenderPatternInvalid = "notification.sender_pattern_invalid"

// NotificationSenderNoDefault: patterns are declared but no profile claims
// "*", so an unmatched category would fail closed. 422.
const NotificationSenderNoDefault = "notification.sender_no_default"

// NotificationSenderDuplicateDefault: more than one profile claims "*". 422.
const NotificationSenderDuplicateDefault = "notification.sender_duplicate_default"

// NotificationSenderPatternConflict: the same pattern is declared by two
// profiles, so the send would be ambiguous. 422.
const NotificationSenderPatternConflict = "notification.sender_pattern_conflict"

// NotificationSenderUnknownDriver: a routing profile's provider names no
// registered driver. 422.
const NotificationSenderUnknownDriver = "notification.sender_unknown_driver"

// NotificationSenderIncomplete: a profile lacks a non-secret field its
// driver requires (save time), or any required field (test send). 422.
const NotificationSenderIncomplete = "notification.sender_incomplete"

// NotificationSenderNotFound: a test send named a profile slug that is not
// in the roster. 404.
const NotificationSenderNotFound = "notification.sender_not_found"

// NotificationSenderBadAllowedType: a sender profile's allowed_types names
// a value outside {marketing, transactional}. 422.
const NotificationSenderBadAllowedType = "notification.sender_bad_allowed_type"

// NotificationSendFailed: the sender's transport or vendor refused a test
// message. The detail carries the bounded diagnostic, never vendor text. 502.
const NotificationSendFailed = "notification.send_failed"

// NotificationAddressSuppressed: a test send named an address on the email
// suppression list, which receives no email of any type. 422.
const NotificationAddressSuppressed = "notification.address_suppressed"

// NotificationSuppressionUnavailable: the email suppression list could not be
// read, so the test send was refused. 503.
const NotificationSuppressionUnavailable = "notification.suppression_unavailable"

// NotificationSenderDriverNoOneClick: a sender profile declares marketing in
// its allowed_types but its provider cannot put the RFC 8058 one-click
// unsubscribe headers on the wire, while require_one_click_unsubscribe is
// on. 422.
const NotificationSenderDriverNoOneClick = "notification.sender_driver_no_one_click"

// NotificationPublicBaseURLMissing: a sender profile declares marketing in
// its allowed_types but public_api_base_url is unset (or is not a bare https
// origin), so no one-click unsubscribe link can be built, while
// require_one_click_unsubscribe is on. 422.
const NotificationPublicBaseURLMissing = "notification.public_base_url_missing"

// NotificationPushInvalidRequest: a push request or device registration
// failed validation (tier, user list, title/body/data limits). 422.
const NotificationPushInvalidRequest = "notification.push_invalid_request"

// NotificationPushDeviceNotFound: the caller has no push device with that id
// in the tier of the route. 404.
const NotificationPushDeviceNotFound = "notification.push_device_not_found"

// NotificationPushSessionMissing: the access token carries no session id
// (sid), so a device cannot be bound to a session. 401.
const NotificationPushSessionMissing = "notification.push_session_missing"

// NotificationPushUnavailable: push delivery is not configured or the
// provider is down. 503.
const NotificationPushUnavailable = "notification.push_unavailable"

// --- compliance ---

// CompliancePolicyNotFound signals that the compliance policy, or the
// tenant's policy assignment, does not exist. 404.
const CompliancePolicyNotFound = "compliance.policy_not_found"

// ComplianceChangeRequestNotFound signals that the policy change request
// does not exist. 404.
const ComplianceChangeRequestNotFound = "compliance.change_request_not_found"

// ComplianceTenantNotFound signals that the tenant a policy is assigned to
// does not exist, or is not the caller's own tenant on the Tier-2 route. 404.
const ComplianceTenantNotFound = "compliance.tenant_not_found"

// CompliancePolicyVersionConflict signals that the policy or the tenant's
// assignment changed since the caller read it, or that an approved change
// request no longer fits the current state (it is marked superseded). The
// caller reloads. 409.
const CompliancePolicyVersionConflict = "compliance.policy_version_conflict"

// CompliancePolicyPlatformProtected signals an attempt to delete the
// platform policy or to assign it to a tenant. 409.
const CompliancePolicyPlatformProtected = "compliance.policy_platform_protected"

// CompliancePolicyInUse signals an attempt to delete a policy still
// assigned to at least one tenant. 409.
const CompliancePolicyInUse = "compliance.policy_in_use"

// CompliancePolicyNameTaken signals that another policy has the name. 409.
const CompliancePolicyNameTaken = "compliance.policy_name_taken"

// ComplianceChangeRequestNotPending signals that the change request was
// already approved, rejected, superseded or expired. 409.
const ComplianceChangeRequestNotPending = "compliance.change_request_not_pending"

// ComplianceChangeRequestSelfApproval signals that the author of a change
// request tried to decide it (four eyes, separation of duties). 409.
const ComplianceChangeRequestSelfApproval = "compliance.change_request_self_approval"

// CompliancePolicyInvalid signals blocking validation errors; the detail
// lists their codes and POST .../policies/validate returns them per field.
// 422.
const CompliancePolicyInvalid = "compliance.policy_invalid"

// CompliancePolicyWarningsUnacknowledged signals a change with warnings sent
// without acknowledgeWarnings. 422.
const CompliancePolicyWarningsUnacknowledged = "compliance.policy_warnings_unacknowledged"

// CompliancePolicyReasonRequired signals a missing reason or decision note
// (1 to 500 characters). 422.
const CompliancePolicyReasonRequired = "compliance.policy_reason_required"

// CompliancePolicyUnavailable signals that the policy snapshot is not loaded
// yet (first seconds after boot, or MongoDB unreachable since boot). 503.
const CompliancePolicyUnavailable = "compliance.policy_unavailable"

// CompliancePolicyPersistenceFailed signals an unexpected failure of the
// policy engine; the cause is logged server-side, never returned. 500.
const CompliancePolicyPersistenceFailed = "compliance.policy_persistence_failed"

// ComplianceErasureRequestBusy signals that another erasure run holds the
// request's lease. 409.
const ComplianceErasureRequestBusy = "compliance.erasure_request_busy"

// ComplianceErasureRequestStarted signals a reject of an erasure that has
// already started; it can be retried, not rejected. 409.
const ComplianceErasureRequestStarted = "compliance.erasure_request_started"

// ComplianceErasureRequestNotClosable signals a close of a request that still
// waits on an installed producer. 409.
const ComplianceErasureRequestNotClosable = "compliance.erasure_request_not_closable"

// ComplianceErasureCloseNoteRequired signals a close without a note of 1 to
// 500 characters. 422.
const ComplianceErasureCloseNoteRequired = "compliance.erasure_close_note_required"

// ComplianceLegalHoldActive signals an erasure refused because the subject is
// under an active legal hold. 409.
const ComplianceLegalHoldActive = "compliance.legal_hold_active"

// ComplianceRetentionMinimumNotMet signals a hard delete refused because the
// subject's data must be kept longer; the body carries retainUntil (RFC 3339)
// and reasons. 409.
const ComplianceRetentionMinimumNotMet = "compliance.retention_minimum_not_met"

// ComplianceRetentionCheckUnavailable signals a hard delete refused because the
// retention check could not be completed (it fails closed). 503.
const ComplianceRetentionCheckUnavailable = "compliance.retention_check_unavailable"

// ComplianceErasureRequestExists signals that the subject already has a
// pending or incomplete erasure request; the body carries its id. 409.
const ComplianceErasureRequestExists = "compliance.erasure_request_exists"

// ComplianceErasureApprovalsMissing signals an execute with fewer distinct
// approvals than the request requires; the body carries have and need. 409.
const ComplianceErasureApprovalsMissing = "compliance.erasure_approvals_missing"

// ComplianceErasureSelfApproval signals the data subject acting as approver or
// executor of their own erasure request. 409.
const ComplianceErasureSelfApproval = "compliance.erasure_self_approval"

// ComplianceErasureAlreadyApproved signals an operator approving a request
// they already approved. 409.
const ComplianceErasureAlreadyApproved = "compliance.erasure_already_approved"

// ComplianceErasureModeMismatch signals an approve or execute in a mode other
// than the one the first approval locked. 409.
const ComplianceErasureModeMismatch = "compliance.erasure_mode_mismatch"

// ComplianceErasureReceiptUnavailable signals a receipt request for an erasure
// request that is not completed or closed_partial (pending, incomplete or
// rejected). 409.
const ComplianceErasureReceiptUnavailable = "compliance.erasure_receipt_unavailable"

// ComplianceInvalidCursor signals a list cursor the server did not issue. 422.
const ComplianceInvalidCursor = "compliance.invalid_cursor"

// ComplianceReasonRequired signals a reason or note outside 1 to 500
// characters. 422.
const ComplianceReasonRequired = "compliance.reason_required"

// ComplianceLegalHoldExpiryPast signals a legal-hold expiry that is not in the
// future. 422.
const ComplianceLegalHoldExpiryPast = "compliance.legal_hold_expiry_past"

// ComplianceExportStorageUnavailable signals a DSR export that needs object
// storage when none is configured. 503.
const ComplianceExportStorageUnavailable = "compliance.export_storage_unavailable"

// ComplianceExportExpired signals a download of a DSR export past its expiry. 410.
const ComplianceExportExpired = "compliance.export_expired"

// ComplianceExportErasureInProgress signals a DSR export refused or removed
// because the subject is being erased. 409.
const ComplianceExportErasureInProgress = "compliance.export_erasure_in_progress"

// ComplianceExportNotFound signals a DSR export that does not exist. 404.
const ComplianceExportNotFound = "compliance.export_not_found"

// ComplianceSubjectNotFound signals a data subject UUID that matches no
// operator or client user row (a deleted tombstone still counts). 404.
const ComplianceSubjectNotFound = "compliance.subject_not_found"
