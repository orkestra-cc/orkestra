package services

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/orkestra/backend/pkg/sdk/metrics"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/repository"
	"github.com/orkestra/backend/internal/shared/blob"
	"github.com/orkestra/backend/internal/shared/utils"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// defaultSlogger is the default logger factory used by handleRefreshReplay.
// Exposed as a var so tests can swap it for a capture-friendly logger
// without touching the global slog.Default().
func defaultSlogger() *slog.Logger { return slog.Default() }

var (
	ErrCannotRemoveLastOAuthLink = errors.New("cannot remove the last OAuth link")
	ErrOAuthLinkNotFound         = errors.New("OAuth link not found")
	ErrOAuthLinkAlreadyExists    = errors.New("OAuth link already exists")
	// ErrOAuthStoreUnavailable: the OAuth identity store cannot be relied
	// on — the unique (provider, providerId) index is missing (migration
	// 0010 has not run here) or it could not be read/written. Every OAuth
	// entry point answers it before touching the store; the callback maps
	// it to the retryable oauth_store_unavailable code (spec §4.8 D32/D33).
	ErrOAuthStoreUnavailable = errors.New("OAuth identity store unavailable")
	// ErrOAuthIdentityUnlinked: the (provider, providerId) identity carries a
	// tombstone — it was unlinked, by the user or an operator — and must
	// not sign in or be silently re-linked by the email branch. The
	// account itself is unaffected (spec §4.8 D32 item 7).
	ErrOAuthIdentityUnlinked = errors.New("OAuth identity has been unlinked from its account")
	// ErrOAuthIdentityClaimedByOther: the (provider, providerId) identity is
	// recorded against a different user. Callback code
	// oauth_identity_conflict; no session (spec §4.8 D32 item 5).
	ErrOAuthIdentityClaimedByOther = errors.New("OAuth identity is claimed by another account")
	ErrUserMigrationRequired       = errors.New("user migration to UUID required")
	ErrInvalidRefreshToken         = errors.New("invalid refresh token")
	// ErrRefreshTokenReplay signals that a rotated refresh token was used
	// again after its successor already existed — a textbook replay attack.
	// The whole family is revoked before this error is returned.
	ErrRefreshTokenReplay = errors.New("refresh token replay detected — session revoked")
	// ErrRefreshSessionInactive: the presented refresh row is itself valid,
	// but the session document it belongs to has been terminated — by a
	// self-service revoke, an admin kill, a password change, a replay
	// verdict or the absolute cap. The refresh path reads the session on
	// every rotation and every read-only mint and refuses on this, so a
	// successor row inserted in the window between a revocation's bulk
	// update and a concurrent rotation's insert cannot keep a dead session
	// alive. A MISSING session document is deliberately NOT this error:
	// that is the ADR-0017 compatibility window (#277), unchanged.
	ErrRefreshSessionInactive = errors.New("refresh token's session has been terminated")
	// ErrRefreshRotationRaced signals that the presented token was rotated
	// by a CONCURRENT caller moments ago while the family is still intact:
	// several tabs of one app hit their 401 at the same instant (their
	// access tokens share a login, so they expire together) and each posts
	// the same cookie. Exactly one wins the CAS; without this sentinel
	// every loser was answered with ErrRefreshTokenReplay, which revokes
	// the family — including the winner's freshly minted successor — and
	// signs the user out of every tab for doing nothing wrong.
	//
	// It is NOT a sign-out: no family is revoked and no credentials are
	// issued. The caller's cookie jar already holds the winner's successor,
	// so the correct client response is to retry the refresh once.
	// Translated to 409 refresh_rotation_raced at the handler boundary.
	ErrRefreshRotationRaced = errors.New("refresh token superseded by a concurrent rotation — retry")
	// ErrRefreshLookupUnavailable signals that the refresh path could not be
	// COMPLETED because infrastructure failed. THIRTEEN sites return it.
	// Seven are on the rotation path: the refresh-token lookup, the user lookup, the
	// mint, the rotating write, PeekRefreshToken's lookup in the candidate
	// picker that runs in FRONT of the rotation, and the two reads the
	// rotation-race classifier makes — benignRotationRetry's FamilyRevoked and
	// the post-CAS re-read. Those last two are the destructive ones: before
	// §4.9 they folded "could not read" into "revoked" and signed every tab
	// out over a store hiccup. Three more are MintAccessTokenFromRefresh's
	// own reads — its GetByTokenAny, its GetUserByID and its
	// GenerateAccessTokenForSessionWithAMR — the read-only mint that
	// GET /v1/auth/session performs after the picker. They are separate reads
	// from the picker's, so a blip opening between the two answered session
	// bootstrap with a codeless 401 until spec v20 classified them.
	// The last three are the ValidateRefreshToken call that OPENS each of
	// those three functions — RefreshTokensWithRiskAssessment,
	// PeekRefreshToken and MintAccessTokenFromRefresh — and only for
	// ErrJWTKeysNotLoaded: a boot with no verifying key is the server saying
	// it cannot authenticate anyone, not that this token is bad. Every other
	// validation failure there (malformed JWT, bad signature, wrong token
	// type, wrong audience) is a verdict and keeps its "invalid refresh
	// token" wrap and its 401. Signing failures need nothing extra: they
	// surface through the mint wraps already counted above.
	// It says nothing about whether the session is
	// alive, so it must never be answered as an authentication failure:
	// ADR-0017 gave session enforcement its own 503 precisely so a storage
	// outage would not "train clients to discard a session that is still
	// perfectly valid", and these are its siblings. Translated to
	// 503 refresh_lookup_unavailable at the handler boundary — a code
	// DISTINCT from session_enforcement_unavailable, because both clients
	// treat 503 identically so the distinction is free on the wire and tells
	// whoever reads the support ticket which subsystem failed.
	//
	// Every site that returns it wraps BOTH this sentinel and the underlying
	// error (`fmt.Errorf("...: %w: %w", ErrRefreshLookupUnavailable, err)`),
	// so classification holds and the cause survives for whoever logs.
	ErrRefreshLookupUnavailable = errors.New("refresh path infrastructure unavailable")
	// ErrOAuthSignupDisabled signals that an OAuth callback resolved to
	// an unknown email but the audience-scoped oauthAllowSignup policy
	// is off, so we refuse to provision a new account. Translated to
	// 403 oauth_signup_disabled at the handler boundary.
	ErrOAuthSignupDisabled = errors.New("oauth signup disabled by policy")
	// ErrOAuthLinkDisabled signals that the OAuth callback resolved to
	// an existing account by email but oauthAutoLinkByEmail is off.
	// The user must initiate linking from their account settings while
	// already authenticated. Translated to 403 oauth_link_disabled at
	// the handler boundary.
	ErrOAuthLinkDisabled = errors.New("oauth account linking by email is disabled")
	// ErrOAuthEmailUnverified signals that an OAuth identity with no
	// existing (provider, providerID) link arrived with an email the IdP
	// did not mark verified. It is returned BEFORE the local email lookup,
	// so the caller learns nothing about whether an account exists.
	ErrOAuthEmailUnverified = errors.New("oauth provider did not verify the email")
	// ErrLastCredentialRemoval signals that an admin tried to unlink an
	// OAuth identity that would leave the target with no usable login
	// method (no password set AND it was their only OAuth provider).
	// Translated to 409 last_credential at the handler boundary so the
	// UI can prompt the operator to send a password-reset first.
	ErrLastCredentialRemoval = errors.New("cannot remove the user's only remaining credential")
	// ErrCredentialChangeInProgress is returned when another credential
	// removal holds the account's lock: the lockout guard and the removal
	// run serialized per account (across replicas) so two concurrent
	// unlinks cannot each pass the guard on the other's link and leave
	// no way to sign in. Maps to 409; the caller retries.
	ErrCredentialChangeInProgress = errors.New("another credential change on this account is in progress")
	// ErrAdminSelfAction signals that an admin tried to invoke an
	// admin-on-user action against their own account (MFA reset, OAuth
	// unlink) — actions where lock-out risk is real and the admin
	// should be using the self-service flow instead. Translated to 409
	// self_action at the handler boundary.
	ErrAdminSelfAction = errors.New("admin cannot perform this action on their own account")
	// ErrCannotRevokeCurrent signals that the user tried to revoke the
	// session they are calling from. The existing logout endpoint is
	// the right tool for that — revoking the current session through
	// the self-service surface would race the user's own response.
	// Translated to 409 cannot_revoke_current at the handler boundary.
	ErrCannotRevokeCurrent = errors.New("cannot revoke the current session — use logout instead")
	// ErrSessionNotFound signals that the requested session UUID does
	// not exist or does not belong to the calling user. We collapse
	// "doesn't exist" and "not yours" to one error so the response
	// doesn't leak the existence of someone else's session UUID.
	ErrSessionNotFound = errors.New("session not found")
	// ErrOAuthLinkClaimedByOther signals that the OAuth identity the
	// caller is trying to link is already attached to a different
	// account. Returned by SelfLinkOAuthFromCallback so the callback
	// surface can render an "already in use" error rather than
	// silently re-binding the identity to the new user. Translated to
	// 409 oauth_already_linked at the redirect query layer.
	ErrOAuthLinkClaimedByOther = errors.New("OAuth identity already linked to another account")
	// ErrOAuthLinkInvalidUserInfo signals that the OAuth provider's
	// userInfo response was missing fields required to build a link
	// (typically providerID or email). Distinct from ErrOAuthLinkNotFound
	// — that's "the link doesn't exist", this is "the link can't be
	// built from what we got back".
	ErrOAuthLinkInvalidUserInfo = errors.New("OAuth provider returned incomplete user info")
)

// AuthService extends the basic auth service with UUID support and OAuth linking
type AuthService interface {
	// UUID-based user operations
	GetUserByUUID(ctx context.Context, uuid string) (*iface.User, error)
	UpdateUserByUUID(ctx context.Context, uuid string, update *iface.User) error
	UpdateLastLoginByUUID(ctx context.Context, uuid string) error
	DeleteUserByUUID(ctx context.Context, uuid string) error
	// UpdateLanguageByUUID writes the user's preferred BCP-47 language
	// tag. Self-service surface — callers MUST validate the tag against
	// the supported-language allowlist before invoking; the underlying
	// UpdateUserInput re-validates via struct tags, but the service trusts
	// the caller has already rejected the unknown values.
	UpdateLanguageByUUID(ctx context.Context, uuid, language string) error
	// UpdateFullNameByUUID writes the user's display name. Self-service
	// surface — the handler enforces length bounds via Huma struct tags
	// (1..100) and the underlying UpdateUserInput re-validates, so the
	// service treats the value as trusted.
	UpdateFullNameByUUID(ctx context.Context, uuid, fullName string) error

	// OAuth Link Management. Adding a new identity goes through the
	// signed-state OAuth flow (POST /v1/auth/{tier}/me/oauth/link/{provider})
	// in self_user_auth_handler — there is no service-level AddOAuthLink:
	// the OAuth round-trip plus identity-binding only makes sense behind
	// the live HTTP handler.
	RemoveOAuthLink(ctx context.Context, userUUID string, input models.UnlinkOAuthProviderInput) error
	SetPrimaryOAuthLink(ctx context.Context, userUUID string, input models.SetPrimaryOAuthProviderInput) error
	GetOAuthLinks(ctx context.Context, userUUID string) (*models.OAuthLinksResponse, error)
	// AdminUnlinkOAuth removes a linked OAuth identity from another
	// user's account. Enforces two safeguards in addition to the route
	// gate: rejects self-action (actorUUID == targetUUID) and rejects
	// removing the user's only remaining USABLE credential (§4.7 — a
	// password the surface refuses and a disabled/unconfigured provider
	// are not ways in). Both safeguards live here so any caller — HTTP
	// handler, future CLI, internal job — gets the same checks.
	AdminUnlinkOAuth(ctx context.Context, actorUUID, targetUUID string, provider iface.OAuthProvider) error
	// SelfUnlinkOAuth removes one OAuth identity from the caller's own
	// account. Mirrors AdminUnlinkOAuth's last-usable-credential
	// safeguard so a user cannot accidentally remove their only login
	// method, but drops the self-action check (self-action IS the point
	// here). The HTTP handler is gated by RequireStepUp(5m) —
	// credential removal demands a fresh MFA proof.
	SelfUnlinkOAuth(ctx context.Context, userUUID string, provider iface.OAuthProvider) error
	// SelfLinkOAuthFromCallback binds a freshly-completed OAuth flow
	// to an authenticated user. Called from the OAuth callback when
	// the signed-state JWT carries Mode=link. Rejects with
	// ErrOAuthLinkClaimedByOther when the (provider, providerID) pair
	// is already attached to a different user; with
	// ErrOAuthLinkAlreadyExists when the user already has the same
	// provider linked.
	SelfLinkOAuthFromCallback(ctx context.Context, userUUID string, provider iface.OAuthProvider, userInfo map[string]interface{}, oauthTokens *models.OAuthProviderTokens) error
	// GetUserAuthMethods aggregates the user's auth state across the
	// user record, MFA factor row(s), and linked OAuth providers into
	// a single view consumed by the admin profile card and by the
	// self-service /user/security page. The HTTP gate (admin
	// permission vs. RequireGlobal) is applied at the handler.
	GetUserAuthMethods(ctx context.Context, targetUUID string) (*models.AuthMethodsView, error)
	// ListUserSessions returns the active sessions for the user. The
	// IsCurrent flag is NOT populated here — the HTTP handler stamps
	// it by comparing each SessionInfo.SessionID against the JWT sid.
	ListUserSessions(ctx context.Context, userUUID string) (*models.SessionsResponse, error)
	// RevokeUserSession revokes one session by UUID for the user.
	// Rejects revoke-current with ErrCannotRevokeCurrent so the
	// caller's response can complete; returns ErrSessionNotFound when
	// the session doesn't exist or doesn't belong to the user.
	RevokeUserSession(ctx context.Context, userUUID, sessionUUID, currentSid string) error
	// RevokeAllUserSessionsExcept revokes every active session for
	// the user except the one matching currentSid. Returns the count
	// of revoked sessions.
	RevokeAllUserSessionsExcept(ctx context.Context, userUUID, currentSid string) (int, error)

	// Account consolidation
	ConsolidateAccountsByEmail(ctx context.Context, email string) (*iface.User, error)
	FindAccountsForConsolidation(ctx context.Context, email string) ([]*iface.User, error)

	// Enhanced session management (UUID-based)
	GetUserSessionsByUUID(ctx context.Context, userUUID string) (*models.SessionsResponse, error)
	GetSessionCountByUUID(ctx context.Context, userUUID string) (int, error)
	RenameSessionByUUID(ctx context.Context, userUUID string, deviceID, deviceName string) error
	TerminateSessionByUUID(ctx context.Context, userUUID string, deviceID string) error
	// TerminateCurrentSession ends one session by id (the JWT sid): refresh
	// tokens, session doc and Redis sid. No-op for an unknown session or
	// one owned by another user.
	TerminateCurrentSession(ctx context.Context, userUUID, sessionUUID string) error
	TerminateAllSessionsByUUID(ctx context.Context, userUUID string) error

	// Enhanced token management with UUID and risk assessment
	GenerateEnhancedTokenPair(ctx context.Context, user *iface.User, deviceInfo *models.DeviceInfo, securityCtx *models.SecurityContext) (*models.TokenResponse, error)
	RefreshTokensWithRiskAssessment(ctx context.Context, refreshToken string, securityCtx *models.SecurityContext) (*models.TokenResponse, error)
	// PeekRefreshToken validates a refresh token's JWT structure and
	// looks up the stored row WITHOUT rotating it or triggering replay
	// detection. Callers use it to classify cookie candidates before
	// deciding which one to rotate — a stale parent-domain cookie sent
	// alongside the current cookie must not nuke the active family.
	PeekRefreshToken(ctx context.Context, refreshToken string) (*models.RefreshTokenDoc, error)
	// MintAccessTokenFromRefresh validates the refresh row and mints a
	// fresh ACCESS token against it — without rotating the refresh
	// row. Used by session-bootstrap endpoints (e.g. GET /v1/auth/session)
	// that must not race the refresh-cookie rotation path; an idempotent
	// /session lets concurrent SPA queries coexist without triggering
	// replay detection on whichever call lands second. The returned
	// TokenResponse carries an empty RefreshToken because no rotation
	// occurred; the caller's existing cookie stays authoritative.
	MintAccessTokenFromRefresh(ctx context.Context, refreshToken string, securityCtx *models.SecurityContext) (*models.TokenResponse, error)
	ValidateTokenWithRiskAssessment(ctx context.Context, token string, securityCtx *models.SecurityContext) (*models.TokenValidationResult, error)

	// Risk assessment and security
	AssessLoginRisk(ctx context.Context, userUUID string, securityCtx *models.SecurityContext) (*models.RiskAssessment, error)
	RecordSecurityEvent(ctx context.Context, event *models.SecurityEvent) error
	GetSecurityEvents(ctx context.Context, userUUID string, limit int) ([]*models.SecurityEvent, error)
	// RecordAdminAuthEvent is the high-level entry handlers use to log
	// an admin-on-user action. actorUUID = the admin, targetUUID = the
	// user the action affects. Both end up in the persisted row (the
	// actor goes into Metadata["actorUUID"]).
	RecordAdminAuthEvent(ctx context.Context, eventType, actorUUID, targetUUID string, fields map[string]interface{})
	// RecordSelfAuthEvent is the same for the case where the actor is
	// the target — self-service password reconfirm, OAuth link/unlink,
	// session revoke, etc.
	RecordSelfAuthEvent(ctx context.Context, eventType, userUUID string, fields map[string]interface{})

	// Migration utilities
	MigrateUserToUUID(ctx context.Context, userID primitive.ObjectID) (*iface.User, error)
	MigrateAllUsersToUUID(ctx context.Context) (int, error)
	ConvertOAuthLinksToNewFormat(ctx context.Context, userUUID string) error

	// SetWebAuthnAvailability wires the optional passkey-availability checker
	// post-construction. The OAuth login branch consumes it to populate the
	// partial response's WebAuthnAvailable hint. Mirrors the same setter on
	// PasswordAuthService — both login paths must surface the field uniformly.
	SetWebAuthnAvailability(c HasWebAuthnCredentials)

	// SetSessionRevocation wires the Redis-backed sid revocation store
	// post-construction so RevokeUserSession / RevokeAllUserSessionsExcept
	// can push revoked sids into the set the AuthMiddleware consults on
	// every authenticated request. Optional — when nil the persisted
	// session+refresh-token state is still updated, but in-flight access
	// tokens stay valid until their TTL ticks over.
	SetSessionRevocation(rev SessionRevocationService)

	// SetBlobStore wires the object-storage handle used to resolve
	// the uploaded-avatar presigned URL every time the service builds
	// a UserManagementResponse (login, refresh, session-poll). Without
	// this, oauth_*/uploaded users see initials in the navbar because
	// the raw User.Avatar field is empty. Optional.
	SetBlobStore(store blob.Store)

	// SetPolicy wires the admin-managed policy reader. Optional — the
	// OAuth login MFA evaluation falls back to legacy hardcoded values
	// when the receiver is nil.
	SetPolicy(p *AuthPolicyService)

	// SetAudience wires the surface this service serves so policy
	// reads can fetch audience-scoped values (oauthAllowSignup, etc.)
	// without callers having to thread the audience through every
	// signature. Empty falls back to operator semantics.
	SetAudience(a PolicyAudience)

	// SetOAuthStoreGate wires the "is the OAuth identity store degraded"
	// probe (the boot-time index check). While it reports true every OAuth
	// entry point answers ErrOAuthStoreUnavailable before any lookup. Nil
	// keeps the store open — a fork that never wires it keeps today's
	// behaviour.
	SetOAuthStoreGate(gate func() bool)
	// SetUnlinkLock wires the lock store that serializes credential
	// removal per account across replicas.
	SetUnlinkLock(UnlinkLockRedisClient)

	// SetProviderUsability wires the per-audience "is this provider a
	// usable web login method" resolver (§4.7): providerOn ∧ structurally
	// configured against the active snapshot, without this package
	// importing the resolver type. Unlink guards refuse with a policy
	// error when it is missing — an uncertain link must not be counted.
	SetProviderUsability(f func(ctx context.Context, audience PolicyAudience, provider iface.OAuthProvider) (bool, error))

	// Enhanced OAuth callback handling with account linking
	HandleOAuthCallbackWithLinking(ctx context.Context, provider models.OAuthProvider, userInfo map[string]interface{}, oauthTokens *models.OAuthProviderTokens, securityCtx *models.SecurityContext, deviceInfo *models.DeviceInfo) (*models.TokenResponse, error)
	// HandleMobileOAuthCallback is HandleOAuthCallbackWithLinking for the
	// mobile ID-token route (/v1/auth/{tier}/{google,apple}/mobile). That
	// route already answers its tokens in the body, refresh token included,
	// to whoever completed its ID-token + PKCE flow; a second-factor
	// challenge it opens is marked NativeClient so its completion does the
	// same, instead of a cookie such a client may not keep. No other route
	// may call it.
	HandleMobileOAuthCallback(ctx context.Context, provider models.OAuthProvider, userInfo map[string]interface{}, securityCtx *models.SecurityContext, deviceInfo *models.DeviceInfo) (*models.TokenResponse, error)
}

