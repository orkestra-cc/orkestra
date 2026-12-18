package models

import (
	"time"
)

type TokenPair struct {
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	TokenType    string    `json:"tokenType"`
	ExpiresIn    int64     `json:"expiresIn"`
	SessionID    string    `json:"sessionId"`
	DeviceID     string    `json:"deviceId,omitempty"`
	Scope        []string  `json:"scope,omitempty"`
	IssuedAt     time.Time `json:"issuedAt"`
	RefreshCount int       `json:"refreshCount,omitempty"`
}

// TenantMembership is the subset of a tenant membership embedded in JWT
// claims. Only tenant id, tenant kind, and role names are embedded —
// permissions are resolved per-request by the authz module so revocation is
// instant.
//
// TenantKind lets middleware dispatch on tier ("is this request acting in an
// internal operator tenant or an external client tenant?") without a DB
// lookup. See ADR-0001.
type TenantMembership struct {
	TenantUUID string   `json:"tid"`
	TenantKind string   `json:"k,omitempty"`
	Roles      []string `json:"r"`
}

// OrgMembership is a deprecated alias retained for pre-rename test fixtures.
// Remove after all tests migrate to TenantMembership.
//
// Deprecated: use TenantMembership.
type OrgMembership = TenantMembership

type JWTClaims struct {
	// Standard JWT claims
	UserUUID   string `json:"sub"`           // User UUID (subject)
	Email      string `json:"email"`         // User email
	SystemRole string `json:"srole"`         // Global system role (developer/administrator/user)
	TokenType  string `json:"type"`          // "access" or "refresh"
	ExpiresAt  int64  `json:"exp"`           // Expiration timestamp
	IssuedAt   int64  `json:"iat"`           // Issued at timestamp
	NotBefore  int64  `json:"nbf,omitempty"` // Not before timestamp
	Issuer     string `json:"iss"`           // Token issuer
	Audience   string `json:"aud,omitempty"` // Token audience

	// Multi-tenancy claims
	Memberships []TenantMembership `json:"mbr,omitempty"` // tenants the user belongs to

	// TenantFallbackID is the per-token tenant fallback selected at issuance
	// — used when no explicit tenant wins resolution. Wire key stays "dtid"
	// for compatibility with already-issued tokens and clients; the GLOBAL
	// platform-default designation is a different concept and lives in the
	// tenant module (tenant_defaults). Legacy name: DefaultTenantID.
	TenantFallbackID string `json:"dtid,omitempty"`

	// ActingTenantID is the tenant this specific token is minted for. When
	// set, middleware uses it directly instead of deriving the current tenant
	// from the X-Tenant-ID header. Phase 3 external-client flows always set
	// this so a client portal token can never accidentally act on an internal
	// tenant. See ADR-0001.
	ActingTenantID string `json:"acting_tenant_id,omitempty"`

	// ActingTenantKind is cached alongside ActingTenantID so tier-aware
	// middleware does not need to hit the DB. "internal" | "external".
	ActingTenantKind string `json:"acting_tenant_kind,omitempty"`

	// Security and session claims
	SessionID   string  `json:"sid"`            // Session identifier
	DeviceID    string  `json:"did"`            // Device identifier
	IPAddress   string  `json:"ip,omitempty"`   // IP address (for binding)
	Fingerprint string  `json:"fp,omitempty"`   // Device fingerprint
	RiskScore   float64 `json:"risk,omitempty"` // Risk assessment score

	// OAuth and provider claims
	OAuthProvider string `json:"provider,omitempty"` // Primary OAuth provider
	ProviderID    string `json:"pid,omitempty"`      // Provider user ID

	// OAuth scopes
	Scope []string `json:"scope,omitempty"`

	// MFA / authentication methods (RFC 8176). Examples: "pwd", "otp", "oauth",
	// "webauthn". Populated at token issuance, enforced by RequireMFA middleware.
	AMR []string `json:"amr,omitempty"`
	// LastOTPAt is the unix timestamp of the most recent successful OTP step.
	// Used by RequireStepUp (Block D) to detect stale MFA proofs.
	LastOTPAt int64 `json:"last_otp_at,omitempty"`

	// AuthTime (OIDC "auth_time") is the unix time of the INTERACTIVE
	// authentication that created this session. Stamped by every path
	// that creates a session and by nothing else; a refresh carries it
	// unchanged, because a refresh is not an authentication, and so do
	// the password-confirm and step-up mints, which prove a factor
	// rather than creating a session. The machine mints (client-
	// credentials grant, dev token) never stamp it at all — a service
	// principal proves no interactive presence.
	//
	// The enrolment gate reads it: a user with no factor proves presence
	// for a first enrolment with a recent auth_time. Absent on every
	// token minted before this shipped, which reads as stale and costs
	// such a user one re-login.
	AuthTime int64 `json:"auth_time,omitempty"`

	// MFAEpoch (claim "mfae") is the value of User.MFAEpoch when this
	// token was minted. Every request that CONSUMES an MFA marker
	// compares it against the user's current epoch; behind means the
	// markers are ignored, so authority proven by a removed factor dies
	// at once in every session. Absent reads as 0, which matches every
	// document that has no mfaEpoch.
	MFAEpoch int `json:"mfae,omitempty"`

	// TokenID (claim "jti") is a random value stamped on every refresh
	// token so that no two refresh tokens are ever the same string. The
	// refresh row is found by the token's hash, and iat/exp have
	// one-second resolution while RS256 signatures are deterministic:
	// without it, two rotations of one session inside the same second
	// minted identical tokens whose hashes collided, the lookup found the
	// row just marked rotated, and the session was killed as a replay.
	// Absent on tokens minted before it shipped.
	TokenID string `json:"jti,omitempty"`
}

