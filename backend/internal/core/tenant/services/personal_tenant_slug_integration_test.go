package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orkestra/backend/internal/core/tenant/repository"
	"go.mongodb.org/mongo-driver/bson"
)

// Personal tenants take their slug from the customer's name, and names
// repeat. The fallback used to append the first 8 characters of the user's
// UUID, which for a UUIDv7 are its timestamp: every user created within the
// same ~65 seconds shares them. From the third customer with the same name
// created in that window the slug collided, the creation failed with
// ErrSlugAlreadyInUse, and the caller's first self-service request (e.g.
// /v1/me/billing-identity) answered 500.
func TestEnsureTenantForUser_SameNameSameMinuteGetsDistinctSlugs(t *testing.T) {
	for _, name := range []string{"Mario Rossi", "李雷"} { // the second slugifies to ""
		t.Run(name, func(t *testing.T) {
			db, cleanup := newSetupTenantTestDB(t)
			defer cleanup()
			_, svc, _, _ := newSetupTenantService(db)
			svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
				return name, "", nil
			})
			ctx := context.Background()

			// UUIDv7s minted in the same minute: same first 8 characters.
			slugs := map[string]string{}
			for i := 1; i <= 4; i++ {
				userUUID := fmt.Sprintf("0193abcd-%04x-7abc-8def-%012x", i, i)
				tn, err := svc.EnsureTenantForUser(ctx, userUUID)
				if err != nil {
					t.Fatalf("user %d: EnsureTenantForUser: %v", i, err)
				}
				if prev, dup := slugs[tn.Slug]; dup {
					t.Fatalf("user %d got slug %q, already given to %s", i, tn.Slug, prev)
				}
				slugs[tn.Slug] = userUUID
				if strings.Contains(tn.Slug, "0193abcd") {
					t.Errorf("user %d: slug %q carries the UUID's timestamp", i, tn.Slug)
				}

				// Idempotent: the same user gets the same tenant back.
				again, err := svc.EnsureTenantForUser(ctx, userUUID)
				if err != nil || again.UUID != tn.UUID {
					t.Fatalf("user %d: second call = %v, %v; want tenant %s", i, again, err, tn.UUID)
				}
			}
			if name == "Mario Rossi" {
				if _, ok := slugs["mario-rossi"]; !ok {
					t.Errorf("slugs = %v, want the first customer to keep the plain name", slugs)
				}
			}
		})
	}
}

// Two first requests of the same user race, with the plain slug free or
// already taken by another customer. Both must ask for the same slugs, so
// the unique index lets one create the tenant and the other return it —
// not two tenants, and not an error.
func TestEnsureTenantForUser_ConcurrentCallsCreateOneTenant(t *testing.T) {
	for _, nameTaken := range []bool{false, true} {
		t.Run(fmt.Sprintf("nameTaken=%v", nameTaken), func(t *testing.T) {
			db, cleanup := newSetupTenantTestDB(t)
			defer cleanup()
			_, svc, _, _ := newSetupTenantService(db)
			svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
				return "Mario Rossi", "", nil
			})
			// A slow last provisioning step keeps the winner's row half-made
			// while the losers look at it: they must not return it until the
			// winner is done.
			var bindMu sync.Mutex
			bound := map[string]bool{}
			svc.SetOwnerRoleBinder(func(_ context.Context, _, tenantUUID, _ string) error {
				time.Sleep(200 * time.Millisecond)
				bindMu.Lock()
				bound[tenantUUID] = true
				bindMu.Unlock()
				return nil
			})
			ctx := context.Background()
			if nameTaken {
				if _, err := svc.EnsureTenantForUser(ctx, "0193abcd-0001-7abc-8def-000000000001"); err != nil {
					t.Fatalf("first customer: %v", err)
				}
			}

			const user = "0193abcd-0002-7abc-8def-000000000002"
			const racers = 6
			var wg sync.WaitGroup
			start := make(chan struct{})
			got := make([]string, racers)
			provisioned := make([]bool, racers)
			errs := make([]error, racers)
			for i := 0; i < racers; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					tn, err := svc.EnsureTenantForUser(ctx, user)
					errs[i] = err
					if tn != nil {
						got[i] = tn.UUID
						bindMu.Lock()
						provisioned[i] = bound[tn.UUID]
						bindMu.Unlock()
					}
				}(i)
			}
			close(start)
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Fatalf("racer %d: %v", i, err)
				}
				if got[i] != got[0] {
					t.Fatalf("racers got different tenants: %v", got)
				}
				if !provisioned[i] {
					t.Fatalf("racer %d got tenant %s before its provisioning finished", i, got[i])
				}
			}
			//tenantscope:allow system: test assertion counts every tenant the racing user owns
			owned, err := db.Collection(repository.CollTenants).CountDocuments(ctx, bson.M{"ownerUserUUID": user})
			if err != nil {
				t.Fatalf("count tenants: %v", err)
			}
			if owned != 1 {
				t.Fatalf("user owns %d tenants, want 1", owned)
			}
		})
	}
}

