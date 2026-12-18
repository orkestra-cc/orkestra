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

func TestLoginRelease_BoundToTheHashAndNeverBelowZero(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1", "failedLoginCount": 1})

	// The password changed: nothing to take back.
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h-old", 1); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 1 {
		t.Fatalf("count = %d, want 1: a release on another hash must change nothing", count)
	}
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", 1); err != nil {
		t.Fatal(err)
	}
	// The run was cleared since (a success zeroed the count): a late
	// release must not take the count below zero.
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", 4); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 0 {
		t.Fatalf("count = %d, want 0", count)
	}
}

// Two right passwords in flight at once: reservations 1 and 2. The first
// release brings the count to 1, below the second reservation's number:
// bound to "count >= attempt" the second release matched nothing and left a
// right password counted as a failure, so repeated parallel sign-ins that
// end without a reset (an unverified email, a reused password) locked the
// account. Every reservation is taken back, whatever order the releases
// land in.
func TestLoginRelease_ParallelRightPasswordsLeaveNothingCounted(t *testing.T) {
	repo, cleanup := liveUserRepository(t)
	defer cleanup()
	ctx := context.Background()
	seedPINUser(t, repo, bson.M{"uuid": "u-1", "passwordHash": "h1"})

	first, err := repo.ReserveFailedLogin(ctx, "u-1", "h1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.ReserveFailedLogin(ctx, "u-1", "h1")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", first); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", second); err != nil {
		t.Fatal(err)
	}
	if count, _ := loginState(t, repo, "u-1"); count != 0 {
		t.Fatalf("count = %d after two right passwords, want 0", count)
	}

	// And a burst of them, released concurrently.
	const burst = 20
	attempts := make([]int, burst)
	for i := range attempts {
		if attempts[i], err = repo.ReserveFailedLogin(ctx, "u-1", "h1"); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func(attempt int) {
			defer wg.Done()
			if err := repo.ReleaseFailedLogin(ctx, "u-1", "h1", attempt); err != nil {
				t.Error(err)
			}
		}(attempts[i])
	}
	wg.Wait()
	if count, _ := loginState(t, repo, "u-1"); count != 0 {
		t.Fatalf("count = %d after a burst of right passwords, want 0", count)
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
