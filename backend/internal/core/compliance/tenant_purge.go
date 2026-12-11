package compliance

import (
	"github.com/orkestra/backend/internal/core/compliance/models"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. Compliance holds registers
// and evidence, kept on purpose: a purge appends to them and erases none.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Exempt: map[string]string{
		models.AuditEventsCollection:             "append-only audit trail with its own retention (TTL); the purge itself is recorded here",
		models.KMSKeysCollection:                 "the purge crypto-shreds the key material; the row stays as proof the key existed and when it was shredded",
		models.LegalHoldsCollection:              "per-user legal holds, platform-wide evidence",
		models.DSRExportsCollection:              "per-user DSR exports, no tenant key; expire through their cleanup job",
		models.DSRExportErasuresCollection:       "per-user DSR markers, no tenant key",
		models.ErasureRequestsCollection:         "per-user erasure requests, retained evidence",
		models.PoliciesCollection:                "platform policy catalog",
		models.PolicyVersionsCollection:          "immutable platform policy versions",
		models.PolicyAssignmentsCollection:       "policy governance record; an operator unassigns a purged tenant explicitly",
		models.PolicyAssignmentHistoryCollection: "policy change evidence",
		models.PolicyChangeRequestsCollection:    "four-eyes change evidence",
	}}
}