type RefreshTokenRequest struct {
	RefreshToken string `json:"refreshToken" validate:"required"`
}

type LogoutRequest struct {
	RefreshToken string `json:"refreshToken,omitempty"`
	SessionID    string `json:"sessionId,omitempty"`
	DeviceID     string `json:"deviceId,omitempty"`
	AllDevices   bool   `json:"allDevices"`
	Reason       string `json:"reason,omitempty"`
}

type TokenValidationResult struct {
	Valid            bool
	Claims           *JWTClaims
	Error            error
	ExpiresAt        time.Time
	RiskScore        float64
	RequiresMFA      bool
	RequiresReauth   bool
	SecurityWarnings []string
}

type OAuthState struct {
	State       string    `json:"state"`
	RedirectURL string    `json:"redirectUrl"`
	DeviceID    string    `json:"deviceId,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
	// PKCE fields for OAuth 2.1 compliance
	CodeChallenge       string `json:"codeChallenge,omitempty"`
	CodeChallengeMethod string `json:"codeChallengeMethod,omitempty"`
	Nonce               string `json:"nonce,omitempty"`
	// Enhanced security fields
	IPAddress   string  `json:"ipAddress,omitempty"`
	UserAgent   string  `json:"userAgent,omitempty"`
	Fingerprint string  `json:"fingerprint,omitempty"`
	RiskScore   float64 `json:"riskScore,omitempty"`
}

// Enhanced token request types
type TokenRequest struct {
	GrantType    string           `json:"grantType" validate:"required"`
	Code         string           `json:"code,omitempty"`
	RedirectURI  string           `json:"redirectUri,omitempty"`
	RefreshToken string           `json:"refreshToken,omitempty"`
	Scope        []string         `json:"scope,omitempty"`
	DeviceInfo   *DeviceInfo      `json:"deviceInfo,omitempty"`
	SecurityInfo *SecurityContext `json:"securityInfo,omitempty"`
	PKCE         *PKCEData        `json:"pkce,omitempty"`
}

type PKCEData struct {
	CodeVerifier  string `json:"codeVerifier" validate:"required"`
	CodeChallenge string `json:"codeChallenge" validate:"required"`
	Method        string `json:"method" validate:"required,oneof=S256 plain"`
}

// Risk assessment types
type RiskFactors struct {
	UnknownDevice    bool     `json:"unknownDevice"`
	UnknownLocation  bool     `json:"unknownLocation"`
	UnusualTime      bool     `json:"unusualTime"`
	HighRiskIP       bool     `json:"highRiskIP"`
	VPNDetected      bool     `json:"vpnDetected"`
	TorDetected      bool     `json:"torDetected"`
	BotDetected      bool     `json:"botDetected"`
	MultipleFailures bool     `json:"multipleFailures"`
	RiskScore        float64  `json:"riskScore"`
	RequiresMFA      bool     `json:"requiresMfa"`
	RequiresReauth   bool     `json:"requiresReauth"`
	Recommendations  []string `json:"recommendations"`
}
