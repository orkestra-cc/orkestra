package module_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/orkestra/backend/pkg/sdk/module"
)

const (
	purgeTenantA = "tenant-a-0001"
	purgeTenantB = "tenant-b-0002"
)

func purgeTestDB(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("set MONGO_TEST_URI to run (e.g. mongodb://127.0.0.1:27317/?directConnection=true)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("mongo connect: %v", err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	db := client.Database("orkestra_test_tenant_purge_" + hex.EncodeToString(suffix))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	return db
}

// seedPurgeFixture writes, in two collections, documents of tenant A, of
// tenant B, platform rows (empty or absent tenant field) and rows that name A
// only in a field the spec does not target.
func seedPurgeFixture(t *testing.T, db *mongo.Database) {
	t.Helper()
	ctx := context.Background()
	docs := map[string][]any{
		"purge_scoped": {
			bson.M{"_id": "a1", "tenantId": purgeTenantA, "name": "Ada"},
			bson.M{"_id": "a2", "tenantId": purgeTenantA, "name": "Alan"},
			bson.M{"_id": "b1", "tenantId": purgeTenantB, "name": "Bea"},
			bson.M{"_id": "g1", "tenantId": "", "name": "system"},
			bson.M{"_id": "g2", "name": "no tenant field"},
			bson.M{"_id": "x1", "tenantId": purgeTenantB, "ownerTenantId": purgeTenantA},
			bson.M{"_id": "x2", "tenantId": bson.M{"nested": purgeTenantA}},
		},
		"purge_owned": {
			bson.M{"_id": "a1", "ownerTenantId": purgeTenantA},
			bson.M{"_id": "b1", "ownerTenantId": purgeTenantB},
			bson.M{"_id": "g1", "ownerTenantId": ""},
			bson.M{"_id": "x1", "tenantId": purgeTenantA},
		},
		"purge_untouched": {
			bson.M{"_id": "a1", "tenantId": purgeTenantA},
		},
	}
	for coll, rows := range docs {
		if _, err := db.Collection(coll).InsertMany(ctx, rows); err != nil {
			t.Fatalf("seed %s: %v", coll, err)
		}
	}
}

func purgeFixtureSpec() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{Delete: []module.PurgeTarget{
		{Collection: "purge_scoped", Field: "tenantId"},
		{Collection: "purge_owned", Field: "ownerTenantId"},
	}}
}

func snapshotIDs(t *testing.T, db *mongo.Database, coll string) []string {
	t.Helper()
	cur, err := db.Collection(coll).Find(context.Background(), bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatalf("find %s: %v", coll, err)
	}
	var rows []bson.M
	if err := cur.All(context.Background(), &rows); err != nil {
		t.Fatalf("decode %s: %v", coll, err)
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r["_id"].(string))
	}
	return ids
}

func snapshotDocs(t *testing.T, db *mongo.Database, coll string) []bson.M {
	t.Helper()
	cur, err := db.Collection(coll).Find(context.Background(), bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatalf("find %s: %v", coll, err)
	}
	var rows []bson.M
	if err := cur.All(context.Background(), &rows); err != nil {
		t.Fatalf("decode %s: %v", coll, err)
	}
	return rows
}

func TestPurgeTenantData_DeletesOnlyTheTargetTenantRows(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	env := module.PurgeEnv{DB: db}

	if err := module.PurgeTenantData(context.Background(), env, purgeTenantA, purgeFixtureSpec()); err != nil {
		t.Fatalf("PurgeTenantData: %v", err)
	}
	if got, want := snapshotIDs(t, db, "purge_scoped"), []string{"b1", "g1", "g2", "x1", "x2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("purge_scoped ids = %v, want %v", got, want)
	}
	if got, want := snapshotIDs(t, db, "purge_owned"), []string{"b1", "g1", "x1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("purge_owned ids = %v, want %v", got, want)
	}
	if got, want := snapshotIDs(t, db, "purge_untouched"), []string{"a1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("an undeclared collection was touched: %v", got)
	}
}

