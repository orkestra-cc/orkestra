package module

import (
	"context"
	"fmt"
	"sync"
)

// ServiceKey identifies a cross-module service in the registry.
type ServiceKey string

// Well-known service keys for cross-module communication.
const (
	ServiceNavItems      ServiceKey = "system.nav_items"  // []NavItemSpec from registry
	ServiceConfigService ServiceKey = "system.config_svc" // *ModuleConfigService

	ServiceUserService ServiceKey = "user.service"
	// ADR-0003 PR-B: tier-aware user providers. Registered alongside
	// the legacy ServiceUserService; consumers stay on the legacy key
	// at the PR-B boundary. PR-D is the cutover — auth flows pick the
	// audience-matching provider via these keys.
	ServiceOperatorUserProvider ServiceKey = "user.operator_provider"
	ServiceClientUserProvider   ServiceKey = "user.client_provider"
	ServiceAuthService          ServiceKey = "auth.service"
	// ADR-0003 PR-D: tier-aware auth/password-auth services. Bound to
	// the per-tier sessions / refresh-tokens / oauth-providers / mfa-
	// factors / email-tokens repositories from PR-B and to the matching
	// OperatorUserProvider / ClientUserProvider. Registered alongside
	// the legacy ServiceAuthService / ServicePasswordAuthService keys;
	// the legacy keys remain canonical until D-8 deletes the legacy
	// auth_* collections. PR-D's per-tier auth path handlers (D-4, D-5)
	// pull these directly.
	ServiceOperatorAuthService         ServiceKey = "auth.operator_service"
	ServiceClientAuthService           ServiceKey = "auth.client_service"
	ServiceOperatorPasswordAuthService ServiceKey = "auth.operator_password_auth"
	ServiceClientPasswordAuthService   ServiceKey = "auth.client_password_auth"
	ServiceJWTService                  ServiceKey = "auth.jwt"
	// ServiceOperatorJWTService / ServiceClientJWTService publish each
	// tier's JWTService under a named key so audience-aware consumers
	// (dev token generator, future test harnesses) can mint a token
	// stamped with the matching `aud` claim. The canonical
	// ServiceJWTService stays bound to the operator-tier service for
	// audience-unaware consumers.
	ServiceOperatorJWTService   ServiceKey = "auth.jwt_operator"
	ServiceClientJWTService     ServiceKey = "auth.jwt_client"
	ServiceOAuthProviderFactory ServiceKey = "auth.oauth_factory"
	ServiceOAuthStateService    ServiceKey = "auth.oauth_state"
	ServiceOAuthProviderRepo    ServiceKey = "auth.oauth_provider_repo"
	ServiceLLMGateway           ServiceKey = "llm.gateway" // iface.LLMGateway, registered by core/llm
	ServicePDFService           ServiceKey = "documents.pdf"
	ServiceGraphRepo            ServiceKey = "graph.repository"
	// Deprecated: use ServiceRetrieval with iface.RetrievalSearch (ADR-0023 D16); removed in a later release.
	ServiceRAGQuery  ServiceKey = "rag.query"
	ServiceRetrieval ServiceKey = "retrieval.service" // *retrieval/services.Service: RetrievalCorpusRegistry, RetrievalOutbox, RetrievalSearch, RetrievalPrincipalResolver (ADR-0023)

	ServiceNotificationSender ServiceKey = "notification.sender"
	// ServiceMarketingOptoutManager is the audited lookup/lift/record of
	// durable marketing opt-outs (iface.MarketingOptoutManager).
	ServiceMarketingOptoutManager ServiceKey = "notification.marketing_optout_manager"
	// ServiceEmailSuppressionManager is the audited lookup/suppress/lift of
	// the email suppression list (iface.EmailSuppressionManager): an address
	// on it receives no email of any type.
	ServiceEmailSuppressionManager ServiceKey = "notification.email_suppression_manager"
	ServicePasswordService         ServiceKey = "auth.password"
	ServicePasswordAuthService     ServiceKey = "auth.password_auth"

	// ServiceSessionRevocation is the Redis-backed revoked-session set. Every
	// authenticated request checks it before running the handler, so an
	// admin-kill or logout-all takes effect instantly instead of waiting for
	// the access-token TTL. Value: auth/services.SessionRevocationService.
	ServiceSessionRevocation ServiceKey = "auth.session_revocation"

	// ServiceSessionRiskLookup resolves a session's most recent risk score
	// (0.0–1.0). Section C item #2 of the 2026-04-24 auth roadmap. Wired
	// by the auth module from the auth_sessions collection; consumed
	// post-InitAll by both the HTTP middleware's RequireLowRisk gate and
	// the Cedar shadow evaluator's principal.risk_score attribute.
	// Value: func(ctx context.Context, sessionID string) (float64, error)
	ServiceSessionRiskLookup ServiceKey = "auth.session_risk_lookup"

	// ServiceMFAEnrollmentLookup resolves whether a user has any MFA factor
	// (TOTP or WebAuthn) enrolled, scoped to the tier that minted the
	// caller's token. Consumed by AuthMiddleware.RequireStepUp to split
	// step-up failures into three buckets — fresh MFA, password reconfirm,
	// or enrollment-required. Wired by the auth module from both tiers'
	// MFAFactorRepository instances. Value: middleware.MFAEnrollmentLookup.
	ServiceMFAEnrollmentLookup ServiceKey = "auth.mfa_enrollment_lookup"

	// ServiceMFAEpochLookup resolves a user's CURRENT MFA epoch, scoped to
	// the tier that minted the caller's token. Consumed by AuthMiddleware to
	// decide whether the MFA markers on an access token are still backed by
	// a factor the user holds — a removal bumps the epoch, and every token
	// minted before it loses its MFA authority on its next request. Wired by
	// the auth module from BOTH tiers' user providers: one AuthMiddleware
	// serves both surfaces, so a single-provider lookup would fail closed on
	// every token of the other tier. Value: middleware.MFAEpochLookup.
	ServiceMFAEpochLookup ServiceKey = "auth.mfa_epoch_lookup"

	// ServicePasswordSetLookup resolves whether a user has a password set,
	// scoped to the tier that minted the caller's token. Consumed by
	// AuthMiddleware.RequireStepUp so a caller with no factor and no
	// password (an OAuth-only account) is told to enroll a factor instead
	// of being offered a password reconfirm. Wired by the auth module from
	// both tiers' user providers. Value: middleware.PasswordSetLookup.
	ServicePasswordSetLookup ServiceKey = "auth.password_set_lookup"

	// ServiceWebAuthn is the W3C WebAuthn ceremony orchestrator (registration
	// + assertion). Registered by the auth module when the deployment has
	// configured an RP via WEBAUTHN_RP_ID + WEBAUTHN_RP_ORIGINS. Consumers
	// resolve it to expose passkey enrollment / verification UX. Missing
	// registration means the deployment chose to disable passkeys entirely.
	// Value: auth/services.WebAuthnService.
	ServiceWebAuthn ServiceKey = "auth.webauthn"

	// ServiceAuthPolicy publishes the shared *services.AuthPolicyService so
	// non-auth callers (the operator IP-gate middleware in main.go,
	// future admin tooling) can read the live admin-managed policy
	// without reaching into auth-module internals. Phase 7 of the
	// auth-policy roadmap. Value: *auth/services.AuthPolicyService.
	ServiceAuthPolicy ServiceKey = "auth.policy"

	ServiceTenantProvider        ServiceKey = "tenant.provider"
	ServiceTenantDirectoryReader ServiceKey = "tenant.directory_reader" // iface.TenantDirectoryReader, registered by core/tenant
	// ServiceAccessProvider is the polymorphic-owner capability-entitlement
	// surface. Registered by the tenant module alongside ServiceTenantProvider
	// because the entitlements projection lives in the tenant collection set
	// today. Consumers (RequireCapability middleware, authz Cedar evaluator,
	// subscriptions entitlement syncer) ask for this key directly so the
	// capability check is independent of whether the owner is a user or a
	// tenant. Value: iface.AccessProvider.
	ServiceAccessProvider ServiceKey = "access.provider"
	// ServiceTenantService is the concrete *tenant/services.Service registered
	// alongside the TenantProvider interface. Compliance consumes it to wire
	// its audit sink via SetAuditSink — the public provider interface stays
	// slim, the concrete service carries post-init setters.
	ServiceTenantService ServiceKey = "tenant.service"
	// ServiceModuleStatus is the *ModuleRegistry, registered by the server
	// bootstrap so a module can ask whether another module is started
	// (ModuleStatusReader). Resolve it lazily: the registry is populated before
	// InitAll, but module state changes at runtime. Value: *ModuleRegistry.
	ServiceModuleStatus ServiceKey = "module.status"
	// ServiceDefaultTenantProvider resolves the platform default Tier-1
	// tenant (tenant_defaults pointer). Value: iface.DefaultTenantProvider.
	ServiceDefaultTenantProvider ServiceKey = "tenant.default_provider"
	// ServiceBillingTenantProvider exposes the unified-clients billing-party
	// resolver: walks up Tenant.ParentTenantUUID until it finds a tenant
	// carrying FatturaPA fields and returns the snapshot the billing send
	// path stamps onto an Invoice's CessionarioCommittente. Registered by
	// the tenant module from the same concrete *tenant/services.Service that
	// implements TenantProvider — the unified-client refactor (Phase 5)
	// switches billing.invoice_service.Send onto this seam in place of the
	// soon-to-be-deleted billing.Customer lookup.
	// Value: iface.BillingTenantProvider.
	ServiceBillingTenantProvider ServiceKey = "tenant.billing_provider"
	ServiceAuthzProvider         ServiceKey = "authz.provider"
	// ServiceAuthzService is the concrete *authz/services.Service registered
	// alongside the AuthzProvider interface. main.go resolves it post-
	// InitAll to wire late dependencies (e.g. SetSessionRiskLookup) that
	// are only available after peer modules have finished their Init.
	ServiceAuthzService ServiceKey = "authz.service"

	// ServiceCapabilityRegistry is the boot-time catalog of Capability
	// declarations collected from every module's Capabilities() method.
	// Value: *capability.Registry. Consumers use it to enumerate or resolve
	// capability IDs when building the admin catalog UI or validating grants.
	ServiceCapabilityRegistry ServiceKey = "system.capability_registry"

	// ServiceJobCatalog is the boot-time catalog of module-contributed
	// background jobs (HasJobs) collected after InitAll. Registered empty
	// before any Init. Value: *jobs.Catalog.
	ServiceJobCatalog ServiceKey = "jobs.catalog"

	// ServiceFirstAdminClaimer gates the platform's one-time super_admin seat.
	// Registered by main.go wiring; consumed by password auth + setup wizard
	// to race-proof their first-user heuristic. Value: *systeminit.Repo
	// (structurally an auth/services.FirstAdminClaimer).
	ServiceFirstAdminClaimer ServiceKey = "system.first_admin_claimer"

	// ServiceSetupFinalizationStore is the keyed bootstrap coordinator for
	// the setup finalization saga (system_init/{key:"setup_finalization"}).
	// Registered by main.go wiring with the same *systeminit.Repo value as
	// ServiceFirstAdminClaimer; consumed by the setup service (explicitly
	// wired) and by tenant.Module.Init for boot reconciliation. Value:
	// *systeminit.Repo (structurally a systeminit.FinalizationStore).
	ServiceSetupFinalizationStore ServiceKey = "system.setup_finalization_store"

	ServicePaymentProvider        ServiceKey = "payments.provider"
	ServiceSubscriptionReconciler ServiceKey = "subscriptions.reconciler"

	// ServiceSelfServiceCheckoutPlanner is the per-subscription checkout
	// snapshot resolver consumed by the payments client-surface handler
	// when building Stripe Checkout sessions for /v1/me/payments/checkout-
	// session. Implemented by the subscriptions module. Optional from
	// payments' point of view — when absent, the route returns 503.
	ServiceSelfServiceCheckoutPlanner ServiceKey = "subscriptions.checkout_planner"

	// ServiceAuditSink is the platform-wide append-only audit trail sink
	// provided by the compliance module. Consumers resolve it via
	// module.GetTyped[iface.AuditSink] and call Emit on hot paths — the
	// sink is fire-and-forget, so a missing implementation is not fatal.
	ServiceAuditSink ServiceKey = "compliance.audit_sink"

	// Identity concretes published alongside the module's handlers so the
	// compliance module can drive their post-init SetAuditSink calls.
	// Split by emit locus: OIDC callbacks emit from the service, IdP CRUD
	// emits from the admin handler, SCIM rotations from the scim admin
	// handler. Compliance looks each up by key — missing keys are
	// tolerated so the identity module can be disabled independently.
	ServiceIdentityOIDCService      ServiceKey = "identity.oidc_service"
	ServiceIdentityAdminHandler     ServiceKey = "identity.admin_handler"
	ServiceIdentityScimAdminHandler ServiceKey = "identity.scim_admin_handler"

	// ServiceSubscriptionService is the concrete *subscriptions/services.
	// SubscriptionService. Nothing pushes an audit sink into it: a
	// subscriptions module resolves ServiceAuditSink itself, so lifecycle
	// events (created, cancelled, reactivated, self-subscribed) land on the
	// audit trail alongside its own subscriptions_activity log.
	ServiceSubscriptionService ServiceKey = "subscriptions.service"

	// ServiceUserPreferenceRegistry is the boot-time catalog of per-user
	// preference schemas and profile sections declared by modules
	// (*UserPreferenceRegistry, user_preferences.go). Created and
	// registered by the module registry before Init, populated after.
	ServiceUserPreferenceRegistry ServiceKey = "user.preference_registry"

	// ServicePIIProducerRegistry is the boot-time catalog of PII
	// producers. Pre-created in cmd/server/main.go before InitAll so
	// producer modules can Register themselves during their own Init.
	// The compliance module resolves it when servicing DSR (GDPR
	// right-of-access / right-to-erasure) requests. Value: a concrete
	// *iface.PIIProducerRegistry.
	ServicePIIProducerRegistry ServiceKey = "compliance.pii_producer_registry"

	// ServiceKMSProvider is the per-tenant envelope-encryption provider.
	// Registered by the compliance module; consumed by the tenant
	// module for crypto-shred on purge and (in later phases) by any
	// module that envelope-encrypts PII fields. Value: iface.KMSProvider.
	ServiceKMSProvider ServiceKey = "compliance.kms_provider"

	// ServiceCompliancePolicy is the live compliance policy resolver
	// (iface.CompliancePolicyProvider), published by the compliance module.
	// main.go swaps it into the slog PolicyHandler and the span exporter
	// after InitAll (compliance spec §2.1).
	ServiceCompliancePolicy ServiceKey = "compliance.policy"

	// ServiceLegalHoldChecker reports whether a data subject is under an
	// active legal hold (platform-wide). Published by the compliance module
	// during Init; consumed by modules that delete user data (a tenant purge,
	// a scheduled deletion). Value: iface.LegalHoldChecker.
	ServiceLegalHoldChecker ServiceKey = "compliance.legal_hold_checker"

	// ServiceLogLevelResolver is the DB-backed log-level resolver
	// (ADR-0005 Phase F). Registered by the logging core module;
	// main.go reads it after module init and calls
	// utils.SwapLevelResolver so PerModuleLevelHandler hot-swaps from
	// the boot env-driven snapshot to the live resolver. Value: any
	// implementing utils.LevelResolver (the LogLevelService satisfies
	// both interfaces structurally).
	ServiceLogLevelResolver ServiceKey = "logging.level_resolver"

	// ServiceBlobStore exposes the process-wide blob.Store implementation
	// (S3-compatible: RustFS by default; AWS S3 / MinIO equally supported)
	// to producer modules that need to mint presigned upload/download URLs
	// or delete user-uploaded objects. Registered by main.go after Redis
	// + S3 endpoints come up. Value: blob.Store from
	// internal/shared/blob. Consumers degrade gracefully when the key is
	// missing — a deploy without object storage should still serve the
	// app, just without upload affordances.
	ServiceBlobStore ServiceKey = "system.blob_store"

	// ServiceObjectStoreProvider exposes the process-wide
	// iface.ObjectStoreProvider. Domain-aware consumers resolve a
	// bucket-pinned store via provider.Bucket("<domain>") (e.g.
	// "avatars", "crm-photos"). Registered by main.go alongside
	// ServiceBlobStore, which remains the "avatars" bucket for
	// back-compat. Value: iface.ObjectStoreProvider.
	ServiceObjectStoreProvider ServiceKey = "system.object_store_provider"

	// ServicePDFRenderer is the optional HTML→PDF platform service
	// (iface.PDFRenderer), registered by main.go when PDF_RENDERER_URL is
	// set. Resolve it per request; absent ⇒ degrade.
	ServicePDFRenderer ServiceKey = "system.pdf_renderer"

	// ServiceLogLevelModuleNames is the []string of registered
	// module names. main.go populates it AFTER RegisterAll runs (so
	// every catalog factory has fired) and BEFORE InitAll runs (so
	// the logging module's Init can read it). Consumed by the
	// LogLevelService to render the admin view's "row per module"
	// section. Value: []string.
	ServiceLogLevelModuleNames ServiceKey = "logging.module_names"

	// ServiceNotificationTemplateSeeder is implemented by the notification
	// module and consumed by the registry to seed templates declared by
	// modules through HasNotificationTemplates — without the notification
	// module (or the registry) importing any addon. Value:
	// NotificationTemplateSeeder.
	ServiceNotificationTemplateSeeder ServiceKey = "notification.template_seeder"
)

