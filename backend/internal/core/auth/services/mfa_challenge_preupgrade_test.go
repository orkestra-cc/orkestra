package services

import (
	"encoding/json"
	"testing"
)

// ADR-0025 D4 removed MFAChallenge.NativeClient: nothing about a challenge
// decides where the refresh token goes any more. A challenge stored by a
// server before the upgrade (it lives ten minutes in Redis) still carries
// "nativeClient" in its JSON; it must decode and complete like any other.
func TestMFAChallenge_PreUpgradeNativeClientFieldIsIgnored(t *testing.T) {
	stored := []byte(`{"id":"ch-1","userUuid":"u-1","purpose":"login","sessionId":"s-1","nativeClient":true}`)
	var ch MFAChallenge
	if err := json.Unmarshal(stored, &ch); err != nil {
		t.Fatalf("a pre-upgrade challenge no longer decodes: %v", err)
	}
	if ch.ID != "ch-1" || ch.UserUUID != "u-1" || ch.SessionID != "s-1" {
		t.Fatalf("decoded %+v", ch)
	}
}
