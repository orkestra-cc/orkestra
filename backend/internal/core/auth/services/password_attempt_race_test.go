package services

// The durable password lockout (User.FailedLoginCount against
// accountLockoutThreshold) was decided on the count each request READ, and
// the failure was counted only AFTER the argon2 verification. Requests that
// arrive together all read the same count, all pass every peek, and all
// verify: a parallel burst got one real verification per request, not
// accountLockoutThreshold. The tests below hold every real verification at
// a gate until each request of the burst has either reached it or
// answered, so the interleaving is the worst one, every time.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// gatedPasswordService counts real and dummy verifications and holds every
// REAL one until release is closed.
type gatedPasswordService struct {
	PasswordService
	mu          sync.Mutex
	real, dummy int
	entered     chan struct{}
	release     chan struct{}
}

func newGatedPasswordService(inner PasswordService, burst int) *gatedPasswordService {
	return &gatedPasswordService{PasswordService: inner, entered: make(chan struct{}, burst), release: make(chan struct{})}
}

func (g *gatedPasswordService) Verify(plain, encoded string) (bool, error) {
	if encoded == g.DummyHash() {
		g.mu.Lock()
		g.dummy++
		g.mu.Unlock()
		return g.PasswordService.Verify(plain, encoded)
	}
	g.mu.Lock()
	g.real++
	g.mu.Unlock()
	g.entered <- struct{}{}
	<-g.release
	return g.PasswordService.Verify(plain, encoded)
}

func (g *gatedPasswordService) counts() (real, dummy int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.real, g.dummy
}

// snapshotUsers hands every request its OWN copy of the user row, as the
// real store does (a decoded document), so the requests share nothing but
// the store. Each read can be held at a gate (readGate) to line the
// requests up after their read and before anything they write.
type snapshotUsers struct {
	*gateUserFake
	reads    chan struct{}
	readGate chan struct{}
}

func (s *snapshotUsers) GetUserForAuth(ctx context.Context, email string) (*iface.User, error) {
	u, err := s.gateUserFake.GetUserForAuth(ctx, email)
	if err != nil {
		return nil, err
	}
	s.gateUserFake.mu.Lock()
	cp := *u
	s.gateUserFake.mu.Unlock()
	if s.reads != nil {
		s.reads <- struct{}{}
		<-s.readGate
	}
	return &cp, nil
}

func (s *snapshotUsers) GetUserByID(ctx context.Context, id string) (*iface.User, error) {
	u, err := s.gateUserFake.GetUserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	s.gateUserFake.mu.Lock()
	cp := *u
	s.gateUserFake.mu.Unlock()
	return &cp, nil
}

func (f *gateUserFake) failedLoginCount(email string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.byEmail[email].FailedLoginCount
}

// raceFixture is a lockout fixture whose verifications are gated and whose
// user reads are snapshots.
type raceFixture struct {
	*lockoutFixture
	gate  *gatedPasswordService
	users *snapshotUsers
}

func newRaceFixture(t *testing.T, threshold, burst int) *raceFixture {
	t.Helper()
	f := newLockoutFixture(t, threshold)
	gate := newGatedPasswordService(f.pwd, burst)
	f.env.auth.passwordService = gate
	users := &snapshotUsers{gateUserFake: f.users}
	f.env.auth.userService = users
	return &raceFixture{lockoutFixture: f, gate: gate, users: users}
}

// runBurst starts burst concurrent calls of call, waits until each of them
// has either reached the verification gate or answered, then opens the
// gate and waits for all of them. With lineUpReads, every request first
// reads the user, and only then are they let go, one at a time, each one
// running until it reaches the gate or answers before the next one starts.
func (f *raceFixture) runBurst(t *testing.T, burst int, lineUpReads bool, call func() error) []error {
	t.Helper()
	if lineUpReads {
		f.users.reads = make(chan struct{}, burst)
		f.users.readGate = make(chan struct{})
	}
	errs := make([]error, burst)
	done := make(chan struct{}, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = call()
			done <- struct{}{}
		}(i)
	}
	timeout := time.After(30 * time.Second)
	progressed := 0
	waitOne := func() {
		select {
		case <-f.gate.entered:
		case <-done:
		case <-timeout:
			t.Fatalf("burst stuck after %d of %d requests", progressed, burst)
		}
		progressed++
	}
	if lineUpReads {
		for i := 0; i < burst; i++ {
			select {
			case <-f.users.reads:
			case <-timeout:
				t.Fatalf("only %d of %d requests read the user", i, burst)
			}
		}
		for i := 0; i < burst; i++ {
			f.users.readGate <- struct{}{}
			waitOne()
		}
	} else {
		for progressed < burst {
			waitOne()
		}
	}
	close(f.gate.release)
	wg.Wait()
	return errs
}

