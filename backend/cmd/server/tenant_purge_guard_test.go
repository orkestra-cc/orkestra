package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
// (Delete) to be a key of one of the collection's declared indexes, unless
// the target says why not (PurgeTarget.Unindexed): a misspelt Delete field
// would make the purge delete nothing, silently. Legal-hold owner fields are
// checked by TestEveryLegalHoldOwnerFieldIsAModelField instead: most are
// audit fields no index carries, and their read is already bounded by the
// tenant's rows.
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
		for _, target := range spec.Delete {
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

// moduleSourceDir is the directory of the module's package, relative to this
// test's package (cmd/server).
func moduleSourceDir(t *testing.T, m module.Module) string {
	t.Helper()
	typ := reflect.TypeOf(m)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	rel, ok := strings.CutPrefix(typ.PkgPath(), "github.com/orkestra/backend/")
	if !ok {
		t.Fatalf("module %s: package %s is outside the backend module", m.Name(), typ.PkgPath())
	}
	return filepath.Join("..", "..", filepath.FromSlash(rel))
}

var bsonTagRe = regexp.MustCompile(`bson:"([^",]+)`)

// moduleBSONTags returns every bson field name the module's non-test Go
// sources declare, with one place each is declared.
func moduleBSONTags(t *testing.T, m module.Module) map[string]string {
	t.Helper()
	dir := moduleSourceDir(t, m)
	tags := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, mt := range bsonTagRe.FindAllStringSubmatch(line, -1) {
				if _, seen := tags[mt[1]]; !seen {
					tags[mt[1]] = fmt.Sprintf("%s:%d", path, i+1)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("module %s: read the sources: %v", m.Name(), err)
	}
	return tags
}

// TestEveryDeletedCollectionSaysHowItMeetsALegalHold is the guard of decision
// 20 (2026-12-13): every collection a tenant purge deletes either names, in
// LegalHoldOwners, the fields through which its rows name a platform user —
// so a legal hold on that user keeps the module's rows — or states in
// HoldFree why its rows name none. Owner and HoldFree entries name deleted
// collections only.
func TestEveryDeletedCollectionSaysHowItMeetsALegalHold(t *testing.T) {
	for _, m := range purgeCatalogModules() {
		spec := module.TenantPurgeOf(m)
		deleted := map[string]bool{}
		for _, target := range spec.Delete {
			deleted[target.Collection] = true
		}
		owned := map[string]bool{}
		for _, o := range spec.LegalHoldOwners {
			if !deleted[o.Collection] {
				t.Errorf("module %s: legal hold owner %s/%s names a collection the purge does not delete", m.Name(), o.Collection, o.Field)
			}
			if o.Unindexed != "" {
				t.Errorf("module %s: legal hold owner %s/%s carries an Unindexed reason, which means nothing for an owner field", m.Name(), o.Collection, o.Field)
			}
			owned[o.Collection] = true
		}
		for coll, reason := range spec.HoldFree {
			if !deleted[coll] {
				t.Errorf("module %s: HoldFree names %s, which the purge does not delete", m.Name(), coll)
			}
			if strings.TrimSpace(reason) == "" {
				t.Errorf("module %s: %s is HoldFree without a reason", m.Name(), coll)
			}
			if owned[coll] {
				t.Errorf("module %s: %s is HoldFree and has legal hold owners", m.Name(), coll)
			}
		}
		for coll := range deleted {
			if _, free := spec.HoldFree[coll]; !free && !owned[coll] {
				t.Errorf("module %s: the purge deletes %s without saying how it meets a legal hold: list in LegalHoldOwners every field through which its rows name a platform user (owner, recipient, createdBy, updatedBy, ...), or state in HoldFree why they name none", m.Name(), coll)
			}
		}
	}
}

// TestEveryLegalHoldOwnerFieldIsAModelField requires every segment of a legal
// hold owner field to be a bson field the module's sources declare: a misspelt
// owner field would let the purge delete a held user's rows, silently.
func TestEveryLegalHoldOwnerFieldIsAModelField(t *testing.T) {
	for _, m := range purgeCatalogModules() {
		spec := module.TenantPurgeOf(m)
		if len(spec.LegalHoldOwners) == 0 {
			continue
		}
		tags := moduleBSONTags(t, m)
		for _, o := range spec.LegalHoldOwners {
			for _, seg := range strings.Split(o.Field, ".") {
				if _, ok := tags[seg]; !ok {
					t.Errorf("module %s: legal hold owner %s/%s: %q is no bson field of the module's models", m.Name(), o.Collection, o.Field, seg)
				}
			}
		}
	}
}

// userRefTagRe matches bson field names that read as a reference to a
// platform user: an actor (createdBy, resolvedBy, ...) or a user, operator,
// owner or actor id.
var userRefTagRe = regexp.MustCompile(`(?i)(By|(user|operator|owner|actor|grantee)(uuid|uuids|id|ids))$`)

// userRefNotAHoldOwner lists, per module, the bson fields that read like a
// user reference but are not a legal hold owner, with the reason. A new field
// that reads like one fails TestEveryUserLikeFieldIsDeclared until it is
// declared in LegalHoldOwners or listed here. An optional module adds its
// entries from its tenant_purge_legal_hold_<module>_test.go.
var userRefNotAHoldOwner = map[string]map[string]string{
	"notification": {
		"recipientUserUuid": "notification_messages, per-recipient delivery log the purge keeps (no tenant key)",
		"actorUuid":         "notification_suppressions, platform-wide, kept by the purge",
		"userUuid":          "preferences, unsubscribe tokens and device tokens: per-user, kept by the purge",
	},
	"retrieval": {
		"userUuid": "retrieval_search_log, erased by the module's own tenant tombstone, which checks legal holds itself (ErasureService.PurgeTenant)",
	},
	"tenant": {
		"ownerUserUUID": "tenants row, kept by the purge",
		"userUUID":      "tenant_memberships, deleted by the purge transaction before any hook (and by an archive)",
		"updatedBy":     "tenant_defaults, platform pointer the purge does not touch",
	},
	"llm": {
		"userUuid": "also llm_usage, the cost ledger the purge keeps; llm_grants and llm_user_accounts declare it",
	},
}

// TestEveryUserLikeFieldIsDeclared catches a field added to a module's models
// that names a platform user but that the module's purge declaration ignores:
// in a module the purge deletes from, every bson field that reads like a user
// reference must be part of a legal hold owner field, or be listed in
// userRefNotAHoldOwner with the reason it is not one. It matches names per
// module, not per collection (the test does not know which struct a
// collection stores): a name declared on one collection covers it on every
// other collection of the module, so a new createdBy on a HoldFree
// collection of a module that already declares createdBy elsewhere passes
// here and must be declared by hand.
func TestEveryUserLikeFieldIsDeclared(t *testing.T) {
	for _, m := range purgeCatalogModules() {
		spec := module.TenantPurgeOf(m)
		if len(spec.Delete) == 0 {
			continue
		}
		declared := map[string]bool{}
		for _, o := range spec.LegalHoldOwners {
			for _, seg := range strings.Split(o.Field, ".") {
				declared[seg] = true
			}
		}
		for tag, where := range moduleBSONTags(t, m) {
			if !userRefTagRe.MatchString(tag) || declared[tag] {
				continue
			}
			if reason := userRefNotAHoldOwner[m.Name()][tag]; strings.TrimSpace(reason) != "" {
				continue
			}
			t.Errorf("module %s: bson field %q (%s) reads like a reference to a platform user, but no legal hold owner of the module's purge names it: add it to LegalHoldOwners for every deleted collection that carries it, or list it in userRefNotAHoldOwner with the reason it names no user", m.Name(), tag, where)
		}
	}
}
