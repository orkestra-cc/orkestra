// Package compliance is the platform audit-log + DSR foundation. It owns the
// append-only audit_events collection, registers iface.AuditSink so every
// other module can emit events without importing this package, drives the
// GDPR DSR pipeline over the iface.PIIProducerRegistry, mints per-tenant KMS
// keys for crypto-shred, and serves the platform-admin + self-service
// surfaces.
//
// ADR-0009: re-homed from the (ADR-0006-removed) optional addon to a CORE
// module — the personal data DSR acts on is core-owned (user/auth/tenant),
// so the compliance plane ships always-on. Keep the audit write path lean —
// consumers call Emit from hot paths.
package compliance

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	authServices "github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/core/compliance/handlers"
	"github.com/orkestra/backend/internal/core/compliance/models"
	"github.com/orkestra/backend/internal/core/compliance/repository"
	"github.com/orkestra/backend/internal/core/compliance/services"
	tenantServices "github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/jobs"
	"github.com/orkestra/backend/pkg/sdk/metrics"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// Module wires the audit sink, DSR pipeline, SOC2 evidence, and
// admin/me handlers.
type Module struct {
	module.BaseModule
	sink          *services.AuditSink
	admin         *handlers.AdminHandler
	me            *handlers.MeHandler
	soc2          *handlers.SOC2Handler
	legalHold     *handlers.LegalHoldHandler
	legalHoldSvc  *services.LegalHoldService
	dsrExport     *handlers.DSRExportHandler
	dsrExportSvc  *services.DSRExportService
	dsrPreview    *handlers.DSRPreviewHandler
	retention     *handlers.RetentionHandler
	retentionSvc  *services.RetentionService
	erasureRetry  *services.ErasureRetryWorker
	erasureReq    *handlers.ErasureRequestHandler
	policySvc     *services.PolicyService
	policyAdmin   *services.PolicyAdminService
	policyHandler *handlers.PolicyHandler
	tenantPolicy  *handlers.TenantPolicyHandler
	stopCh        chan struct{}
	logger        *slog.Logger
}

// NewModule returns an unwired module; Init constructs the sink.
func NewModule() *Module { return &Module{} }

func (m *Module) Name() string        { return "compliance" }
func (m *Module) DisplayName() string { return "Compliance (Audit + DSR)" }
func (m *Module) Description() string {
	return "Platform compliance plane: append-only audit log consumed by every module, GDPR DSR pipeline (right-of-access export + right-to-erasure), per-tenant KMS crypto-shred, and SOC2 evidence."
}

// Bounds of min_retention_years.
var (
	minRetentionYearsMin = 0
	minRetentionYearsMax = 30

	exportRetentionDaysMin = 1
	exportRetentionDaysMax = 365

	erasureRequiredApprovalsMin = 1
	erasureRequiredApprovalsMax = 5
)

