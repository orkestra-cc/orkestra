package services

import (
	"context"
	stderrors "errors"
	"fmt"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/repository"
)

// loginFactors is what a sign-in knows about the second factors a user
// holds. A held factor is ASKED at every sign-in — password, OAuth — and
// a PIN is refused while one is held: holding a factor is the user's own
// choice, and it is honoured whatever their role and whatever the
// mfaEnabled switch says. The switch and mfaRequiredForRoles decide only
// who is OBLIGED to hold one (AuthPolicyService.MFARequired); they never
// decide whether a held factor is asked. A remembered device
// (DeviceTrustService) still stands in for the prompt.
type loginFactors struct {
	TOTP     bool
	WebAuthn bool
}

// Any reports whether the user holds at least one second factor.
func (f loginFactors) Any() bool { return f.TOTP || f.WebAuthn }

// readLoginFactors reads the user's factors for a sign-in decision. A
// failed read is an error wrapping ErrAuthPolicyUnavailable (503
// auth.policy_unavailable on the wire), never "no factor": reading an
// outage as "none" would sign the user in on the first factor alone.
//
// A nil repo or checker is a wiring choice (no TOTP store, WebAuthn not
// configured), not a failure: that factor kind cannot be held, so it is
// reported absent.
func readLoginFactors(ctx context.Context, repo repository.MFAFactorRepository, passkeys HasWebAuthnCredentials, userUUID string) (loginFactors, error) {
	var f loginFactors
	if repo != nil {
		doc, err := repo.FindByUserAndType(ctx, userUUID, authModels.MFAFactorTOTP)
		switch {
		case err == nil && doc != nil:
			f.TOTP = true
		case err != nil && !stderrors.Is(err, repository.ErrMFAFactorNotFound):
			return loginFactors{}, fmt.Errorf("%w: mfa factor read: %w", ErrAuthPolicyUnavailable, err)
		}
	}
	if passkeys != nil {
		has, err := passkeys.HasWebAuthnCredentials(ctx, userUUID)
		if err != nil {
			return loginFactors{}, fmt.Errorf("%w: passkey read: %w", ErrAuthPolicyUnavailable, err)
		}
		f.WebAuthn = has
	}
	return f, nil
}
