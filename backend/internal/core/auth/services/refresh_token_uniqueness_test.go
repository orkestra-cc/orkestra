package services

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"
	"time"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// Two refresh tokens minted for the same session must never be the same
// string. The refresh row is looked up by the token's hash, so a successor
// identical to its predecessor shares the predecessor's hash; the lookup then
// finds the row that was just marked rotated, the client is answered 409
// raced for the grace window and then refresh_token_replay, and the session
// is killed. In production that happened whenever two rotations of one
// session landed in the same wall-clock second (several console tabs, or a
// refresh right after login): iat/exp have one-second resolution and RS256
// signatures are deterministic.
func TestRefreshTokensMintedInTheSameSecondDiffer(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewJWTService(priv, &priv.PublicKey, "test", 15*time.Minute, 7*24*time.Hour)
	user := &iface.User{UUID: "u-1", Email: "a@b.test", Role: "operator"}
	device := &authModels.DeviceInfo{DeviceID: "tab-1"}
	sec := &authModels.SecurityContext{SessionID: "sid-1", AuthTime: 1_700_000_000}

	for attempt := 0; attempt < 5; attempt++ {
		first, err := svc.GenerateEnhancedRefreshToken(user, device, sec)
		if err != nil {
			t.Fatal(err)
		}
		second, err := svc.GenerateEnhancedRefreshToken(user, device, sec)
		if err != nil {
			t.Fatal(err)
		}
		a, err := svc.ValidateRefreshToken(first)
		if err != nil {
			t.Fatal(err)
		}
		b, err := svc.ValidateRefreshToken(second)
		if err != nil {
			t.Fatal(err)
		}
		if a.IssuedAt != b.IssuedAt {
			continue // a second boundary fell between the two mints; try again
		}
		if first == second {
			t.Fatal("two refresh tokens for one session minted in the same second are identical: their hashes collide")
		}
		return
	}
	t.Skip("could not mint two tokens inside one second")
}
