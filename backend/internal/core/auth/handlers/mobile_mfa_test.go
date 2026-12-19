package handlers

import (
	"testing"

	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// A mobile ID-token sign-in for a user who holds a second factor pauses
// on the challenge like every other sign-in: the answer carries no token
// and names the challenge, so the app can complete it on
// /v1/auth/{tier}/mfa/login/verify instead of reading an empty token pair
// as a success. Apple completes through the same completeMobileAuth and
// the same response type; the harness has no happy Apple path (its nonce
// claim is hashed), so Google stands for both.
func TestMobileFlow_PartialMFAAnswerNamesTheChallenge(t *testing.T) {
	for _, provider := range []models.OAuthProvider{models.OAuthProviderGoogle} {
		hx := newCallbackHarness(t)
		hx.opAuth.resp = &models.TokenResponse{
			RequiresMFA: true, MFAToken: "challenge-1", WebAuthnAvailable: true,
			User: &iface.UserManagementResponse{ID: "u-1", Email: "u@example.com"},
		}
		nonce := beginMobile(t, hx.operator, provider, challengeOf(testVerifier))
		res, err := completeMobile(hx.operator, provider, idTokenWithNonce(hx, nonce), testVerifier)
		if err != nil {
			t.Fatalf("%s: completion: %v", provider, err)
		}
		b := res.Body
		if !b.RequiresMFA || b.MFAToken != "challenge-1" || !b.WebAuthnAvailable {
			t.Fatalf("%s: requires_mfa=%v mfa_token set=%v webauthn=%v, want the challenge named", provider, b.RequiresMFA, b.MFAToken != "", b.WebAuthnAvailable)
		}
		if b.AccessToken != "" || b.RefreshToken != "" {
			t.Fatalf("%s: a partial answer must carry no token", provider)
		}
		// Through the mobile entry point, the one whose challenge completes
		// with the refresh token in the body for this native app.
		if hx.opAuth.mobileCalls != 1 || hx.opAuth.calls != 0 {
			t.Fatalf("%s: mobile calls %d, web calls %d; want the mobile entry point only", provider, hx.opAuth.mobileCalls, hx.opAuth.calls)
		}
	}
}