// ConfigSchema gates optional sub-features. SOC2 evidence is off by default —
// most deployments don't pursue SOC2, so the evidence page + API stay dormant
// unless explicitly enabled. The audit log + GDPR DSR pipeline are always on
// (the core reason this module is core).
func (m *Module) ConfigSchema() []module.ConfigField {
	return []module.ConfigField{
		{Key: "soc2_enabled", Label: "SOC2 evidence", Group: "soc2", Description: "Expose the SOC2 evidence admin page and API. Off by default — enable only for deployments pursuing SOC2 certification.", Type: module.FieldBool, Default: "false", EnvVar: "COMPLIANCE_SOC2_ENABLED"},
		{Key: "auto_cleanup_enabled", Label: "Retention auto-cleanup", Group: "retention", Description: "Run a daily job that hard-deletes anonymized user tombstones past the retention window. OFF by default — this is irreversible bulk deletion.", Type: module.FieldBool, Default: "false", EnvVar: "COMPLIANCE_AUTO_CLEANUP_ENABLED"},
		// Gated: retention_years only takes effect while auto-cleanup is on (the
		// reaper reads the two together), so hide it until then.
		{Key: "retention_years", Label: "Retention years", Group: "retention", Description: "Years an anonymized tombstone is kept before auto-cleanup may hard-delete it.", Type: module.FieldInt, Default: "5", EnvVar: "COMPLIANCE_RETENTION_YEARS",
			DependsOn: []module.FieldCondition{{Key: "auto_cleanup_enabled", In: []string{"true"}}}},
		// NOT gated: export_retention_days governs how long a stored DSR export
		// stays downloadable. It stays ungated because that TTL is independent
		// of the cleanup job — it must stay visible whether or not auto-cleanup
		// is on.
		{Key: "export_retention_days", Label: "Export retention (days)", Group: "retention", Description: "Days a generated DSR export stays downloadable before it expires.", Type: module.FieldInt, Default: "30", Min: &exportRetentionDaysMin, Max: &exportRetentionDaysMax, EnvVar: "COMPLIANCE_EXPORT_RETENTION_DAYS"},
		{Key: "min_retention_years", Label: "Minimum retention (years)", Group: "retention", Description: "Years after an account was created before it can be hard-deleted. A hard delete earlier is refused with the date it becomes possible; anonymize is not affected, and producers can require longer. 0 turns the platform floor off.", Type: module.FieldInt, Default: "0", Min: &minRetentionYearsMin, Max: &minRetentionYearsMax, EnvVar: "COMPLIANCE_MIN_RETENTION_YEARS"},
		{Key: "erasure_required_approvals", Label: "Erasure approvals", Group: "retention", Description: "Distinct operators that must approve an erasure request before it runs; the operator who executes it counts as one and the data subject never counts. Read when a request is created. 1 keeps a single operator enough.", Type: module.FieldInt, Default: "1", Min: &erasureRequiredApprovalsMin, Max: &erasureRequiredApprovalsMax, EnvVar: "COMPLIANCE_ERASURE_REQUIRED_APPROVALS"},
		// Four eyes (compliance spec §1.5): a policy change with warnings
		// waits for a second operator. Turning it off is itself a module
		// config change, audited by the SDK module admin handler.
		{Key: "four_eyes_enabled", Label: "Four-eyes approval", Group: "policy", Description: "A compliance policy change with warnings (less restrictive, longer retention, full IPs, overdue review) waits for the approval of a second operator.", Type: module.FieldBool, Default: "true", EnvVar: "COMPLIANCE_FOUR_EYES_ENABLED"},
	}
}

// ConfigGroups puts the compliance settings on the full-page rail. SOC2
// evidence (off unless pursuing certification) is its own group; the retention
// auto-cleanup window and the DSR-export download TTL share "Retention & DSR".
// The policy group holds the four-eyes switch.
func (m *Module) ConfigGroups() []module.ConfigGroup {
	return []module.ConfigGroup{
		{Key: "soc2", Label: "SOC2 evidence", Order: 1,
			Description: "The SOC2 evidence page and API, off unless you pursue certification."},
		{Key: "retention", Label: "Retention & DSR", Order: 2,
			Description: "How long anonymized tombstones, generated DSR exports and accounts before a hard delete are kept, and how many operators approve an erasure."},
		{Key: "policy", Label: "Policy engine", Order: 3,
			Description: "How changes to the compliance policies are approved."},
	}
}

// Category is inherited from BaseModule (CategoryCore): the compliance plane
// is always-on per ADR-0009 — no enable/disable, Init failure is fatal.

// Dependencies: user/auth/tenant are core and hold the personal data the DSR
// pipeline erases/exports; listing them forces the topological sort to run
// their Init (which registers the PII producers + concrete services) before
// this module resolves the registry and pushes the audit sink in.
func (m *Module) Dependencies() []string {
	return []string{"user", "auth", "tenant"}
}

// ProvidedServices publishes the sink under a stable key so every consumer
// can resolve it with module.GetTyped.
func (m *Module) ProvidedServices() []module.ServiceKey {
	return []module.ServiceKey{module.ServiceAuditSink, module.ServiceCompliancePolicy, module.ServiceLegalHoldChecker}
}

