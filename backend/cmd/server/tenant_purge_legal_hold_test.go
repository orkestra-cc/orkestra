package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"

	tenantModels "github.com/orkestra/backend/internal/core/tenant/models"
	tenantRepo "github.com/orkestra/backend/internal/core/tenant/repository"
	tenantServices "github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// heldRef is one field through which a row a tenant purge deletes names a
// platform user.
type heldRef struct{ module, coll, path string }

// heldPersonRefs is the inventory of the legal-hold purge guard: every field
// through which a row a tenant purge deletes names a platform user — the
// person's own data (owner, grantee, recipient) and the trace of what the
// person did (created, updated, published, decided). A legal hold on that
// user keeps every row of the module for the tenant (extended to every
// module). The list is written from the models, independently of the modules'
// declarations, so a declaration that misses a field fails here. The core
// modules' fields are here; an optional module adds its own from its
// tenant_purge_legal_hold_<module>_test.go.
var heldPersonRefs = []heldRef{
	{"tenant", "tenant_invites", "invitedBy"},
	{"tenant", "tenant_entitlements", "grantedBy"},

	{"authz", "authz_bindings", "userUUID"},
	{"authz", "authz_bindings", "grantedBy"},

	{"llm", "llm_credentials", "createdBy"},
	{"llm", "llm_models", "createdBy"},
	{"llm", "llm_grants", "userUuid"},
	{"llm", "llm_grants", "grantedBy"},
	{"llm", "llm_user_accounts", "userUuid"},
	{"llm", "llm_budgets", "notifyExtraUserUuids"},
	{"llm", "llm_budgets", "updatedBy"},
	{"llm", "llm_budget_outbox", "deliveredTo"},
}

// heldUsers is a legal-hold checker whose answers the test changes: the
// placed and released holds of the person.
type heldUsers struct {
	mu   sync.Mutex
	held map[string]bool
	err  error
}

func (h *heldUsers) IsHeld(_ context.Context, userUUID string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return false, h.err
	}
	return h.held[userUUID], nil
}

func (h *heldUsers) set(userUUID string, held bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[userUUID] = held
}

// nestPath builds the document that carries value at a dotted path: the
// first level below the top is an array of sub-documents (how the models
// store log entries and attempts), deeper levels are plain sub-documents.
func nestPath(path string, value any) bson.M {
	segs := strings.Split(path, ".")
	var v any = value
	for i := len(segs) - 1; i >= 1; i-- {
		v = bson.M{segs[i]: v}
		if i == 1 {
			v = bson.A{v}
		}
	}
	return bson.M{segs[0]: v}
}

// purgeModuleByName returns the catalog's module of that name; a module this
// build does not ship skips the test, so the inventory travels down the fork
// chain unchanged.
func purgeModuleByName(t *testing.T, name string) module.Module {
	t.Helper()
	for _, m := range purgeCatalogModules() {
		if m.Name() == name {
			return m
		}
	}
	t.Skipf("module %s is not in this build's catalog", name)
	return nil
}

// seedModuleRows writes one row of tenant in every collection the module's
// purge deletes and returns how many it wrote.
func seedModuleRows(t *testing.T, db *mongo.Database, spec module.TenantPurgeSpec, tenant, tag string) int {
	t.Helper()
	for i, target := range spec.Delete {
		row := bson.M{"_id": fmt.Sprintf("%s-%d", tag, i), target.Field: tenant, "name": "row " + tag}
		if _, err := db.Collection(target.Collection).InsertOne(context.Background(), row); err != nil {
			t.Fatalf("seed %s: %v", target.Collection, err)
		}
	}
	return len(spec.Delete)
}

// countModuleRows counts the tenant's rows left in the module's purged
// collections.
func countModuleRows(t *testing.T, db *mongo.Database, spec module.TenantPurgeSpec, tenant string) int {
	t.Helper()
	n := 0
	for _, target := range spec.Delete {
		c, err := db.Collection(target.Collection).CountDocuments(context.Background(), bson.M{target.Field: tenant})
		if err != nil {
			t.Fatalf("count %s: %v", target.Collection, err)
		}
		n += int(c)
	}
	return n
}