// NotificationTemplateSeeder is implemented by the notification module and
// consumed by the registry to seed module-declared templates.
//
// This contract lives here rather than in pkg/sdk/iface because it takes a
// []NotificationTemplateSpec: iface would have to import module for that
// type, and module already imports iface (PermissionsOf returns
// []iface.PermissionSpec) — the reverse import would be a cycle.
type NotificationTemplateSeeder interface {
	SeedModuleTemplates(ctx context.Context, specs []NotificationTemplateSpec) error
}

// ServiceRegistry is a typed key-value store for cross-module service sharing.
// Producer modules register their services during Init(); consumer modules
// retrieve them during their own Init() with a nil-safe pattern.
type ServiceRegistry struct {
	mu          sync.RWMutex
	services    map[ServiceKey]any
	replaceMode bool // when true, Register silently replaces existing keys (used by RetryInit)
}

// NewServiceRegistry creates an empty service registry.
func NewServiceRegistry() *ServiceRegistry {
	return &ServiceRegistry{
		services: make(map[ServiceKey]any),
	}
}

// SetReplaceMode toggles whether Register silently replaces existing keys.
// Used during RetryInit so modules can re-register their services without panicking.
func (r *ServiceRegistry) SetReplaceMode(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replaceMode = on
}

// Register stores a service under the given key.
// Panics if the key is already registered (catches wiring bugs at startup),
// unless replace mode is enabled (used during module retry-init).
func (r *ServiceRegistry) Register(key ServiceKey, svc any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.services[key]; exists {
		if r.replaceMode {
			r.services[key] = svc
			return
		}
		panic(fmt.Sprintf("module: service %q already registered", key))
	}
	r.services[key] = svc
}