// NavItems surfaces the admin-only compliance pages in the sidebar. Both
// entries are gated on administrator — the underlying APIs additionally
// require the system.compliance.audit.read permission, which super_admin /
// administrator / developer inherit via the system-role seed.
func (m *Module) NavItems() []module.NavItemSpec {
	return []module.NavItemSpec{
		{Realm: "platform", Tier: "internal", Name: "Compliance", Icon: "shield-halved", Path: "/admin/compliance", MinRole: "administrator", Active: true},
		// SOC2 page is emitted unconditionally but gated on the
		// compliance.soc2_enabled config flag, evaluated per request by the
		// navigation filter — so toggling it at /admin/modules surfaces (or
		// hides) the link on the next nav fetch without a restart. NavItems()
		// runs before Init, so it can't read the resolved flag itself.
		{Realm: "platform", Tier: "internal", Name: "SOC2 Evidence", Icon: "shield-alt", Path: "/admin/compliance/soc2", MinRole: "administrator", Active: true, RequiresConfig: "soc2_enabled"},
	}
}

// Permissions contributes the system-level read gate used by the admin
// handler. Marked System:true so super_admin / administrator / developer
// inherit it automatically from authz role seeding.
func (m *Module) Permissions() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{
			Key:         "system.compliance.audit.read",
			Module:      "compliance",
			Description: "Read the platform audit event trail, DSR status, and legal holds",
			System:      true,
		},
		{
			Key:         "system.compliance.legalhold.manage",
			Module:      "compliance",
			Description: "Place and release legal holds that block GDPR erasure",
			System:      true,
		},
		{
			Key:         "system.compliance.dsr.manage",
			Module:      "compliance",
			Description: "Open, approve, execute or reject right-to-erasure requests on behalf of data subjects",
			System:      true,
		},
		{
			Key:         "system.compliance.policy.read",
			Module:      "compliance",
			Description: "Read compliance policies, their versions, tenant assignments and change requests",
			System:      true,
		},
		{
			Key:         "system.compliance.policy.manage",
			Module:      "compliance",
			Description: "Create, change, delete and assign compliance policies; approve or reject change requests",
			System:      true,
		},
	}
}