// A provisioning step that fails after the insert without rolling back
// (a membership write, a crash) leaves a live self_serve row the
// personal-tenant predicate never matches. Waiting on it would fail every
// later call of that user: once it is old enough it is skipped.
func TestEnsureTenantForUser_SkipsAnAbandonedHalfMadeTenant(t *testing.T) {
	db, cleanup := newSetupTenantTestDB(t)
	defer cleanup()
	_, svc, _, _ := newSetupTenantService(db)
	svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
		return "Mario Rossi", "", nil
	})
	ctx := context.Background()
	const user = "0193abcd-0003-7abc-8def-000000000003"
	//tenantscope:allow system: test fixture, a half-provisioned personal tenant left by a failed attempt
	if _, err := db.Collection(repository.CollTenants).InsertOne(ctx, bson.M{
		"uuid": "01a00000-0000-7000-8000-00000000abcd", "kind": "external", "status": "active",
		"name": "Mario Rossi", "slug": "mario-rossi", "ownerUserUUID": user,
		"signupChannel": "self_serve", "createdAt": time.Now().UTC().Add(-10 * time.Minute),
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	start := time.Now()
	tn, err := svc.EnsureTenantForUser(ctx, user)
	if err != nil {
		t.Fatalf("EnsureTenantForUser: %v", err)
	}
	if tn.Slug == "mario-rossi" {
		t.Fatalf("got the abandoned row back")
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("took %v: an abandoned row must not be waited on", waited)
	}
	again, err := svc.EnsureTenantForUser(ctx, user)
	if err != nil || again.UUID != tn.UUID {
		t.Fatalf("second call = %v, %v; want tenant %s", again, err, tn.UUID)
	}
}

// A call that waits for a concurrent provisioning of the same user must
// report why the wait ended. A read that fails while it waits (here: the
// request's context ends, so every Mongo read fails) used to be swallowed:
// the call polled until the 5 s deadline and then answered the slug
// conflict it had started from.
func TestEnsureTenantForUser_WaitReportsAFailedRead(t *testing.T) {
	db, cleanup := newSetupTenantTestDB(t)
	defer cleanup()
	_, svc, _, _ := newSetupTenantService(db)
	svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
		return "Mario Rossi", "", nil
	})
	const user = "0193abcd-0004-7abc-8def-000000000004"
	//tenantscope:allow system: test fixture, a personal tenant another call of the same user is still provisioning
	if _, err := db.Collection(repository.CollTenants).InsertOne(context.Background(), bson.M{
		"uuid": "01a00000-0000-7000-8000-00000000abce", "kind": "external", "status": "active",
		"name": "Mario Rossi", "slug": "mario-rossi", "ownerUserUUID": user,
		"signupChannel": "self_serve", "createdAt": time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	_, err := svc.EnsureTenantForUser(ctx, user)
	if err == nil {
		t.Fatal("EnsureTenantForUser succeeded with its context gone")
	}
	if errors.Is(err, ErrSlugAlreadyInUse) {
		t.Fatalf("got the slug conflict (%v); want the error that ended the wait", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v; want it to wrap context.Canceled", err)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("took %v: a failed read must end the wait at once", waited)
	}
}

// A provisioning that rolls back soft-deletes its row, and the unique slug
// index keeps the slug: five failed first calls of a user leave every slug
// of the hashed sequence's first five attempts taken. Two first calls that
// then start together must still ask for the same slugs past those, so the
// index lets one create the tenant and the other return it. With random
// slugs past the fifth attempt each call asked for its own, both inserted,
// and the user owned two personal tenants.
func TestEnsureTenantForUser_ConcurrentCallsAfterRollbacksCreateOneTenant(t *testing.T) {
	db, cleanup := newSetupTenantTestDB(t)
	defer cleanup()
	_, svc, _, _ := newSetupTenantService(db)
	svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
		return "Mario Rossi", "", nil
	})
	var failing atomic.Bool
	failing.Store(true)
	svc.SetOwnerRoleBinder(func(context.Context, string, string, string) error {
		if failing.Load() {
			return errors.New("binder down")
		}
		// Slow enough that the racers below are all in flight together.
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	ctx := context.Background()
	const user = "0193abcd-0004-7abc-8def-000000000004"

	for i := 0; i < 5; i++ {
		if _, err := svc.EnsureTenantForUser(ctx, user); err == nil {
			t.Fatalf("failing call %d created a tenant", i)
		}
	}
	//tenantscope:allow system: test assertion counts the rows the rolled-back calls left
	rolledBack, err := db.Collection(repository.CollTenants).CountDocuments(ctx, bson.M{
		"ownerUserUUID": user, "deletedAt": bson.M{"$ne": nil},
	})
	if err != nil || rolledBack != 5 {
		t.Fatalf("rolled-back rows = %d, %v; want 5", rolledBack, err)
	}
	failing.Store(false)

	const racers = 6
	var wg sync.WaitGroup
	start := make(chan struct{})
	got := make([]string, racers)
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			tn, err := svc.EnsureTenantForUser(ctx, user)
			errs[i] = err
			if tn != nil {
				got[i] = tn.UUID
			}
		}(i)
	}
	close(start)
	wg.Wait()
	//tenantscope:allow system: test assertion counts every live tenant the racing user owns
	owned, err := db.Collection(repository.CollTenants).CountDocuments(ctx, bson.M{
		"ownerUserUUID": user, "deletedAt": nil,
	})
	if err != nil {
		t.Fatalf("count tenants: %v", err)
	}
	if owned != 1 {
		t.Fatalf("user owns %d live tenants, want 1 (racers got %v)", owned, got)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racer %d: %v", i, err)
		}
		if got[i] != got[0] {
			t.Fatalf("racers got different tenants: %v", got)
		}
	}
}

