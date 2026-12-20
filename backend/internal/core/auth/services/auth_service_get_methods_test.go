package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// newGetMethodsSvc wires a minimal *authService for the aggregator
// tests. Only userService and (optionally) mfaFactorRepo are needed;
// tenantProvider is left nil so the role-only RoleRequiresMFA branch
// is exercised.
//
// policyValues seeds the per-surface method policy the §4.8 password
// split reads: nil means "no keys set", which the compatibility rule
// reads as password login ON, matching the pre-toggle behaviour. The
// MFAGraceExpiresAt branch stays inert because the grace keys are
// absent, not because the reader is nil.
func newGetMethodsSvc(fake *adminUnlinkUserFake, factors *fakeFactorRepo, policyValues map[string]string) *authService {
	return &authService{
		userService:       fake,
		oauthProviderRepo: &mirrorOAuthRepo{users: fake},
		mfaFactorRepo:     factors,
		policy:            &AuthPolicyService{cs: &stubReader{values: policyValues}},
		audience:          PolicyAudienceOperator,
	}
}

func TestGetUserAuthMethods_PasswordOnly(t *testing.T) {
	t.Parallel()
	pwTime := time.Now().Add(-30 * 24 * time.Hour)
	last := time.Now().Add(-1 * time.Hour)
	fake := newAdminUnlinkUserFake()
	fake.seed(&iface.User{
		UUID:              "u1",
		Email:             "u1@example.com",
		Role:              "operator",
		PasswordHash:      "argon2id$...",
		PasswordUpdatedAt: &pwTime,
		EmailVerified:     true,
		LastLogin:         &last,
	})
	svc := newGetMethodsSvc(fake, newFakeFactorRepo(), nil)

	view, err := svc.GetUserAuthMethods(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if !view.HasUsablePassword {
		t.Errorf("HasUsablePassword = false, want true")
	}
	if view.PasswordUpdatedAt == nil || !view.PasswordUpdatedAt.Equal(pwTime) {
		t.Errorf("PasswordUpdatedAt mismatch")
	}
	if !view.EmailVerified {
		t.Errorf("EmailVerified = false, want true")
	}
	if view.LastLoginAt == nil || !view.LastLoginAt.Equal(last) {
		t.Errorf("LastLoginAt mismatch")
	}
	if view.MFARequired {
		t.Errorf("operator role should not require MFA")
	}
	if len(view.MFAFactors) != 0 {
		t.Errorf("MFAFactors should be empty, got %+v", view.MFAFactors)
	}
	if len(view.OAuthProviders) != 0 {
		t.Errorf("OAuthProviders should be empty")
	}
}

func TestGetUserAuthMethods_TOTPEnrolled(t *testing.T) {
	t.Parallel()
	fake := newAdminUnlinkUserFake()
	fake.seed(&iface.User{UUID: "u-totp", Role: "administrator", PasswordHash: "x"})

	enrolled := time.Now().Add(-7 * 24 * time.Hour)
	used := time.Now().Add(-2 * time.Hour)
	factors := newFakeFactorRepo()
	_ = factors.Insert(context.Background(), &models.MFAFactorDoc{
		UUID:              "fact-1",
		UserUUID:          "u-totp",
		Type:              models.MFAFactorTOTP,
		VerifiedAt:        &enrolled,
		LastUsedAt:        &used,
		BackupCodesHashed: []string{"h1", "h2", "h3", "h4", "h5"},
	})
	svc := newGetMethodsSvc(fake, factors, nil)

	view, err := svc.GetUserAuthMethods(context.Background(), "u-totp")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if !view.MFARequired {
		t.Errorf("administrator role must require MFA")
	}
	if len(view.MFAFactors) != 1 {
		t.Fatalf("expected 1 MFA factor, got %d", len(view.MFAFactors))
	}
	totp := view.MFAFactors[0]
	if totp.Type != string(models.MFAFactorTOTP) {
		t.Errorf("type = %q, want totp", totp.Type)
	}
	if totp.BackupCodesRemaining != 5 {
		t.Errorf("BackupCodesRemaining = %d, want 5", totp.BackupCodesRemaining)
	}
	if totp.EnrolledAt == nil || !totp.EnrolledAt.Equal(enrolled) {
		t.Errorf("EnrolledAt mismatch")
	}
}

func TestGetUserAuthMethods_BothFactors(t *testing.T) {
	t.Parallel()
	fake := newAdminUnlinkUserFake()
	fake.seed(&iface.User{UUID: "u-both", Role: "administrator", PasswordHash: "x"})

	factors := newFakeFactorRepo()
	totpEnrolled := time.Now().Add(-30 * 24 * time.Hour)
	_ = factors.Insert(context.Background(), &models.MFAFactorDoc{
		UUID:              "fact-totp",
		UserUUID:          "u-both",
		Type:              models.MFAFactorTOTP,
		VerifiedAt:        &totpEnrolled,
		BackupCodesHashed: []string{"h1"},
	})
	wAtCreated := time.Now().Add(-1 * 24 * time.Hour)
	_ = factors.Insert(context.Background(), &models.MFAFactorDoc{
		UUID:     "fact-wa",
		UserUUID: "u-both",
		Type:     models.MFAFactorWebAuthn,
		WebAuthnCredentials: []models.WebAuthnCredential{
			{CredentialID: []byte{0x01, 0x02, 0x03}, Name: "MacBook Touch ID", CreatedAt: wAtCreated},
		},
	})
	svc := newGetMethodsSvc(fake, factors, nil)

	view, err := svc.GetUserAuthMethods(context.Background(), "u-both")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if len(view.MFAFactors) != 2 {
		t.Fatalf("expected 2 factors, got %d (%+v)", len(view.MFAFactors), view.MFAFactors)
	}
	var sawTOTP, sawWA bool
	for _, f := range view.MFAFactors {
		switch f.Type {
		case string(models.MFAFactorTOTP):
			sawTOTP = true
			if f.BackupCodesRemaining != 1 {
				t.Errorf("totp backup codes = %d, want 1", f.BackupCodesRemaining)
			}
		case string(models.MFAFactorWebAuthn):
			sawWA = true
			if len(f.Credentials) != 1 {
				t.Errorf("webauthn credentials = %d, want 1", len(f.Credentials))
			} else if f.Credentials[0].Name != "MacBook Touch ID" {
				t.Errorf("credential name = %q", f.Credentials[0].Name)
			} else if f.Credentials[0].CredentialID != "AQID" {
				// base64url(0x01,0x02,0x03) = "AQID" (no padding)
				t.Errorf("credential id = %q, want AQID", f.Credentials[0].CredentialID)
			}
		}
	}
	if !sawTOTP || !sawWA {
		t.Errorf("expected both TOTP and WebAuthn factors, sawTOTP=%v sawWA=%v", sawTOTP, sawWA)
	}
}

func TestGetUserAuthMethods_OAuthOnly(t *testing.T) {
	t.Parallel()
	fake := newAdminUnlinkUserFake()
	linked := time.Now().Add(-90 * 24 * time.Hour)
	fake.seed(&iface.User{
		UUID:         "u-oauth",
		Role:         "operator",
		PasswordHash: "", // no password
		OAuthLinks: []iface.OAuthLink{
			{Provider: "google", ProviderID: "g-1", Email: "u@x.test", IsActive: true, IsPrimary: true, LinkedAt: linked},
			{Provider: "github", ProviderID: "gh-1", Email: "u@x.test", IsActive: false}, // inactive — should be filtered out
		},
	})
	svc := newGetMethodsSvc(fake, newFakeFactorRepo(), nil)

	view, err := svc.GetUserAuthMethods(context.Background(), "u-oauth")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if view.HasUsablePassword {
		t.Errorf("HasUsablePassword = true, want false (OAuth-only)")
	}
	if len(view.OAuthProviders) != 1 {
		t.Fatalf("expected 1 active OAuth provider, got %d", len(view.OAuthProviders))
	}
	if view.OAuthProviders[0].Provider != "google" {
		t.Errorf("provider = %q, want google", view.OAuthProviders[0].Provider)
	}
	if !view.OAuthProviders[0].IsPrimary {
		t.Errorf("expected IsPrimary=true on the active link")
	}
}

func TestGetUserAuthMethods_UnknownUser(t *testing.T) {
	t.Parallel()
	svc := newGetMethodsSvc(newAdminUnlinkUserFake(), newFakeFactorRepo(), nil)
	_, err := svc.GetUserAuthMethods(context.Background(), "missing")
	if err == nil {
		t.Errorf("expected error for unknown user")
	}
}

func TestGetUserAuthMethods_RejectsEmptyTarget(t *testing.T) {
	t.Parallel()
	svc := newGetMethodsSvc(newAdminUnlinkUserFake(), newFakeFactorRepo(), nil)
	_, err := svc.GetUserAuthMethods(context.Background(), "")
	if err == nil {
		t.Errorf("expected error for empty target")
	}
}

// PR 3 §4.8: the view separates "hash present" from "method usable".
func TestGetUserAuthMethods_PasswordSplit(t *testing.T) {
	t.Parallel()
	fake := newAdminUnlinkUserFake()
	fake.seed(&iface.User{UUID: "u1", Email: "u1@example.com", Role: "operator", PasswordHash: "argon2id$..."})

	on := newGetMethodsSvc(fake, newFakeFactorRepo(), nil)
	view, err := on.GetUserAuthMethods(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if !view.HasPasswordSet || !view.PasswordUsableForLogin || !view.HasUsablePassword {
		t.Fatalf("method on: want all three true, got %+v", view)
	}

	off := newGetMethodsSvc(fake, newFakeFactorRepo(), map[string]string{"passwordLoginEnabledAdmin": "false"})
	view, err = off.GetUserAuthMethods(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetUserAuthMethods: %v", err)
	}
	if !view.HasPasswordSet || view.PasswordUsableForLogin {
		t.Fatalf("method off: hash stays set, usable must be false, got %+v", view)
	}
	if !view.HasUsablePassword {
		t.Fatal("deprecated alias must mirror hasPasswordSet, not usability")
	}
}

func TestGetUserAuthMethods_PolicyOutageIs503Shaped(t *testing.T) {
	t.Parallel()
	fake := newAdminUnlinkUserFake()
	fake.seed(&iface.User{UUID: "u1", Email: "u1@example.com", Role: "operator", PasswordHash: "argon2id$..."})
	svc := newGetMethodsSvc(fake, newFakeFactorRepo(), nil)
	svc.policy = &AuthPolicyService{cs: &stubReader{rawErr: errors.New("mongo down")}}
	if _, err := svc.GetUserAuthMethods(context.Background(), "u1"); !errors.Is(err, ErrAuthPolicyUnavailable) {
		t.Fatalf("want ErrAuthPolicyUnavailable, got %v", err)
	}
}

// The view reports the obligation the live policy imposes, the one sign-in
// applies: with the mfaEnabled switch off an administrator owes no factor,
// and a configured role list replaces the built-in one.
func TestGetUserAuthMethods_MFARequiredFollowsThePolicy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		role   string
		policy map[string]string
		want   bool
	}{
		"switch off":            {"administrator", map[string]string{"mfaEnabled": "false"}, false},
		"switch on":             {"administrator", map[string]string{"mfaEnabled": "true"}, true},
		"configured role list":  {"operator", map[string]string{"mfaEnabled": "true", "mfaRequiredForRoles": "operator"}, true},
		"role outside the list": {"administrator", map[string]string{"mfaEnabled": "true", "mfaRequiredForRoles": "operator"}, false},
	} {
		fake := newAdminUnlinkUserFake()
		fake.seed(&iface.User{UUID: "u-policy", Role: tc.role, PasswordHash: "x"})
		view, err := newGetMethodsSvc(fake, newFakeFactorRepo(), tc.policy).GetUserAuthMethods(context.Background(), "u-policy")
		if err != nil {
			t.Fatalf("%s: GetUserAuthMethods: %v", name, err)
		}
		if view.MFARequired != tc.want {
			t.Errorf("%s: MFARequired = %v, want %v", name, view.MFARequired, tc.want)
		}
	}
}