func TestPurgeTenantData_OtherTenantRowsStayIdentical(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	env := module.PurgeEnv{DB: db}
	field := map[string]string{"purge_scoped": "tenantId", "purge_owned": "ownerTenantId"}
	before := map[string][]bson.M{}
	for c, f := range field {
		for _, d := range snapshotDocs(t, db, c) {
			if d[f] == purgeTenantA {
				continue
			}
			before[c] = append(before[c], d)
		}
	}
	if err := module.PurgeTenantData(context.Background(), env, purgeTenantA, purgeFixtureSpec()); err != nil {
		t.Fatalf("PurgeTenantData: %v", err)
	}
	for c, want := range before {
		if got := snapshotDocs(t, db, c); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s changed:\n got  %v\n want %v", c, got, want)
		}
	}
}

func TestPurgeTenantData_EmptyTenantIsRefusedAndDeletesNothing(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	env := module.PurgeEnv{DB: db}
	before := map[string][]bson.M{}
	for _, c := range []string{"purge_scoped", "purge_owned"} {
		before[c] = snapshotDocs(t, db, c)
	}
	for _, id := range []string{"", "   ", "\t"} {
		err := module.PurgeTenantData(context.Background(), env, id, purgeFixtureSpec())
		if !errors.Is(err, module.ErrPurgeTenantRequired) {
			t.Fatalf("PurgeTenantData(%q) err = %v, want ErrPurgeTenantRequired", id, err)
		}
	}
	for c, want := range before {
		if got := snapshotDocs(t, db, c); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s changed after a refused purge", c)
		}
	}
}

func TestPurgeTenantData_RunsTwiceWithTheSameResult(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	env := module.PurgeEnv{DB: db}
	for i := 0; i < 2; i++ {
		if err := module.PurgeTenantData(context.Background(), env, purgeTenantA, purgeFixtureSpec()); err != nil {
			t.Fatalf("PurgeTenantData run %d: %v", i+1, err)
		}
	}
	if got, want := snapshotIDs(t, db, "purge_scoped"), []string{"b1", "g1", "g2", "x1", "x2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("purge_scoped ids = %v, want %v", got, want)
	}
}

func TestPurgeTenantData_PrecheckErrorDeletesNothing(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	spec := purgeFixtureSpec()
	refused := errors.New("held")
	var gotTenant string
	spec.Precheck = func(_ context.Context, env module.PurgeEnv, tenantUUID string) error {
		if env.DB != db {
			t.Errorf("precheck got another database")
		}
		gotTenant = tenantUUID
		return refused
	}
	err := module.PurgeTenantData(context.Background(), module.PurgeEnv{DB: db}, purgeTenantA, spec)
	if !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the precheck error", err)
	}
	if gotTenant != purgeTenantA {
		t.Fatalf("precheck tenant = %q", gotTenant)
	}
	if got := snapshotIDs(t, db, "purge_scoped"); len(got) != 7 {
		t.Fatalf("purge_scoped deleted rows despite the precheck: %v", got)
	}
}

func TestPurgeTenantData_InvalidTargetDeletesNothing(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	for name, bad := range map[string]module.PurgeTarget{
		"empty field":      {Collection: "purge_owned", Field: ""},
		"empty collection": {Collection: "", Field: "tenantId"},
		"operator field":   {Collection: "purge_owned", Field: "$where"},
	} {
		spec := purgeFixtureSpec()
		spec.Delete = append(spec.Delete, bad)
		err := module.PurgeTenantData(context.Background(), module.PurgeEnv{DB: db}, purgeTenantA, spec)
		if err == nil || !strings.Contains(err.Error(), "invalid purge target") {
			t.Fatalf("%s: err = %v, want an invalid purge target error", name, err)
		}
		if got := snapshotIDs(t, db, "purge_scoped"); len(got) != 7 {
			t.Fatalf("%s: rows deleted despite an invalid target: %v", name, got)
		}
	}
}

// --- registration ---------------------------------------------------------

type purgeHooksRecorder struct {
	hooks []func(ctx context.Context, tenantUUID string) error
}

func (r *purgeHooksRecorder) RegisterTenantPurgeHook(fn func(ctx context.Context, tenantUUID string) error) {
	r.hooks = append(r.hooks, fn)
}

type purgeModule struct {
	module.BaseModule
	name string
	spec module.TenantPurgeSpec
}

func (m *purgeModule) Name() string                        { return m.name }
func (m *purgeModule) Init(*module.Dependencies) error     { return nil }
func (m *purgeModule) TenantPurge() module.TenantPurgeSpec { return m.spec }

type plainModule struct {
	module.BaseModule
}