// AuthConfig holds configuration for the auth service
type AuthConfig struct {
	UserService         iface.UserProvider
	TenantProvider      iface.TenantProvider // used by MFA policy evaluation on OAuth login
	OAuthProviderRepo   repository.OAuthProviderRepository
	RefreshTokenRepo    repository.RefreshTokenRepository
	AuthSessionRepo     repository.AuthSessionRepository
	JWTService          JWTService
	MFAFactorRepo       repository.MFAFactorRepository // nil disables MFA gating (tests/minimal)
	MFAChallengeService MFAChallengeService            // required alongside MFAFactorRepo
	FirstAdminClaimer   FirstAdminClaimer              // race-proofs first-user super_admin on OAuth signup
	// RiskAssessment scores login + refresh attempts against the user's
	// session history. Nil falls back to a zero-score stub so tests and
	// minimal deploys don't need the full scorer plumbed. Section C item
	// #1 of the 2026-04-24 auth roadmap.
	RiskAssessment RiskAssessmentService
	// SecurityEventRepo persists the auth_security_events audit log.
	// Nil falls back to the legacy no-op contract — events are logged
	// via slog but not stored. Phase 2.1 of the core-completion epic.
	SecurityEventRepo repository.SecurityEventRepository
}

type authService struct {
	// pinSessions re-validates a PIN session on every refresh
	// (SetPINSessionChecker); nil refuses PIN refreshes.
	pinSessions PINSessionChecker
	// oauthCompensationFailure counts a failed backwards compensation on
	// the signup reservation (spec §4.8 D32 item 5). Nil records on the
	// process-wide metrics collector; tests inject a counter.
	oauthCompensationFailure func()
	// oauthStoreGate reports whether the OAuth identity store is degraded
	// (module.go wires it to the boot index check). Nil = open.
	oauthStoreGate func() bool

	userService         iface.UserProvider
	tenantProvider      iface.TenantProvider
	oauthProviderRepo   repository.OAuthProviderRepository
	refreshTokenRepo    repository.RefreshTokenRepository
	authSessionRepo     repository.AuthSessionRepository
	jwtService          JWTService
	mfaFactorRepo       repository.MFAFactorRepository
	mfaChallengeService MFAChallengeService
	firstAdminClaimer   FirstAdminClaimer
	riskAssessment      RiskAssessmentService
	// webauthnAvailability is wired post-construction so the OAuth login
	// branch can flag passkey availability on the partial response. Nil
	// when WebAuthn is disabled — falls back to TOTP-only behavior.
	webauthnAvailability HasWebAuthnCredentials
	// policy is the admin-managed kill switches + grace-window source
	// for the OAuth login MFA evaluation. Nil falls back to legacy
	// hardcoded values (mfaEnabled=true, grace=7d).
	policy *AuthPolicyService
	// audience names the surface this service serves. Used so OAuth
	// signup gating can read the audience-scoped oauthAllowSignup
	// policy without needing the caller to pass it explicitly.
	audience PolicyAudience
	// providerUsability answers "is this OAuth provider a usable web
	// login method on this surface" for the unlink guards. Wired
	// post-construction from module.go over the shared OAuth config
	// resolver; nil means the guards refuse rather than guess.
	providerUsability func(ctx context.Context, audience PolicyAudience, provider iface.OAuthProvider) (bool, error)
	// unlinkLock serializes credential removal per account across
	// replicas (SetNX + scripted release). Nil keeps the guard
	// unserialized — a fork that never wires it keeps today's behaviour.
	unlinkLock UnlinkLockRedisClient
	// sessionRevocation is the Redis-backed sid revocation store
	// shared across all tiers. Wired post-construction via
	// SetSessionRevocation; nil disables the in-flight access-token
	// kill (the persisted state still updates, just no immediate
	// effect on outstanding bearer tokens).
	sessionRevocation SessionRevocationService
	// securityEventRepo persists the auth_security_events audit log.
	// Nil falls back to the pre-Phase-2.1 no-op: events log via slog
	// but are not stored. Set via AuthConfig at construction.
	securityEventRepo repository.SecurityEventRepository
	// auditSink is the compliance addon's audit sink, wired
	// post-construction via SetAuditSink. When present, recordAuthEvent
	// also emits a row to compliance_audit_events so the operator-tier
	// /admin/audit-events and /admin/compliance/soc2 surfaces reflect
	// admin-on-user and self-action events alongside the
	// login/password/MFA events PasswordAuthService already publishes.
	// Nil falls back to slog + auth_security_events only.
	auditSink iface.AuditSink
	// blobStore is consumed every time the service builds a
	// UserManagementResponse from a raw User — the wire `avatar` field
	// needs to be the freshly-resolved URL (presigned GET for
	// uploaded, OAuth provider picture for oauth_*, empty for
	// initials), NOT the stale value the document happens to carry.
	// Optional — nil falls back to whatever User.Avatar holds.
	blobStore blob.Store
}

// SetAuditSink wires the compliance audit sink post-construction.
// Satisfies iface.AuditSinkSetter so the compliance addon's probe loop
// pushes its sink onto every authService instance under the
// ServiceAuthService key. Nil-tolerant — when compliance is disabled
// the existing slog + auth_security_events lanes still run.
func (s *authService) SetAuditSink(sink iface.AuditSink) {
	s.auditSink = sink
}

// SetWebAuthnAvailability wires the optional checker. Mirrors the same
// setter on PasswordAuthService so both login paths surface
// WebAuthnAvailable identically.
func (s *authService) SetWebAuthnAvailability(c HasWebAuthnCredentials) {
	s.webauthnAvailability = c
}

// SetPolicy wires the admin-managed AuthPolicyService so the OAuth
// login path honours the same MFA kill switch + grace window the
// password login path consults.
func (s *authService) SetPolicy(p *AuthPolicyService) {
	s.policy = p
}

// SetAudience records the surface this service serves so policy
// reads can fetch audience-scoped knobs.
func (s *authService) SetOAuthStoreGate(gate func() bool) { s.oauthStoreGate = gate }

// SetPINSessionChecker wires the tier's PIN service, which every refresh
// of a PIN session consults (CheckPINSession). Unset, a PIN session
// cannot refresh: there is nothing to re-validate it against.
func (s *authService) SetPINSessionChecker(c PINSessionChecker) { s.pinSessions = c }

// checkPINSession re-validates a PIN session before a refresh mints.
func (s *authService) checkPINSession(ctx context.Context, userUUID, deviceID string) error {
	if s.pinSessions == nil {
		return ErrRefreshSessionInactive
	}
	return s.pinSessions.CheckPINSession(ctx, userUUID, deviceID)
}

func (s *authService) SetAudience(a PolicyAudience) {
	s.audience = a
}

// SetProviderUsability wires the per-audience provider-usability
// resolver the unlink guards consult (§4.7).
func (s *authService) SetProviderUsability(f func(ctx context.Context, audience PolicyAudience, provider iface.OAuthProvider) (bool, error)) {
	s.providerUsability = f
}

// usableProvidersForLinks precomputes usability for every ACTIVE link's
// provider before any mutation (§4.7). Any config read, decrypt or parse
// error — or missing wiring — refuses with the policy sentinel rather
// than counting an uncertain link.
func (s *authService) usableProvidersForLinks(ctx context.Context, links []iface.OAuthLink) (map[iface.OAuthProvider]bool, error) {
	if s.providerUsability == nil {
		return nil, fmt.Errorf("%w: provider usability not wired", ErrAuthPolicyUnavailable)
	}
	out := make(map[iface.OAuthProvider]bool, len(links))
	for _, link := range links {
		if !link.IsActive {
			continue
		}
		if _, seen := out[link.Provider]; seen {
			continue
		}
		ok, err := s.providerUsability(ctx, s.audience, link.Provider)
		if err != nil {
			return nil, err
		}
		out[link.Provider] = ok
	}
	return out, nil
}

// SetSessionRevocation wires the Redis-backed sid revocation store.
func (s *authService) SetSessionRevocation(rev SessionRevocationService) {
	s.sessionRevocation = rev
}

// UnlinkLockRedisClient is the narrow shape the per-account unlink lock
// needs: SetNX to take the key, Eval to release it only if still ours.
type UnlinkLockRedisClient interface {
	SetNX(ctx context.Context, key string, value interface{}, expiration time.Duration) (bool, error)
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) (interface{}, error)
}

// unlinkLockTTL bounds how long a crashed replica can hold an account's
// lock. An unlink is two reads and two writes; ten seconds is generous.
const unlinkLockTTL = 10 * time.Second

// SetUnlinkLock wires the lock store that serializes credential removal
// per account.
func (s *authService) SetUnlinkLock(client UnlinkLockRedisClient) {
	s.unlinkLock = client
}

// withAccountLock runs fn while holding the account's credential-change
// lock. A held lock refuses with ErrCredentialChangeInProgress; a lock
// store that cannot answer refuses with ErrOAuthStoreUnavailable — the
// guard this protects is "do not remove the last way in", and running
// it unserialized because Redis is down would be guessing. No store
// wired means no lock (fork behaviour preserved).
func (s *authService) withAccountLock(ctx context.Context, userUUID string, fn func() error) error {
	if s.unlinkLock == nil {
		return fn()
	}
	token, err := randomLeaseToken()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}
	key := "auth:credential-change:" + string(s.audience) + ":" + userUUID
	ok, err := s.unlinkLock.SetNX(ctx, key, token, unlinkLockTTL)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}
	if !ok {
		return ErrCredentialChangeInProgress
	}
	defer func() {
		// Release on our own clock: the request may be cancelled by now,
		// and a lock left behind blocks the account for the whole TTL.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, rerr := s.unlinkLock.Eval(rctx, leaseReleaseScript, []string{key}, token); rerr != nil {
			slog.Default().Warn("auth: failed to release the account credential-change lock; it expires on its own",
				slog.String("user_uuid", userUUID), slog.String("error", rerr.Error()))
		}
	}()
	return fn()
}

// SetBlobStore wires the object-storage handle used to resolve
// uploaded avatars on every response-building path (login, refresh,
// session-poll). Without this, oauth_*/uploaded users see initials in
// the navbar because the raw User.Avatar field is empty.
func (s *authService) SetBlobStore(store blob.Store) {
	s.blobStore = store
}

// buildUserResponse converts a raw User into a wire response with
// Avatar resolved from AvatarSource. Centralizes the resolution so
// every code path that returns a User to the SPA (login, refresh,
// session-poll, …) produces the same shape.
func (s *authService) buildUserResponse(ctx context.Context, user *iface.User) *iface.UserManagementResponse {
	resp := user.ToResponse()
	if user.AvatarSource != "" {
		resp.Avatar = blob.ResolveAvatarURL(ctx, user, s.blobStore)
	}
	return resp
}

// NewAuthService creates a new auth service
func NewAuthService(config *AuthConfig) (AuthService, error) {
	return &authService{
		userService:         config.UserService,
		tenantProvider:      config.TenantProvider,
		oauthProviderRepo:   config.OAuthProviderRepo,
		refreshTokenRepo:    config.RefreshTokenRepo,
		authSessionRepo:     config.AuthSessionRepo,
		jwtService:          config.JWTService,
		mfaFactorRepo:       config.MFAFactorRepo,
		mfaChallengeService: config.MFAChallengeService,
		firstAdminClaimer:   config.FirstAdminClaimer,
		riskAssessment:      config.RiskAssessment,
		securityEventRepo:   config.SecurityEventRepo,
	}, nil
}

// Placeholder implementations for now - to be fully implemented later

func (s *authService) GetUserByUUID(ctx context.Context, uuid string) (*iface.User, error) {
	userModel, err := s.userService.GetUserByID(ctx, uuid)
	if err != nil {
		return nil, err
	}

	return userModel, nil
}

func (s *authService) UpdateUserByUUID(ctx context.Context, uuid string, update *iface.User) error {
	// Convert user model to update input
	updateInput := &iface.UpdateUserInput{
		FullName: update.FullName,
		Avatar:   update.Avatar,
		Role:     update.Role,
	}
	_, err := s.userService.UpdateUser(ctx, uuid, updateInput)
	return err
}

func (s *authService) UpdateLastLoginByUUID(ctx context.Context, uuid string) error {
	return s.userService.UpdateUserLastLogin(ctx, uuid)
}

func (s *authService) UpdateLanguageByUUID(ctx context.Context, uuid, language string) error {
	_, err := s.userService.UpdateUser(ctx, uuid, &iface.UpdateUserInput{Language: language})
	return err
}

func (s *authService) UpdateFullNameByUUID(ctx context.Context, uuid, fullName string) error {
	_, err := s.userService.UpdateUser(ctx, uuid, &iface.UpdateUserInput{FullName: fullName})
	return err
}

func (s *authService) DeleteUserByUUID(ctx context.Context, uuid string) error {
	return s.userService.DeleteUser(ctx, uuid)
}

func (s *authService) RemoveOAuthLink(ctx context.Context, userUUID string, input models.UnlinkOAuthProviderInput) error {
	// Get user's OAuth links to find the one to remove
	links, err := s.userService.GetUserOAuthLinks(ctx, userUUID)
	if err != nil {
		return err
	}

	// Find the link for this provider
	var targetProviderID string
	for _, link := range links {
		if iface.OAuthProvider(input.Provider) == link.Provider {
			targetProviderID = link.ProviderID
			break
		}
	}

	if targetProviderID == "" {
		return fmt.Errorf("OAuth link for provider %s not found", input.Provider)
	}

	return s.userService.RemoveOAuthLinkFromUser(ctx, userUUID, iface.OAuthProvider(input.Provider), targetProviderID)
}

func (s *authService) SetPrimaryOAuthLink(ctx context.Context, userUUID string, input models.SetPrimaryOAuthProviderInput) error {
	// Get user's OAuth links to find the one to set as primary
	links, err := s.userService.GetUserOAuthLinks(ctx, userUUID)
	if err != nil {
		return err
	}

	// Find the link for this provider
	var targetProviderID string
	for _, link := range links {
		if iface.OAuthProvider(input.Provider) == link.Provider {
			targetProviderID = link.ProviderID
			break
		}
	}

	if targetProviderID == "" {
		return fmt.Errorf("OAuth link for provider %s not found", input.Provider)
	}

	return s.userService.SetPrimaryOAuthLink(ctx, userUUID, iface.OAuthProvider(input.Provider), targetProviderID)
}

// activeOAuthLinks reads the user's linked identities from the provider
// collection — the source of truth for OAuth identity (spec §4.8 D32) —
// in the iface.OAuthLink shape the listings and the lockout calculation
// consume. The repository already excludes tombstoned rows, so every
// link returned is active. user.oauthLinks is a derived read-model and
// decides nothing.
func (s *authService) activeOAuthLinks(ctx context.Context, userUUID string) ([]iface.OAuthLink, error) {
	if s.oauthProviderRepo == nil {
		return nil, nil
	}
	docs, err := s.oauthProviderRepo.GetByUserUUID(ctx, userUUID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}
	links := make([]iface.OAuthLink, 0, len(docs))
	for _, d := range docs {
		links = append(links, iface.OAuthLink{
			Provider:   iface.OAuthProvider(d.Provider),
			ProviderID: d.ProviderID,
			Email:      d.Email,
			LinkedAt:   d.LinkedAt,
			IsActive:   true,
			IsPrimary:  d.IsPrimary,
			OAuthData:  d.Metadata,
			LastUsed:   d.LastUsed,
		})
	}
	return links, nil
}