// Collections declares the audit_events collection. Indexes are tuned for
// the admin list (tenant+timestamp desc, actor+timestamp desc, action
// prefix scans) plus a TTL on timestamp that enforces the default
// retention window (2 years).
func (m *Module) Collections() []module.CollectionSpec {
	return []module.CollectionSpec{
		{Name: models.AuditEventsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{OrderedKeys: []module.IndexKey{
				{Field: "tenantId", Direction: 1},
				{Field: "timestamp", Direction: -1},
			}},
			{OrderedKeys: []module.IndexKey{
				{Field: "actorUserId", Direction: 1},
				{Field: "timestamp", Direction: -1},
			}},
			{OrderedKeys: []module.IndexKey{
				{Field: "action", Direction: 1},
				{Field: "timestamp", Direction: -1},
			}},
			{Keys: map[string]int{"resourceType": 1, "resourceId": 1}},
			// Retention: 2 years. SOC2 auditors typically require 1 year;
			// GDPR lets us keep audit logs as long as there is a legitimate
			// interest. Two years covers both without forcing per-tenant
			// retention config in this phase.
			{Keys: map[string]int{"timestamp": 1}, TTL: 2 * 365 * 24 * time.Hour},
		}},
		{Name: models.KMSKeysCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{Keys: map[string]int{"tenantUuid": 1}, Unique: true},
		}},
		{Name: models.LegalHoldsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{OrderedKeys: []module.IndexKey{
				{Field: "userUuid", Direction: 1},
				{Field: "active", Direction: 1},
			}},
			// ExpireDue finds due holds by (active, expiresAt).
			{OrderedKeys: []module.IndexKey{
				{Field: "active", Direction: 1},
				{Field: "expiresAt", Direction: 1},
			}},
		}},
		{Name: models.DSRExportsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{Keys: map[string]int{"userUuid": 1}},
			{Keys: map[string]int{"expiresAt": 1}},
		}},
		{Name: models.DSRExportErasuresCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"userUuid": 1}, Unique: true},
		}},
		{Name: models.ErasureRequestsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{OrderedKeys: []module.IndexKey{
				{Field: "status", Direction: 1},
				{Field: "requestedAt", Direction: -1},
			}},
			// The list's stable order (requestedAt desc, uuid desc), for the
			// cursor paging of any status filter.
			{OrderedKeys: []module.IndexKey{
				{Field: "requestedAt", Direction: -1},
				{Field: "uuid", Direction: -1},
			}},
			{OrderedKeys: []module.IndexKey{
				{Field: "status", Direction: 1},
				{Field: "nextAttemptAt", Direction: 1},
			}},
			{OrderedKeys: []module.IndexKey{
				{Field: "userUuid", Direction: 1},
				{Field: "status", Direction: 1},
			}},
			// One incomplete retention request per subject: two replicas
			// running retention at once cannot both record and run one.
			{OrderedKeys: []module.IndexKey{{Field: "userUuid", Direction: 1}}, Unique: true,
				PartialFilter: models.ActiveRetentionErasurePartialFilter()},
			// One pending admin-opened request per subject: two operators
			// opening one at once cannot both insert (compound with source so
			// the index name differs from the retention one).
			{OrderedKeys: []module.IndexKey{{Field: "userUuid", Direction: 1}, {Field: "source", Direction: 1}}, Unique: true,
				PartialFilter: models.PendingAdminErasurePartialFilter()},
		}},
		// Policy engine (compliance spec §1.1). Platform state managed by
		// Tier-1 operators; the partial unique index enforces a single
		// platform policy even under concurrent first boots.
		{Name: models.PoliciesCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{Keys: map[string]int{"name": 1}, Unique: true},
			{Keys: map[string]int{"isPlatformDefault": 1}, Unique: true,
				PartialFilter: map[string]any{"isPlatformDefault": true}},
		}},
		{Name: models.PolicyVersionsCollection, Indexes: []module.IndexSpec{
			{OrderedKeys: []module.IndexKey{
				{Field: "policyUuid", Direction: 1},
				{Field: "version", Direction: 1},
			}, Unique: true},
			{Keys: map[string]int{"changedAt": 1}},
		}},
		{Name: models.PolicyAssignmentsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"tenantId": 1}, Unique: true},
			{Keys: map[string]int{"policyUuid": 1}},
		}},
		{Name: models.PolicyAssignmentHistoryCollection, Indexes: []module.IndexSpec{
			{OrderedKeys: []module.IndexKey{
				{Field: "tenantId", Direction: 1},
				{Field: "changedAt", Direction: -1},
			}},
			{Keys: map[string]int{"changedAt": 1}},
		}},
		{Name: models.PolicyChangeRequestsCollection, Indexes: []module.IndexSpec{
			{Keys: map[string]int{"uuid": 1}, Unique: true},
			{OrderedKeys: []module.IndexKey{
				{Field: "status", Direction: 1},
				{Field: "requestedAt", Direction: -1},
			}},
		}},
	}
}

