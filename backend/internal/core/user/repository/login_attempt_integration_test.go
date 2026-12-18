package repository

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/orkestra/backend/pkg/sdk/iface"
	"go.mongodb.org/mongo-driver/bson"
)

func loginState(t *testing.T, repo *mongoUserRepository, uuid string) (int, *time.Time) {
	t.Helper()
	u, err := repo.GetByID(context.Background(), uuid)
	if err != nil {
		t.Fatal(err)
	}
	return u.FailedLoginCount, u.LockedUntil
}

func TestLoginReserve_CountsOnlyAgainstTheExpectedHash(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1", "failedLoginCount": 2})
	seedPINUser(t, repo, bson.M{"uuid": "u-deleted", "passwordHash": "h1", "deletedAt": time.Now()})

	n, err := repo.ReserveFailedLogin(ctx, "u-1", "h1")
	if err != nil || n != 3 {
		t.Fatalf("reserve = %d, %v; want 3", n, err)
	}
	if _, err := repo.ReserveFailedLogin(ctx, "u-1", "h-old"); !errors.Is(err, iface.ErrPasswordChanged) {
		t.Fatalf("reserve on another hash = %v, want ErrPasswordChanged", err)
	}
	if _, err := repo.ReserveFailedLogin(ctx, "u-deleted", "h1"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("reserve on a deleted user = %v, want ErrUserNotFound", err)
	}
	if _, err := repo.ReserveFailedLogin(ctx, "u-missing", "h1"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("reserve on a missing user = %v, want ErrUserNotFound", err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 3 {
		t.Fatalf("count = %d, want 3: a refused reservation counts nothing", count)
	}
}

// Concurrent reservations each get a distinct count.
func TestLoginReserve_ConcurrentReservationsAreDistinct(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1"})

	const burst = 20
	seen := make([]int, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n, err := repo.ReserveFailedLogin(ctx, "u-1", "h1")
			if err != nil {
				t.Error(err)
			}
			seen[i] = n
		}(i)
	}
	wg.Wait()
	got := map[int]bool{}
	for _, n := range seen {
		got[n] = true
	}
	for n := 1; n <= burst; n++ {
		if !got[n] {
			t.Fatalf("count %d never returned: %v", n, seen)
		}
	}
}

func TestLoginRelease_OnlyWithinTheSameRun(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1", "failedLoginCount": 3})

	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", 3); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 2 {
		t.Fatalf("count = %d after a release, want 2", count)
	}
	// The run was cleared since reservation 5: nothing to take back.
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", 5); err != nil {
		t.Fatal(err)
	}
	// The password changed: nothing to take back either.
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h-old", 1); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 2 {
		t.Fatalf("count = %d, want 2: a release outside its run must change nothing", count)
	}
}

func TestLoginLock_BoundToHashRunAndNoLiveLock(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1", "failedLoginCount": 5})
	until := time.Now().Add(15 * time.Minute).Truncate(time.Millisecond)

	// Another password, or a run cleared since: no lock.
	if err := repo.LockLogin(ctx, "u-1", "h-old", 5, until); err != nil {
		t.Fatal(err)
	}
	if err := repo.LockLogin(ctx, "u-1", "h1", 6, until); err != nil {
		t.Fatal(err)
	}
	if _, lock := loginState(t, repo, "u-1"); lock != nil {
		t.Fatalf("lock = %v, want none", lock)
	}
	if err := repo.LockLogin(ctx, "u-1", "h1", 5, until); err != nil {
		t.Fatal(err)
	}
	if _, lock := loginState(t, repo, "u-1"); lock == nil || !lock.Equal(until) {
		t.Fatalf("lock = %v, want %v", lock, until)
	}
	// A live lock is never extended.
	if err := repo.LockLogin(ctx, "u-1", "h1", 5, until.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, lock := loginState(t, repo, "u-1"); lock == nil || !lock.Equal(until) {
		t.Fatalf("lock = %v, want the first one, %v", lock, until)
	}
}

func TestLoginClearExpiredLock_OnlyTheLockItRead(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	expired := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1", "failedLoginCount": 5, "lockedUntil": expired})

	// Another (older) lock value: nothing cleared.
	if err := repo.ClearExpiredLoginLock(ctx, "u-1", expired.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if count, lock := loginState(t, repo, "u-1"); count != 5 || lock == nil {
		t.Fatalf("count=%d lock=%v, want untouched", count, lock)
	}
	// The value read with the user (round-tripped through the driver).
	_, read := loginState(t, repo, "u-1")
	if err := repo.ClearExpiredLoginLock(ctx, "u-1", *read); err != nil {
		t.Fatal(err)
	}
	if count, lock := loginState(t, repo, "u-1"); count != 0 || lock != nil {
		t.Fatalf("count=%d lock=%v, want cleared", count, lock)
	}
	// A second request of the same burst: the run the first one started
	// is left alone.
	if _, err := repo.ReserveFailedLogin(ctx, "u-1", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := repo.ClearExpiredLoginLock(ctx, "u-1", *read); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 1 {
		t.Fatalf("count = %d, want 1: a stale clear must not restart the run", count)
	}
}
