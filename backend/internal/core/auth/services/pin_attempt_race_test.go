package services

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// pinStoreInterleaved runs between once just before the sign-in reserves its
// attempt: what another request or an administrator writes after the
// sign-in read the user and before it counted the attempt.
type pinStoreInterleaved struct {
	*pinStoreFake
	once    sync.Once
	between func()
}

func (s *pinStoreInterleaved) RecordFailedPIN(ctx context.Context, userUUID string) (int, error) {
	s.once.Do(s.between)
	return s.pinStoreFake.RecordFailedPIN(ctx, userUUID)
}

func (s *pinStoreInterleaved) ReserveFailedPIN(ctx context.Context, userUUID, expectedHash string) (int, error) {
	s.once.Do(s.between)
	return s.pinStoreFake.ReserveFailedPIN(ctx, userUUID, expectedHash)
}

// newInterleavedPINFixture sets the worker's PIN and puts between in front
// of the attempt reservation, with real and dummy verifications counted.
func newInterleavedPINFixture(t *testing.T, between func(f *pinFixture)) (*pinFixture, *passwordVerifyCounter) {
	t.Helper()
	f := newPINFixture(t, map[string]string{"pinRequiresTrustedDevice": "false", "accountLockoutThreshold": "1000", "ipLockoutThreshold": "1000"})
	if err := f.svc.AdminSetPIN(context.Background(), "admin-1", pinWorkerUUID, goodPIN); err != nil {
		t.Fatal(err)
	}
	counter := &passwordVerifyCounter{PasswordService: f.svc.passwords}
	f.svc.passwords = counter
	f.svc.store = &pinStoreInterleaved{pinStoreFake: f.store, between: func() { between(f) }}
	return f, counter
}

func (f *pinFixture) loginNoDevice(pin string) error {
	_, err := f.svc.Login(context.Background(), PINLoginInput{Username: pinWorker, PIN: pin, IP: "10.0.0.9"})
	return err
}

// A PIN removed after the sign-in read it (another request reached the cap,
// or an administrator removed it) is not verified any more, and the attempt
// leaves no failure count on a user who has no PIN.
func TestPIN_AttemptOnAPINRemovedMeanwhileIsNotVerified(t *testing.T) {
	f, counter := newInterleavedPINFixture(t, func(f *pinFixture) {
		if err := f.store.ClearPIN(context.Background(), pinWorkerUUID, ""); err != nil {
			t.Error(err)
		}
	})

	if err := f.loginNoDevice("99999"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login = %v, want ErrInvalidCredentials", err)
	}
	if counter.real != 0 {
		t.Fatalf("%d real verifications against a removed PIN, want 0", counter.real)
	}
	if counter.dummy != 1 {
		t.Fatalf("%d dummy verifications, want 1: the answer must cost what a wrong PIN costs", counter.dummy)
	}
	if got := f.user(t).PINFailedCount; got != 0 {
		t.Fatalf("pinFailedCount = %d on a user without a PIN, want 0", got)
	}
}

// A PIN replaced after the sign-in read it: the old PIN is not verified, and
// the attempt does not spend the new PIN's failure budget.
func TestPIN_AttemptOnAPINReplacedMeanwhileSpendsNothing(t *testing.T) {
	f, counter := newInterleavedPINFixture(t, func(f *pinFixture) {
		if err := f.svc.AdminSetPIN(context.Background(), "admin-1", pinWorkerUUID, "73915"); err != nil {
			t.Error(err)
		}
	})

	if err := f.loginNoDevice(goodPIN); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login with the replaced PIN = %v, want ErrInvalidCredentials", err)
	}
	if counter.real != 0 {
		t.Fatalf("%d real verifications against a replaced PIN, want 0", counter.real)
	}
	if counter.dummy != 1 {
		t.Fatalf("%d dummy verifications, want 1", counter.dummy)
	}
	if got := f.user(t).PINFailedCount; got != 0 {
		t.Fatalf("the new PIN's failure count = %d, want 0", got)
	}
}

// A user deleted after the sign-in read it gets the generic wrong-PIN
// answer, at its cost, not an outage.
func TestPIN_AttemptOnAUserDeletedMeanwhileIsAWrongPIN(t *testing.T) {
	f, counter := newInterleavedPINFixture(t, func(f *pinFixture) {
		f.store.users.softDelete(pinWorkerUUID)
	})

	if err := f.loginNoDevice(goodPIN); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login = %v, want ErrInvalidCredentials", err)
	}
	if counter.real != 0 || counter.dummy != 1 {
		t.Fatalf("%d real and %d dummy verifications, want 0 and 1", counter.real, counter.dummy)
	}
}

// pinStoreUnbound is a fork's store that predates iface.PINAttemptReserver.
type pinStoreUnbound struct{ iface.PINCredentialStore }

// A store without the bound reservation keeps the PIN method working, with
// the unbound count it had before.
func TestPIN_StoreWithoutAttemptReserverStillCounts(t *testing.T) {
	f := newPINFixture(t, map[string]string{"pinRequiresTrustedDevice": "false", "accountLockoutThreshold": "1000", "ipLockoutThreshold": "1000"})
	if err := f.svc.AdminSetPIN(context.Background(), "admin-1", pinWorkerUUID, goodPIN); err != nil {
		t.Fatal(err)
	}
	f.svc.store = pinStoreUnbound{f.store}
	if _, ok := f.svc.store.(iface.PINAttemptReserver); ok {
		t.Fatal("the unbound store must not offer the bound reservation")
	}
	if err := f.loginNoDevice("99999"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong PIN: %v", err)
	}
	if got := f.user(t).PINFailedCount; got != 1 {
		t.Fatalf("pinFailedCount = %d, want 1", got)
	}
	if err := f.loginNoDevice(goodPIN); err != nil {
		t.Fatalf("right PIN: %v", err)
	}
}