// A user whose provisioning kept failing — a KMS or authz outage the client
// retried through — has used up a slug per failed call. The rolled-back
// slugs are skipped without counting as collisions, and without an insert
// each, so the first call that can succeed still does: 70 failures go past
// the first page of the sequence (64) and past what a fixed cap of tries
// would allow.
func TestEnsureTenantForUser_ManyRollbacksDoNotExhaustTheSlugs(t *testing.T) {
	db, cleanup := newSetupTenantTestDB(t)
	defer cleanup()
	_, svc, _, _ := newSetupTenantService(db)
	svc.SetUserDisplayResolver(func(context.Context, string) (string, string, error) {
		return "Mario Rossi", "", nil
	})
	var failing atomic.Bool
	failing.Store(true)
	svc.SetOwnerRoleBinder(func(context.Context, string, string, string) error {
		if failing.Load() {
			return errors.New("binder down")
		}
		return nil
	})
	ctx := context.Background()
	const user = "0193abcd-0005-7abc-8def-000000000005"
	for i := 0; i < 70; i++ {
		if _, err := svc.EnsureTenantForUser(ctx, user); err == nil {
			t.Fatalf("failing call %d created a tenant", i)
		}
	}
	failing.Store(false)
	tn, err := svc.EnsureTenantForUser(ctx, user)
	if err != nil {
		t.Fatalf("EnsureTenantForUser after 70 rollbacks: %v", err)
	}
	again, err := svc.EnsureTenantForUser(ctx, user)
	if err != nil || again.UUID != tn.UUID {
		t.Fatalf("second call = %v, %v; want tenant %s", again, err, tn.UUID)
	}
}
