package authz

import (
	"github.com/orkestra/backend/internal/core/authz/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. A tenant's custom roles carry
// its id (system roles carry ""). Its bindings already go on archive and
// purge through the post-delete hook this module registers in Init; they are
// listed here too because that hook gets an empty tenant id when the tenant
// row cannot be read, and then removes nothing.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollRoles, Field: "tenantId"},
			{Collection: repository.CollBindings, Field: "tenantId"},
			{Collection: repository.CollOperatorRoles, Field: "tenantId"},
			{Collection: repository.CollClientRoles, Field: "tenantId"},
		},
		Exempt: map[string]string{
			repository.CollPermissions: "platform permission catalog, no tenant data",
		},
	}
}
