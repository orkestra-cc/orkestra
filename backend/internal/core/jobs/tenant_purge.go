package jobs

import (
	"github.com/orkestra/backend/internal/core/jobs/models"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge: scheduler state and run
// history are platform-level and carry no tenant scope.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Exempt: map[string]string{
		models.StatesCollection: "platform-level scheduler state, no tenant scope",
		models.RunsCollection:   "platform-level run history, no tenant scope; trimmed by its retention job",
	}}
}