// deleteProviderRow removes the user's row for (provider, providerID) from
// the provider collection — the source of truth every listing reads
// (D32). In D1 this is a hard delete, not a tombstone: an older binary
// then sees exactly what it saw before an unlink, no row. D2 replaces the
// delete with the tombstone write. Already gone is not an error.
func (s *authService) deleteProviderRow(ctx context.Context, userUUID string, provider iface.OAuthProvider, providerID string) error {
	if s.oauthProviderRepo == nil {
		return nil
	}
	docs, err := s.oauthProviderRepo.GetByUserUUID(ctx, userUUID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}
	for _, d := range docs {
		if string(d.Provider) == string(provider) && d.ProviderID == providerID {
			if err := s.oauthProviderRepo.DeleteProvider(ctx, d.UUID); err != nil {
				return fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
			}
			return nil
		}
	}
	return nil
}

// orphanDisposition decides what a provider row whose owner GetUserByID
// cannot find really is (D32 item 8). "Not found" alone proves nothing:
// a soft-deleted owner answers not found too, and so does an in-flight
// signup whose user row is not written yet. Deleting a real user's
// identity in either case would be a loss, so the lifecycle probe and a
// grace window decide, and every uncertain case is retryable.
type orphanDisposition int

const (
	orphanRetry orphanDisposition = iota
	orphanHeal
	orphanRefuse
)

// oauthOrphanGrace is how old a reservation must be before a missing owner
// counts as a crashed signup rather than one still in flight.
const oauthOrphanGrace = 60 * time.Second

func (s *authService) orphanDisposition(ctx context.Context, doc *models.OAuthProviderDoc) orphanDisposition {
	probe, ok := s.userService.(iface.UserLifecycleStateProvider)
	if !ok {
		slog.Default().Warn("auth: user provider has no lifecycle probe — an orphan reservation cannot be told from a deleted owner, not healing",
			slog.String("provider_doc", doc.UUID))
		return orphanRetry
	}
	state, err := probe.UserLifecycleState(ctx, doc.UserUUID)
	if err != nil {
		return orphanRetry
	}
	switch state {
	case iface.UserLifecycleMissing:
		if !doc.CreatedAt.IsZero() && time.Since(doc.CreatedAt) < oauthOrphanGrace {
			return orphanRetry
		}
		return orphanHeal
	case iface.UserLifecycleDeleted:
		return orphanRefuse
	default:
		// The probe sees a live row GetUserByID did not: inconsistent,
		// never a reason to delete anything.
		return orphanRetry
	}
}

// signupDisplayName is the name a first social sign-in lands with: the
// IdP's, or the email's local part when the IdP sends none (Apple never
// carries a name in the ID token; GitHub users may have no profile name).
// Never a type assertion on a possibly-missing key — that panic would
// fire after the identity is reserved and the sentinel claimed.
func signupDisplayName(userInfo map[string]interface{}, email string) string {
	if name, _ := userInfo["name"].(string); strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return email
}

func (s *authService) GetOAuthLinks(ctx context.Context, userUUID string) (*models.OAuthLinksResponse, error) {
	links, err := s.activeOAuthLinks(ctx, userUUID)
	if err != nil {
		return nil, err
	}

	// Convert user OAuth links to auth OAuth links
	authLinks := make([]models.OAuthLink, len(links))
	for i, link := range links {
		authLinks[i] = models.OAuthLink{
			Provider:   models.OAuthProvider(link.Provider),
			ProviderID: link.ProviderID,
			Email:      link.Email,
			LinkedAt:   link.LinkedAt,
			IsActive:   link.IsActive,
			IsPrimary:  link.IsPrimary,
			OAuthData:  link.OAuthData,
			LastUsed:   link.LastUsed,
		}
	}

	return &models.OAuthLinksResponse{
		Links:       authLinks,
		CanUnlink:   len(authLinks) > 1, // Can only unlink if more than one link exists
		RequiresMFA: s.userHasEnrolledMFAFactor(ctx, userUUID),
	}, nil
}

// userHasEnrolledMFAFactor returns true when the user has any enrolled MFA
// factor (TOTP or WebAuthn) so the unlink-OAuth flow knows to surface the
// step-up modal rather than the password-reconfirm one. Mirrors the lookup
// `RequireStepUp` middleware performs via MFAEnrollmentLookup. Best-effort:
// repo errors return false so a transient Mongo blip degrades the UX hint
// without erroring the whole response.
func (s *authService) userHasEnrolledMFAFactor(ctx context.Context, userUUID string) bool {
	if s.mfaFactorRepo == nil || userUUID == "" {
		return false
	}
	if totp, err := s.mfaFactorRepo.FindByUserAndType(ctx, userUUID, models.MFAFactorTOTP); err == nil && totp != nil {
		return true
	}
	if wa, err := s.mfaFactorRepo.FindByUserAndType(ctx, userUUID, models.MFAFactorWebAuthn); err == nil && wa != nil && len(wa.WebAuthnCredentials) > 0 {
		return true
	}
	return false
}

// AdminUnlinkOAuth removes one linked OAuth identity from another
// user's account. The HTTP handler is gated by
// RequireSystemPermission("system.users.oauth_unlink") + RequireStepUp,
// but the lock-out and self-action invariants are enforced here so a
// future caller (CLI, internal job) cannot bypass them.
//
// Safeguards (in this order):
//  1. actorUUID != targetUUID — admins must not unlink their own
//     identities through the admin path; the self-service flow exists
//     for that and carries different audit semantics.
//  2. Last-credential lockout — refuse when removing a USABLE link
//     would leave the target with no usable credential: no password the
//     surface accepts, and no other link whose provider is enabled and
//     structurally configured (§4.7). The operator should re-enable a
//     method or send a password-reset first, then unlink. Any policy or
//     provider-config uncertainty refuses with ErrAuthPolicyUnavailable
//     rather than counting a link it cannot vouch for.
//
// The provider-specific subject ID is resolved from the target's
// User.OAuthLinks rather than from the OAuth provider repo so this
// path stays free of tier-specific repo plumbing.
func (s *authService) AdminUnlinkOAuth(ctx context.Context, actorUUID, targetUUID string, provider iface.OAuthProvider) error {
	if actorUUID == "" || targetUUID == "" {
		return fmt.Errorf("admin unlink: actorUUID and targetUUID are required")
	}
	if actorUUID == targetUUID {
		return ErrAdminSelfAction
	}

	target, err := s.userService.GetUserByID(ctx, targetUUID)
	if err != nil {
		return err
	}
	if target == nil {
		return ErrOAuthLinkNotFound
	}

	// Same lock as the self path — the account is what is serialized,
	// not the caller (see ErrCredentialChangeInProgress).
	if err := s.withAccountLock(ctx, targetUUID, func() error {
		links, err := s.activeOAuthLinks(ctx, targetUUID)
		if err != nil {
			return err
		}
		// §4.7: resolve what actually counts as a way in BEFORE mutating.
		// Strict reads — break-glass never counts as a lasting credential,
		// and any uncertainty refuses with 503 rather than guessing.
		passwordUsable, err := s.policy.PasswordLoginEnabled(ctx, s.audience)
		if err != nil {
			return err
		}
		usable, err := s.usableProvidersForLinks(ctx, links)
		if err != nil {
			return err
		}
		providerID, locked, found := wouldLockOutOAuthUnlink(target, links, provider, passwordUsable, usable)
		if !found {
			return ErrOAuthLinkNotFound
		}
		if locked {
			return ErrLastCredentialRemoval
		}
		if err := s.deleteProviderRow(ctx, targetUUID, provider, providerID); err != nil {
			return err
		}
		return s.userService.RemoveOAuthLinkFromUser(ctx, targetUUID, provider, providerID)
	}); err != nil {
		return err
	}

	s.RecordAdminAuthEvent(ctx, "admin_oauth_unlink", actorUUID, targetUUID, map[string]interface{}{
		"provider": string(provider),
	})
	return nil
}

// wouldLockOutOAuthUnlink computes the shared lockout decision used by
// AdminUnlinkOAuth and SelfUnlinkOAuth, counting USABLE credentials
// (§4.7): a link whose provider is disabled or structurally incomplete
// is not a way in, and neither is a password the surface refuses.
//
//	targetUsable    := target link IsActive ∧ usableProviders[provider]
//	remainingUsable := count(other links: IsActive ∧ usableProviders[Provider])
//	locked          := targetUsable ∧ (¬passwordUsable ∨ PasswordHash == "") ∧ remainingUsable == 0
//
// Removing an unusable target link is always allowed. found=false keeps
// meaning "provider not linked" (404).
func wouldLockOutOAuthUnlink(target *iface.User, links []iface.OAuthLink,
	provider iface.OAuthProvider, passwordUsable bool,
	usableProviders map[iface.OAuthProvider]bool) (providerID string, locked bool, found bool) {
	if target == nil {
		return "", false, false
	}
	targetActive := false
	remainingUsable := 0
	for _, link := range links {
		if link.Provider == provider && providerID == "" {
			providerID = link.ProviderID
			targetActive = link.IsActive
			continue
		}
		if link.IsActive && usableProviders[link.Provider] {
			remainingUsable++
		}
	}
	found = providerID != ""
	if !found {
		return "", false, false
	}
	targetUsable := targetActive && usableProviders[provider]
	locked = targetUsable && (!passwordUsable || target.PasswordHash == "") && remainingUsable == 0
	return providerID, locked, true
}

// SelfUnlinkOAuth removes one OAuth identity from the caller's own
// account. Reuses the shared wouldLockOutOAuthUnlink helper so a user
// cannot accidentally lock themselves out — but skips the self-action
// guard, since self-action is the entire point. The HTTP handler
// gates this with RequireStepUp(5m); credential removal demands a
// fresh MFA proof.
func (s *authService) SelfUnlinkOAuth(ctx context.Context, userUUID string, provider iface.OAuthProvider) error {
	if userUUID == "" {
		return fmt.Errorf("self unlink: userUUID is required")
	}
	user, err := s.userService.GetUserByID(ctx, userUUID)
	if err != nil {
		return err
	}
	if user == nil {
		return ErrOAuthLinkNotFound
	}
	// The guard and the removal run under the account's lock: two
	// concurrent unlinks must not each pass the guard on the other's
	// link (see ErrCredentialChangeInProgress).
	if err := s.withAccountLock(ctx, userUUID, func() error {
		links, err := s.activeOAuthLinks(ctx, userUUID)
		if err != nil {
			return err
		}
		// §4.7: resolve what actually counts as a way in BEFORE mutating.
		// Strict reads — break-glass never counts as a lasting credential,
		// and any uncertainty refuses with 503 rather than guessing.
		passwordUsable, err := s.policy.PasswordLoginEnabled(ctx, s.audience)
		if err != nil {
			return err
		}
		usable, err := s.usableProvidersForLinks(ctx, links)
		if err != nil {
			return err
		}
		providerID, locked, found := wouldLockOutOAuthUnlink(user, links, provider, passwordUsable, usable)
		if !found {
			return ErrOAuthLinkNotFound
		}
		if locked {
			return ErrLastCredentialRemoval
		}
		if err := s.deleteProviderRow(ctx, userUUID, provider, providerID); err != nil {
			return err
		}
		return s.userService.RemoveOAuthLinkFromUser(ctx, userUUID, provider, providerID)
	}); err != nil {
		return err
	}
	s.RecordSelfAuthEvent(ctx, "self_oauth_unlink", userUUID, map[string]interface{}{
		"provider": string(provider),
	})
	return nil
}

// SelfLinkOAuthFromCallback binds an OAuth identity returned by a
// completed OAuth flow to an authenticated user. Driven by the
// link-mode branch of the shared OAuth callback (state.Mode=="link";
// state.LinkUserUUID names this user). Mirrors the safeguards in
// HandleOAuthCallbackWithLinking but never mints tokens — the user
// is already authenticated.
//
// Safeguards:
//  1. providerID + email must be present in userInfo; reject with
//     ErrOAuthLinkInvalidUserInfo otherwise.
//  2. (provider, providerID) must not already be claimed by a
//     different user — return ErrOAuthLinkClaimedByOther.
//  3. The user must not already have a link for this provider —
//     return ErrOAuthLinkAlreadyExists.
//
// On success the link is appended to User.OAuthLinks (the embedded
// slice that powers self/admin OAuth-unlink) and a corresponding
// row is written to the auth-side oauth_provider_repo so existing
// provider-side lookups (login resolution) see the new identity.
func (s *authService) SelfLinkOAuthFromCallback(
	ctx context.Context,
	userUUID string,
	provider iface.OAuthProvider,
	userInfo map[string]interface{},
	oauthTokens *models.OAuthProviderTokens,
) error {
	if userUUID == "" {
		return fmt.Errorf("self link: userUUID is required")
	}
	if s.oauthStoreGate != nil && s.oauthStoreGate() {
		return ErrOAuthStoreUnavailable
	}
	user, err := s.userService.GetUserByID(ctx, userUUID)
	if err != nil {
		return err
	}
	if user == nil {
		// A wrap of the SDK sentinel, not a fresh error carrying the same
		// text: the handler mappers classify not-found with errors.Is, and
		// a look-alike message is invisible to that.
		return fmt.Errorf("self link: %w", iface.ErrUserNotFound)
	}

	providerID, _ := userInfo["provider_id"].(string)
	email, _ := userInfo["email"].(string)
	if providerID == "" || email == "" {
		return ErrOAuthLinkInvalidUserInfo
	}

	// Already-claimed-by-another check: keyed on the provider-side
	// index, the source of truth for "who owns this providerID". The
	// repo speaks the auth-side OAuthProvider type, so cross from
	// user-side to auth-side at the boundary.
	authProvider := models.OAuthProvider(provider)
	if existing, _ := s.oauthProviderRepo.GetByProviderAndID(ctx, authProvider, providerID); existing != nil {
		if existing.UserUUID != userUUID {
			return ErrOAuthLinkClaimedByOther
		}
		// Already linked to this same user — make the call idempotent
		// so a refresh / replay doesn't surface as a hard error.
		return nil
	}

	// Already-on-this-user check, on the provider collection (D32): a
	// link created by a login has no embedded twin, and the
	// (userUuid, provider) unique index would reject the row anyway —
	// answer the typed sentinel instead of a duplicate-key error.
	existingLinks, err := s.activeOAuthLinks(ctx, userUUID)
	if err != nil {
		return err
	}
	for _, l := range existingLinks {
		if l.Provider == provider {
			return ErrOAuthLinkAlreadyExists
		}
	}

	now := time.Now()
	name, _ := userInfo["name"].(string)
	picture, _ := userInfo["picture"].(string)
	emailVerified, _ := userInfo["email_verified"].(bool)
	metadata := map[string]interface{}{
		"name":           name,
		"picture":        picture,
		"email_verified": emailVerified,
	}

	link := iface.OAuthLink{
		Provider:   provider,
		ProviderID: providerID,
		Email:      email,
		LinkedAt:   now,
		IsActive:   true,
		IsPrimary:  false,
		LastUsed:   &now,
		OAuthData:  metadata,
	}

	// Mirror to the provider-side index so future logins by this
	// identity resolve back to the right user. Best-effort — a write
	// failure here leaves the embedded link in place; admin can
	// re-link if needed. Tokens are stored unencrypted only when the
	// caller chose not to provide encryption material; the canonical
	// HandleOAuthCallbackWithLinking does encrypt — we keep the
	// surface minimal here since these tokens are only used as a
	// linking artifact, not for ongoing API access.
	providerDoc := &models.OAuthProviderDoc{
		UUID:       models.GenerateUUIDv7(),
		UserUUID:   userUUID,
		Provider:   authProvider,
		ProviderID: providerID,
		Email:      email,
		IsPrimary:  false,
		LinkedAt:   now,
		Metadata:   metadata,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if oauthTokens != nil {
		providerDoc.Scopes = oauthTokens.Scopes
	}
	// Ownership FIRST (D32 item 5): the provider row is the source of
	// truth, so it is written before the embedded read-model and its
	// outcome decides the call. A duplicate owned by someone else is the
	// typed self-link conflict; a store failure refuses.
	reserved, created, err := s.claimIdentity(ctx, providerDoc)
	if err != nil {
		if errors.Is(err, ErrOAuthIdentityClaimedByOther) {
			return ErrOAuthLinkClaimedByOther
		}
		return err
	}
	if err := s.userService.AddOAuthLinkToUser(ctx, userUUID, link); err != nil {
		// Compensate: the read-model failed, so the ownership row must
		// not stand alone (a login would heal it, but the user asked to
		// link now and is told it failed). Only a row THIS call created
		// is released — a duplicate handed back by claimIdentity belongs
		// to the concurrent flow that wrote it, and deleting it would
		// undo that flow's successful link.
		if created {
			if derr := s.oauthProviderRepo.DeleteProvider(ctx, reserved.UUID); derr != nil {
				s.recordOAuthCompensationFailure()
				slog.Default().Error("auth: failed to release a self-link identity after a read-model failure",
					slog.String("provider_doc", reserved.UUID), slog.String("error", derr.Error()))
			}
		}
		return fmt.Errorf("persist user link: %w", err)
	}

	s.RecordSelfAuthEvent(ctx, "self_oauth_link", userUUID, map[string]interface{}{
		"provider": string(provider),
	})
	return nil
}

// GetUserAuthMethods aggregates a single user's authentication state
// (password, MFA factors, OAuth identities, email verification) into
// the AuthMethodsView the admin card consumes. Reads from three
// sources: the user record (PasswordHash, MFAGraceStartedAt,
// OAuthLinks, EmailVerified, LastLogin), the tier's mfa_factors
// collection (TOTP + WebAuthn rows for the user), and — implicitly —
// the policy reader for MFARequired/MFAGraceExpiresAt.
//
// MFA factor reads are best-effort: a transient repo error must not
// blank the password / OAuth half of the response. The caller can
// retry the whole call to refresh the MFA section if it surfaces as
// empty when it shouldn't.
func (s *authService) GetUserAuthMethods(ctx context.Context, targetUUID string) (*models.AuthMethodsView, error) {
	if targetUUID == "" {
		return nil, fmt.Errorf("get auth methods: targetUUID is required")
	}
	user, err := s.userService.GetUserByID(ctx, targetUUID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrOAuthLinkNotFound
	}

	// §4.8: presence and usability are different facts. The strict read
	// fails the whole call (503) rather than guessing — an outage must
	// not render an unlock the backend would refuse.
	passwordUsable, err := s.policy.PasswordLoginEnabled(ctx, s.audience)
	if err != nil {
		return nil, err
	}
	view := &models.AuthMethodsView{
		HasPasswordSet:         user.PasswordHash != "",
		PasswordUsableForLogin: user.PasswordHash != "" && passwordUsable,
		HasUsablePassword:      user.PasswordHash != "", // Deprecated alias of HasPasswordSet
		PasswordUpdatedAt:      user.PasswordUpdatedAt,
		EmailVerified:          user.EmailVerified,
		LastLoginAt:            user.LastLogin,
		MFAGraceStartedAt:      user.MFAGraceStartedAt,
		MFAFactors:             []models.MFAFactorView{},
		OAuthProviders:         []models.OAuthProviderView{},
	}

	// MFARequired is the obligation the live policy puts on the user
	// (the mfaEnabled switch and mfaRequiredForRoles included), the same
	// rule sign-in applies: it starts from the system role alone, without
	// a tenant lookup. If that doesn't trigger it and a tenant provider
	// is wired, fold in the user's tenant memberships so a privileged
	// membership in any tenant flips the requirement on. A factor the
	// user holds is asked at sign-in whatever this says (loginFactors).
	view.MFARequired = s.policy.MFARequired(user, nil)
	if !view.MFARequired && s.tenantProvider != nil {
		if mems, mErr := s.tenantProvider.ListUserMemberships(ctx, targetUUID); mErr == nil {
			view.MFARequired = s.policy.MFARequired(user, ifaceMembershipsToAuth(mems))
		}
	}
	if s.policy != nil {
		if deadline := s.policy.MFAGraceExpiresAt(ctx, user); !deadline.IsZero() {
			view.MFAGraceExpiresAt = &deadline
		}
	}

	if s.mfaFactorRepo != nil {
		if totp, err := s.mfaFactorRepo.FindByUserAndType(ctx, targetUUID, models.MFAFactorTOTP); err == nil && totp != nil {
			view.MFAFactors = append(view.MFAFactors, models.MFAFactorView{
				Type:                 string(models.MFAFactorTOTP),
				EnrolledAt:           totp.VerifiedAt,
				LastUsedAt:           totp.LastUsedAt,
				BackupCodesRemaining: len(totp.BackupCodesHashed),
			})
		}
		if wa, err := s.mfaFactorRepo.FindByUserAndType(ctx, targetUUID, models.MFAFactorWebAuthn); err == nil && wa != nil && len(wa.WebAuthnCredentials) > 0 {
			creds := make([]models.WebAuthnCredentialSummary, 0, len(wa.WebAuthnCredentials))
			for _, c := range wa.WebAuthnCredentials {
				creds = append(creds, models.WebAuthnCredentialSummary{
					CredentialID: encodeCredentialID(c.CredentialID),
					Name:         c.Name,
					CreatedAt:    c.CreatedAt,
					LastUsedAt:   c.LastUsedAt,
				})
			}
			view.MFAFactors = append(view.MFAFactors, models.MFAFactorView{
				Type:        string(models.MFAFactorWebAuthn),
				EnrolledAt:  wa.VerifiedAt,
				LastUsedAt:  wa.LastUsedAt,
				Credentials: creds,
			})
		}
	}

	// The provider collection, not user.oauthLinks: a link created by a
	// login exists only there, and a tombstoned one must not be listed.
	links, err := s.activeOAuthLinks(ctx, targetUUID)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		view.OAuthProviders = append(view.OAuthProviders, models.OAuthProviderView{
			Provider:   string(link.Provider),
			Email:      link.Email,
			LinkedAt:   link.LinkedAt,
			LastUsedAt: link.LastUsed,
			IsPrimary:  link.IsPrimary,
		})
	}

	return view, nil
}

