package retrieval

import (
	"github.com/orkestra/backend/internal/core/retrieval/repository"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// TenantPurge implements module.HasTenantPurge. The index and the search log
// are erased by this module's own purge hook (the tenant tombstone and its
// finalizer, with reconciliation); this declaration adds the work queue and
// the build progress of the tenant, which hold ids only.
func (m *Module) TenantPurge() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{
			{Collection: repository.CollOutbox, Field: "tenantId"},
			{Collection: repository.CollTenantProgress, Field: "tenantId"},
		},
		HoldFree: map[string]string{
			repository.CollOutbox:         "work queue of item ids to index, no user",
			repository.CollTenantProgress: "build progress counters, no user",
		},
		Exempt: map[string]string{
			repository.CollCorpusState: "platform-wide corpus state, no tenant key",
			repository.CollErasures:    "erasure tombstones are never deleted: the tenant tombstone keeps the purged tenant out of the index",
			repository.CollSearchLog:   "deleted by the retrieval erasure finalizer the tenant tombstone starts",
		},
	}
}