// Init constructs the repository, the sink, the DSR service, the KMS
// provider, and the handlers, then registers everything in the service
// registry and pushes setters into consumer services that accept
// post-init wiring.
func (m *Module) Init(deps *module.Dependencies) error {
	repo := repository.New(deps.DB)
	m.sink = services.NewSink(repo, deps.Logger)
	m.admin = handlers.New(repo)
	m.logger = deps.Logger

	sink := iface.AuditSink(m.sink)

	// Policy engine (compliance spec §1–§2). The platform policy is created
	// on first boot and the first snapshot is loaded before main.go swaps
	// this resolver into the log and span masking.
	policyRepo := repository.NewPolicyRepo(deps.DB)
	m.policySvc = services.NewPolicyService(policyRepo, deps.Logger)
	m.policySvc.SetSnapshotAgeHook(metrics.Default().SetCompliancePolicySnapshotAge)
	tenants, _ := module.GetTyped[iface.TenantProvider](deps.Services, module.ServiceTenantProvider)
	fourEyes := func(context.Context) bool {
		return deps.GetConfigBool("compliance", "four_eyes_enabled", true)
	}
	m.policyAdmin = services.NewPolicyAdminService(policyRepo, m.policySvc, tenants, sink, fourEyes, deps.Logger)
	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelBoot()
	if err := m.policyAdmin.EnsurePlatformPolicy(bootCtx); err != nil {
		return fmt.Errorf("compliance: create the platform policy: %w", err)
	}
	if err := m.policySvc.Refresh(bootCtx); err != nil {
		deps.Logger.Warn("compliance: first policy snapshot failed, static defaults until the next refresh",
			slog.String("error", err.Error()))
	}
	deps.Services.Register(module.ServiceCompliancePolicy, iface.CompliancePolicyProvider(m.policySvc))
	m.policyHandler = handlers.NewPolicyHandler(m.policyAdmin, m.policySvc)
	m.tenantPolicy = handlers.NewTenantPolicyHandler(m.policySvc)

	// KMS provider — per-tenant envelope encryption + crypto-shred on
	// purge. Boots lazily: if the master key env is missing the provider
	// is absent and the tenant service runs without crypto-shred (dev
	// deployments that opt out). A future AWS KMS provider swaps in here.
	kmsRepo := repository.NewKMSKeyRepo(deps.DB)
	if kms, err := services.NewLocalKMS(kmsRepo); err == nil {
		publishKMSProvider(deps.Services, kms)
	} else {
		deps.Logger.Warn("compliance: KMS provider disabled — ORKESTRA_KMS_MASTER_KEY missing or invalid",
			slog.String("error", err.Error()),
		)
	}

	// Legal-hold subsystem — gates DSR erasure (and, later, retention
	// auto-cleanup) for subjects under an active litigation/investigation hold.
	legalHoldSvc := services.NewLegalHoldService(repository.NewLegalHoldRepo(deps.DB))
	legalHoldSvc.SetAuditSink(sink)
	m.legalHoldSvc = legalHoldSvc
	publishLegalHoldChecker(deps.Services, legalHoldSvc)
	m.legalHold = handlers.NewLegalHoldHandler(legalHoldSvc)

	// DSR pipeline — drives every registered PII producer. The registry is
	// pre-created in main.go before InitAll, so by the time this core module
	// inits (after user/auth/tenant) the producers are registered.
	if reg, ok := module.GetTyped[*iface.PIIProducerRegistry](deps.Services, module.ServicePIIProducerRegistry); ok {
		erasureRepoForExports := repository.NewErasureRequestRepo(deps.DB)
		dsrSvc := services.NewDSRService(reg, sink, deps.Logger)
		dsrSvc.SetLegalHoldChecker(legalHoldSvc)
		dsrSvc.SetSubjectLookup(services.NewSubjectLookup(deps.DB))
		// Stored exports: operator-generated exports kept as expiring blobs.
		// Without object storage the store is nil and creating one answers 503.
		var exportStore iface.ObjectStore
		if provider, ok := module.GetTyped[iface.ObjectStoreProvider](deps.Services, module.ServiceObjectStoreProvider); ok {
			if st, err := provider.Bucket(services.DSRExportBucket); err == nil {
				exportStore = st
			} else {
				deps.Logger.Warn("compliance: DSR export bucket unavailable", slog.String("error", err.Error()))
			}
		}
		m.dsrExportSvc = services.NewDSRExportService(repository.NewDSRExportRepo(deps.DB), dsrSvc, exportStore, sink, func() int {
			return deps.GetConfigInt("compliance", "export_retention_days", 30)
		}, deps.Logger)
		m.dsrExportSvc.SetErasureGuard(repository.NewDSRExportErasureRepo(deps.DB), func(ctx context.Context, u string) (bool, error) {
			return erasureRepoForExports.HasIncomplete(ctx, u)
		})
		m.dsrExport = handlers.NewDSRExportHandler(m.dsrExportSvc)
		reg.Register(services.NewDSRExportProducer(m.dsrExportSvc))

		// Minimum-retention gate on hard delete: a platform floor from the
		// account's creation (min_retention_years, read fresh) plus the
		// obligations producers report. Anonymize is not gated.
		retentionGate := services.NewRetentionGate(deps.DB, reg, func() int {
			return deps.GetConfigInt("compliance", "min_retention_years", 0)
		})
		retentionGate.SetLogger(deps.Logger)
		dsrSvc.SetRetentionGate(retentionGate)

		// Mediated right-to-erasure workflow — subjects lodge a request, an
		// operator reviews and executes (running the DSR erase) or rejects it.
		// Every erasure (operator, self-service, retention) is a durable
		// request kept incomplete until every producer is done; the retry
		// worker, launched by Start(), finishes the ones that are not.
		erasureReqSvc := services.NewErasureRequestService(erasureRepoForExports, dsrSvc, sink, deps.Logger)
		erasureReqSvc.SetRequiredApprovals(func(context.Context) int {
			return deps.GetConfigInt("compliance", "erasure_required_approvals", 1)
		})
		m.dsrPreview = handlers.NewDSRPreviewHandler(services.NewDSRPreviewService(dsrSvc, legalHoldSvc, erasureReqSvc, sink, deps.Logger))
		m.me = handlers.NewMeHandler(dsrSvc, erasureReqSvc)
		m.erasureReq = handlers.NewErasureRequestHandler(erasureReqSvc)
		m.erasureRetry = services.NewErasureRetryWorker(erasureReqSvc, deps.Logger)

		// Retention auto-cleanup — reaps anonymized user tombstones past the
		// window through the erasure workflow (so the legal-hold gate applies). Off by
		// default; the daily ticker is launched by Start() only when enabled.
		retentionCfg := func() services.RetentionConfig {
			return services.RetentionConfig{
				Enabled: deps.GetConfigBool("compliance", "auto_cleanup_enabled", false),
				Years:   deps.GetConfigInt("compliance", "retention_years", 5),
			}
		}
		m.retentionSvc = services.NewRetentionService(deps.DB, erasureReqSvc, deps.Logger, retentionCfg)
		m.retention = handlers.NewRetentionHandler(m.retentionSvc)
	}

	// SOC2 evidence — gated behind compliance.soc2_enabled (default false):
	// SOC2 isn't pursued by every deployment. The handler + route are wired
	// unconditionally so the toggle works at runtime (no restart); the gate is
	// enforced per request via the soc2Enabled closure (and the nav link is
	// gated the same way via NavItemSpec.RequiresConfig). Reads from users,
	// mfa factors, audit events, kms keys (read-only aggregation).
	soc2Enabled := func(context.Context) bool {
		return deps.GetConfigBool("compliance", "soc2_enabled", false)
	}
	m.soc2 = handlers.NewSOC2Handler(services.NewSOC2EvidenceService(deps.DB), soc2Enabled)

	publishAuditSink(deps.Services, sink)

	deps.Logger.Info("Compliance module initialized — audit sink ready")
	return nil
}

