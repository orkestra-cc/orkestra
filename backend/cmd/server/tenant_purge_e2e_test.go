package main

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	tenantModels "github.com/orkestra/backend/internal/core/tenant/models"
	tenantRepo "github.com/orkestra/backend/internal/core/tenant/repository"
	tenantServices "github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// The tenant module's own registry rows are written by the tenant service the
// test drives; seeding fake rows there would only blur what is checked.
var purgeE2ESkipSeed = map[string]bool{
	tenantRepo.CollTenants:           true,
	tenantRepo.CollDefaults:          true,
	tenantRepo.CollProvisioningLocks: true,
}

type notHeld struct{}

func (notHeld) IsHeld(context.Context, string) (bool, error) { return false, nil }

func purgeE2EDB(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("MONGO_TEST_URI not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	db := client.Database(fmt.Sprintf("e2e_tenant_purge_%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	return db
}

// purgeField is the field a module's purge declaration keys a collection on;
// "tenantId" (the tenantrepo stamp) for the rest.
func purgeField(spec module.TenantPurgeSpec, coll string) string {
	for _, target := range spec.Delete {
		if target.Collection == coll {
			return target.Field
		}
	}
	return "tenantId"
}

func allDocs(t *testing.T, db *mongo.Database, coll string) []bson.M {
	t.Helper()
	cur, err := db.Collection(coll).Find(context.Background(), bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatalf("find %s: %v", coll, err)
	}
	var out []bson.M
	if err := cur.All(context.Background(), &out); err != nil {
		t.Fatalf("decode %s: %v", coll, err)
	}
	return out
}

// TestTenantPurgeErasesEveryModulesRowsOfThatTenantOnly reproduces the defect: an
// internal tenant with rows in every module's collections, a second tenant
// with the same rows, and platform rows with an empty tenant field. Purging
// the first through the tenant service — with the purge hooks wired exactly
// as InitAll wires them — must leave no row of it in any collection that is
// not exempt, and must leave every row of the second tenant and every
// platform row identical, document by document. A second purge changes
// nothing more.
func TestTenantPurgeErasesEveryModulesRowsOfThatTenantOnly(t *testing.T) {
	db := purgeE2EDB(t)
	ctx := context.Background()
	repo := tenantRepo.New(db)
	svc := tenantServices.New(repo)
	stamp := time.Now().UnixNano()
	mkTenant := func(tag string) *tenantModels.Tenant {
		tn := &tenantModels.Tenant{
			UUID:          fmt.Sprintf("tenant-%s-%d", tag, stamp),
			Kind:          tenantModels.TenantKindInternal,
			Status:        tenantModels.TenantStatusActive,
			Name:          "Tenant " + tag,
			Slug:          fmt.Sprintf("slug-%s-%d", tag, stamp),
			OwnerUserUUID: "owner-" + tag,
		}
		if err := repo.CreateTenant(ctx, tn); err != nil {
			t.Fatalf("create tenant %s: %v", tag, err)
		}
		return tn
	}
	a, b := mkTenant("a"), mkTenant("b")

	mods := purgeCatalogModules()
	type probe struct {
		module, coll, field string
		exempt              bool
	}
	var probes []probe
	for _, m := range mods {
		spec := module.TenantPurgeOf(m)
		for _, c := range module.CollectionsOf(m) {
			if purgeE2ESkipSeed[c.Name] {
				continue
			}
			field := purgeField(spec, c.Name)
			_, exempt := spec.Exempt[c.Name]
			probes = append(probes, probe{module: m.Name(), coll: c.Name, field: field, exempt: exempt})
			rows := []any{
				bson.M{"_id": "a-1", field: a.UUID, "name": "Ada Lovelace", "email": "ada@example.test"},
				bson.M{"_id": "a-2", field: a.UUID, "name": "Alan Turing", "email": "alan@example.test"},
				bson.M{"_id": "b-1", field: b.UUID, "name": "Bea Bianchi", "email": "bea@example.test"},
				bson.M{"_id": "b-2", field: b.UUID, "other": a.UUID},
				bson.M{"_id": "p-1", field: "", "name": "platform row"},
				bson.M{"_id": "p-2", "name": "row without a tenant field"},
			}
			if _, err := db.Collection(c.Name).InsertMany(ctx, rows); err != nil {
				t.Fatalf("seed %s: %v", c.Name, err)
			}
		}
	}
	if len(probes) == 0 {
		t.Fatal("no collection seeded")
	}

	services := module.NewServiceRegistry()
	services.Register(module.ServiceLegalHoldChecker, notHeld{})
	module.RegisterTenantPurges(svc, module.PurgeEnv{DB: db, Services: services}, mods, discardLogger())

	keep := map[string][]bson.M{}
	for _, p := range probes {
		for _, d := range allDocs(t, db, p.coll) {
			if d["_id"] == "a-1" || d["_id"] == "a-2" {
				continue
			}
			keep[p.coll] = append(keep[p.coll], d)
		}
	}

	for run := 1; run <= 2; run++ {
		if err := svc.PurgeTenant(ctx, a.UUID); err != nil {
			t.Fatalf("PurgeTenant run %d: %v", run, err)
		}
		for _, p := range probes {
			left, err := db.Collection(p.coll).CountDocuments(ctx, bson.M{p.field: a.UUID})
			if err != nil {
				t.Fatalf("count %s: %v", p.coll, err)
			}
			if !p.exempt && left != 0 {
				t.Errorf("run %d: %s.%s still holds %d row(s) of the purged tenant", run, p.module, p.coll, left)
			}
			var others []bson.M
			for _, d := range allDocs(t, db, p.coll) {
				if d["_id"] != "a-1" && d["_id"] != "a-2" {
					others = append(others, d)
				}
			}
			if !reflect.DeepEqual(others, keep[p.coll]) {
				t.Errorf("run %d: %s.%s changed rows that are not the purged tenant's:\n got  %v\n want %v", run, p.module, p.coll, others, keep[p.coll])
			}
		}
	}

	got, err := repo.GetTenantByUUIDIncludingDeleted(ctx, b.UUID)
	if err != nil || got == nil || got.Status != tenantModels.TenantStatusActive {
		t.Fatalf("the other tenant was affected: %+v, %v", got, err)
	}
}