const raceThreshold = 5

func (f *raceFixture) login(password string) error {
	_, err := f.env.auth.Login(context.Background(), LoginInput{Email: "known@example.com", Password: password, IP: "203.0.113.77"})
	return err
}

// A parallel burst of wrong passwords gets at most accountLockoutThreshold
// real verifications, then the account is locked as after a serial run.
func TestPasswordLogin_ParallelBurstIsBoundedByTheThreshold(t *testing.T) {
	const burst = 4 * raceThreshold
	f := newRaceFixture(t, raceThreshold, burst)

	errs := f.runBurst(t, burst, false, func() error { return f.login("wrong password") })

	real, dummy := f.gate.counts()
	if real > raceThreshold {
		t.Fatalf("%d real verifications in a burst of %d, want at most %d", real, burst, raceThreshold)
	}
	if real+dummy != burst {
		t.Fatalf("%d real + %d dummy verifications for %d requests: every refusal must cost one verification", real, dummy, burst)
	}
	// Each request answers as a wrong password, or meets the lock if it
	// read the user after the lock was put in place: what a serial run, or
	// an unknown email's run through the email scope, answers.
	for i, err := range errs {
		if !errors.Is(err, ErrInvalidCredentials) && !errors.Is(err, ErrAccountLocked) {
			t.Fatalf("request %d: %v, want ErrInvalidCredentials or the lock", i, err)
		}
	}
	if !f.users.lockedUntilSet("known@example.com") {
		t.Fatal("the account must be locked after the burst")
	}
	// The next request meets the lock, as after a serial run.
	if err := f.login(correctTestPassword); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("a request after the burst = %v, want the lock", err)
	}
}

// Once a lock has expired, every request of a burst sees the expired lock.
// The first one clears it; the others must not clear it again, or each of
// them restarts the count at zero and gets verified.
func TestPasswordLogin_BurstOnAnExpiredLockIsBoundedByTheThreshold(t *testing.T) {
	const burst = 4 * raceThreshold
	f := newRaceFixture(t, raceThreshold, burst)
	f.users.setExpiredLock("known@example.com", raceThreshold)

	f.runBurst(t, burst, true, func() error { return f.login("wrong password") })

	if real, _ := f.gate.counts(); real > raceThreshold {
		t.Fatalf("%d real verifications after an expired lock, want at most %d", real, raceThreshold)
	}
	if !f.users.lockedUntilSet("known@example.com") {
		t.Fatal("the account must be locked again after the burst")
	}
}

// A password changed after the sign-in read the user is not verified any
// more, and the attempt spends nothing of the new password's budget.
func TestPasswordLogin_AttemptOnAPasswordChangedMeanwhileIsNotVerified(t *testing.T) {
	f := newRaceFixture(t, raceThreshold, 1)
	f.users.reads = make(chan struct{}, 1)
	f.users.readGate = make(chan struct{})
	errc := make(chan error, 1)
	go func() { errc <- f.login(correctTestPassword) }()
	<-f.users.reads
	if err := f.users.UpdatePasswordHash(context.Background(), knownTestUserUUID, "argon2id-of-a-new-password"); err != nil {
		t.Fatal(err)
	}
	close(f.users.readGate)
	close(f.gate.release)
	if err := <-errc; !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login with the replaced password = %v, want ErrInvalidCredentials", err)
	}
	real, dummy := f.gate.counts()
	if real != 0 {
		t.Fatalf("%d real verifications against a replaced password, want 0", real)
	}
	if dummy != 1 {
		t.Fatalf("%d dummy verifications, want 1: the answer must cost what a wrong password costs", dummy)
	}
	if got := f.users.failedLoginCount("known@example.com"); got != 0 {
		t.Fatalf("failedLoginCount = %d against the new password, want 0", got)
	}
}

// The authenticated routes that verify the current password share the
// same lockout, and so the same bound.
func TestChangePassword_ParallelBurstIsBoundedByTheThreshold(t *testing.T) {
	const burst = 4 * raceThreshold
	f := newRaceFixture(t, raceThreshold, burst)

	f.runBurst(t, burst, false, func() error {
		return f.env.auth.ChangePassword(context.Background(), ChangePasswordInput{
			UserUUID: knownTestUserUUID, Current: "wrong password", New: "a brand new passphrase 42", IP: "203.0.113.77",
		})
	})

	if real, _ := f.gate.counts(); real > raceThreshold {
		t.Fatalf("%d real verifications in a burst of %d, want at most %d", real, burst, raceThreshold)
	}
	if !f.users.lockedUntilSet("known@example.com") {
		t.Fatal("the account must be locked after the burst")
	}
}

// ===== serial behaviour, unchanged by the reservation =====

