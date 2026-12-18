package iface

import "context"

// LegalHoldChecker reports whether a data subject is under an active legal
// hold. A hold applies across every tenant (platform-wide), not to a single
// org. An error means the hold state is UNKNOWN: a caller that deletes data
// must stop and leave it in place rather than treat the error as "not held".
type LegalHoldChecker interface {
	IsHeld(ctx context.Context, userUUID string) (bool, error)
}
