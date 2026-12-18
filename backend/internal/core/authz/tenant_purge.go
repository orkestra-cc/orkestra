package authz

import (
	"github.com/orkestra/backend/internal/core/authz/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. A tenant's custom roles carry
// its id (system roles carry ""). Its bindings already go on archive and
// purge through the post-delete hook this module registers in Init; they are
// listed here too because that hook gets an empty tenant id when the tenant
// row cannot be read, and then removes nothing. Only in that case can a
// binding be left for this hook: while the user it binds, or the operator
// who granted it, is under legal hold (or the holds cannot be read) no authz
// row of the tenant is deleted and the hook fails. Roles name no user.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollRoles, Field: "tenantId"},
			{Collection: repository.CollBindings, Field: "tenantId"},
			{Collection: repository.CollOperatorRoles, Field: "tenantId"},
			{Collection: repository.CollClientRoles, Field: "tenantId"},
		},
		LegalHoldOwners: []module.PurgeTarget{
			{Collection: repository.CollBindings, Field: "userUUID"},
			{Collection: repository.CollBindings, Field: "grantedBy"},
		},
		HoldFree: map[string]string{
			repository.CollRoles:         "custom roles: names and permissions, no user",
			repository.CollOperatorRoles: "operator role catalog: names and permissions, no user",
			repository.CollClientRoles:   "client role catalog: names and permissions, no user",
		},
		Exempt: map[string]string{
			repository.CollPermissions: "platform permission catalog, no tenant data",
		},
	}
}
