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
	// PasskeyCeremony reports whether a passkey can actually be asked on
	// this deployment (the WebAuthn checker is wired). A stored passkey
	// counts as held either way; see PromptOrRefuse.
	PasskeyCeremony bool
}

// Any reports whether the user holds at least one second factor.
func (f loginFactors) Any() bool { return f.TOTP || f.WebAuthn }

// PasskeyOffered reports whether the challenge may offer the passkey
// (webauthnAvailable on the partial response).
func (f loginFactors) PasskeyOffered() bool { return f.WebAuthn && f.PasskeyCeremony }

// Askable reports whether at least one held factor can be asked here. A
// user whose only factor is a passkey, on a deployment whose WebAuthn is
// not configured, holds a factor nobody can ask: the sign-in is refused as
// an outage (ErrAuthPolicyUnavailable), never let in on the first factor.
func (f loginFactors) Askable() bool { return f.TOTP || f.PasskeyOffered() }

// readLoginFactors reads the user's factors for a sign-in decision. A
// failed read is an error wrapping ErrAuthPolicyUnavailable (503
// auth.policy_unavailable on the wire), never "no factor": reading an
// outage as "none" would sign the user in on the first factor alone.
//
// Both factor kinds are read from the factor store, the same rows
// ConfirmPassword reads, so a passkey counts even when the WebAuthn checker
// is not wired (a misconfigured relying party). The checker, when wired, is
// asked too and also counts. A nil repo or checker is a wiring choice, not
// a failure.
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
		wa, err := repo.FindByUserAndType(ctx, userUUID, authModels.MFAFactorWebAuthn)
		switch {
		case err == nil && wa != nil && len(wa.WebAuthnCredentials) > 0:
			f.WebAuthn = true
		case err != nil && !stderrors.Is(err, repository.ErrMFAFactorNotFound):
			return loginFactors{}, fmt.Errorf("%w: passkey read: %w", ErrAuthPolicyUnavailable, err)
		}
	}
	if passkeys != nil {
		f.PasskeyCeremony = true
		has, err := passkeys.HasWebAuthnCredentials(ctx, userUUID)
		if err != nil {
			return loginFactors{}, fmt.Errorf("%w: passkey read: %w", ErrAuthPolicyUnavailable, err)
		}
		f.WebAuthn = f.WebAuthn || has
	}
	return f, nil
}

// errNoAskableFactor is returned when a user holds only factors this
// deployment cannot ask (a passkey with WebAuthn unconfigured).
var errNoAskableFactor = fmt.Errorf("%w: the user's only second factor is a passkey and WebAuthn is not configured", ErrAuthPolicyUnavailable)

// ErrSecondFactorRequired is returned by a token-minting seam that cannot
// ask a second factor (IssueLoginTokensExternal) when the user holds one.
var ErrSecondFactorRequired = stderrors.New("the user holds a second factor: complete the sign-in through the mfa challenge")
