package tenant

import (
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. The purge transaction already
// drops memberships and closure rows (cascadeTenantData, also on archive);
// the hook adds the pending invites and the entitlements, which only a purge
// erases. While the operator who sent one of those invites or granted one of
// those entitlements is under legal hold (or the holds cannot be read)
// neither is deleted and the hook fails; purging the tenant again after the
// release finishes it. Memberships are deleted by the purge transaction
// before any hook runs (and by an archive too); the audit trail keeps who was
// a member, with which role.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollInvites, Field: "tenantId"},
			{Collection: repository.CollEntitlements, Field: "tenantUUID"},
		},
		LegalHoldOwners: []module.PurgeTarget{
			{Collection: repository.CollInvites, Field: "invitedBy"},
			{Collection: repository.CollEntitlements, Field: "grantedBy"},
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
