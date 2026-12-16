package models

import "time"

// AuthMethodsView is the aggregator response for the admin user-auth
// endpoint. It collapses three sources — the user document, the user's
// MFA factor row(s), and their linked OAuth providers — into one shape
// the admin profile card consumes. Mirrors the operator-facing card so
// every method shown in the UI maps to a concrete field here.
type AuthMethodsView struct {
	// HasPasswordSet is true iff the user has a non-empty password hash.
	// Presence only: whether the surface currently ACCEPTS the password
	// is PasswordUsableForLogin.
	HasPasswordSet bool `json:"hasPasswordSet"`
	// PasswordUsableForLogin is HasPasswordSet ∧ the per-surface
	// passwordLoginEnabled policy for this user's tier. Unlink and reset
	// decisions read this; "set / change / last updated" UI reads
	// HasPasswordSet.
	PasswordUsableForLogin bool `json:"passwordUsableForLogin"`
	// HasUsablePassword is the pre-toggle name.
	//
	// Deprecated: alias of HasPasswordSet (NOT of usability), kept one
	// release for wire compatibility; remove per spec §8.
	HasUsablePassword bool       `json:"hasUsablePassword"`
	PasswordUpdatedAt *time.Time `json:"passwordUpdatedAt,omitempty"`

	EmailVerified bool       `json:"emailVerified"`
	LastLoginAt   *time.Time `json:"lastLoginAt,omitempty"`

	// MFARequired reflects whether the live policy currently obliges the
	// target user to hold a second factor (AuthPolicyService.MFARequired:
	// the mfaEnabled switch, then mfaRequiredForRoles or the built-in
	// privileged roles). The card uses this to label the MFA section
	// "Required for this role" vs "Optional". A factor the user holds is
	// asked at every sign-in either way.
	MFARequired       bool       `json:"mfaRequired"`
	MFAGraceStartedAt *time.Time `json:"mfaGraceStartedAt,omitempty"`
	MFAGraceExpiresAt *time.Time `json:"mfaGraceExpiresAt,omitempty"`

	MFAFactors     []MFAFactorView     `json:"mfaFactors"`
	OAuthProviders []OAuthProviderView `json:"oauthProviders"`

	// PIN is the PIN sign-in method's state. Nil
	// when the auth module has no PIN service wired.
	PIN *PINMethodView `json:"pin,omitempty"`
}

// MFAFactorView is one row in AuthMethodsView.MFAFactors. The shape
// covers both TOTP and WebAuthn factors — for TOTP only
// BackupCodesRemaining is populated; for WebAuthn only Credentials is.
type MFAFactorView struct {
	Type                 string                      `json:"type" enum:"totp,webauthn"`
	EnrolledAt           *time.Time                  `json:"enrolledAt,omitempty"`
	LastUsedAt           *time.Time                  `json:"lastUsedAt,omitempty"`
	BackupCodesRemaining int                         `json:"backupCodesRemaining,omitempty"`
	Credentials          []WebAuthnCredentialSummary `json:"credentials,omitempty"`
}

// WebAuthnCredentialSummary is the admin-facing slice of a single
// passkey: enough to identify it in the UI without exposing the public
// key bytes. CredentialID is base64url-encoded at the API boundary.
type WebAuthnCredentialSummary struct {
	CredentialID string     `json:"credentialId"`
	Name         string     `json:"name"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastUsedAt   *time.Time `json:"lastUsedAt,omitempty"`
}

// OAuthProviderView is one linked identity in AuthMethodsView.OAuthProviders.
type OAuthProviderView struct {
	Provider   string     `json:"provider" enum:"google,apple,github,discord"`
	Email      string     `json:"email"`
	LinkedAt   time.Time  `json:"linkedAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	IsPrimary  bool       `json:"isPrimary"`
}