func (m *plainModule) Name() string                    { return "plain" }
func (m *plainModule) Init(*module.Dependencies) error { return nil }

func discardPurgeLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRegisterTenantPurges_OneHookPerDeclaringModule(t *testing.T) {
	db := purgeTestDB(t)
	seedPurgeFixture(t, db)
	rec := &purgeHooksRecorder{}
	mods := []module.Module{
		&purgeModule{name: "scoped", spec: module.TenantPurgeSpec{Delete: []module.PurgeTarget{{Collection: "purge_scoped", Field: "tenantId"}}}},
		&plainModule{},
		&purgeModule{name: "exempt-only", spec: module.TenantPurgeSpec{Exempt: map[string]string{"purge_owned": "kept"}}},
		&purgeModule{name: "owned", spec: module.TenantPurgeSpec{Delete: []module.PurgeTarget{{Collection: "purge_owned", Field: "ownerTenantId"}}}},
	}
	if n := module.RegisterTenantPurges(rec, module.PurgeEnv{DB: db}, mods, discardPurgeLogger()); n != 2 {
		t.Fatalf("registered %d hooks, want 2", n)
	}
	if len(rec.hooks) != 2 {
		t.Fatalf("recorder holds %d hooks, want 2", len(rec.hooks))
	}
	for _, h := range rec.hooks {
		if err := h(context.Background(), ""); !errors.Is(err, module.ErrPurgeTenantRequired) {
			t.Fatalf("hook with empty tenant err = %v", err)
		}
	}
	for _, h := range rec.hooks {
		if err := h(context.Background(), purgeTenantA); err != nil {
			t.Fatalf("hook: %v", err)
		}
	}
	if got, want := snapshotIDs(t, db, "purge_scoped"), []string{"b1", "g1", "g2", "x1", "x2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("purge_scoped ids = %v, want %v", got, want)
	}
	if got, want := snapshotIDs(t, db, "purge_owned"), []string{"b1", "g1", "x1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("purge_owned ids = %v, want %v", got, want)
	}
}

func TestRegisterTenantPurges_HookErrorNamesTheModule(t *testing.T) {
	rec := &purgeHooksRecorder{}
	mods := []module.Module{&purgeModule{name: "notes", spec: module.TenantPurgeSpec{
		Delete:   []module.PurgeTarget{{Collection: "x", Field: "tenantId"}},
		Precheck: func(context.Context, module.PurgeEnv, string) error { return errors.New("boom") },
	}}}
	module.RegisterTenantPurges(rec, module.PurgeEnv{}, mods, discardPurgeLogger())
	if len(rec.hooks) != 1 {
		t.Fatalf("hooks = %d", len(rec.hooks))
	}
	err := rec.hooks[0](context.Background(), purgeTenantA)
	if err == nil || !strings.Contains(err.Error(), "notes") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want it to name the module and the cause", err)
	}
}

func TestRegisterTenantPurges_NilHooksRegistersNothing(t *testing.T) {
	mods := []module.Module{&purgeModule{name: "scoped", spec: purgeFixtureSpec()}}
	if n := module.RegisterTenantPurges(nil, module.PurgeEnv{}, mods, discardPurgeLogger()); n != 0 {
		t.Fatalf("registered %d hooks without a hook registry", n)
	}
}

// --- legal hold owners -----------------------------------------------------

type holdsByUser struct {
	held map[string]bool
	err  error
}

func (h holdsByUser) IsHeld(_ context.Context, userUUID string) (bool, error) {
	if h.err != nil {
		return false, h.err
	}
	return h.held[userUUID], nil
}

