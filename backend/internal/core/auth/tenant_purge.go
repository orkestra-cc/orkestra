package auth

import (
	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. Every auth collection is keyed
// by user (or platform-wide), none by tenant.
func (m *AuthModule) TenantPurge() module.TenantPurgeSpec {
	const perUser = "per-user, no tenant key"
	return module.TenantPurgeSpec{Exempt: map[string]string{
		models.SecurityEventsCollection:               "per-user security log, no tenant key",
		models.DeviceTrustCollection:                  perUser,
		models.OperatorPINDevicesCollection:           perUser,
		models.ClientPINDevicesCollection:             perUser,
		models.OperatorOAuthProvidersCollection:       perUser,
		models.ClientOAuthProvidersCollection:         perUser,
		models.OperatorRefreshTokensCollection:        perUser,
		models.ClientRefreshTokensCollection:          perUser,
		models.OperatorRefreshTokenFamiliesCollection: perUser,
		models.ClientRefreshTokenFamiliesCollection:   perUser,
		models.OperatorSessionsCollection:             perUser,
		models.ClientSessionsCollection:               perUser,
		models.OperatorEmailTokensCollection:          perUser,
		models.ClientEmailTokensCollection:            perUser,
		models.OperatorMFAFactorsCollection:           perUser,
		models.ClientMFAFactorsCollection:             perUser,
		models.ServiceAccountCredentialsCollection:    "platform service-account credentials, no tenant key",
	}}
}