// publishKMSProvider registers the provider and pushes it into every core
// consumer that opted in through iface.KMSProviderSetter. The llm gateway
// (ADR-0022) seals credentials with it; absent consumers are skipped
// because module sets vary by fork.
func publishKMSProvider(registry *module.ServiceRegistry, kms iface.KMSProvider) {
	registry.Register(module.ServiceKMSProvider, kms)
	if ts, ok := module.GetTyped[*tenantServices.Service](registry, module.ServiceTenantService); ok {
		ts.SetKMSProvider(kms)
	}
	if gw, ok := module.GetTyped[iface.KMSProviderSetter](registry, module.ServiceLLMGateway); ok {
		gw.SetKMSProvider(kms)
	}
}

// publishLegalHoldChecker exposes the legal-hold query to other modules (a
// tenant purge, a scheduled deletion) so they can skip held subjects.
func publishLegalHoldChecker(registry *module.ServiceRegistry, checker iface.LegalHoldChecker) {
	registry.Register(module.ServiceLegalHoldChecker, checker)
}

// publishAuditSink makes the sink visible only after every fallible Init step
// has succeeded, then pushes the same instance into known core consumers.
// Missing consumers are ignored because module dependencies can vary by fork.
func publishAuditSink(registry *module.ServiceRegistry, sink iface.AuditSink) {
	registry.Register(module.ServiceAuditSink, sink)
	if authAudit, ok := module.GetTyped[iface.AuditSinkSetter](registry, module.ServiceAuthService); ok {
		authAudit.SetAuditSink(sink)
	}
	if pa, ok := module.GetTyped[*authServices.PasswordAuthService](registry, module.ServicePasswordAuthService); ok {
		pa.SetAuditSink(sink)
	}
	if ts, ok := module.GetTyped[*tenantServices.Service](registry, module.ServiceTenantService); ok {
		ts.SetAuditSink(sink)
	}
	// Role and binding writes (authz.role.*, authz.binding.*).
	if as, ok := module.GetTyped[iface.AuditSinkSetter](registry, module.ServiceAuthzService); ok {
		as.SetAuditSink(sink)
	}
	if gw, ok := module.GetTyped[iface.AuditSinkSetter](registry, module.ServiceLLMGateway); ok {
		gw.SetAuditSink(sink)
	}
	if rs, ok := module.GetTyped[iface.AuditSinkSetter](registry, module.ServiceRetrieval); ok {
		rs.SetAuditSink(sink)
	}
}