// ifaceMembershipsToAuth converts the iface.TenantMembership slice
// returned by TenantProvider.ListUserMemberships into the
// authModels.OrgMembership shape that RoleRequiresMFA consumes. Only
// the fields the policy reads are copied; everything else is dropped.
func ifaceMembershipsToAuth(mems []iface.TenantMembership) []models.OrgMembership {
	out := make([]models.OrgMembership, 0, len(mems))
	for _, m := range mems {
		out = append(out, models.OrgMembership{
			TenantUUID: m.TenantUUID,
			TenantKind: m.TenantKind,
			Roles:      m.Roles,
		})
	}
	return out
}

// encodeCredentialID renders the raw WebAuthn credential ID bytes as
// the same base64url-no-padding string the W3C JSON wire format uses,
// so the admin UI can deep-link to "remove this credential" later
// without reshaping IDs at the boundary.
func encodeCredentialID(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *authService) ConsolidateAccountsByEmail(ctx context.Context, email string) (*iface.User, error) {
	userResponse, err := s.userService.GetUserByEmail(ctx, email)
	if err != nil {
		return nil, err
	}

	// Convert user response to auth model
	return convertUserResponseToAuthModel(userResponse), nil
}

func (s *authService) FindAccountsForConsolidation(ctx context.Context, email string) ([]*iface.User, error) {
	userResponse, err := s.userService.GetUserByEmail(ctx, email)
	if err != nil {
		return []*iface.User{}, nil
	}
	return []*iface.User{convertUserResponseToAuthModel(userResponse)}, nil
}

// ActiveSessions implements iface.SessionActivityReader for this tier: true
// for each id whose session doc is isActive and unexpired and, when a
// revocation store is wired, not in the revocation set.
// A session therefore reads ended once it expires (idle TTL or max age) or
// once a revocation runs revokeSessionInternal on it: password change,
// admin or self revoke, refresh replay, and logout. Logout reaches it only
// when the request identifies the session: a verified bearer access token
// of that session (TerminateCurrentSession on its sid) or a verified
// refresh cookie (TerminateSessionByUUID on the cookie's device). A logout
// carrying neither ends nothing. The doc is authoritative, Redis is defense
// in depth and a Redis error is logged at Warn and ignored so push never
// hard-depends on Redis.
// Unknown ids are absent from the map; empty input does not query.
func (s *authService) ActiveSessions(ctx context.Context, sessionIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(sessionIDs))
	if len(sessionIDs) == 0 || s.authSessionRepo == nil {
		return out, nil
	}
	docs, err := s.authSessionRepo.GetActiveByUUIDs(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if d == nil {
			continue
		}
		if s.sessionRevocation != nil {
			revoked, rerr := s.sessionRevocation.IsRevoked(ctx, d.UUID)
			if rerr != nil {
				slog.Default().Warn("auth: session revocation lookup failed; trusting the session doc",
					slog.String("error", rerr.Error()))
			} else if revoked {
				continue
			}
		}
		out[d.UUID] = true
	}
	return out, nil
}

// TerminateCurrentSession ends the single session sessionUUID of userUUID
// (refresh tokens, session doc, Redis sid) — the logout path of a bearer
// caller that has no verifiable refresh cookie. A session that is unknown
// or belongs to another user is a silent no-op (logout is idempotent).
func (s *authService) TerminateCurrentSession(ctx context.Context, userUUID, sessionUUID string) error {
	if userUUID == "" || sessionUUID == "" || s.authSessionRepo == nil {
		return nil
	}
	sess, err := s.authSessionRepo.GetByUUID(ctx, sessionUUID)
	if err != nil {
		return err
	}
	if sess == nil || sess.UserUUID != userUUID {
		return nil
	}
	return s.revokeSessionInternal(ctx, sessionUUID, "user_logout")
}

var _ iface.SessionActivityReader = (*authService)(nil)

// GetUserSessionsByUUID lists active (isActive && !expired) sessions
// for the user, sorted most-recent-first. The IsCurrent flag is left
// unset — the HTTP handler stamps it by comparing each
// SessionInfo.SessionID against the JWT sid claim.
func (s *authService) GetUserSessionsByUUID(ctx context.Context, userUUID string) (*models.SessionsResponse, error) {
	if userUUID == "" {
		return nil, fmt.Errorf("get user sessions: userUUID is required")
	}
	if s.authSessionRepo == nil {
		return &models.SessionsResponse{Sessions: []models.SessionInfo{}}, nil
	}
	docs, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	out := make([]models.SessionInfo, 0, len(docs))
	for _, d := range docs {
		if d == nil {
			continue
		}
		out = append(out, models.SessionInfo{
			SessionID:    d.UUID,
			DeviceID:     d.DeviceID,
			DeviceName:   d.DeviceInfo.DeviceName,
			DeviceType:   d.DeviceInfo.DeviceType,
			Platform:     d.DeviceInfo.Platform,
			Location:     d.Location,
			IPAddress:    d.IPAddress,
			LastActivity: d.LastActivity,
			CreatedAt:    d.CreatedAt,
			ExpiresAt:    d.ExpiresAt,
			RiskScore:    d.RiskScore,
		})
	}
	return &models.SessionsResponse{
		Sessions:    out,
		ActiveCount: len(out),
	}, nil
}

// ListUserSessions is the explicitly-named alias used by the
// self-service handler. Same contract as GetUserSessionsByUUID.
func (s *authService) ListUserSessions(ctx context.Context, userUUID string) (*models.SessionsResponse, error) {
	return s.GetUserSessionsByUUID(ctx, userUUID)
}

func (s *authService) GetSessionCountByUUID(ctx context.Context, userUUID string) (int, error) {
	if userUUID == "" || s.authSessionRepo == nil {
		return 0, nil
	}
	docs, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return 0, err
	}
	return len(docs), nil
}

func (s *authService) RenameSessionByUUID(ctx context.Context, userUUID string, deviceID, deviceName string) error {
	if s.authSessionRepo == nil {
		return fmt.Errorf("session repo unavailable")
	}
	return s.authSessionRepo.RenameDevice(ctx, userUUID, deviceID, deviceName)
}

// TerminateSessionByUUID terminates every active session matching
// (userUUID, deviceID). Used by the existing logout-by-device path
// (auth_handler.LogoutHTTP). Coordinates the three-step revoke per
// matching session so refresh tokens are revoked, the session doc is
// flipped, and the sid is pushed into the Redis revocation set.
func (s *authService) TerminateSessionByUUID(ctx context.Context, userUUID string, deviceID string) error {
	if userUUID == "" || deviceID == "" {
		return fmt.Errorf("terminate session: userUUID and deviceID required")
	}
	if s.authSessionRepo == nil {
		return fmt.Errorf("session repo unavailable")
	}
	sessions, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return err
	}
	var degraded error
	for _, sess := range sessions {
		if sess == nil || sess.DeviceID != deviceID {
			continue
		}
		if err := s.revokeSessionInternal(ctx, sess.UUID, "user_logout"); err != nil {
			var partial *SessionRevocationDegradedError
			if !errors.As(err, &partial) {
				return err
			}
			degraded = err
		}
	}
	// Sweep any stale rows the per-session loop didn't touch (older
	// duplicates, expired-but-still-active rows that the repo's
	// "active" predicate filtered out).
	if err := s.authSessionRepo.TerminateSessionByDevice(ctx, userUUID, deviceID); err != nil {
		return err
	}
	return degraded
}

// TerminateAllSessionsByUUID terminates every active session for the
// user. Drives /v1/auth/logout?allDevices=true. Best-effort revoke
// across each session, then a final TerminateAllUserSessions sweep so
// any rows missed by the per-session loop still flip isActive=false.
func (s *authService) TerminateAllSessionsByUUID(ctx context.Context, userUUID string) error {
	if userUUID == "" {
		return fmt.Errorf("terminate all sessions: userUUID required")
	}
	if s.authSessionRepo == nil {
		return fmt.Errorf("session repo unavailable")
	}
	sessions, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return err
	}
	var degraded error
	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		if err := s.revokeSessionInternal(ctx, sess.UUID, "user_logout_all"); err != nil {
			var partial *SessionRevocationDegradedError
			if !errors.As(err, &partial) {
				return err
			}
			degraded = err
		}
	}
	if err := s.authSessionRepo.TerminateAllUserSessions(ctx, userUUID); err != nil {
		return err
	}
	return degraded
}

// RevokeUserSession revokes one session by UUID for the user.
// Rejects revoke-current with ErrCannotRevokeCurrent (the user has
// the existing logout for that). Returns ErrSessionNotFound when
// the session doesn't exist or doesn't belong to the calling user —
// the two are collapsed so the response can't be used to probe for
// other users' session UUIDs.
func (s *authService) RevokeUserSession(ctx context.Context, userUUID, sessionUUID, currentSid string) error {
	if userUUID == "" || sessionUUID == "" {
		return fmt.Errorf("revoke session: userUUID and sessionUUID required")
	}
	if currentSid != "" && sessionUUID == currentSid {
		return ErrCannotRevokeCurrent
	}
	if s.authSessionRepo == nil {
		return fmt.Errorf("session repo unavailable")
	}
	sess, err := s.authSessionRepo.GetByUUID(ctx, sessionUUID)
	if err != nil {
		return err
	}
	if sess == nil || sess.UserUUID != userUUID {
		return ErrSessionNotFound
	}
	if err := s.revokeSessionInternal(ctx, sessionUUID, "user_self_revoke"); err != nil {
		return err
	}
	s.RecordSelfAuthEvent(ctx, "self_session_revoke", userUUID, map[string]interface{}{
		"sessionUUID": sessionUUID,
	})
	return nil
}

// RevokeAllUserSessionsExcept revokes every active session for the
// user except the one matching currentSid so the caller's request
// can complete. Returns the count of sessions revoked.
func (s *authService) RevokeAllUserSessionsExcept(ctx context.Context, userUUID, currentSid string) (int, error) {
	if userUUID == "" {
		return 0, fmt.Errorf("revoke all sessions: userUUID required")
	}
	if s.authSessionRepo == nil {
		return 0, nil
	}
	sessions, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return 0, err
	}
	revoked := 0
	var degraded error
	for _, sess := range sessions {
		if sess == nil || sess.UUID == currentSid {
			continue
		}
		if err := s.revokeSessionInternal(ctx, sess.UUID, "user_self_revoke_others"); err != nil {
			var partial *SessionRevocationDegradedError
			if !errors.As(err, &partial) {
				return revoked, err
			}
			degraded = err
		}
		revoked++
	}
	s.RecordSelfAuthEvent(ctx, "self_session_revoke_all", userUUID, map[string]interface{}{
		"revoked": revoked,
	})
	return revoked, degraded
}

// RevokePINSessions revokes the user's active sessions that began with a
// PIN — every one, or only those on deviceID when it is non-empty — with
// the same three-step revocation as every other path. A PIN set, change
// or removal, and a device revocation, end the sessions the old secret
// opened without touching the user's password or OAuth sessions.
// Returns the count revoked; a partial Redis push is reported through
// SessionRevocationDegradedError after the loop, as RevokeAllUserSessionsExcept does.
// RevokePINSession ends one PIN session of the user, leaving the others
// alone. A session that is not the user's, not a PIN session or already
// gone is a no-op.
func (s *authService) RevokePINSession(ctx context.Context, userUUID, sessionUUID, reason string) error {
	if userUUID == "" || sessionUUID == "" || s.authSessionRepo == nil {
		return nil
	}
	sess, err := s.authSessionRepo.GetByUUID(ctx, sessionUUID)
	if err != nil {
		return err
	}
	if sess == nil || sess.UserUUID != userUUID || sess.LoginMethod != models.LoginMethodPIN {
		return nil
	}
	return s.revokeSessionInternal(ctx, sessionUUID, reason)
}

func (s *authService) RevokePINSessions(ctx context.Context, userUUID, deviceID, reason string) (int, error) {
	if userUUID == "" {
		return 0, fmt.Errorf("revoke pin sessions: userUUID required")
	}
	if s.authSessionRepo == nil {
		return 0, nil
	}
	sessions, err := s.authSessionRepo.GetActiveSessionsByUser(ctx, userUUID)
	if err != nil {
		return 0, err
	}
	revoked := 0
	var degraded error
	for _, sess := range sessions {
		if sess == nil || sess.LoginMethod != models.LoginMethodPIN {
			continue
		}
		if deviceID != "" && sess.DeviceID != deviceID {
			continue
		}
		if err := s.revokeSessionInternal(ctx, sess.UUID, reason); err != nil {
			var partial *SessionRevocationDegradedError
			if !errors.As(err, &partial) {
				return revoked, err
			}
			degraded = err
		}
		revoked++
	}
	return revoked, degraded
}

// revokeSessionInternal performs the three-step revocation for a
// single session: revoke its refresh tokens → flip the session doc
// to inactive → push the sid into the Redis revocation set so
// in-flight access tokens are rejected by AuthMiddleware on the
// next request. If the Redis push fails after durable state succeeds,
// a typed SessionRevocationDegradedError reports that partial outcome so
// security-sensitive callers can distinguish it from persistence failure.
func (s *authService) revokeSessionInternal(ctx context.Context, sessionUUID, reason string) error {
	if sessionUUID == "" {
		return nil
	}
	if s.refreshTokenRepo != nil {
		if err := s.refreshTokenRepo.RevokeTokensBySession(ctx, sessionUUID, reason); err != nil {
			return fmt.Errorf("revoke refresh tokens: %w", err)
		}
	}
	if s.authSessionRepo != nil {
		if err := s.authSessionRepo.TerminateSession(ctx, sessionUUID); err != nil {
			// Tolerate the repo's "session not found" sentinel —
			// the row may already be terminated by a concurrent
			// caller. Anything else is a real failure.
			if err.Error() != "session not found" {
				return fmt.Errorf("terminate session doc: %w", err)
			}
		}
	}
	if s.sessionRevocation != nil {
		if err := s.sessionRevocation.Revoke(ctx, sessionUUID, reason); err != nil {
			return &SessionRevocationDegradedError{Cause: err}
		}
	}
	return nil
}

