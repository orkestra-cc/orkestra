package notification

import (
	"github.com/orkestra/backend/internal/core/notification/models"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. A tenant owns only the
// templates other modules snapshot under its id (ownerTenantId; system
// templates carry none). Suppressions and marketing opt-outs are facts about
// an address that bind every tenant, and are kept by design.
func (m *NotificationModule) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: models.NotificationTemplatesCollection, Field: "ownerTenantId"},
		},
		HoldFree: map[string]string{
			models.NotificationTemplatesCollection: "template texts snapshotted by other modules, no user",
		},
		Exempt: map[string]string{
			models.NotificationMessagesCollection:               "per-recipient delivery log with no tenant key; expires after 90 days (TTL)",
			models.NotificationPreferencesCollection:            "per-user, no tenant key",
			models.NotificationSuppressionsCollection:           "platform-wide, address-keyed: a bounce stops sends from every tenant (tenantId is attribution only)",
			models.NotificationUnsubscribeTokensCollect:         "per-user, no tenant key; expires after 30 days (TTL)",
			models.NotificationOperatorUnsubscribeTokensCollect: "unused placeholder, no tenant key",
			models.NotificationClientUnsubscribeTokensCollect:   "unused placeholder, no tenant key",
			models.NotificationMarketingOptoutsCollection:       "kept by design past erasure: deleting an opt-out would let marketing reach the address again",
			models.DeviceTokensCollection:                       "per-user, no tenant key",
		},
	}
}
