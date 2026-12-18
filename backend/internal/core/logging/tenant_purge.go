package logging

import "github.com/orkestra/backend/pkg/sdk/module"

// TenantPurge implements module.HasTenantPurge: log levels are platform-wide.
func (m *LoggingModule) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Exempt: map[string]string{
		"log_levels": "platform-wide log levels, no tenant data",
	}}
}
