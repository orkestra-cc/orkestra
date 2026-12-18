package user

import (
	"github.com/orkestra/backend/internal/core/user/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. User rows belong to a person,
// not to a tenant: one operator can work in several tenants. The tenant
// module's post-delete hook evicts an orphaned external owner; the rest is a
// data-subject (DSR) matter.
func (m *UserModule) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Exempt: map[string]string{
		repository.OperatorUsersCollection:   "per-user, no tenant key: operator users outlive a single tenant",
		repository.ClientUsersCollection:     "per-user, no tenant key: an orphaned external owner is evicted by the tenant module's post-delete hook",
		repository.UserPreferencesCollection: "per-user, no tenant key",
	}}
}