// TestTenantPurgeKeepsAModuleWhoseRowsNameAHeldPerson pins the guard: for
// every field of the inventory, a row of the purged tenant that names a user
// under legal hold through that field keeps every row of the module for that
// tenant, and the hook fails without naming the user; unreadable holds do the
// same; once the hold is released the same purge deletes them all. A user
// held in another tenant's rows changes nothing.
func TestTenantPurgeKeepsAModuleWhoseRowsNameAHeldPerson(t *testing.T) {
	db := purgeE2EDB(t)
	ctx := context.Background()
	for i, ref := range heldPersonRefs {
		t.Run(ref.module+"/"+ref.coll+"/"+ref.path, func(t *testing.T) {
			spec := module.TenantPurgeOf(purgeModuleByName(t, ref.module))
			deleted := false
			for _, target := range spec.Delete {
				deleted = deleted || target.Collection == ref.coll
			}
			if !deleted {
				t.Fatalf("module %s does not purge %s: fix the inventory", ref.module, ref.coll)
			}
			tenant, other := fmt.Sprintf("t-held-%d", i), fmt.Sprintf("t-other-%d", i)
			person, stranger := fmt.Sprintf("user-held-%d", i), fmt.Sprintf("user-other-%d", i)
			seeded := seedModuleRows(t, db, spec, tenant, fmt.Sprintf("r%d", i))
			field := purgeField(spec, ref.coll)
			row := nestPath(ref.path, person)
			if ref.path == "notifyExtraUserUuids" || ref.path == "deliveredTo" {
				row = bson.M{ref.path: bson.A{person}}
			}
			row["_id"] = fmt.Sprintf("ref-%d", i)
			row[field] = tenant
			strangerRow := nestPath(ref.path, stranger)
			strangerRow["_id"] = fmt.Sprintf("ref-other-%d", i)
			strangerRow[field] = other
			if _, err := db.Collection(ref.coll).InsertMany(ctx, []any{row, strangerRow}); err != nil {
				t.Fatalf("seed the reference: %v", err)
			}
			seeded++

			holds := &heldUsers{held: map[string]bool{person: true, stranger: true}}
			services := module.NewServiceRegistry()
			services.Register(module.ServiceLegalHoldChecker, holds)
			env := module.PurgeEnv{DB: db, Services: services}

			err := module.PurgeTenantData(ctx, env, tenant, spec)
			if err == nil || !strings.Contains(err.Error(), "legal hold") {
				t.Fatalf("purge with %s held = %v, want a legal hold refusal", ref.path, err)
			}
			if strings.Contains(err.Error(), person) {
				t.Fatalf("the refusal names the held user: %v", err)
			}
			if left := countModuleRows(t, db, spec, tenant); left != seeded {
				t.Fatalf("held: %d of %d rows of the tenant left in module %s", left, seeded, ref.module)
			}

			holds.err = errors.New("holds unreadable")
			if err := module.PurgeTenantData(ctx, env, tenant, spec); err == nil {
				t.Fatal("purge with unreadable holds succeeded")
			}
			if left := countModuleRows(t, db, spec, tenant); left != seeded {
				t.Fatalf("unreadable: %d of %d rows of the tenant left in module %s", left, seeded, ref.module)
			}
			holds.err = nil

			holds.set(person, false)
			if err := module.PurgeTenantData(ctx, env, tenant, spec); err != nil {
				t.Fatalf("purge after the release: %v", err)
			}
			if left := countModuleRows(t, db, spec, tenant); left != 0 {
				t.Fatalf("after the release %d rows of the tenant left in module %s", left, ref.module)
			}
			if n, _ := db.Collection(ref.coll).CountDocuments(ctx, bson.M{"_id": strangerRow["_id"]}); n != 1 {
				t.Fatal("the other tenant's row was deleted")
			}
		})
	}
}

