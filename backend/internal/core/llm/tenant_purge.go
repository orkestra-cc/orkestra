package llm

import (
	"github.com/orkestra/backend/internal/core/llm/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. The tenant's credentials,
// models, grants, linked user accounts and budgets go. The usage ledgers are
// kept: they are cost records with their own retention (90 days and 24
// months), the same as for a live tenant. While a user the tenant's rows name
// — the grantee of an access, the owner of a linked account, a budget
// recipient, or the operator who created, granted or changed a row — is
// under legal hold (or the holds cannot be read) no llm row of the tenant is
// deleted and the hook fails; purging the tenant again after the release
// finishes it. The credential secrets and linked-account tokens of rows kept
// this way are already unreadable: the purge crypto-shreds the tenant's key
// before any hook runs. Tokens held by an external provider are not revoked
// here.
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
		LegalHoldOwners: []module.PurgeTarget{
			{Collection: repository.CollCredentials, Field: "createdBy"},
			{Collection: repository.CollModels, Field: "createdBy"},
			{Collection: repository.CollGrants, Field: "userUuid"},
			{Collection: repository.CollGrants, Field: "grantedBy"},
			{Collection: repository.CollUserAccounts, Field: "userUuid"},
			{Collection: repository.CollBudgets, Field: "notifyExtraUserUuids"},
			{Collection: repository.CollBudgets, Field: "updatedBy"},
			{Collection: repository.CollBudgetOutbox, Field: "deliveredTo"},
		},
		Exempt: map[string]string{
			repository.CollInstallation: "installation-level singleton, no tenant key",
			repository.CollUsage:        "cost ledger kept as for any tenant; deleted by the usage retention job (usage_retention_days)",
			repository.CollUsageMonthly: "monthly cost ledger kept as for any tenant; deleted by its retention job after 24 months",
		},
	}
}
