package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/repository"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// A second factor the user enrolled is asked at every sign-in, whatever
// their role and whatever the mfaEnabled switch says. The switch and the
// role list decide who is OBLIGED to hold a factor; they never decide
// whether a factor someone holds is asked for.

// failingFactorRepo answers every factor read with an error, so a test
// can prove a sign-in does not read the outage as "no factor".
type failingFactorRepo struct {
	repository.MFAFactorRepository
}

func (failingFactorRepo) FindByUserAndType(context.Context, string, authModels.MFAFactorType) (*authModels.MFAFactorDoc, error) {
	return nil, errors.New("factor store unavailable")
}

// passkeyChecker is the WebAuthn availability seam with a fixed answer.
type passkeyChecker struct {
	has bool
	err error
}

func (c passkeyChecker) HasWebAuthnCredentials(context.Context, string) (bool, error) {
	return c.has, c.err
}

// trustingDeviceTrust trusts every device: the remembered-device grant
// keeps working for a user who is not obliged to hold a factor.
type trustingDeviceTrust struct {
	recordingDeviceTrust
	asked int
}

func (d *trustingDeviceTrust) IsTrusted(context.Context, string, string, string) (bool, *authModels.DeviceTrustDoc, error) {
	d.asked++
	return true, &authModels.DeviceTrustDoc{GrantedAMR: "otp"}, nil
}

func enrollTOTP(t *testing.T, repo *fakeFactorRepo, userUUID string) {
	t.Helper()
	if err := repo.Insert(context.Background(), &authModels.MFAFactorDoc{
		UUID: "factor-" + userUUID, UserUUID: userUUID, Type: authModels.MFAFactorTOTP,
	}); err != nil {
		t.Fatalf("Insert factor: %v", err)
	}
}

const enrolledPassword = "correct-horse-battery"

// passwordLoginEnv builds a password login over the gate fakes with the
// MFA seams wired, for one audience and one mfaEnabled value.
func passwordLoginEnv(t *testing.T, aud PolicyAudience, mfaEnabled string) (*gatesEnv, *iface.User, *fakeFactorRepo) {
	t.Helper()
	env := newGatesEnv(t, aud, map[string]string{"mfaEnabled": mfaEnabled}, nil)
	user := env.hashedUser("enrolled-"+mfaEnabled+"@example.com", enrolledPassword)
	user.Role = "operator" // not a privileged role: nobody obliges this user
	factors := newFakeFactorRepo()
	env.auth.mfaFactorRepo = factors
	env.auth.mfaChallengeService = newFakeMFAChallenge()
	return env, user, factors
}

func TestLogin_EnrolledFactorIsAskedWhateverTheRoleAndSwitch(t *testing.T) {
	for _, aud := range []PolicyAudience{PolicyAudienceOperator, PolicyAudienceClient} {
		for _, mfaEnabled := range []string{"false", "true"} {
			t.Run(string(aud)+"/mfaEnabled="+mfaEnabled, func(t *testing.T) {
				env, user, factors := passwordLoginEnv(t, aud, mfaEnabled)
				enrollTOTP(t, factors, user.UUID)

				resp, err := env.auth.Login(context.Background(), LoginInput{
					Email: user.Email, Password: enrolledPassword, DeviceID: "device-1",
				})
				if err != nil {
					t.Fatalf("Login: %v", err)
				}
				if !resp.RequiresMFA || resp.MFAToken == "" {
					t.Fatalf("response = %s, want the factor asked", describeLogin(resp))
				}
				if resp.AccessToken != "" || resp.RefreshToken != "" {
					t.Fatal("a partial response must carry no token")
				}
			})
		}
	}
}

func TestLogin_PasskeyOnlyIsAskedWithMFAOff(t *testing.T) {
	env, user, _ := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	env.auth.webauthnAvailability = passkeyChecker{has: true}

	resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !resp.RequiresMFA || !resp.WebAuthnAvailable || resp.AccessToken != "" {
		t.Fatalf("response = %s, want the passkey asked", describeLogin(resp))
	}
}

func TestLogin_FactorReadFailureNeverSignsInSilently(t *testing.T) {
	t.Run("totp store", func(t *testing.T) {
		env, user, _ := passwordLoginEnv(t, PolicyAudienceOperator, "false")
		env.auth.mfaFactorRepo = failingFactorRepo{}
		resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
		if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
			t.Fatalf("Login = %s, %v; want ErrAuthPolicyUnavailable and no response", describeLogin(resp), err)
		}
	})
	t.Run("passkey store", func(t *testing.T) {
		env, user, _ := passwordLoginEnv(t, PolicyAudienceOperator, "false")
		env.auth.webauthnAvailability = passkeyChecker{err: errors.New("passkey store unavailable")}
		resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
		if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
			t.Fatalf("Login = %s, %v; want ErrAuthPolicyUnavailable and no response", describeLogin(resp), err)
		}
	})
}

