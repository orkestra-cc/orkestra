package navigation

import "github.com/orkestra/backend/pkg/sdk/module"

// TenantPurge implements module.HasTenantPurge: the menu overrides are
// platform-wide.
func (m *NavigationModule) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Exempt: map[string]string{
		navOverridesCollection: "platform-wide menu overrides, no tenant data",
	}}
}
