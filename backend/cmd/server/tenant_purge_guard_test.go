package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// purgeCatalogModules builds every module this binary can boot — the core
// modules and the fork's optional catalog — without initializing them.
func purgeCatalogModules() []module.Module {
	var mods []module.Module
	for _, f := range coreModules(&config.Config{}) {
		mods = append(mods, f())
	}
	names := make([]string, 0, len(optionalModules))
	for name := range optionalModules {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		mods = append(mods, optionalModules[name]())
	}
	return mods
}

// TestEveryDeclaredCollectionHasATenantPurgeDecision is the guard against the
// The defect (a tenant purge leaving a module's rows behind): every collection
// a module declares in Collections() must be either deleted by its
// HasTenantPurge declaration or exempted from it with a written reason. A new
// collection — or a new module — that does neither fails here.
func TestEveryDeclaredCollectionHasATenantPurgeDecision(t *testing.T) {
	for _, m := range purgeCatalogModules() {
		declared := map[string]bool{}
		for _, c := range module.CollectionsOf(m) {
			declared[c.Name] = true
		}
		spec := module.TenantPurgeOf(m)
		decided := map[string]string{}
		for _, target := range spec.Delete {
			if target.Collection == "" || target.Field == "" || strings.HasPrefix(target.Field, "$") || strings.ContainsAny(target.Field, ". ") {
				t.Errorf("module %s: invalid purge target %+v", m.Name(), target)
			}
			if prev, dup := decided[target.Collection]; dup {
				t.Errorf("module %s: collection %s is both %s and deleted", m.Name(), target.Collection, prev)
			}
			decided[target.Collection] = "deleted"
		}
		for coll, reason := range spec.Exempt {
			if strings.TrimSpace(reason) == "" {
				t.Errorf("module %s: collection %s is exempt from the tenant purge without a reason", m.Name(), coll)
			}
			if prev, dup := decided[coll]; dup {
				t.Errorf("module %s: collection %s is both %s and exempt", m.Name(), coll, prev)
			}
			decided[coll] = "exempt"
		}
		for coll := range declared {
			if _, ok := decided[coll]; !ok {
				t.Errorf("module %s: collection %s has no tenant purge decision: add it to the module's TenantPurge() Delete list, or to Exempt with the reason it survives a purge", m.Name(), coll)
			}
		}
		for coll := range decided {
			if !declared[coll] {
				t.Errorf("module %s: TenantPurge() names %s, which the module does not declare in Collections()", m.Name(), coll)
			}
		}
	}
}

// TestEveryTenantPurgeFieldIsAnIndexedKey requires every purge target
// (Delete) and legal-hold owner field (LegalHoldOwners) to be a key of one of
// the collection's declared indexes, unless the target says why not
// (PurgeTarget.Unindexed): a misspelt Delete field would make the purge delete
// nothing, a misspelt owner field would let it delete a held person's rows —
// both silently.
func TestEveryTenantPurgeFieldIsAnIndexedKey(t *testing.T) {
	for _, m := range purgeCatalogModules() {
		keys := map[string]map[string]bool{}
		for _, c := range module.CollectionsOf(m) {
			k := map[string]bool{}
			for _, ix := range c.Indexes {
				for f := range ix.Keys {
					k[f] = true
				}
				for _, ok := range ix.OrderedKeys {
					k[ok.Field] = true
				}
			}
			keys[c.Name] = k
		}
		spec := module.TenantPurgeOf(m)
		for _, target := range append(append([]module.PurgeTarget{}, spec.Delete...), spec.LegalHoldOwners...) {
			id := target.Collection + "/" + target.Field
			if keys[target.Collection][target.Field] {
				if target.Unindexed != "" {
					t.Errorf("module %s: %s is indexed now; drop its Unindexed reason", m.Name(), id)
				}
				continue
			}
			if strings.TrimSpace(target.Unindexed) == "" {
				t.Errorf("module %s: purge target %s names a field no declared index carries: check the field name against the model, then state why in Unindexed", m.Name(), id)
			}
		}
	}
}
