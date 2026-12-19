package services

import (
	"context"
	"errors"
	"testing"
)

// A PIN signs in without a second factor, so a user who enrolled one
// cannot sign in with a PIN: the factor would be skipped.
func TestPIN_EnrolledFactorRefusesThePIN(t *testing.T) {
	f := newPINFixture(t, nil)
	secret := f.enrolledDevice(t)
	factors := newFakeFactorRepo()
	f.svc.login.mfaFactorRepo = factors
	enrollTOTP(t, factors, pinWorkerUUID)

	resp, err := f.login(goodPIN, secret)
	if !errors.Is(err, ErrPINNotAllowed) || resp != nil {
		t.Fatalf("Login = %s, %v; want ErrPINNotAllowed", describeLogin(resp), err)
	}
	if err := f.svc.AdminSetPIN(context.Background(), "admin-1", pinWorkerUUID, "73915"); !errors.Is(err, ErrPINNotAllowed) {
		t.Fatalf("AdminSetPIN = %v, want ErrPINNotAllowed", err)
	}
}

func TestPIN_PasskeyRefusesThePIN(t *testing.T) {
	f := newPINFixture(t, nil)
	secret := f.enrolledDevice(t)
	f.svc.login.webauthnAvailability = passkeyChecker{has: true}

	if _, err := f.login(goodPIN, secret); !errors.Is(err, ErrPINNotAllowed) {
		t.Fatalf("Login = %v, want ErrPINNotAllowed", err)
	}
}

func TestPIN_FactorReadFailureRefusesThePIN(t *testing.T) {
	f := newPINFixture(t, nil)
	secret := f.enrolledDevice(t)
	f.svc.login.mfaFactorRepo = failingFactorRepo{}

	resp, err := f.login(goodPIN, secret)
	if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
		t.Fatalf("Login = %s, %v; want ErrAuthPolicyUnavailable", describeLogin(resp), err)
	}
}

func TestPIN_SessionOfAUserWhoEnrolledAFactorEnds(t *testing.T) {
	f := newPINFixture(t, nil)
	f.enrolledDevice(t)
	factors := newFakeFactorRepo()
	f.svc.login.mfaFactorRepo = factors
	if err := f.svc.CheckPINSession(context.Background(), pinWorkerUUID, "tab-1"); err != nil {
		t.Fatalf("CheckPINSession before the factor: %v", err)
	}
	enrollTOTP(t, factors, pinWorkerUUID)
	if err := f.svc.CheckPINSession(context.Background(), pinWorkerUUID, "tab-1"); !errors.Is(err, ErrRefreshSessionInactive) {
		t.Fatalf("CheckPINSession after the factor = %v, want ErrRefreshSessionInactive", err)
	}
}
