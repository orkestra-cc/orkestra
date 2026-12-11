package llm

import (
	"github.com/orkestra/backend/internal/core/llm/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. The tenant's credentials,
// models, grants, linked user accounts and budgets go. The usage ledgers are
// kept: they are cost records with their own retention (90 days and 24
// months), the same as for a live tenant. Tokens held by an external provider
// are not revoked here.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollCredentials, Field: "tenantId"},
			{Collection: repository.CollModels, Field: "tenantId"},
			{Collection: repository.CollGrants, Field: "tenantId"},
			{Collection: repository.CollUserAccounts, Field: "tenantId"},
			{Collection: repository.CollBudgets, Field: "tenantId"},
			{Collection: repository.CollBudgetOutbox, Field: "tenantId"},
		},
		Exempt: map[string]string{
			repository.CollInstallation: "installation-level singleton, no tenant key",
			repository.CollUsage:        "cost ledger kept as for any tenant; deleted by the usage retention job (usage_retention_days)",
			repository.CollUsageMonthly: "monthly cost ledger kept as for any tenant; deleted by its retention job after 24 months",
		},
	}
}
