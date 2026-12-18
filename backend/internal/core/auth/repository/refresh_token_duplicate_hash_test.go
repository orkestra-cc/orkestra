package repository

import (
	"context"
	"testing"

	"github.com/orkestra/backend/internal/shared/utils"
)

// A rotation whose successor is the same string as its predecessor (tokens
// minted before the jti claim, two rotations in one second) leaves two rows
// under one hash: the predecessor marked rotated and the successor active.
// The browser holds the successor, so the lookup must answer with the active
// row; answering with the rotated one is what turned an ordinary refresh into
// "409 raced" and then refresh_token_replay, killing the session.
func TestRefreshRepository_GetByTokenAnyPrefersTheActiveRowUnderADuplicateHash(t *testing.T) {
	repo, cleanup := liveRefreshRepository(t)
	defer cleanup()
	ctx := context.Background()
	const family, raw = "family-duplicate-hash", "identical-refresh-token"

	if err := repo.CreateRefreshToken(ctx, refreshRaceDoc(raw, family)); err != nil {
		t.Fatalf("CreateRefreshToken: %v", err)
	}
	successor := refreshRaceDoc(raw, family)
	if err := repo.RotateWithFamily(ctx, utils.HashRefreshToken(raw), successor); err != nil {
		t.Fatalf("RotateWithFamily: %v", err)
	}

	got, err := repo.GetByTokenAny(ctx, utils.HashRefreshToken(raw))
	if err != nil {
		t.Fatalf("GetByTokenAny: %v", err)
	}
	if got == nil {
		t.Fatal("GetByTokenAny returned no row")
	}
	if got.IsRevoked {
		t.Fatalf("GetByTokenAny returned the rotated predecessor (reason %q), want the active successor", got.RevokedReason)
	}
	if got.UUID != successor.UUID {
		t.Fatalf("GetByTokenAny returned row %s, want the successor %s", got.UUID, successor.UUID)
	}
}
