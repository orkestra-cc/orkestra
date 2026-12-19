package services

import (
	"context"
	"testing"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// Who marks a sign-in challenge as opened by a native client, the one fact
// that lets its completion return the refresh token in the body. Only the
// mobile ID-token route does (HandleMobileOAuthCallback). The web OAuth
// callback never does, whatever device it records: that device comes from
// shared/middleware/device.go, which reads X-Platform or GUESSES from the
// User-Agent, so a browser on a phone records ios or android — and with a
// forged X-Platform, anything. The first attempt (reverted before v0.13.1)
// decided from that platform and handed a phone browser the token in a
// body its page scripts could read.
func TestOAuthChallenge_NativeClientOnlyFromTheMobileRoute(t *testing.T) {
	newEnv := func(t *testing.T) (*authService, MFAChallengeService, *iface.User) {
		t.Helper()
		factors := newFakeFactorRepo()
		users := newGateUserFake()
		user := activeUser("oauth-native@example.com", "x")
		users.seed(user)
		enrollTOTP(t, factors, user.UUID)
		challenges := NewMFAChallengeService(NewMemoryOAuthStateStore())
		svc := &authService{
			userService:    users,
			tenantProvider: gateTenantProvider{},
			oauthProviderRepo: &inactiveOAuthRepo{linked: &authModels.OAuthProviderDoc{
				UUID: "oauth-link-native", UserUUID: user.UUID,
				Provider: authModels.OAuthProviderGoogle, ProviderID: "google-native",
			}},
			mfaFactorRepo:       factors,
			mfaChallengeService: challenges,
			policy:              NewAuthPolicyServiceForTest(map[string]string{}),
		}
		return svc, challenges, user
	}
	info := func(email string) map[string]interface{} {
		return map[string]interface{}{"email": email, "name": "Native", "provider_id": "google-native"}
	}
	// What the device middleware records for a phone: from the User-Agent
	// alone, or with an X-Platform header the caller chose.
	phones := map[string]*authModels.DeviceInfo{
		"iPhone User-Agent":          {DeviceID: "d", DeviceType: "mobile", Platform: "ios", UserAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Safari/604.1"},
		"Android User-Agent":         {DeviceID: "d", DeviceType: "mobile", Platform: "android", UserAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 9) Chrome/131.0 Mobile Safari/537.36"},
		"forged X-Platform: ios":     {DeviceID: "d", DeviceType: "mobile", Platform: "ios", UserAgent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/133.0"},
		"forged X-Platform: android": {DeviceID: "d", DeviceType: "mobile", Platform: "android", UserAgent: "Mozilla/5.0 (Windows NT 10.0) Chrome/131.0"},
		"desktop browser":            {DeviceID: "d", DeviceType: "desktop", Platform: "web", UserAgent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/133.0"},
	}
	peek := func(t *testing.T, challenges MFAChallengeService, resp *authModels.TokenResponse) *MFAChallenge {
		t.Helper()
		if resp == nil || !resp.RequiresMFA || resp.MFAToken == "" {
			t.Fatalf("response = %+v, want an MFA challenge", resp)
		}
		ch, err := challenges.Peek(context.Background(), resp.MFAToken)
		if err != nil {
			t.Fatalf("Peek: %v", err)
		}
		return ch
	}
	for name, device := range phones {
		t.Run("web callback, "+name, func(t *testing.T) {
			svc, challenges, user := newEnv(t)
			resp, err := svc.HandleOAuthCallbackWithLinking(context.Background(), authModels.OAuthProviderGoogle, info(user.Email), nil, &authModels.SecurityContext{IPAddress: "203.0.113.20"}, device)
			if err != nil {
				t.Fatalf("HandleOAuthCallbackWithLinking: %v", err)
			}
			if peek(t, challenges, resp).NativeClient {
				t.Fatal("a web OAuth callback opened a native-client challenge")
			}
		})
		t.Run("mobile ID-token route, "+name, func(t *testing.T) {
			svc, challenges, user := newEnv(t)
			resp, err := svc.HandleMobileOAuthCallback(context.Background(), authModels.OAuthProviderGoogle, info(user.Email), &authModels.SecurityContext{IPAddress: "203.0.113.20"}, device)
			if err != nil {
				t.Fatalf("HandleMobileOAuthCallback: %v", err)
			}
			if !peek(t, challenges, resp).NativeClient {
				t.Fatal("the mobile ID-token route opened a challenge that is not native-client")
			}
		})
	}
	t.Run("GenerateEnhancedTokenPair, an ios device", func(t *testing.T) {
		svc, challenges, user := newEnv(t)
		resp, err := svc.GenerateEnhancedTokenPair(context.Background(), user, phones["iPhone User-Agent"], &authModels.SecurityContext{})
		if err != nil {
			t.Fatalf("GenerateEnhancedTokenPair: %v", err)
		}
		if peek(t, challenges, resp).NativeClient {
			t.Fatal("GenerateEnhancedTokenPair opened a native-client challenge")
		}
	})
}

// A password sign-in never opens a native-client challenge, whatever
// platform and User-Agent the request carries: the route takes no client
// declaration. Driven through the real password login (passkey or TOTP
// held), then the challenge it stored is read back.
func TestPasswordLogin_ChallengeIsNeverNativeClient(t *testing.T) {
	for name, passkey := range map[string]bool{"totp": false, "passkey": true} {
		t.Run(name, func(t *testing.T) {
			env, user, factors := passwordLoginEnv(t, PolicyAudienceOperator, "false")
			challenges := NewMFAChallengeService(NewMemoryOAuthStateStore())
			env.auth.mfaChallengeService = challenges
			if passkey {
				env.auth.webauthnAvailability = passkeyChecker{has: true}
			} else {
				enrollTOTP(t, factors, user.UUID)
			}
			resp, err := env.auth.Login(context.Background(), LoginInput{
				Email: user.Email, Password: enrolledPassword, DeviceID: "device-1",
				Platform: "ios", UserAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Safari/604.1",
			})
			if err != nil {
				t.Fatalf("Login: %v", err)
			}
			if !resp.RequiresMFA || resp.MFAToken == "" {
				t.Fatalf("response = %s, want the factor asked", describeLogin(resp))
			}
			ch, err := challenges.Peek(context.Background(), resp.MFAToken)
			if err != nil {
				t.Fatalf("Peek: %v", err)
			}
			if ch.NativeClient {
				t.Fatal("a password sign-in opened a native-client challenge")
			}
		})
	}
}

// The challenge store keeps NativeClient across the round trip the
// completions read it from.
func TestMFAChallenge_NativeClientSurvivesTheStore(t *testing.T) {
	challenges := NewMFAChallengeService(NewMemoryOAuthStateStore())
	native, err := challenges.BeginLogin(context.Background(), LoginChallengeInput{UserUUID: "u-1", SessionID: "s", NativeClient: true})
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	got, err := challenges.Consume(context.Background(), native.ID)
	if err != nil || !got.NativeClient {
		t.Fatalf("stored challenge lost NativeClient: %+v, %v", got, err)
	}
}