// Jobs declares the background jobs of the jobs framework: the hourly legal
// hold expiry (key compliance.legal_hold_expiry) and the hourly cleanup of
// expired stored DSR exports (compliance.dsr_exports_cleanup). Collected after Init, so the
// closures see the services Init built.
func (m *Module) Jobs() []jobs.Definition {
	return []jobs.Definition{{
		Name:        "legal_hold_expiry",
		Title:       "Legal hold expiry",
		Description: "Releases legal holds whose expiry date has passed and audits each release. A hold stops blocking erasure at its expiry even before this job runs.",
		Schedule:    jobs.Every(time.Hour),
		Timeout:     5 * time.Minute,
		Run: func(ctx context.Context, run *jobs.Run) error {
			if m.legalHoldSvc == nil {
				return nil
			}
			return services.RunLegalHoldExpiry(m.legalHoldSvc)(ctx, run)
		},
	}, {
		Name:        "dsr_exports_cleanup",
		Title:       "DSR export cleanup",
		Description: "Deletes stored DSR exports past their expiry, object and record. An expired export is refused for download even before this job runs.",
		Schedule:    jobs.Every(time.Hour),
		Timeout:     10 * time.Minute,
		Run: func(ctx context.Context, run *jobs.Run) error {
			if m.dsrExportSvc == nil {
				return nil
			}
			return services.RunDSRExportsCleanup(m.dsrExportSvc)(ctx, run)
		},
	}}
}

// Start launches the background loops: the policy snapshot refresh (every
// 5 s), the change-request expiry (hourly) and the retention auto-cleanup
// ticker (which re-reads its enable flag every run), plus the erasure retry
// worker (every minute) that finishes incomplete erasure requests.
func (m *Module) Start(ctx context.Context) error {
	m.stopCh = make(chan struct{})
	if m.policySvc != nil {
		go m.policySvc.Loop(ctx, m.stopCh)
	}
	if m.policyAdmin != nil {
		go m.policyAdmin.ExpiryLoop(ctx, m.stopCh)
	}
	if m.retentionSvc != nil {
		go m.retentionSvc.Loop(ctx, m.stopCh)
	}
	if m.erasureRetry != nil {
		go m.erasureRetry.Loop(ctx, m.stopCh)
	}
	return nil
}

// Stop halts the background loops (policy refresh, expiry, retention, erasure
// retry) on module disable / host shutdown by closing stopCh.
func (m *Module) Stop(_ context.Context) error {
	if m.stopCh != nil {
		close(m.stopCh)
		m.stopCh = nil
	}
	return nil
}