// seedOwnedRows writes rows that name their owner at the top level and inside
// an array of sub-documents.
func seedOwnedRows(t *testing.T, db *mongo.Database) {
	t.Helper()
	if _, err := db.Collection("owned_rows").InsertMany(context.Background(), []any{
		bson.M{"_id": "a1", "tenantId": purgeTenantA, "ownerUuid": "alice"},
		bson.M{"_id": "a2", "tenantId": purgeTenantA, "ownerUuid": "", "loggedBy": bson.A{bson.M{"operatorUuid": "carol"}, bson.M{"operatorUuid": "dave"}}},
		bson.M{"_id": "b1", "tenantId": purgeTenantB, "ownerUuid": "held-bob"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func holdEnv(db *mongo.Database, checker any) module.PurgeEnv {
	services := module.NewServiceRegistry()
	if checker != nil {
		services.Register(module.ServiceLegalHoldChecker, checker)
	}
	return module.PurgeEnv{DB: db, Services: services}
}

func holdSpec() module.TenantPurgeSpec {
	return module.TenantPurgeSpec{
		Delete: []module.PurgeTarget{{Collection: "owned_rows", Field: "tenantId"}},
		LegalHoldOwners: []module.PurgeTarget{
			{Collection: "owned_rows", Field: "ownerUuid"},
			{Collection: "owned_rows", Field: "loggedBy.operatorUuid"},
		},
	}
}

func TestPurgeTenantData_LegalHoldOwners(t *testing.T) {
	cases := []struct {
		name     string
		tenant   string
		checker  any
		wantErr  string
		wantLeft int
	}{
		{"owner of another tenant held", purgeTenantA, holdsByUser{held: map[string]bool{"held-bob": true}}, "", 1},
		{"top-level owner held", purgeTenantA, holdsByUser{held: map[string]bool{"alice": true}}, "legal hold", 3},
		{"owner inside an array held", purgeTenantA, holdsByUser{held: map[string]bool{"dave": true}}, "legal hold", 3},
		{"holds unreadable", purgeTenantA, holdsByUser{err: errors.New("down")}, "legal hold state unknown", 3},
		{"no checker", purgeTenantA, nil, "checker unavailable", 3},
		{"tenant without owned rows needs no checker", "tenant-c", nil, "", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := purgeTestDB(t)
			seedOwnedRows(t, db)
			err := module.PurgeTenantData(context.Background(), holdEnv(db, tc.checker), tc.tenant, holdSpec())
			if tc.wantErr == "" && err != nil {
				t.Fatalf("err = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if err != nil && (strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "dave")) {
				t.Fatalf("the refusal names a user: %v", err)
			}
			if got := snapshotIDs(t, db, "owned_rows"); len(got) != tc.wantLeft {
				t.Fatalf("rows left = %v, want %d", got, tc.wantLeft)
			}
		})
	}
}

func TestPurgeTenantData_InvalidHoldOwnerFieldDeletesNothing(t *testing.T) {
	db := purgeTestDB(t)
	seedOwnedRows(t, db)
	spec := holdSpec()
	spec.LegalHoldOwners = append(spec.LegalHoldOwners, module.PurgeTarget{Collection: "owned_rows", Field: "loggedBy.$x"})
	err := module.PurgeTenantData(context.Background(), holdEnv(db, holdsByUser{}), purgeTenantA, spec)
	if err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("err = %v, want an invalid field error", err)
	}
	if got := snapshotIDs(t, db, "owned_rows"); len(got) != 3 {
		t.Fatalf("rows deleted: %v", got)
	}
}

// TestPurgeTenantData_LegalHoldOwnersOnACollectionKeyedByAnotherField: the
// users a collection names are read among the rows its Delete target keys on
// the tenant, not among rows carrying "tenantId", so a collection keyed by
// another field (tenantUUID) still keeps the module while one is held.
func TestPurgeTenantData_LegalHoldOwnersOnACollectionKeyedByAnotherField(t *testing.T) {
	db := purgeTestDB(t)
	if _, err := db.Collection("keyed_rows").InsertMany(context.Background(), []any{
		bson.M{"_id": "a1", "tenantUUID": purgeTenantA, "grantedBy": "held-erin"},
		bson.M{"_id": "b1", "tenantUUID": purgeTenantB, "grantedBy": "frank"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	spec := module.TenantPurgeSpec{
		Delete:          []module.PurgeTarget{{Collection: "keyed_rows", Field: "tenantUUID"}},
		LegalHoldOwners: []module.PurgeTarget{{Collection: "keyed_rows", Field: "grantedBy"}},
	}
	err := module.PurgeTenantData(context.Background(), holdEnv(db, holdsByUser{held: map[string]bool{"held-erin": true}}), purgeTenantA, spec)
	if err == nil || !strings.Contains(err.Error(), "legal hold") {
		t.Fatalf("err = %v, want a legal hold refusal", err)
	}
	if got := snapshotIDs(t, db, "keyed_rows"); len(got) != 2 {
		t.Fatalf("rows left = %v, want both", got)
	}
}