// Get retrieves a service by key. Returns nil if not registered.
// Consumer modules should handle nil gracefully (feature degradation).
func (r *ServiceRegistry) Get(key ServiceKey) any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.services[key]
}

// MustGet retrieves a service by key. Panics if not found.
// Use only for hard dependencies that cannot be degraded.
func (r *ServiceRegistry) MustGet(key ServiceKey) any {
	svc := r.Get(key)
	if svc == nil {
		panic(fmt.Sprintf("module: required service %q not registered", key))
	}
	return svc
}

// GetTyped retrieves a service and asserts it to type T.
// Returns the zero value and false if the service is not registered or has the wrong type.
func GetTyped[T any](r *ServiceRegistry, key ServiceKey) (T, bool) {
	svc := r.Get(key)
	if svc == nil {
		var zero T
		return zero, false
	}
	typed, ok := svc.(T)
	return typed, ok
}

// MustGetTyped retrieves a service and asserts it to type T.
// Panics if the service is not registered or has the wrong type.
func MustGetTyped[T any](r *ServiceRegistry, key ServiceKey) T {
	svc := r.MustGet(key)
	typed, ok := svc.(T)
	if !ok {
		panic(fmt.Sprintf("module: service %q has wrong type: got %T", key, svc))
	}
	return typed
}

// ServiceCRMActivitySink is the crm addon's iface.CRMActivitySink —
// records a billing event (payment failed, subscription suspended, manual
// payment required) against an existing CRM person so someone can follow
// up. Consumed by: subscriptions' billing-lifecycle notifier. Optional
// from the consumer's side: a nil result means crm is absent/disabled, in
// which case the notification is skipped.
const (
	ServiceCRMActivitySink ServiceKey = "crm.activity_sink"
)

// ModuleStatusReader reports whether a module is currently started. It is the
// narrow view of *ModuleRegistry registered under ServiceModuleStatus.
type ModuleStatusReader interface {
	IsStarted(name string) bool
}