func (s *authService) GenerateEnhancedTokenPair(ctx context.Context, user *iface.User, deviceInfo *models.DeviceInfo, securityCtx *models.SecurityContext) (*models.TokenResponse, error) {
	return s.generateEnhancedTokenPair(ctx, user, deviceInfo, securityCtx, false)
}

// generateEnhancedTokenPair: nativeClient says the caller is the mobile
// ID-token route (HandleMobileOAuthCallback), and only that; it reaches the
// MFA challenge as LoginChallengeInput.NativeClient.
func (s *authService) generateEnhancedTokenPair(ctx context.Context, user *iface.User, deviceInfo *models.DeviceInfo, securityCtx *models.SecurityContext, nativeClient bool) (*models.TokenResponse, error) {
	if err := ValidateTokenEligibleUser(user); err != nil {
		return nil, err
	}
	// Service principals authenticate only through the client-credentials
	// grant; every interactive surface is closed by construction.
	if user.Kind == iface.UserKindService {
		return nil, ErrUserInactive
	}

	// MFA gating for OAuth-resolved users. Mirrors the password login path:
	// any user who holds a factor receives a partial response and must call
	// /v1/auth/mfa/login/verify, whatever the MFA policy says; a user the
	// policy obliges to hold one and who holds none gets the grace window.
	if resp, handled, err := s.evaluateMFAForOAuth(ctx, user, deviceInfo, securityCtx, nativeClient); handled {
		return resp, err
	}

	now := time.Now()
	ipAddress := "unknown"
	if securityCtx != nil && securityCtx.IPAddress != "" {
		ipAddress = securityCtx.IPAddress
	}

	// Extract device information safely with fallbacks
	deviceID := "default-device"
	deviceType := "web"
	platform := "web"
	fingerprint := "default-fingerprint"

	if deviceInfo != nil {
		// Use extracted device ID or fallback to default
		if deviceInfo.DeviceID != "" {
			deviceID = deviceInfo.DeviceID
		}

		// Use extracted device type or fallback to web
		if deviceInfo.DeviceType != "" {
			deviceType = deviceInfo.DeviceType
		}

		// Use extracted platform or fallback to web
		if deviceInfo.Platform != "" {
			platform = deviceInfo.Platform
		}

		// Use extracted fingerprint or fallback to default
		if deviceInfo.Fingerprint != "" {
			fingerprint = deviceInfo.Fingerprint
		}
	}

	// Choose the canonical session before signing anything. OAuth logins get
	// amr:["oauth"] and both JWTs, persisted rows, and the response carry the
	// same random session UUID.
	sessionID := uuid.NewString()
	device := &models.DeviceInfo{
		DeviceID:    deviceID,
		DeviceType:  deviceType,
		Platform:    platform,
		Fingerprint: fingerprint,
	}
	security := &models.SecurityContext{
		SessionID: sessionID,
		IPAddress: ipAddress,
		Timestamp: now,
		// The provider just authenticated the user interactively. This
		// stamp lives in GenerateEnhancedTokenPair — an EXPORTED
		// interface method — and every OAuth completion funnels through
		// it: HandleOAuthCallbackWithLinking delegates here, and so does
		// the client-tier relay (HandleOAuthRelayCompleteHTTP →
		// finishOAuthCompletion → that method), as do the mobile
		// Google/Apple ID-token logins. So there is no second OAuth mint
		// to stamp — but note that any FUTURE caller of this method
		// inherits an unconditional now(), which is only correct for a
		// caller that has genuinely just authenticated someone.
		AuthTime: now.Unix(),
	}
	pair, err := s.jwtService.GenerateTokenPairWithAMR(user, device, security, []string{"oauth"}, 0)
	if err != nil {
		return nil, err
	}

	// Revoke existing active tokens for this device to enforce single-token-per-device
	// This prevents token accumulation when users login multiple times from the same device
	if err := s.refreshTokenRepo.RevokeTokensByDevice(ctx, user.UUID, deviceID, "new_login"); err != nil {
		// Continue with token creation - don't fail the login for cleanup failures
	}

	// Fresh login → fresh family. Every subsequent refresh inherits this ID
	// via RotateWithFamily so a replay of any descendant kills the lineage.
	familyID := uuid.New().String()

	refreshTokenRecord := &models.RefreshTokenDoc{
		UUID:         models.GenerateUUIDv7(),
		UserUUID:     user.UUID,
		Token:        pair.RefreshToken, // Repository layer will hash this for storage
		SessionUUID:  sessionID,
		DeviceID:     deviceID,
		DeviceType:   deviceType,
		Platform:     platform,
		Fingerprint:  fingerprint,
		IPAddress:    ipAddress,
		RiskScore:    0.1, // Low risk for OAuth
		IssuedAt:     now,
		ExpiresAt:    now.Add(s.jwtService.RefreshTokenTTL()),
		LastActivity: now,
		IsRevoked:    false,
		CreatedAt:    now,
		UpdatedAt:    now,
		FamilyID:     familyID,
	}

	// Store refresh token in database
	err = s.refreshTokenRepo.CreateRefreshToken(ctx, refreshTokenRecord)
	if err != nil {
		return nil, fmt.Errorf("failed to store refresh token: %w", err)
	}

	if s.authSessionRepo == nil {
		_ = s.refreshTokenRepo.RevokeTokensBySession(ctx, sessionID, models.RevokeReasonManualRevoke)
		return nil, fmt.Errorf("failed to store auth session: persistence unavailable")
	}
	if err := s.authSessionRepo.CreateSession(ctx, &models.AuthSessionDoc{
		UUID:         sessionID,
		UserUUID:     user.UUID,
		DeviceID:     deviceID,
		IsActive:     true,
		StartedAt:    now,
		LastActivity: now,
		ExpiresAt:    now.Add(models.AuthSessionRetention),
		LoginMethod:  "oauth",
		DeviceInfo:   *device,
		IPAddress:    ipAddress,
		RiskScore:    0.1,
		TrustLevel:   "medium",
		CreatedAt:    now,
		UpdatedAt:    now,
	}); err != nil {
		_ = s.refreshTokenRepo.RevokeTokensBySession(ctx, sessionID, models.RevokeReasonManualRevoke)
		return nil, fmt.Errorf("failed to store auth session: %w", err)
	}

	// Update user's last login timestamp
	err = s.UpdateLastLoginByUUID(ctx, user.UUID)
	if err != nil {
		// Don't fail authentication when updating its observational timestamp.
	}

	// Fetch OAuth provider information for complete user data (similar to /auth/me endpoint)
	oauthProviders, err := s.oauthProviderRepo.GetByUserUUID(ctx, user.UUID)
	if err != nil {
		// OAuth providers are optional data.
		oauthProviders = []*models.OAuthProviderDoc{}
	}

	// Convert OAuth providers to response format
	oauthProvidersInfo := models.ConvertOAuthProvidersToInfo(oauthProviders)

	// Create user response — go through buildUserResponse so Avatar
	// is resolved from AvatarSource (presigned for uploaded, OAuth
	// link picture for oauth_*).
	userResponse := s.buildUserResponse(ctx, user)

	tokenResponse := &models.TokenResponse{
		AccessToken:    pair.AccessToken,
		RefreshToken:   pair.RefreshToken,
		TokenType:      "Bearer",
		ExpiresIn:      int64(s.jwtService.AccessTokenTTL(ctx).Seconds()),
		SessionID:      sessionID,
		DeviceID:       deviceID,
		User:           userResponse,
		OAuthProviders: oauthProvidersInfo,
	}

	return tokenResponse, nil
}

// carryAMR recomputes the authentication-method markers for a refreshed
// token instead of copying them forward (spec §4.3 D17).
//
// Refresh used to hand claims.AMR and claims.LastOTPAt to the mint
// verbatim, so a session whose factor had been removed would keep minting
// MFA-satisfied tokens for as long as it lived — the second half of M-2.
// The rules:
//
//   - "reauth" is ALWAYS dropped, whatever the epoch says. A password
//     reconfirm is a five-minute proof of presence, never a property of
//     the session, and a refresh is not a reconfirm.
//   - the epoch-governed markers (otp, webauthn, mfa, device_trust)
//     survive only when the token's epoch still matches the user's. Both
//     refresh paths have already loaded the user, so this costs no extra
//     read.
//   - LastOTPAt is carried only when at least one of those markers
//     survived. A freshness stamp with nothing to be fresh about is worse
//     than no stamp: it is a timestamp a gate would believe.
//   - the base markers (pwd, oauth) always survive. They describe how the
//     session began, which a refresh does not change.
//
// Both call sites read `prior` off the REFRESH token's claims, which today
// carry no amr at all (GenerateEnhancedRefreshToken omits it deliberately),
// so on the shipped paths this returns an empty slice from an empty one and
// changes no behaviour. That is the point: the invariant is stated in the
// one place that mints from a refresh, so it holds the day a refresh token
// does carry markers, instead of being rediscovered as a second M-2.
//
// If that day comes, add "mfae" to the refresh token in the SAME change.
// Adding amr without it leaves tokenEpoch at 0 for every refresh, so every
// epoch-governed marker is dropped for any user whose epoch has ever moved.
// That is the safe direction to fail — a user re-proves a factor they still
// hold, rather than keeping authority for one they do not — but it is a
// silent step-up prompt, not a no-op, so it should be a decision rather
// than a surprise.
func carryAMR(prior []string, priorLastOTPAt int64, tokenEpoch, userEpoch int) ([]string, int64) {
	current := tokenEpoch == userEpoch
	out := make([]string, 0, len(prior))
	kept := false
	for _, v := range prior {
		switch {
		case v == models.AMRReauth:
			continue
		case models.IsEpochBoundAMR(v):
			if current {
				out = append(out, v)
				kept = true
			}
		default:
			out = append(out, v)
		}
	}
	if !kept {
		return out, 0
	}
	return out, priorLastOTPAt
}