// A right password never counts as a failure, whatever the route answers
// next: the reservation is taken back.
func TestPasswordLogin_RightPasswordOnAnUnverifiedEmailCountsNothing(t *testing.T) {
	f := newLockoutFixture(t, raceThreshold)
	f.env.auth.requireEmailVerification = true
	f.users.mu.Lock()
	f.users.byEmail["known@example.com"].EmailVerified = false
	f.users.byEmail["known@example.com"].FailedLoginCount = 2
	f.users.mu.Unlock()

	_, err := f.env.auth.Login(context.Background(), LoginInput{Email: "known@example.com", Password: correctTestPassword, IP: "203.0.113.77"})
	if !errors.Is(err, ErrEmailNotVerified) {
		t.Fatalf("Login = %v, want ErrEmailNotVerified", err)
	}
	if got := f.users.failedLoginCount("known@example.com"); got != 2 {
		t.Fatalf("failedLoginCount = %d after a right password, want the 2 it had", got)
	}
}

func TestChangePassword_RightCurrentPasswordReusedCountsNothing(t *testing.T) {
	f := newLockoutFixture(t, raceThreshold)
	err := f.env.auth.ChangePassword(context.Background(), ChangePasswordInput{
		UserUUID: knownTestUserUUID, Current: correctTestPassword, New: correctTestPassword, IP: "203.0.113.77",
	})
	if !errors.Is(err, ErrPasswordReused) {
		t.Fatalf("ChangePassword = %v, want ErrPasswordReused", err)
	}
	if got := f.users.failedLoginCount("known@example.com"); got != 0 {
		t.Fatalf("failedLoginCount = %d after a right password, want 0", got)
	}
}

// A count already at the threshold with no lock (the request that should
// have locked never finished, or an administrator lowered the threshold)
// is refused unverified, as a wrong password, and the lock is put in place:
// the account can never stay unverifiable and unlocked. The budget does not
// grow with the count read, or the late readers of a burst would each be
// verified in turn.
func TestPasswordLogin_CountPastTheThresholdWithoutALockLocks(t *testing.T) {
	f := newLockoutFixture(t, raceThreshold)
	f.users.mu.Lock()
	f.users.byEmail["known@example.com"].FailedLoginCount = raceThreshold
	f.users.mu.Unlock()
	before := f.pwd.verifyCalls()

	_, err := f.env.auth.Login(context.Background(), LoginInput{Email: "known@example.com", Password: correctTestPassword, IP: "203.0.113.77"})
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login = %v, want ErrInvalidCredentials", err)
	}
	if n := f.pwd.verifyCalls() - before; n != 1 {
		t.Fatalf("%d verifications, want exactly 1 (the dummy one)", n)
	}
	if !f.users.lockedUntilSet("known@example.com") {
		t.Fatal("the account must be locked")
	}
}

// failingReserver is a store whose counting write fails while reads work
// (a primary refusing writes).
type failingReserver struct{ *gateUserFake }

func (failingReserver) ReserveFailedLogin(context.Context, string, string) (int, error) {
	return 0, errors.New("write concern timeout")
}

// An attempt that cannot be counted is not verified, and is answered as a
// wrong password: a 503 for known accounts only would tell them apart
// from unknown ones, which get 401 throughout.
func TestPasswordLogin_UncountableAttemptIsAWrongPassword(t *testing.T) {
	f := newRaceFixture(t, raceThreshold, 1)
	f.env.auth.userService = failingReserver{f.users.gateUserFake}
	close(f.gate.release)

	if err := f.login(correctTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login = %v, want ErrInvalidCredentials", err)
	}
	if real, dummy := f.gate.counts(); real != 0 || dummy != 1 {
		t.Fatalf("%d real and %d dummy verifications, want 0 and 1", real, dummy)
	}
}

// unboundUsers is a fork's provider that predates iface.LoginAttemptReserver.
type unboundUsers struct{ iface.UserProvider }

// A provider without the companion keeps counting and locking as before:
// after the verify, on the count it read.
func TestPasswordLogin_ProviderWithoutAttemptReserverStillLocks(t *testing.T) {
	f := newLockoutFixture(t, raceThreshold)
	f.env.auth.userService = unboundUsers{f.users}
	if f.env.auth.loginReserver() != nil {
		t.Fatal("the unbound provider must not offer the reservation")
	}
	for i := 1; i <= raceThreshold; i++ {
		_, err := f.env.auth.Login(context.Background(), LoginInput{Email: "known@example.com", Password: "wrong password", IP: "198.51.100.1"})
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if got := f.users.failedLoginCount("known@example.com"); got != i {
			t.Fatalf("failedLoginCount = %d after %d failures", got, i)
		}
	}
	if !f.users.lockedUntilSet("known@example.com") {
		t.Fatal("the account must be locked at the threshold")
	}
}