// TestTenantPurgeWithAHeldPersonIsIncompleteAndRepeatable drives the purge
// through the tenant service, with the hooks wired as InitAll wires them: a
// held user who created an llm credential and sent an invite of the tenant
// keeps those two modules' rows, every other module's rows of the tenant go,
// the purge reports itself incomplete, and repeating it after the release
// finishes the job. The other tenant's rows stay identical throughout.
func TestTenantPurgeWithAHeldPersonIsIncompleteAndRepeatable(t *testing.T) {
	db := purgeE2EDB(t)
	ctx := context.Background()
	repo := tenantRepo.New(db)
	svc := tenantServices.New(repo)
	stamp := time.Now().UnixNano()
	mk := func(tag string) *tenantModels.Tenant {
		tn := &tenantModels.Tenant{
			UUID: fmt.Sprintf("tenant-%s-%d", tag, stamp), Kind: tenantModels.TenantKindInternal,
			Status: tenantModels.TenantStatusActive, Name: "Tenant " + tag,
			Slug: fmt.Sprintf("slug-%s-%d", tag, stamp), OwnerUserUUID: "owner-" + tag,
		}
		if err := repo.CreateTenant(ctx, tn); err != nil {
			t.Fatalf("create tenant %s: %v", tag, err)
		}
		return tn
	}
	a, b := mk("a"), mk("b")
	const person = "user-under-hold"

	mods := purgeCatalogModules()
	specs := map[string]module.TenantPurgeSpec{}
	for _, m := range mods {
		spec := module.TenantPurgeOf(m)
		specs[m.Name()] = spec
		seedModuleRows(t, db, spec, a.UUID, "a-"+m.Name())
		seedModuleRows(t, db, spec, b.UUID, "b-"+m.Name())
	}
	refs := []struct{ coll, path string }{{"llm_credentials", "createdBy"}, {"tenant_invites", "invitedBy"}}
	for i, r := range refs {
		row := nestPath(r.path, person)
		row["_id"], row["tenantId"] = fmt.Sprintf("held-ref-%d", i), a.UUID
		if _, err := db.Collection(r.coll).InsertOne(ctx, row); err != nil {
			t.Fatalf("seed %s: %v", r.coll, err)
		}
	}
	before := map[string]int{}
	for name, spec := range specs {
		before[name] = countModuleRows(t, db, spec, a.UUID)
	}
	keepB := map[string]int{}
	for name, spec := range specs {
		keepB[name] = countModuleRows(t, db, spec, b.UUID)
	}

	holds := &heldUsers{held: map[string]bool{person: true}}
	services := module.NewServiceRegistry()
	services.Register(module.ServiceLegalHoldChecker, holds)
	module.RegisterTenantPurges(svc, module.PurgeEnv{DB: db, Services: services}, mods, discardLogger())

	err := svc.PurgeTenant(ctx, a.UUID)
	if !errors.Is(err, tenantServices.ErrPurgeIncomplete) {
		t.Fatalf("PurgeTenant with a held person = %v, want ErrPurgeIncomplete", err)
	}
	for name, spec := range specs {
		left := countModuleRows(t, db, spec, a.UUID)
		switch name {
		case "llm", "tenant":
			if left != before[name] {
				t.Errorf("module %s: %d of %d rows of the tenant left, want all kept", name, left, before[name])
			}
		default:
			if left != 0 {
				t.Errorf("module %s: %d rows of the tenant left, want none", name, left)
			}
		}
		if got := countModuleRows(t, db, spec, b.UUID); got != keepB[name] {
			t.Errorf("module %s: the other tenant has %d rows, want %d", name, got, keepB[name])
		}
	}

	holds.set(person, false)
	if err := svc.PurgeTenant(ctx, a.UUID); err != nil {
		t.Fatalf("repeat after the release: %v", err)
	}
	for name, spec := range specs {
		if left := countModuleRows(t, db, spec, a.UUID); left != 0 {
			t.Errorf("after the release module %s keeps %d rows of the tenant", name, left)
		}
		if got := countModuleRows(t, db, spec, b.UUID); got != keepB[name] {
			t.Errorf("after the release module %s: the other tenant has %d rows, want %d", name, got, keepB[name])
		}
	}
}