// RefreshTokensWithRiskAssessment rotates a refresh token atomically and
// detects replay. Flow:
//  1. JWT structural validation.
//  2. Look up the row (including revoked rows — replay detection can't see
//     rotated rows otherwise).
//  3. If the row is revoked with reason "rotated", the legitimate client
//     has already advanced past this token. That's a replay — kill the
//     whole family, log, and return ErrRefreshTokenReplay.
//  4. If the row is revoked for any other reason (logout / password
//     change / role change), just reject as invalid.
//  5. Mint a new access + refresh pair and persist the new row via
//     RotateWithFamily, which atomically marks the old row rotated.
//     A CAS failure means another caller beat us to the rotation —
//     re-read to tell a race from a replay; an unreadable state is
//     neither, and answers ErrRefreshLookupUnavailable without revoking.
func (s *authService) RefreshTokensWithRiskAssessment(ctx context.Context, refreshToken string, securityCtx *models.SecurityContext) (*models.TokenResponse, error) {
	// 1. Validate JWT structure and extract claims.
	claims, err := s.jwtService.ValidateRefreshToken(refreshToken)
	if err != nil {
		if errors.Is(err, ErrJWTKeysNotLoaded) {
			// No verifying key loaded is the SERVER failing, not a verdict on
			// this token: it cannot authenticate anyone until an operator
			// fixes the key material. 503, so no client reads it as its own
			// session ending. Every other validation failure below is a
			// verdict and keeps its 401.
			return nil, fmt.Errorf("refresh token validation unavailable: %w: %w", ErrRefreshLookupUnavailable, err)
		}
		return nil, fmt.Errorf("invalid refresh token: %w", err)
	}

	// 2. Look up the row — unfiltered so replay detection can see rotated rows.
	hashedToken := utils.HashRefreshToken(refreshToken)
	tokenDoc, err := s.refreshTokenRepo.GetByTokenAny(ctx, hashedToken)
	if err != nil {
		// An unreachable store is not a verdict on the token. 503, not 401.
		return nil, fmt.Errorf("refresh token lookup failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	if tokenDoc == nil {
		return nil, ErrInvalidRefreshToken
	}
	if time.Now().After(tokenDoc.ExpiresAt) {
		return nil, ErrInvalidRefreshToken
	}

	// 3+4. Already-revoked branches.
	if tokenDoc.IsRevoked {
		if tokenDoc.RevokedReason == models.RevokeReasonRotated {
			// Three answers, not two. A sibling caller rotated this row
			// between our read and theirs; inside the grace window against
			// a healthy family that is the multi-tab race, not an attack —
			// answer "retry" and leave the family alone. Against a revoked
			// family or outside the window it is a replay. And if the
			// family could not be READ, it is neither: answer 503 and touch
			// nothing, because the sibling that won this race is holding a
			// live successor that a revocation here would kill.
			benign, err := s.benignRotationRetry(ctx, tokenDoc)
			if err != nil {
				return nil, err
			}
			if benign {
				return nil, ErrRefreshRotationRaced
			}
			s.handleRefreshReplay(ctx, tokenDoc, securityCtx, "rotated_token_reused")
			return nil, ErrRefreshTokenReplay
		}
		return nil, ErrInvalidRefreshToken
	}

	// Load the user for JWT claim population. A user that is genuinely GONE is
	// terminal — 401, or the client holds a token for a deleted account
	// forever. Anything else is the store being unreachable, and answering
	// that 401 is how an outage acquires the appearance of a deleted account.
	// The not-found branch is checked FIRST so the outage wrap can never
	// re-classify a deletion.
	userModel, err := s.userService.GetUserByID(ctx, claims.UserUUID)
	if err != nil {
		if errors.Is(err, iface.ErrUserNotFound) {
			return nil, ErrInvalidRefreshToken
		}
		return nil, fmt.Errorf("user lookup failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	if userModel == nil {
		return nil, ErrInvalidRefreshToken
	}
	user := convertUserModelToAuthModel(userModel)

	// Keep refresh failures on their established neutral sentinel while
	// sharing the same eligibility invariant as initial token issuance.
	if err := ValidateTokenEligibleUser(user); err != nil {
		return nil, ErrInvalidRefreshToken
	}

	// A client-credentials principal never receives a refresh token, so a
	// presented one is forged or leaked collateral — refuse the rotation.
	if user.Kind == iface.UserKindService {
		return nil, ErrInvalidRefreshToken
	}

	now := time.Now()
	newSessionID := tokenDoc.SessionUUID // preserve the session — rotation is within one session
	device := &models.DeviceInfo{
		DeviceID:    tokenDoc.DeviceID,
		DeviceType:  tokenDoc.DeviceType,
		Platform:    tokenDoc.Platform,
		Fingerprint: tokenDoc.Fingerprint,
	}
	security := &models.SecurityContext{
		SessionID: newSessionID,
		IPAddress: nonEmpty(securityCtxIP(securityCtx), tokenDoc.IPAddress),
		Timestamp: now,
		// Carried, never re-stamped: a rotation is not an authentication.
		// Re-stamping would make freshness unfalsifiable — a client that
		// refreshes on a timer would look permanently just-authenticated.
		AuthTime: claims.AuthTime,
	}
	// Absolute session cap. Placed after the row's revocation/expiry
	// checks and before the mint, so a capped session never receives a
	// token pair. ADR-0017 D3.
	// A terminated session refuses the refresh before anything is minted or
	// rotated — see ErrRefreshSessionInactive for the race this closes.
	if err := s.refuseTerminatedSession(ctx, newSessionID); err != nil {
		return nil, err
	}
	if err := s.sessionWithinAbsoluteCap(ctx, newSessionID); err != nil {
		return nil, err
	}

	// Recompute rather than copy forward (D17). The mint itself stamps
	// mfae from `user`, so the new token is issued under the CURRENT epoch
	// and is never stale the moment it is signed.
	amr, lastOTPAt := carryAMR(claims.AMR, claims.LastOTPAt, claims.MFAEpoch, user.MFAEpoch)
	refreshTTL := s.jwtService.RefreshTokenTTL()
	pinSession := tokenDoc.LoginMethod == models.LoginMethodPIN
	if pinSession {
		if err := s.checkPINSession(ctx, user.UUID, tokenDoc.DeviceID); err != nil {
			return nil, err
		}
		amr, lastOTPAt, refreshTTL = s.pinSessionMint(ctx, security)
	}
	pair, err := s.jwtService.GenerateTokenPairWithAMR(user, device, security, amr, lastOTPAt)
	if err != nil {
		// Signing is ours to get right; a failure here is not the caller's.
		return nil, fmt.Errorf("token mint failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	newDoc := &models.RefreshTokenDoc{
		UUID:         models.GenerateTimeOrderedUUID(),
		UserUUID:     tokenDoc.UserUUID,
		Token:        pair.RefreshToken, // repo layer hashes on insert
		SessionUUID:  newSessionID,
		DeviceID:     tokenDoc.DeviceID,
		DeviceName:   tokenDoc.DeviceName,
		DeviceType:   tokenDoc.DeviceType,
		Platform:     tokenDoc.Platform,
		AppVersion:   tokenDoc.AppVersion,
		Fingerprint:  tokenDoc.Fingerprint,
		IPAddress:    security.IPAddress,
		RiskScore:    tokenDoc.RiskScore,
		IssuedAt:     now,
		ExpiresAt:    now.Add(refreshTTL),
		LastActivity: now,
		IsRevoked:    false,
		CreatedAt:    now,
		UpdatedAt:    now,
		FamilyID:     tokenDoc.FamilyID, // inherit: rotation doesn't start a new family
		LoginMethod:  tokenDoc.LoginMethod,
	}

	if err := s.refreshTokenRepo.RotateWithFamily(ctx, hashedToken, newDoc); err != nil {
		if errors.Is(err, repository.ErrTokenAlreadyRotated) {
			// Concurrency: another caller rotated between our Get and our
			// CAS, or the client retried. Re-read the row to tell the two
			// apart — our stale copy still says isRevoked:false. The
			// re-read's OWN failure is an outage, not evidence: answer 503
			// before the family check, and never fire replay on it.
			current, rerr := s.refreshTokenRepo.GetByTokenAny(ctx, hashedToken)
			if rerr != nil {
				return nil, fmt.Errorf("post-CAS re-read failed: %w: %w", ErrRefreshLookupUnavailable, rerr)
			}
			benign, berr := s.benignRotationRetry(ctx, current)
			if berr != nil {
				return nil, berr
			}
			if benign {
				return nil, ErrRefreshRotationRaced
			}
			// A sibling that won the CAS within the grace window leaves a
			// healthy family and gets "retry" above; anything else is a
			// replay and the family dies. This also covers our own CAS
			// having succeeded while the family was revoked underneath us
			// (RotateWithFamily reports that as ErrTokenAlreadyRotated too)
			// — FamilyRevoked sees the fence and routes it here.
			s.handleRefreshReplay(ctx, tokenDoc, securityCtx, "rotation_cas_lost")
			return nil, ErrRefreshTokenReplay
		}
		// Not the CAS sentinel: the write itself failed. An outage, not a verdict.
		return nil, fmt.Errorf("refresh token rotation write failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}

	// Refresh user OAuth provider list for the response (matches the
	// existing GenerateEnhancedTokenPair shape so clients see no diff).
	oauthProviders, _ := s.oauthProviderRepo.GetByUserUUID(ctx, user.UUID)
	oauthProvidersInfo := models.ConvertOAuthProvidersToInfo(oauthProviders)

	expiresIn := int64(s.jwtService.AccessTokenTTL(ctx).Seconds())
	if pinSession {
		expiresIn = pair.ExpiresIn
	}
	return &models.TokenResponse{
		AccessToken:      pair.AccessToken,
		RefreshToken:     pair.RefreshToken,
		TokenType:        "Bearer",
		ExpiresIn:        expiresIn,
		RefreshExpiresIn: int64(refreshTTL.Seconds()),
		SessionID:        newSessionID,
		DeviceID:         tokenDoc.DeviceID,
		User:             s.buildUserResponse(ctx, user),
		OAuthProviders:   oauthProvidersInfo,
	}, nil
}

// PeekRefreshToken validates the JWT envelope and looks up the row in
// the unfiltered repo (so revoked rows are visible). It does not mint
// new tokens, does not call handleRefreshReplay, and does not touch
// the family — by design, so the cookie-iteration path can classify
// every candidate the browser sent before any mutating call.
func (s *authService) PeekRefreshToken(ctx context.Context, refreshToken string) (*models.RefreshTokenDoc, error) {
	if _, err := s.jwtService.ValidateRefreshToken(refreshToken); err != nil {
		if errors.Is(err, ErrJWTKeysNotLoaded) {
			// Same split as the rotation's: no verifying key is the server's
			// failure, not a verdict. It matters doubly here — the picker
			// treats every other Peek error as "not a candidate", so without
			// the sentinel an unverifiable cookie is silently skipped.
			return nil, fmt.Errorf("refresh token validation unavailable: %w: %w", ErrRefreshLookupUnavailable, err)
		}
		return nil, fmt.Errorf("invalid refresh token: %w", err)
	}
	hashedToken := utils.HashRefreshToken(refreshToken)
	doc, err := s.refreshTokenRepo.GetByTokenAny(ctx, hashedToken)
	if err != nil {
		// An unreachable store is NOT "not a candidate". The picker in front
		// of the rotation reads this sentinel and answers 503; every other
		// error from this function is an invalid candidate and is skipped.
		return nil, fmt.Errorf("refresh token lookup failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	if doc == nil {
		return nil, ErrInvalidRefreshToken
	}

	// A client-credentials principal never receives a refresh token, so a
	// presented one is forged or leaked collateral — refuse the rotation.
	// A lookup failure here is not this principal's problem to enforce —
	// leave it to the mutating rotation path, which already fails closed
	// on a user-load error; Peek stays a pure classification read.
	if userModel, err := s.userService.GetUserByID(ctx, doc.UserUUID); err == nil && userModel.Kind == iface.UserKindService {
		return nil, ErrInvalidRefreshToken
	}

	return doc, nil
}

// MintAccessTokenFromRefresh mints a fresh access token from a valid
// refresh row WITHOUT rotating it. The refresh row must exist,
// be non-expired, and non-revoked (any revocation reason is rejected
// — including "rotated"; that path is reserved for replay detection in
// RefreshTokensWithRiskAssessment). The returned TokenResponse has an
// empty RefreshToken on purpose: this call is idempotent and the
// caller's existing cookie remains authoritative. Used by session
// endpoints so concurrent SPA queries do not race the rotation path
// and trigger replay detection on themselves.
func (s *authService) MintAccessTokenFromRefresh(ctx context.Context, refreshToken string, securityCtx *models.SecurityContext) (*models.TokenResponse, error) {
	claims, err := s.jwtService.ValidateRefreshToken(refreshToken)
	if err != nil {
		if errors.Is(err, ErrJWTKeysNotLoaded) {
			// Same split as the rotation's: no verifying key is the server's
			// failure, not a verdict. This is the session-bootstrap path, and
			// a codeless 401 here is the one status a client reads as the end
			// of its session.
			return nil, fmt.Errorf("refresh token validation unavailable: %w: %w", ErrRefreshLookupUnavailable, err)
		}
		return nil, fmt.Errorf("invalid refresh token: %w", err)
	}
	hashedToken := utils.HashRefreshToken(refreshToken)
	doc, err := s.refreshTokenRepo.GetByTokenAny(ctx, hashedToken)
	if err != nil {
		// An unreachable store is not a verdict on the token. 503, not 401.
		// This is a SECOND read: the picker already classified the cookie
		// through PeekRefreshToken, so a blip opening between the two used to
		// reach the browser as a sign-out on session bootstrap.
		return nil, fmt.Errorf("refresh token lookup failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	if doc == nil {
		return nil, ErrInvalidRefreshToken
	}
	if time.Now().After(doc.ExpiresAt) {
		return nil, ErrInvalidRefreshToken
	}
	if doc.IsRevoked {
		// Any revocation reason — including "rotated" — disqualifies
		// the row for read-only mint. Replay detection is the rotation
		// endpoint's job, not session-bootstrap's.
		return nil, ErrInvalidRefreshToken
	}

	// Same split as the rotation path. A user that is genuinely GONE is
	// terminal — 401, or the client holds a token for a deleted account
	// forever. Anything else is the store being unreachable, and answering
	// that 401 is how an outage acquires the appearance of a deleted account.
	// The not-found branch is checked FIRST so the outage wrap can never
	// re-classify a deletion.
	userModel, err := s.userService.GetUserByID(ctx, claims.UserUUID)
	if err != nil {
		if errors.Is(err, iface.ErrUserNotFound) {
			return nil, ErrInvalidRefreshToken
		}
		return nil, fmt.Errorf("user lookup failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	if userModel == nil {
		return nil, ErrInvalidRefreshToken
	}
	user := convertUserModelToAuthModel(userModel)

	// Same rule as the rotation path: a deactivated account gets no
	// fresh access token, whichever endpoint asks.
	if err := ValidateTokenEligibleUser(user); err != nil {
		return nil, ErrInvalidRefreshToken
	}

	// A client-credentials principal never receives a refresh token, so a
	// presented one is forged or leaked collateral — refuse the rotation.
	if user.Kind == iface.UserKindService {
		return nil, ErrInvalidRefreshToken
	}

	device := &models.DeviceInfo{
		DeviceID:    doc.DeviceID,
		DeviceType:  doc.DeviceType,
		Platform:    doc.Platform,
		Fingerprint: doc.Fingerprint,
	}
	security := &models.SecurityContext{
		SessionID: doc.SessionUUID,
		IPAddress: nonEmpty(securityCtxIP(securityCtx), doc.IPAddress),
		Timestamp: time.Now(),
		// Same rule as the rotation path: the session's origin, carried.
		AuthTime: claims.AuthTime,
	}
	// The same cap on the non-rotating path. /session mints without
	// rotating, so omitting this would let a client that calls only the
	// bootstrap endpoint hold a session open indefinitely. ADR-0017 D3.
	// A terminated session refuses the refresh before anything is minted or
	// rotated — see ErrRefreshSessionInactive for the race this closes.
	if err := s.refuseTerminatedSession(ctx, doc.SessionUUID); err != nil {
		return nil, err
	}
	if err := s.sessionWithinAbsoluteCap(ctx, doc.SessionUUID); err != nil {
		return nil, err
	}

	// Same recomputation as the rotation path (D17): /session mints without
	// rotating, so a client that only ever calls it must not be the one path
	// where a removed factor's markers live on.
	amr, lastOTPAt := carryAMR(claims.AMR, claims.LastOTPAt, claims.MFAEpoch, user.MFAEpoch)
	expiresIn := int64(s.jwtService.AccessTokenTTL(ctx).Seconds())
	if doc.LoginMethod == models.LoginMethodPIN {
		if err := s.checkPINSession(ctx, user.UUID, doc.DeviceID); err != nil {
			return nil, err
		}
		amr, lastOTPAt, _ = s.pinSessionMint(ctx, security)
		expiresIn = int64(security.AccessTTL.Seconds())
	}
	access, err := s.jwtService.GenerateAccessTokenForSessionWithAMR(user, device, security, amr, lastOTPAt)
	if err != nil {
		// Signing is ours to get right; a failure here is not the caller's.
		return nil, fmt.Errorf("token mint failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}

	oauthProviders, _ := s.oauthProviderRepo.GetByUserUUID(ctx, user.UUID)
	return &models.TokenResponse{
		AccessToken:    access,
		RefreshToken:   "", // no rotation — caller's cookie stays authoritative
		TokenType:      "Bearer",
		ExpiresIn:      expiresIn,
		SessionID:      doc.SessionUUID,
		DeviceID:       doc.DeviceID,
		User:           s.buildUserResponse(ctx, user),
		OAuthProviders: models.ConvertOAuthProvidersToInfo(oauthProviders),
	}, nil
}

// pinSessionMint is what a refresh of a PIN session mints.
// The refresh JWT carries no amr, so without this a
// refreshed PIN session would come back with an EMPTY amr — the same shape
// as a refreshed password session — and every gate that refuses a PIN
// session would stop recognising it after the first refresh. It re-asserts
// amr ["pin"] (no second factor, last_otp_at 0) and sets the PIN
// lifetimes on security; the returned duration is the refresh row's idle
// timeout.
func (s *authService) pinSessionMint(ctx context.Context, security *models.SecurityContext) ([]string, int64, time.Duration) {
	security.AccessTTL = s.policy.PINAccessTokenTTL(ctx)
	security.RefreshTTL = s.policy.PINRefreshTokenTTL(ctx)
	return []string{models.AMRPIN}, 0, security.RefreshTTL
}

// handleRefreshReplay kills the family and logs a structured warning. The
// FamilyID can be empty on pre-Block-C rows — RevokeFamily short-circuits
// to a no-op in that case so we don't accidentally revoke unrelated rows.
// RefreshRotationGrace bounds how long after a successful rotation the
// superseded token may be re-presented without being treated as a replay.
// It covers the window in which concurrent callers that read the same
// cookie are still in flight; a few seconds is far longer than that race
// and far shorter than any realistic attacker dwell time.
//
// The security trade this makes, stated plainly: an attacker who replays a
// stolen token INSIDE this window is answered with a retry hint instead of
// tripping the family kill. They gain nothing from it — the grace path
// mints no tokens, and making progress still requires the successor cookie,
// which only the legitimate client holds. Any reuse after the window, or
// once the family has been revoked, is detected exactly as before.
const RefreshRotationGrace = 10 * time.Second

// benignRotationRetry reports whether a rotated row presented inside the
// grace window belongs to a HEALTHY family — the multi-tab race the 409
// exists for — as opposed to a replay that already tripped detection or a
// rotation that lost to a concurrent family revocation.
//
// The family check is what separates the two cases that both present a
// row marked "rotated": a racing sibling runs against a healthy family,
// while a replay that already tripped detection (or a rotation that lost
// to a concurrent family revocation) runs against a revoked one.
//
// The error return is the THIRD state: the family could not be read, so
// neither "retry" nor "replay" is justified. A caller must answer 503 on it
// and must NOT revoke. This used to return false here, with a log line
// saying "treating rotation as replay" — and both callers then revoked the
// family, so a store hiccup during a legitimate two-tab race signed every
// tab out and killed the successor the winner had just minted. Fail closed
// denies the CURRENT request; it does not invent a verdict and persist it.
func (s *authService) benignRotationRetry(ctx context.Context, doc *models.RefreshTokenDoc) (bool, error) {
	if doc == nil || !doc.IsRevoked || doc.RevokedReason != models.RevokeReasonRotated {
		return false, nil
	}
	if doc.RevokedAt == nil || time.Since(*doc.RevokedAt) > RefreshRotationGrace {
		return false, nil
	}
	revoked, err := s.refreshTokenRepo.FamilyRevoked(ctx, doc.FamilyID)
	if err != nil {
		slogDefault().WarnContext(ctx, "refresh: family-state read failed, answering unavailable",
			"outcome", errorOutcome(err))
		return false, fmt.Errorf("family state read failed: %w: %w", ErrRefreshLookupUnavailable, err)
	}
	return !revoked, nil
}

// refuseTerminatedSession reads the session document a refresh row belongs
// to and refuses when it has been terminated. It runs on every rotation and
// every read-only mint, before the absolute cap and before any write.
//
// Three outcomes, deliberately: an inactive document is the verdict
// (ErrRefreshSessionInactive → 401 session_revoked, cookie cleared); an
// unreadable store is an outage (ErrSessionEnforcementUnavailable → 503,
// never a sign-out); a MISSING document is permitted unchanged — that is the
// ADR-0017 compatibility window the absolute cap already measures (#277),
// and this check must not pre-empt that decision. An empty session UUID
// cannot yield credentials anyway (requireSessionContext) and is skipped.
func (s *authService) refuseTerminatedSession(ctx context.Context, sessionUUID string) error {
	if s.authSessionRepo == nil || sessionUUID == "" {
		return nil
	}
	sess, err := s.authSessionRepo.GetByUUID(ctx, sessionUUID)
	if err != nil {
		// The session store is the subsystem the absolute cap already
		// classifies as ErrSessionEnforcementUnavailable (503, cookie kept,
		// client retries); an unreadable session document here is the same
		// outage and keeps the same name — session_cap_enforcement_test.go
		// pins it for both entry points.
		slogDefault().ErrorContext(ctx, "refresh: session state lookup failed",
			slog.String("outcome", "fail_closed"),
			slog.String("error", err.Error()))
		return ErrSessionEnforcementUnavailable
	}
	if sess != nil && !sess.IsActive {
		return ErrRefreshSessionInactive
	}
	return nil
}

// handleRefreshReplay is the consequence of a replay VERDICT: the family is
// revoked, the SESSION the row belonged to is terminated (refresh rows,
// session document, sid denylist — the same three steps every other
// revocation path runs), and a security-event row names the user.
//
// The session half used to be missing. Revoking the family alone left the
// attacker who provoked the replay — by exfiltrating the cookie and rotating
// it — holding an access token that stayed valid until its exp, a session
// that still read "active" in /me/sessions, and no durable record for an
// operator to act on. Each consequence is independent: a failed session
// step or a degraded denylist is logged, never surfaced, because the wire
// answer is the verdict (ErrRefreshTokenReplay) and the family is already
// dead. The log carries outcome classifiers only — no identifier, no
// address, no error text (refresh_replay_logging_test.go).
func (s *authService) handleRefreshReplay(ctx context.Context, doc *models.RefreshTokenDoc, securityCtx *models.SecurityContext, kind string) {
	revoked, err := s.refreshTokenRepo.RevokeFamily(ctx, doc.FamilyID, models.RevokeReasonReplayDetected)

	sessionOutcome := "terminated"
	if serr := s.revokeSessionInternal(ctx, doc.SessionUUID, models.RevokeReasonReplayDetected); serr != nil {
		var degraded *SessionRevocationDegradedError
		if errors.As(serr, &degraded) {
			sessionOutcome = "denylist_degraded"
		} else {
			sessionOutcome = errorOutcome(serr)
		}
	}
	s.recordReplayEvent(ctx, doc, securityCtx, kind)

	logger := slogDefault()
	logger.Warn("refresh_token_replay",
		"revokedCount", revoked,
		"kind", kind,
		"outcome", errorOutcome(err),
		"session_outcome", sessionOutcome,
	)
}

// recordReplayEvent writes the auth_security_events row for a detected
// replay. Modelled on recordSessionCapEvent: nil-safe, never propagates —
// durable state is already revoked, so a failed insert cannot restore
// anything — and logs the failure without identifiers. The IP is the
// presenting request's (the replayer's), falling back to the context's.
// Metadata carries the replay kind only; never token material.
func (s *authService) recordReplayEvent(ctx context.Context, doc *models.RefreshTokenDoc, securityCtx *models.SecurityContext, kind string) {
	if s.securityEventRepo == nil || doc == nil || doc.UserUUID == "" {
		return
	}
	ctxIP, _ := ipFromCtx(ctx)
	event := &models.SecurityEvent{
		UserUUID:    doc.UserUUID,
		EventType:   "refresh_token_replay",
		Severity:    "critical",
		Description: "refresh token reuse detected; token family and session revoked",
		IPAddress:   nonEmpty(securityCtxIP(securityCtx), ctxIP),
		DeviceID:    doc.DeviceID,
		SessionID:   doc.SessionUUID,
		Success:     false,
		Metadata:    map[string]interface{}{"kind": kind},
		Timestamp:   time.Now().UTC(),
	}
	if err := s.securityEventRepo.Insert(ctx, event); err != nil {
		slogDefault().WarnContext(ctx, "refresh replay: security event persist failed",
			slog.String("outcome", "store_error"))
	}
}

// securityCtxIP safely extracts an IP from a possibly-nil context.
func securityCtxIP(sc *models.SecurityContext) string {
	if sc == nil {
		return ""
	}
	return sc.IPAddress
}

// nonEmpty returns the first non-empty argument, or "".
func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func errorOutcome(err error) string {
	if err == nil {
		return "success"
	}
	return "store_error"
}

// slogDefault wraps slog.Default() so test code can swap the logger via a
// package variable if we ever need to assert on log output. Today it's a
// passthrough — no behavioural change.
var slogDefault = defaultSlogger

func (s *authService) ValidateTokenWithRiskAssessment(ctx context.Context, token string, securityCtx *models.SecurityContext) (*models.TokenValidationResult, error) {
	claims, err := s.jwtService.ValidateAccessToken(token)
	if err != nil {
		return &models.TokenValidationResult{
			Valid: false,
			Error: err,
		}, err
	}

	return &models.TokenValidationResult{
		Valid:     true,
		Claims:    claims,
		ExpiresAt: time.Unix(claims.ExpiresAt, 0),
		RiskScore: 0.0,
	}, nil
}

func (s *authService) AssessLoginRisk(ctx context.Context, userUUID string, securityCtx *models.SecurityContext) (*models.RiskAssessment, error) {
	if s.riskAssessment == nil {
		// Degenerate deployments (tests, setup-time first admin) run
		// without a scorer wired. Returning a zero assessment keeps the
		// surface consistent without forcing every caller to nil-check.
		return &models.RiskAssessment{
			Score:      0.0,
			Level:      RiskLevelLow,
			Factors:    []models.RiskFactor{},
			AssessedAt: time.Now(),
		}, nil
	}
	return s.riskAssessment.AssessLoginRisk(ctx, userUUID, securityCtx)
}

// RecordSecurityEvent appends one row to auth_security_events. When the
// repository is wired (production path) the call persists. When it is
// nil (legacy tests, minimal builds) the method behaves as the pre-
// Phase-2.1 no-op so existing callers keep working.
//
// Persistence failures are surfaced to the caller — admin and self
// handlers log + downgrade so a degraded Mongo doesn't break the
// user-facing action (the slog line still survives in stdout / Loki).
func (s *authService) RecordSecurityEvent(ctx context.Context, event *models.SecurityEvent) error {
	if s.securityEventRepo == nil {
		return nil
	}
	if event == nil {
		return fmt.Errorf("RecordSecurityEvent: event is nil")
	}
	return s.securityEventRepo.Insert(ctx, event)
}

// GetSecurityEvents returns up to `limit` most-recent events for the
// user, newest first. limit<=0 falls back to the repository default
// (100). Returns an empty slice when the user has no events. When the
// repository is not wired the method returns an empty slice and nil
// error — matches the pre-Phase-2.1 no-op so callers don't have to
// special-case the degraded build.
func (s *authService) GetSecurityEvents(ctx context.Context, userUUID string, limit int) ([]*models.SecurityEvent, error) {
	if s.securityEventRepo == nil {
		return []*models.SecurityEvent{}, nil
	}
	return s.securityEventRepo.ListByUser(ctx, userUUID, limit)
}

// recordAuthEvent emits the unified audit-log line for an auth-side
// action and persists a row in auth_security_events when the repo is
// wired. The slog half always runs so log shipping picks up the signal
// even when persistence is degraded. Persistence is best-effort:
// failures log a Warn but never error the caller's operation — losing
// an audit row must not strand the user.
//
// eventType naming convention: `admin_<verb>` for actor-on-target
// admin actions, `self_<verb>` for the same user acting on themselves.
// The "userUUID" field on the persisted row is the *target* — the user
// the action affects; "actor" lives in Metadata for admin paths.
func (s *authService) recordAuthEvent(ctx context.Context, eventType, targetUUID string, metadata map[string]interface{}) {
	if targetUUID == "" || eventType == "" {
		return
	}
	ip, _ := ipFromCtx(ctx)

	args := []any{"event", eventType, "targetUUID", targetUUID}
	if ip != "" {
		args = append(args, "ip", ip)
	}
	for k, v := range metadata {
		args = append(args, k, v)
	}
	slog.InfoContext(ctx, "auth_security_event", args...)

	if s.securityEventRepo == nil {
		return
	}
	// Copy the metadata so the persisted row is independent of any
	// mutation a downstream caller might do on the source map.
	md := make(map[string]interface{}, len(metadata)+1)
	for k, v := range metadata {
		md[k] = v
	}
	event := &models.SecurityEvent{
		UserUUID:  targetUUID,
		EventType: eventType,
		IPAddress: ip,
		Success:   true,
		Metadata:  md,
		Timestamp: time.Now().UTC(),
	}
	if err := s.securityEventRepo.Insert(ctx, event); err != nil {
		slog.WarnContext(ctx, "auth_security_event persist failed",
			"eventType", eventType,
			"targetUUID", targetUUID,
			"error", err.Error(),
		)
	}

	// Compliance lane — mirror the event into the platform audit log so
	// /admin/audit-events and the SOC2 evidence query see it. Mapped via
	// authEventComplianceAction; events without a mapping (e.g. legacy
	// or addon-private types) skip silently rather than guessing an
	// action name. ActorUUID lives in metadata for the admin path; the
	// resource is always the target user.
	if s.auditSink != nil {
		if action := authEventComplianceAction(eventType); action != "" {
			actorUUID, _ := metadata["actorUUID"].(string)
			if actorUUID == "" {
				// Self-action paths set actor == target on purpose.
				actorUUID = targetUUID
			}
			s.auditSink.Emit(ctx, iface.AuditEvent{
				ActorUserID:  actorUUID,
				ActorType:    "user",
				Action:       action,
				ResourceType: "user",
				ResourceID:   targetUUID,
				Outcome:      "success",
				IPAddress:    ip,
				Metadata:     metadata,
			})
		}
	}
}

// authEventComplianceAction maps the auth module's internal event-type
// strings to the dotted compliance action vocabulary
// (compliance/models/audit_event.go). Only events we deliberately want
// in the SOC2 audit-events view are mapped — unmapped types still hit
// slog + auth_security_events but don't get duplicated to compliance,
// so adding a new event-type here is opt-in.
func authEventComplianceAction(eventType string) string {
	switch eventType {
	case "self_password_added":
		return "auth.password.added"
	case "admin_password_reset_sent":
		return "auth.password.reset_requested"
	case "admin_verification_resent":
		return "auth.email.verify_resend"
	case "admin_oauth_unlink":
		return "auth.oauth.unlinked"
	case "admin_mfa_reset":
		return "auth.mfa.reset"
	// A failed reset gets its own action, not a metadata flag on the
	// success one: recordAuthEvent hardcodes Outcome to "success" for
	// every auth event, so an evidence query filtering on outcome cannot
	// see the failure any other way.
	case "admin_mfa_reset_failed":
		return "auth.mfa.reset_failed"
	// Every credential change, not just the admin reset (spec §4.2 D13).
	// Before this, only backup-code regeneration emitted anything at all,
	// so an enrolment performed with a stolen bearer token left no trace.
	case "self_mfa_enrolled":
		return "auth.mfa.enrolled"
	case "self_mfa_factor_replaced":
		return "auth.mfa.replaced"
	case "self_passkey_registered":
		return "auth.mfa.passkey_registered"
	case "self_passkey_removed":
		return "auth.mfa.passkey_removed"
	case "self_mfa_removed":
		return "auth.mfa.removed"
	case "self_oauth_unlink":
		return "auth.oauth.unlinked.self"
	case "self_oauth_link":
		return "auth.oauth.linked.self"
	case "self_session_revoke":
		return "auth.session.revoked.self"
	case "self_session_revoke_all":
		return "auth.session.revoked_all.self"
	// PIN sign-in: every change to the credential
	// or to the devices allowed to use it.
	case "admin_pin_set":
		return "auth.pin.set"
	case "admin_pin_removed":
		return "auth.pin.removed"
	case "self_pin_changed":
		return "auth.pin.changed.self"
	case "self_pin_removed":
		return "auth.pin.removed.self"
	case "admin_pin_enrollment_code", "self_pin_enrollment_code":
		return "auth.pin.enrollment_code_issued"
	case "pin_device_enrolled":
		return "auth.pin.device_enrolled"
	case "admin_pin_device_revoked", "self_pin_device_revoked":
		return "auth.pin.device_revoked"
	case "pin_disabled_after_failures":
		return "auth.pin.disabled"
	}
	return ""
}

// RecordAdminAuthEvent is the public entry point handlers use to log a
// successful admin-on-user auth action. actorUUID is the admin
// performing the action; targetUUID is the user the action affects.
// Both land in the persisted row so the audit timeline shows who did
// what to whom.
func (s *authService) RecordAdminAuthEvent(ctx context.Context, eventType, actorUUID, targetUUID string, fields map[string]interface{}) {
	md := make(map[string]interface{}, len(fields)+1)
	for k, v := range fields {
		md[k] = v
	}
	if actorUUID != "" {
		md["actorUUID"] = actorUUID
	}
	s.recordAuthEvent(ctx, eventType, targetUUID, md)
}

// RecordSelfAuthEvent logs an action the user performed on their own
// account. userUUID is both the actor and the target.
func (s *authService) RecordSelfAuthEvent(ctx context.Context, eventType, userUUID string, fields map[string]interface{}) {
	s.recordAuthEvent(ctx, eventType, userUUID, fields)
}

// ipFromCtx is a thin wrapper around ctxauth.GetClientIP that drops the
// `ok` flag at this call site (the audit record tolerates an empty IP).
func ipFromCtx(ctx context.Context) (string, bool) {
	return ctxauth.GetClientIP(ctx)
}

func (s *authService) MigrateUserToUUID(ctx context.Context, userID primitive.ObjectID) (*iface.User, error) {
	return nil, fmt.Errorf("migration not yet implemented")
}

func (s *authService) MigrateAllUsersToUUID(ctx context.Context) (int, error) {
	return 0, fmt.Errorf("migration not yet implemented")
}

func (s *authService) ConvertOAuthLinksToNewFormat(ctx context.Context, userUUID string) error {
	return fmt.Errorf("OAuth link conversion not yet implemented")
}

// claimIdentity writes ownership and is the FIRST durable step of every
// link path (spec §4.8 D32 item 5). Nothing is minted without it.
//
// CreateOAuthProvider used to be best-effort here: its error was ignored
// and a session was minted anyway, so a session could exist for an
// identity the store never recorded as the caller's. Under the unique
// index on (provider, providerId) a duplicate key means "already
// recorded", so the outcome of THIS write decides the whole flow:
//
//	success                 → continue (created=true)
//	duplicate, same owner   → continue (a benign double callback, two tabs;
//	                          created=false — the row belongs to the flow
//	                          that wrote it, and only that flow may release it)
//	duplicate, tombstoned   → ErrOAuthIdentityUnlinked (D2 revives it)
//	duplicate, other owner  → ErrOAuthIdentityClaimedByOther, no session
//	any other error         → ErrOAuthStoreUnavailable, no session
func (s *authService) claimIdentity(ctx context.Context, doc *models.OAuthProviderDoc) (row *models.OAuthProviderDoc, created bool, err error) {
	err = s.oauthProviderRepo.CreateOAuthProvider(ctx, doc)
	if err == nil {
		return doc, true, nil
	}
	if errors.Is(err, repository.ErrOAuthProviderAlreadyLinked) {
		// The per-user (userUuid, provider) index: this account already
		// has a different identity of this provider. Not an ownership
		// question, and not an outage to retry forever.
		return nil, false, ErrOAuthLinkAlreadyExists
	}
	if !errors.Is(err, repository.ErrOAuthIdentityDuplicate) {
		slog.Default().Error("auth: oauth identity write failed",
			slog.String("provider", string(doc.Provider)), slog.String("error", err.Error()))
		return nil, false, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}

	existing, rerr := s.oauthProviderRepo.GetByProviderAndIDIncludingUnlinked(ctx, doc.Provider, doc.ProviderID)
	if rerr != nil || existing == nil {
		return nil, false, ErrOAuthStoreUnavailable
	}
	if existing.UnlinkedAt != nil {
		return nil, false, ErrOAuthIdentityUnlinked
	}
	if existing.UserUUID != doc.UserUUID {
		return nil, false, ErrOAuthIdentityClaimedByOther
	}
	return existing, false, nil
}

// recordOAuthCompensationFailure counts a failed backwards compensation —
// the reservation or the sentinel could not be released after a failed
// signup. Item 8 heals the residue on the next callback; it must still be
// visible.
func (s *authService) recordOAuthCompensationFailure() {
	if s.oauthCompensationFailure != nil {
		s.oauthCompensationFailure()
		return
	}
	metrics.Default().RecordOAuthCompensationFailure()
}

// newOAuthProviderDoc builds the identity document a link path writes:
// the IdP's picture/locale as metadata and the provider tokens encrypted
// at rest (a token that cannot be encrypted is simply not stored — the
// tokens are a linking artifact, not ownership).
func newOAuthProviderDoc(userUUID string, provider models.OAuthProvider, providerID, email string, isPrimary bool, oauthTokens *models.OAuthProviderTokens, userInfo map[string]interface{}) *models.OAuthProviderDoc {
	now := time.Now()
	metadata := make(map[string]interface{})
	if picture, _ := userInfo["picture"].(string); picture != "" {
		metadata["picture"] = picture
	}
	if locale, _ := userInfo["locale"].(string); locale != "" {
		metadata["locale"] = locale
	}
	doc := &models.OAuthProviderDoc{
		UUID:        models.GenerateUUIDv7(),
		UserUUID:    userUUID,
		Provider:    provider,
		ProviderID:  providerID,
		Email:       email,
		IsPrimary:   isPrimary,
		LinkedAt:    now,
		TokenStatus: "active",
		Metadata:    metadata,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if oauthTokens == nil {
		return doc
	}
	if oauthTokens.AccessToken != "" {
		if enc, err := utils.EncryptOAuthToken(oauthTokens.AccessToken); err == nil {
			doc.AccessToken = enc
			if oauthTokens.ExpiresIn > 0 {
				expiresAt := now.Add(time.Duration(oauthTokens.ExpiresIn) * time.Second)
				doc.AccessTokenExpiresAt = &expiresAt
			}
		}
	}
	if oauthTokens.RefreshToken != "" {
		if enc, err := utils.EncryptOAuthToken(oauthTokens.RefreshToken); err == nil {
			doc.RefreshToken = enc
			if oauthTokens.RefreshTokenExpiresIn > 0 {
				expiresAt := now.Add(time.Duration(oauthTokens.RefreshTokenExpiresIn) * time.Second)
				doc.RefreshTokenExpiresAt = &expiresAt
			}
		}
	}
	doc.Scopes = oauthTokens.Scopes
	return doc
}

// repairEmbeddedOAuthLink re-adds the embedded user.oauthLinks entry for a
// provider document that has none (a link created by a login). The
// embedded slice is a derived read-model since D32 — nothing decides on
// it — so a failure is a WARN, never a failed login.
func (s *authService) repairEmbeddedOAuthLink(ctx context.Context, user *iface.User, doc *models.OAuthProviderDoc) {
	if user == nil || doc == nil || s.userService == nil {
		return
	}
	for _, l := range user.OAuthLinks {
		if string(l.Provider) == string(doc.Provider) && l.ProviderID == doc.ProviderID {
			return
		}
	}
	err := s.userService.AddOAuthLinkToUser(ctx, user.UUID, iface.OAuthLink{
		Provider:   iface.OAuthProvider(doc.Provider),
		ProviderID: doc.ProviderID,
		Email:      doc.Email,
		LinkedAt:   doc.LinkedAt,
		IsActive:   true,
		IsPrimary:  doc.IsPrimary,
		OAuthData:  doc.Metadata,
		LastUsed:   doc.LastUsed,
	})
	if err != nil {
		slog.Default().Warn("auth: could not repair the embedded OAuth link read-model",
			slog.String("user_uuid", user.UUID), slog.String("provider", string(doc.Provider)), slog.String("error", err.Error()))
	}
}

func (s *authService) HandleOAuthCallbackWithLinking(ctx context.Context, provider models.OAuthProvider, userInfo map[string]interface{}, oauthTokens *models.OAuthProviderTokens, securityCtx *models.SecurityContext, deviceInfo *models.DeviceInfo) (*models.TokenResponse, error) {
	return s.handleOAuthCallback(ctx, provider, userInfo, oauthTokens, securityCtx, deviceInfo, false)
}

func (s *authService) HandleMobileOAuthCallback(ctx context.Context, provider models.OAuthProvider, userInfo map[string]interface{}, securityCtx *models.SecurityContext, deviceInfo *models.DeviceInfo) (*models.TokenResponse, error) {
	return s.handleOAuthCallback(ctx, provider, userInfo, nil, securityCtx, deviceInfo, true)
}

func (s *authService) handleOAuthCallback(ctx context.Context, provider models.OAuthProvider, userInfo map[string]interface{}, oauthTokens *models.OAuthProviderTokens, securityCtx *models.SecurityContext, deviceInfo *models.DeviceInfo, nativeClient bool) (*models.TokenResponse, error) {
	// Before any lookup: a degraded identity store (migration 0010 not run
	// here) must not run the ownership flow without its constraint.
	if s.oauthStoreGate != nil && s.oauthStoreGate() {
		return nil, ErrOAuthStoreUnavailable
	}
	// First extract email for validation and later use
	email, _ := userInfo["email"].(string)
	if email == "" {
		return nil, errors.New("email required from OAuth provider")
	}

	// Extract provider-specific user ID FIRST to check for existing provider
	providerID, _ := userInfo["provider_id"].(string)
	if providerID == "" {
		// Fallback to sub claim for OpenID Connect providers
		providerID, _ = userInfo["sub"].(string)
	}
	if providerID == "" {
		// Now that the provider collection decides ownership, an empty id
		// would resolve to whoever holds (provider, "") — refuse it.
		return nil, ErrInvalidCredentials
	}

	// Who owns this identity right now? Looked up INCLUDING tombstones,
	// because "unlinked" and "never seen" must answer differently: an
	// unlinked identity is refused here, before the email branch, or the
	// auto-link path (which matches by verified email) would silently
	// re-create the link an operator just removed — and the signup path
	// would mint a second account for it. A store error fails closed:
	// proceeding would run the ownership flow blind.
	existingProvider, err := s.oauthProviderRepo.GetByProviderAndIDIncludingUnlinked(ctx, provider, providerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
	}
	if existingProvider != nil && existingProvider.UnlinkedAt != nil {
		return nil, ErrOAuthIdentityUnlinked
	}

	var user *iface.User
	autoLinked := false
	if existingProvider != nil {
		// Provider exists - fetch the user by UserUUID from the provider record
		userModel, err := s.userService.GetUserByID(ctx, existingProvider.UserUUID)
		switch {
		case err == nil && userModel != nil:
			user = userModel
			// Lazy repair of the derived read-model: a link created by a
			// login has no embedded twin. Best-effort — it decides nothing.
			s.repairEmbeddedOAuthLink(ctx, user, existingProvider)
		case errors.Is(err, iface.ErrUserNotFound) || (err == nil && userModel == nil):
			// Possibly an ORPHAN reservation (D32 item 8): a crash between
			// the identity reservation and the user creation, or a
			// compensation that failed. But "not found" alone is not
			// proof — orphanDisposition tells a true orphan from a
			// soft-deleted owner and from an in-flight signup.
			switch s.orphanDisposition(ctx, existingProvider) {
			case orphanHeal:
				// Nobody owns it — it is not a linked identity — so
				// delete it and continue as unlinked. The same person
				// completes their signup on this very attempt. Before,
				// this state was terminal: any lookup error was fatal.
				if derr := s.oauthProviderRepo.DeleteProvider(ctx, existingProvider.UUID); derr != nil {
					return nil, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, derr)
				}
				existingProvider = nil
			case orphanRefuse:
				// A soft-deleted owner: the account exists, the identity
				// stays with it, and it does not sign in.
				return nil, ErrInvalidCredentials
			default:
				// Too young to call (an in-flight signup), no probe, or an
				// inconsistent answer: retryable, nothing deleted.
				return nil, ErrOAuthStoreUnavailable
			}
		default:
			// An OUTAGE is not an absence. Deleting a real user's
			// identity because Mongo was briefly unavailable would be
			// catastrophic.
			return nil, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
		}
	}
	if existingProvider == nil {
		// No existing (provider, providerID) link. §4.4 — three things are
		// decided BEFORE the local email lookup, in this order:
		//
		//  1. The IdP must vouch for the address. A false/missing/non-bool
		//     email_verified is refused now, identically whether or not a
		//     local account exists (no account-existence oracle), and
		//     before either the auto-link or the signup branch.
		//  2. The auto-link policy must be establishable. A read failure,
		//     a missing auth document or a malformed value is an outage
		//     (503) — evaluated before the lookup so it cannot depend on
		//     account state either.
		//  3. Only then the lookup, and the branch it selects.
		if verified, _ := userInfo["email_verified"].(bool); !verified {
			return nil, ErrOAuthEmailUnverified
		}
		autoLink, err := s.policy.OAuthAutoLinkByEmailEnabled(ctx)
		if err != nil {
			return nil, err
		}
		userResponse, err := s.userService.GetUserByEmail(ctx, email)
		if err != nil && !errors.Is(err, iface.ErrUserNotFound) {
			// D33: a lookup that could not be answered is an OUTAGE, not
			// "no account". Falling through would start a signup for an
			// address that may already have one.
			return nil, fmt.Errorf("%w: %v", ErrOAuthStoreUnavailable, err)
		}
		if err != nil {
			// Signup gates. Two toggles must both allow the new account:
			// the audience-scoped registration kill switch (the umbrella
			// "Allow signups" toggle, shared with password signup) and
			// the OAuth-specific gate. Unlike the password Register()
			// path there is no first-user bypass here — operators
			// bootstrap a fresh install via the password flow, which
			// retains its own kill-switch bypass for that case.
			if s.policy != nil {
				if !s.policy.RegistrationAllowed(ctx, s.audience) {
					return nil, ErrOAuthSignupDisabled
				}
				if !s.policy.OAuthAllowSignup(ctx, s.audience) {
					return nil, ErrOAuthSignupDisabled
				}
			}
			// 1. RESERVE the identity with the UUID the user will be
			//    created with (D32 item 5). A conflict here means no user
			//    is ever created for a lost race, and no sentinel is
			//    claimed for it either.
			newUUID := models.GenerateUUIDv7()
			// A freshly generated UUID cannot own a prior row, so a
			// successful claim here is always a row this flow created and
			// may release.
			reserved, _, err := s.claimIdentity(ctx, newOAuthProviderDoc(newUUID, provider, providerID, email, true, oauthTokens, userInfo))
			if err != nil {
				return nil, err
			}
			// releaseReservation is the backwards compensation: delete the
			// identity document, release the sentinel. Two writes in two
			// modules cannot share a transaction, so a failure here is
			// logged and counted; item 8 heals the residue on the next
			// callback for this identity.
			releaseReservation := func(claimed bool) {
				// The request context may already be cancelled (a client
				// that disconnected mid-signup): the compensation runs on
				// its own clock, or the reservation is stranded.
				cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if derr := s.oauthProviderRepo.DeleteProvider(cctx, reserved.UUID); derr != nil {
					s.recordOAuthCompensationFailure()
					slog.Default().Error("auth: failed to release a reserved oauth identity",
						slog.String("provider_doc", reserved.UUID), slog.String("error", derr.Error()))
				}
				if claimed && s.firstAdminClaimer != nil {
					if rerr := s.firstAdminClaimer.Release(cctx, newUUID); rerr != nil {
						s.recordOAuthCompensationFailure()
						slog.Default().Error("auth: failed to release the first-admin sentinel",
							slog.String("user_uuid", newUUID), slog.String("error", rerr.Error()))
					}
				}
			}

			// 2. Claim the first-admin sentinel when the tier allows it.
			// If the sentinel is already taken by another concurrent
			// signup, fall through to the tier-default role: "guest"
			// (lowest system role) for operator-tier signups so a fresh
			// OAuth callback can't grant itself elevated privileges by
			// default; for client-tier signups, the admin-configurable
			// defaultRoleClient (falls back to "operator" when unset).
			role := "guest"
			if s.audience == PolicyAudienceClient && s.policy != nil {
				role = s.policy.DefaultClientRole(ctx)
			}
			// The claim is OPERATOR-tier only. The claimer is wired into
			// both bundles (tier_bundle.go), so without this guard the
			// first client-tier OAuth signup on a fresh install — an
			// external customer — became the platform super_admin. The
			// password path has had this guard all along
			// (password_auth_service.go: isOperatorBootstrap); this is
			// the mirror. Spec §4.7 D30.
			claimed := false
			if s.audience != PolicyAudienceClient && s.firstAdminClaimer != nil {
				c, err := s.firstAdminClaimer.ClaimFirstAdmin(ctx, newUUID)
				if err != nil {
					// Fatal, as on the password path: a swallowed claim
					// error is how a lost race becomes a silent guest,
					// and how a broken sentinel store silently stops
					// minting super_admins on an install that looks
					// fresh. A LOST race (c == false, err == nil) is
					// not an error: the tier default stands.
					releaseReservation(false)
					return nil, fmt.Errorf("claim first admin: %w", err)
				}
				if c {
					claimed = true
					role = "super_admin"
				}
			}

			// 3. Create the user with that UUID. The IdP verified the
			//    address (checked above), so the account lands verified:
			//    nobody is asked to confirm what the IdP just confirmed.
			//    The OAuth fields make CreateUserFromOAuth write the
			//    embedded read-model link alongside.
			createInput := &iface.CreateUserInput{
				UUID:          newUUID,
				Email:         email,
				FullName:      signupDisplayName(userInfo, email),
				Role:          role,
				EmailVerified: true,
				OAuthProvider: iface.OAuthProvider(provider),
				OAuthID:       providerID,
				OAuthData:     reserved.Metadata,
			}
			userModel, cerr := s.userService.CreateUserFromOAuth(ctx, createInput)
			if cerr != nil {
				// 4. Compensate BACKWARDS.
				releaseReservation(claimed)
				return nil, fmt.Errorf("failed to create user: %w", cerr)
			}
			user = convertUserModelToAuthModel(userModel)
		} else {
			// oauthAutoLinkByEmail gate (read strictly above). The callback
			// found an existing Orkestra account by a VERIFIED matching
			// email — auto-linking is convenient but lets whoever controls
			// a matching IdP identity enter a password account. When off,
			// refuse here so linking happens from an authenticated
			// settings page instead.
			if !autoLink {
				return nil, ErrOAuthLinkDisabled
			}
			user = convertUserResponseToAuthModel(userResponse)
			autoLinked = true
		}
	}

	// Reject an ineligible resolved account before updating or creating its
	// provider link. GenerateEnhancedTokenPair repeats this at the issuance
	// boundary for every direct caller.
	if err := ValidateTokenEligibleUser(user); err != nil {
		return nil, err
	}
	if autoLinked {
		// Ownership FIRST (D32 item 5): the identity is written for the
		// account the verified email matched, and only its outcome lets
		// the flow continue — a session for an identity the store never
		// recorded as this user's was the original bug. The embedded
		// link is the derived read-model, best-effort.
		userProviders, _ := s.oauthProviderRepo.GetByUserUUID(ctx, user.UUID)
		doc := newOAuthProviderDoc(user.UUID, provider, providerID, email, len(userProviders) == 0, oauthTokens, userInfo)
		claimed, _, err := s.claimIdentity(ctx, doc)
		if err != nil {
			return nil, err
		}
		s.repairEmbeddedOAuthLink(ctx, user, claimed)
	}

	// Link OAuth provider (if not already linked)
	if existingProvider != nil {
		// Update OAuth tokens if provided
		if oauthTokens != nil {
			var encryptedAccessToken, encryptedRefreshToken string
			var accessTokenExpiresAt, refreshTokenExpiresAt *time.Time
			var tokenScopes []string

			if oauthTokens.AccessToken != "" {
				encryptedAccessToken, err = utils.EncryptOAuthToken(oauthTokens.AccessToken)
				if err == nil && oauthTokens.ExpiresIn > 0 {
					expiresAt := time.Now().Add(time.Duration(oauthTokens.ExpiresIn) * time.Second)
					accessTokenExpiresAt = &expiresAt
				}
			}

			if oauthTokens.RefreshToken != "" {
				encryptedRefreshToken, err = utils.EncryptOAuthToken(oauthTokens.RefreshToken)
				if err == nil && oauthTokens.RefreshTokenExpiresIn > 0 {
					expiresAt := time.Now().Add(time.Duration(oauthTokens.RefreshTokenExpiresIn) * time.Second)
					refreshTokenExpiresAt = &expiresAt
				}
			}

			tokenScopes = oauthTokens.Scopes

			// Update existing provider with new tokens
			existingProvider.AccessToken = encryptedAccessToken
			existingProvider.RefreshToken = encryptedRefreshToken
			existingProvider.AccessTokenExpiresAt = accessTokenExpiresAt
			existingProvider.RefreshTokenExpiresAt = refreshTokenExpiresAt
			existingProvider.TokenStatus = "active"
			existingProvider.LastTokenRefresh = &time.Time{}
			*existingProvider.LastTokenRefresh = time.Now()
			existingProvider.Scopes = tokenScopes
			existingProvider.UpdatedAt = time.Now()

			// Update tokens in database
			_ = s.oauthProviderRepo.UpdateOAuthTokens(ctx, existingProvider.UUID,
				encryptedAccessToken, encryptedRefreshToken,
				accessTokenExpiresAt, refreshTokenExpiresAt, tokenScopes)
		}

		// Update last used timestamp
		_ = s.oauthProviderRepo.UpdateLastUsed(ctx, existingProvider.UUID)

		// Refresh metadata (notably the `picture` URL) on every login.
		// Two writes — one to auth_oauth_providers.metadata (drives the
		// UserManagementResponse.Providers[].Avatar field), one to
		// User.OAuthLinks[i].oauthData (drives ResolveAvatar for
		// AvatarSource=oauth_*). Stale providers will see the new
		// picture on next read.
		picture, _ := userInfo["picture"].(string)
		locale, _ := userInfo["locale"].(string)
		freshMeta := make(map[string]interface{})
		for k, v := range existingProvider.Metadata {
			freshMeta[k] = v
		}
		if picture != "" {
			freshMeta["picture"] = picture
		}
		if locale != "" {
			freshMeta["locale"] = locale
		}
		if len(freshMeta) > 0 {
			_ = s.oauthProviderRepo.UpdateMetadata(ctx, existingProvider.UUID, freshMeta)
			if updater, ok := s.userService.(iface.OAuthLinkDataUpdater); ok {
				_ = updater.UpdateOAuthLinkData(ctx, user.UUID, iface.OAuthProvider(provider), existingProvider.ProviderID, freshMeta)
			}
		}
	}

	// Use provided device info or create defaults
	if deviceInfo == nil {
		// Fallback to creating minimal device info with a new device ID
		deviceInfo = &models.DeviceInfo{
			DeviceID: uuid.New().String(),
		}
	}

	tokenResponse, err := s.generateEnhancedTokenPair(ctx, user, deviceInfo, securityCtx, nativeClient)
	if err != nil {
		return nil, err
	}
	return tokenResponse, nil
}

// ValidateTokenEligibleUser is the shared full-token issuance invariant.
// Callers must apply it before MFA evaluation, signing, or persistence.
func ValidateTokenEligibleUser(user *iface.User) error {
	if user == nil || user.UUID == "" || !user.IsActive {
		return ErrInvalidCredentials
	}
	return nil
}

// Helper functions for type conversion between user and auth models

// convertUserModelToAuthModel is deprecated - we now use iface.User directly
// This function just returns the same user model
func convertUserModelToAuthModel(userModel *iface.User) *iface.User {
	return userModel
}

// convertUserResponseToAuthModel converts a UserManagementResponse to user.User
func convertUserResponseToAuthModel(userResponse *iface.UserManagementResponse) *iface.User {
	if userResponse == nil {
		return nil
	}

	user := &iface.User{
		UUID:          userResponse.ID,
		Email:         userResponse.Email,
		Username:      userResponse.Username,
		FullName:      userResponse.FullName,
		Avatar:        userResponse.Avatar,
		Role:          userResponse.Role,
		IsActive:      userResponse.IsActive,
		EmailVerified: userResponse.EmailVerified,
		LastLogin:     userResponse.LastLogin,
		CreatedAt:     userResponse.CreatedAt,
		UpdatedAt:     userResponse.UpdatedAt,
	}

	// OAuth links are not included in UserManagementResponse
	// They would need to be fetched separately if needed

	return user
}

// evaluateMFAForOAuth applies the Block B decision tree to an OAuth-resolved
// user before any token is minted. Returns (response, handled, error):
//   - handled=true means evaluateMFAForOAuth produced the final result and
//     GenerateEnhancedTokenPair should return immediately
//   - handled=false means no factor is held and none is owed (or the grace
//     window is open); caller proceeds with the normal full-token issuance
//
// A factor the user holds is asked whatever their role and the mfaEnabled
// switch (see loginFactors); a failed factor read is handled with an error
// wrapping ErrAuthPolicyUnavailable, never with a full token.
func (s *authService) evaluateMFAForOAuth(ctx context.Context, user *iface.User, deviceInfo *models.DeviceInfo, securityCtx *models.SecurityContext, nativeClient bool) (*models.TokenResponse, bool, error) {
	if user == nil {
		return nil, false, nil
	}
	factors, err := readLoginFactors(ctx, s.mfaFactorRepo, s.webauthnAvailability, user.UUID)
	if err != nil {
		return nil, true, err
	}
	if factors.Any() {
		if !factors.Askable() {
			return nil, true, errNoAskableFactor
		}
		if s.mfaChallengeService == nil {
			// A held factor with nothing to ask it is a wiring fault, not
			// a reason to hand out a full token.
			return nil, true, fmt.Errorf("mfa challenge service not wired")
		}
		in := LoginChallengeInput{
			UserUUID:    user.UUID,
			SessionID:   uuid.NewString(),
			SourceAMR:   []string{"oauth"},
			LoginMethod: "oauth",
			TrustLevel:  "medium",
			// Stamped for parity with the password producer; the
			// completion re-check skips OAuth-sourced challenges, and
			// an OAuth login is never break-glass.
			Audience: string(s.audience),
			// Declared by the route, never read from deviceInfo below.
			NativeClient: nativeClient,
		}
		if deviceInfo != nil {
			in.DeviceID = deviceInfo.DeviceID
			in.DeviceType = deviceInfo.DeviceType
			in.Platform = deviceInfo.Platform
			in.Fingerprint = deviceInfo.Fingerprint
			in.UserAgent = deviceInfo.UserAgent
		}
		if securityCtx != nil {
			in.IPAddress = securityCtx.IPAddress
			in.RiskScore = securityCtx.RiskScore
			in.RiskFactors = append([]string(nil), securityCtx.RiskFactors...)
			if securityCtx.RiskScore >= 0.5 {
				in.TrustLevel = "untrusted"
			}
		}
		ch, err := s.mfaChallengeService.BeginLogin(ctx, in)
		if err != nil {
			return nil, true, err
		}
		return &models.TokenResponse{
			RequiresMFA:       true,
			MFAToken:          ch.ID,
			WebAuthnAvailable: factors.PasskeyOffered(),
			User:              s.buildUserResponse(ctx, user),
		}, true, nil
	}

	// No factor held: the policy decides whether one is owed. Without the
	// MFA seams wired there is no enrolment to grant a grace window for,
	// as before this function read the factors first.
	if s.mfaFactorRepo == nil || s.mfaChallengeService == nil {
		return nil, false, nil
	}
	if !s.policy.MFARequired(user, s.loadMembershipsAsAuthModel(ctx, user.UUID)) {
		return nil, false, nil
	}

	// Obliged user without a factor → grace window.
	now := time.Now()
	if s.policy.MFAGraceExpired(ctx, user, now) {
		return nil, true, ErrMFAEnrollmentRequired
	}
	if user.MFAGraceStartedAt == nil {
		_ = s.userService.StartMFAGraceIfUnset(ctx, user.UUID)
	}
	// caller continues to issue a full token — the completeLogin branch
	// for the token response enrichment happens in the OAuth handler layer.
	return nil, false, nil
}

// loadMembershipsAsAuthModel mirrors the password service helper — converts
// tenant memberships into the lightweight auth-model shape RoleRequiresMFA
// consumes. Returns nil on error; RoleRequiresMFA then falls back to the
// system-role check alone.
func (s *authService) loadMembershipsAsAuthModel(ctx context.Context, userUUID string) []models.TenantMembership {
	if s.tenantProvider == nil {
		return nil
	}
	list, err := s.tenantProvider.ListUserMemberships(ctx, userUUID)
	if err != nil || len(list) == 0 {
		return nil
	}
	out := make([]models.TenantMembership, 0, len(list))
	for _, m := range list {
		out = append(out, models.TenantMembership{TenantUUID: m.TenantUUID, TenantKind: m.TenantKind, Roles: m.Roles})
	}
	return out
}
