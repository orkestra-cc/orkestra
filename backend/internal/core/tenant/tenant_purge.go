package tenant

import (
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. The purge transaction already
// drops memberships and closure rows (cascadeTenantData, also on archive);
// the hook adds the pending invites and the entitlements, which only a purge
// erases.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollInvites, Field: "tenantId"},
			{Collection: repository.CollEntitlements, Field: "tenantUUID"},
		},
		Exempt: map[string]string{
			repository.CollTenants:           "the purged row is the durable record of the purge (status purged, purgedAt), read by PurgedTenantIDLister",
			repository.CollMemberships:       "deleted by cascadeTenantData inside the purge transaction",
			repository.CollAncestors:         "deleted by cascadeTenantData inside the purge transaction",
			repository.CollDefaults:          "platform pointer; purging the default tenant is refused before anything runs",
			repository.CollProvisioningLocks: "platform-wide, no tenant data",
		},
	}
}