func TestLogin_NoFactorAndNoObligationStillSignsIn(t *testing.T) {
	for _, mfaEnabled := range []string{"false", "true"} {
		env, user, _ := passwordLoginEnv(t, PolicyAudienceOperator, mfaEnabled)
		resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
		if err != nil {
			t.Fatalf("mfaEnabled=%s: Login: %v", mfaEnabled, err)
		}
		if resp.RequiresMFA || resp.AccessToken == "" || resp.MFAEnrollmentRequired {
			t.Fatalf("mfaEnabled=%s: response = %s, want a plain sign-in", mfaEnabled, describeLogin(resp))
		}
	}
}

// The first super_admin of a fresh install, with the switch at its
// default (off) and no factor, still signs in with the password alone:
// the reason the switch ships off is untouched.
func TestLogin_PrivilegedWithoutFactorAndMFAOffSignsIn(t *testing.T) {
	env, user, _ := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	user.Role = SystemRoleSuperAdmin
	resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if resp.RequiresMFA || resp.MFAEnrollmentRequired || resp.AccessToken == "" {
		t.Fatalf("response = %s, want a plain sign-in", describeLogin(resp))
	}
}

func TestLogin_TrustedDeviceStillSkipsThePromptForAnEnrolledUser(t *testing.T) {
	env, user, factors := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	enrollTOTP(t, factors, user.UUID)
	trust := &trustingDeviceTrust{}
	env.auth.deviceTrust = trust

	resp, err := env.auth.Login(context.Background(), LoginInput{
		Email: user.Email, Password: enrolledPassword, DeviceID: "remembered", Fingerprint: "fp",
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if resp.RequiresMFA || resp.AccessToken == "" || trust.asked != 1 {
		t.Fatalf("response = %s (trust asked %d), want a full sign-in through the trusted device", describeLogin(resp), trust.asked)
	}
	claims, err := env.jwt.ValidateAccessToken(resp.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if !amrContains(claims.AMR, authModels.DeviceTrustAMR) {
		t.Fatalf("amr = %v, want the device_trust annotation", claims.AMR)
	}
}

// describeLogin prints what a test needs to read from a login answer,
// never the tokens themselves.
func describeLogin(resp *authModels.TokenResponse) string {
	if resp == nil {
		return "<nil>"
	}
	return fmt.Sprintf("{tokens:%t requiresMFA:%t mfaToken:%t webauthn:%t enrollmentRequired:%t}",
		resp.AccessToken != "" || resp.RefreshToken != "", resp.RequiresMFA, resp.MFAToken != "",
		resp.WebAuthnAvailable, resp.MFAEnrollmentRequired)
}

func amrContains(amr []string, want string) bool {
	for _, m := range amr {
		if m == want {
			return true
		}
	}
	return false
}

// --- OAuth ---

func TestOAuthLogin_EnrolledFactorIsAskedWithMFAOff(t *testing.T) {
	factors := newFakeFactorRepo()
	user := activeUser("oauth-enrolled@example.com", "x")
	enrollTOTP(t, factors, user.UUID)
	svc := &authService{
		mfaFactorRepo:       factors,
		mfaChallengeService: NewMFAChallengeService(NewMemoryOAuthStateStore()),
		policy:              NewAuthPolicyServiceForTest(map[string]string{"mfaEnabled": "false"}),
	}
	resp, err := svc.GenerateEnhancedTokenPair(context.Background(), user, &authModels.DeviceInfo{DeviceID: "d"}, &authModels.SecurityContext{IPAddress: "203.0.113.9"})
	if err != nil {
		t.Fatalf("GenerateEnhancedTokenPair: %v", err)
	}
	if !resp.RequiresMFA || resp.MFAToken == "" || resp.AccessToken != "" {
		t.Fatalf("response = %s, want the factor asked", describeLogin(resp))
	}
}

func TestOAuthLogin_FactorReadFailureNeverSignsInSilently(t *testing.T) {
	user := activeUser("oauth-outage@example.com", "x")
	for name, svc := range map[string]*authService{
		"totp store": {
			mfaFactorRepo:       failingFactorRepo{},
			mfaChallengeService: NewMFAChallengeService(NewMemoryOAuthStateStore()),
		},
		"passkey store": {
			mfaFactorRepo:        newFakeFactorRepo(),
			mfaChallengeService:  NewMFAChallengeService(NewMemoryOAuthStateStore()),
			webauthnAvailability: passkeyChecker{err: errors.New("passkey store unavailable")},
		},
	} {
		resp, err := svc.GenerateEnhancedTokenPair(context.Background(), user, &authModels.DeviceInfo{DeviceID: "d"}, &authModels.SecurityContext{IPAddress: "203.0.113.9"})
		if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
			t.Fatalf("%s: GenerateEnhancedTokenPair = %s, %v; want ErrAuthPolicyUnavailable", name, describeLogin(resp), err)
		}
	}
}

// An enrolled factor without a challenge service to ask it is a wiring
// fault, not a reason to hand out a full token.
func TestOAuthLogin_EnrolledFactorWithoutChallengeServiceFailsClosed(t *testing.T) {
	factors := newFakeFactorRepo()
	user := activeUser("oauth-unwired@example.com", "x")
	enrollTOTP(t, factors, user.UUID)
	svc := &authService{mfaFactorRepo: factors}
	resp, err := svc.GenerateEnhancedTokenPair(context.Background(), user, &authModels.DeviceInfo{DeviceID: "d"}, &authModels.SecurityContext{IPAddress: "203.0.113.9"})
	if err == nil || resp != nil {
		t.Fatalf("GenerateEnhancedTokenPair = %s, %v; want an error", describeLogin(resp), err)
	}
}

func enrollPasskeyRow(t *testing.T, repo *fakeFactorRepo, userUUID string) {
	t.Helper()
	if err := repo.Insert(context.Background(), &authModels.MFAFactorDoc{
		UUID: "passkey-" + userUUID, UserUUID: userUUID, Type: authModels.MFAFactorWebAuthn,
		WebAuthnCredentials: []authModels.WebAuthnCredential{{CredentialID: []byte("cred-1")}},
	}); err != nil {
		t.Fatalf("Insert passkey: %v", err)
	}
}

// A passkey stored for the user counts even when the WebAuthn checker is
// not wired (the relying party is misconfigured): with no other factor to
// ask, the sign-in is refused as an outage, never let in on the password.
func TestLogin_StoredPasskeyWithoutWebAuthnWiredFailsClosed(t *testing.T) {
	env, user, factors := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	enrollPasskeyRow(t, factors, user.UUID)
	env.auth.webauthnAvailability = nil

	resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
	if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
		t.Fatalf("Login = %s, %v; want ErrAuthPolicyUnavailable", describeLogin(resp), err)
	}
}

// With a TOTP as well, the unwired passkey is simply not offered: the
// code is asked and webauthnAvailable stays false.
func TestLogin_StoredPasskeyWithoutWebAuthnWiredStillAsksTheTOTP(t *testing.T) {
	env, user, factors := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	enrollPasskeyRow(t, factors, user.UUID)
	enrollTOTP(t, factors, user.UUID)
	env.auth.webauthnAvailability = nil

	resp, err := env.auth.Login(context.Background(), LoginInput{Email: user.Email, Password: enrolledPassword})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !resp.RequiresMFA || resp.WebAuthnAvailable || resp.AccessToken != "" {
		t.Fatalf("response = %s, want the TOTP asked and no passkey offered", describeLogin(resp))
	}
}

func TestOAuthLogin_StoredPasskeyWithoutWebAuthnWiredFailsClosed(t *testing.T) {
	factors := newFakeFactorRepo()
	user := activeUser("oauth-passkey@example.com", "x")
	enrollPasskeyRow(t, factors, user.UUID)
	svc := &authService{
		mfaFactorRepo:       factors,
		mfaChallengeService: NewMFAChallengeService(NewMemoryOAuthStateStore()),
	}
	resp, err := svc.GenerateEnhancedTokenPair(context.Background(), user, &authModels.DeviceInfo{DeviceID: "d"}, &authModels.SecurityContext{IPAddress: "203.0.113.9"})
	if !errors.Is(err, ErrAuthPolicyUnavailable) || resp != nil {
		t.Fatalf("GenerateEnhancedTokenPair = %s, %v; want ErrAuthPolicyUnavailable", describeLogin(resp), err)
	}
}

// The SDK seam an addon (an OIDC bridge) would use to mint a session never
// hands out a token to a user who holds a second factor: it cannot ask it.
func TestIssueLoginTokensExternal_RefusesAUserWhoHoldsAFactor(t *testing.T) {
	env, user, factors := passwordLoginEnv(t, PolicyAudienceOperator, "false")
	if _, err := env.auth.IssueLoginTokensExternal(context.Background(), user, "d", "web", "203.0.113.9", []string{"oidc"}); err != nil {
		t.Fatalf("no factor: IssueLoginTokensExternal: %v", err)
	}
	enrollTOTP(t, factors, user.UUID)
	tokens, err := env.auth.IssueLoginTokensExternal(context.Background(), user, "d", "web", "203.0.113.9", []string{"oidc"})
	if !errors.Is(err, ErrSecondFactorRequired) || tokens != nil {
		t.Fatalf("IssueLoginTokensExternal = %v, %v; want ErrSecondFactorRequired", tokens != nil, err)
	}
	env.auth.mfaFactorRepo = failingFactorRepo{}
	if _, err := env.auth.IssueLoginTokensExternal(context.Background(), user, "d", "web", "203.0.113.9", []string{"oidc"}); !errors.Is(err, ErrAuthPolicyUnavailable) {
		t.Fatalf("factor read failure: err = %v, want ErrAuthPolicyUnavailable", err)
	}
}