// RegisterRoutes mounts three groups on the operator (Tier-1) surface:
// audit + SOC2 admin reads behind the system-level permission, and DSR
// self-service endpoints behind RequireGlobal (any authenticated user can
// export / erase their own data).
func (m *Module) RegisterRoutes(ri *module.RouteInfo) {
	// Admin reads — audit events, SOC2 (when enabled), legal-hold list —
	// gated by the audit read permission.
	if m.admin != nil || m.soc2 != nil || m.legalHold != nil || m.retention != nil || m.erasureReq != nil || m.dsrExport != nil || m.dsrPreview != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.audit.read"))
			api := humachi.New(r, ri.APIConfig)
			if m.admin != nil {
				handlers.Register(api, m.admin)
			}
			if m.soc2 != nil {
				handlers.RegisterSOC2Routes(api, m.soc2)
			}
			if m.legalHold != nil {
				handlers.RegisterLegalHoldReadRoutes(api, m.legalHold)
			}
			if m.retention != nil {
				handlers.RegisterRetentionRoutes(api, m.retention)
			}
			if m.erasureReq != nil {
				handlers.RegisterErasureRequestAdminReadRoutes(api, m.erasureReq)
			}
			if m.dsrExport != nil {
				handlers.RegisterDSRExportReadRoutes(api, m.dsrExport)
			}
			if m.dsrPreview != nil {
				handlers.RegisterDSRPreviewRoutes(api, m.dsrPreview)
			}
		})
	}
	// Legal-hold writes change erasure eligibility — gated by the manage
	// permission + a fresh step-up.
	if m.legalHold != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.legalhold.manage"))
			r.Use(ri.Operator.AuthMW.RequireStepUp(5 * time.Minute))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterLegalHoldWriteRoutes(api, m.legalHold)
		})
	}
	// Erasure-request execute/reject change/destroy data — gated by the
	// dsr.manage permission + a fresh step-up.
	if m.erasureReq != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.dsr.manage"))
			r.Use(ri.Operator.AuthMW.RequireStepUp(5 * time.Minute))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterErasureRequestAdminWriteRoutes(api, m.erasureReq)
		})
	}
	// Generating and downloading a subject's export hands out personal data —
	// dsr.manage + a fresh step-up.
	if m.dsrExport != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.dsr.manage"))
			r.Use(ri.Operator.AuthMW.RequireStepUp(5 * time.Minute))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterDSRExportWriteRoutes(api, m.dsrExport)
		})
	}
	// Policy engine (compliance spec §7) — Tier-1 operator. Reads (and the
	// validate POSTs, which change nothing) need policy.read; writes need
	// policy.manage plus a fresh step-up.
	if m.policyHandler != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.policy.read"))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterPolicyReadRoutes(api, m.policyHandler)
		})
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireSystemPermission("system.compliance.policy.manage"))
			r.Use(ri.Operator.AuthMW.RequireStepUp(5 * time.Minute))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterPolicyWriteRoutes(api, m.policyHandler)
		})
	}
	// Tier-2 client: a read-only summary of its own tenant's policy.
	if m.tenantPolicy != nil && ri.Client != nil && ri.Client.ProtectedRouter != nil {
		ri.Client.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Client.AuthMW.RequirePermission("tenant.read"))
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterTenantPolicyRoutes(api, m.tenantPolicy)
		})
	}
	if m.me != nil {
		ri.Operator.ProtectedRouter.Group(func(r chi.Router) {
			r.Use(ri.Operator.AuthMW.RequireGlobal())
			api := humachi.New(r, ri.APIConfig)
			handlers.RegisterMeRoutes(api, m.me)
			if m.erasureReq != nil {
				handlers.RegisterErasureRequestClientRoutes(api, m.erasureReq)
			}
		})
	}
}

// Sink exposes the concrete sink for modules that inject it via a setter
// (onboarding, auth, tenant …) — avoids a second registry lookup when the
// compliance module and the consumer live in the same binary.
func (m *Module) Sink() *services.AuditSink { return m.sink }
