package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/repository"
	"github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/blob"
	"github.com/orkestra/backend/internal/shared/config"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/internal/shared/middleware"
	"github.com/orkestra/backend/internal/shared/types"
	"github.com/orkestra/backend/internal/shared/utils"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// AuthHandler handles authentication endpoints
type AuthHandler struct {
	authService       services.AuthService
	oauthFactory      services.OAuthProviderFactory
	oauthResolver     services.OAuthResolver
	oauthStateService services.OAuthStateService
	oauthProviderRepo repository.OAuthProviderRepository
	jwtService        services.JWTService
	sessionRevocation services.SessionRevocationService
	config            *config.Config

	// cookieDomain scopes refresh-token cookies minted by this handler
	// instance — operator-tier handlers carry the operator host's domain
	// (`console.*`), client-tier handlers carry the client host's
	// (`api.*`). ADR-0003 PR-D D-9 split: resolved per tier from
	// cfg.Auth.Cookie.OperatorDomain / ClientDomain at construction time
	// in module.go. An empty value mints the cookie without a Domain
	// attribute (scoped to the minting host).
	cookieDomain string

	// ADR-0003 PR-D D-6: state-encoded tier dispatch.
	//
	// tier identifies which audience this handler instance was wired
	// for. Stamped into the signed-state JWT every time this instance
	// initiates an OAuth login so the single shared callback can
	// dispatch the resulting flow to the matching tier's authService.
	// Empty on the legacy /v1/auth/oauth/login mount: callbacks for
	// states without a tier claim self-handle on the legacy authService
	// instead of delegating, preserving pre-D-6 behaviour for any
	// /v1/auth/oauth/login flows that were started before the cutover.
	tier string
	// stateSecret signs (and validates) the OAuth state JWT. Derived
	// once at module init from the JWT private key so every replica
	// agrees on the secret. Empty disables OAuth start endpoints — the
	// handler returns a configuration error rather than minting an
	// unsigned state.
	stateSecret []byte
	// tierDispatch routes a callback's tier-stamped state to the
	// AuthHandler instance bound to that tier. Set only on the
	// handler that owns the callback routes (the legacy / operator-mux
	// instance); a nil map means "no dispatch — handle every callback
	// locally" (legacy single-tier deployments). When the state JWT's
	// tier claim is non-empty and matches a key in this map, the
	// callback delegates the user-creation/token-issuance step to the
	// matching handler so the tokens are minted by the audience's
	// authService and stamped with the audience's JWT aud claim.
	tierDispatch map[string]*AuthHandler

	// policy resolves admin-managed login policy. Nil = legacy "always
	// allow" semantics. Currently consulted only for the LoginAllowed
	// kill switch on OAuth start endpoints; later phases will plumb
	// this into MFA / session-limit decisions.
	policy *services.AuthPolicyService

	// blobStore is consumed by GetCurrentUser to mint fresh presigned
	// GET URLs for uploaded avatars. Optional — when nil, uploaded
	// avatars fall back to whatever URL was stored on the user
	// document (likely empty for fresh uploads).
	blobStore blob.Store

	// spaBaseURL is THIS tier's SPA origin, resolved once by module.go
	// (OPERATOR_FRONTEND_URL / CLIENT_FRONTEND_URL → FRONTEND_URL) and
	// handed over with SetSPAURL. Every browser-facing redirect a callback
	// issues — login success/failure, MFA continuation, link return — is
	// built on it (oauth_callback_redirect.go); the Origin header is never
	// consulted. Empty falls back to config.Server.FrontendURL.
	spaBaseURL string
}

// SetBlobStore wires the object-storage handle used to mint presigned
// GET URLs for uploaded avatars on the /me response path. Optional;
// leaving it nil degrades uploaded avatars to "" (the SPA will render
// initials).
func (h *AuthHandler) SetBlobStore(s blob.Store) {
	h.blobStore = s
}

// SetSessionRevocation wires the revoked-session store so logout can
// invalidate the current session's sid instantly instead of waiting for
// the access-token TTL. Optional — nil falls back to refresh-token
// invalidation only (the pre-revocation behavior).
func (h *AuthHandler) SetSessionRevocation(s services.SessionRevocationService) {
	h.sessionRevocation = s
}

// SetTier records which audience this AuthHandler issues OAuth flows
// for. Operator/client tier handlers stamp this value on the state JWT
// their start endpoints mint; the callback decodes the same value to
// dispatch back to the matching authService.
func (h *AuthHandler) SetTier(t string) {
	h.tier = t
}

// SetPolicy wires the admin-managed auth policy reader. Optional —
// nil leaves the kill switch always-allow (legacy behaviour).
func (h *AuthHandler) SetPolicy(p *services.AuthPolicyService) {
	h.policy = p
}

// loginAllowed returns false when the kill switch is active for this
// handler's tier. Empty tier (legacy mount) inherits operator semantics
// so a kill on the operator surface also pauses the legacy callback.
func (h *AuthHandler) loginAllowed(ctx context.Context) bool {
	if h.policy == nil {
		return true
	}
	return h.policy.LoginAllowed(ctx, h.policyAudience())
}

// policyAudience maps the handler's tier string to the PolicyAudience
// enum AuthPolicyService consumes. Empty tier inherits operator
// semantics — same as loginAllowed.
func (h *AuthHandler) policyAudience() services.PolicyAudience {
	if h.tier == services.AudienceClient {
		return services.PolicyAudienceClient
	}
	return services.PolicyAudienceOperator
}

// oauthProviderAllowed combines two checks: the kill switch on the
// surface, and the per-provider per-surface enable flag. Both must
// be true. Returns nil on success, a 403 *errcode.Error otherwise so
// callers can return it directly.
func (h *AuthHandler) oauthProviderAllowed(ctx context.Context, provider string) error {
	if !h.loginAllowed(ctx) {
		return errcode.Forbidden(errcode.AuthLoginDisabled,
			"Login is temporarily disabled for this surface. Contact an administrator.")
	}
	if h.policy != nil && !h.policy.OAuthProviderEnabled(ctx, h.policyAudience(), provider) {
		return errcode.Forbidden(errcode.AuthOAuthProviderDisabled,
			"This OAuth provider is not enabled for this surface. Contact an administrator.")
	}
	return nil
}

// SetStateSecret wires the HMAC secret used to sign and validate the
// OAuth state JWT. Must be the same secret on every replica that may
// receive a callback for a flow initiated elsewhere — derived from
// shared key material in the auth module's Init.
func (h *AuthHandler) SetStateSecret(s []byte) {
	h.stateSecret = s
}

// SetTierDispatch wires the per-tier dispatcher map consulted on every
// OAuth callback. Only the handler instance that owns the callback
// routes (the legacy / operator-mux instance) needs this set; tier-
// specific handlers leave it nil and never receive a callback they
// must dispatch.
func (h *AuthHandler) SetTierDispatch(d map[string]*AuthHandler) {
	h.tierDispatch = d
}

// NewAuthHandler creates a new auth handler
func NewAuthHandler(
	authService services.AuthService,
	oauthFactory services.OAuthProviderFactory,
	oauthResolver services.OAuthResolver,
	oauthStateService services.OAuthStateService,
	oauthProviderRepo repository.OAuthProviderRepository,
	jwtService services.JWTService,
	config *config.Config,
	cookieDomain string,
) *AuthHandler {
	return &AuthHandler{
		authService:       authService,
		oauthFactory:      oauthFactory,
		oauthResolver:     oauthResolver,
		oauthStateService: oauthStateService,
		oauthProviderRepo: oauthProviderRepo,
		jwtService:        jwtService,
		config:            config,
		cookieDomain:      cookieDomain,
	}
}

// currentSessionID returns the JWT sid claim from the request context, or
// "" when the caller is unauthenticated or carrying a pre-sid token.
func currentSessionID(ctx context.Context) string {
	if sid, ok := middleware.GetSessionID(ctx); ok {
		return sid
	}
	sid, _ := ctxauth.GetSessionID(ctx)
	return sid
}

// resolveLogoutIdentity determines which user, device and session a
// logout request acts on.
//
// The logout route is mounted on the raw tier mux (module.go →
// ri.Router / ri.ClientRouter) and no auth middleware runs ahead of it,
// so in production the request context carries no identity. The caller
// is identified, in order, from:
//
//  1. an identity already in the context (only when a future mount adds
//     auth middleware; tests inject it), with its sid;
//  2. the refresh cookie, signature-verified — yields user and device;
//  3. the Authorization: Bearer access token, verified by
//     bearerLogoutIdentity — yields user and sid. This is the mobile
//     path: an app holds its tokens in memory and sends no cookie.
//
// Returns ok=false when no source yields an identity — the handler then
// clears the cookie and reports success (logout is idempotent, and a
// rejected credential is never explained).
func (h *AuthHandler) resolveLogoutIdentity(ctx context.Context, r *http.Request) (userUUID, deviceID, sessionID string, ok bool) {
	if uuid, found := ctxauth.GetUserUUID(ctx); found && uuid != "" {
		userUUID = uuid
	} else if legacy, _ := ctx.Value("userID").(string); legacy != "" {
		userUUID = legacy
	}
	if userUUID != "" {
		sessionID = currentSessionID(ctx)
	}

	if refreshToken, err := utils.GetRefreshTokenFromCookieByName(r, h.config.Auth.Cookie.Name); err == nil && refreshToken != "" {
		// SIGNATURE VERIFICATION IS LOAD-BEARING HERE. This route is
		// public, so the cookie is the only thing standing between an
		// anonymous caller and TerminateAllSessionsByUUID.
		// ParseUnverifiedClaims — which the audience gate uses for cheap
		// routing ahead of a real verifier — must never be used on this
		// path: it would let anyone hand-roll a JWT naming any userUUID
		// and sign every session of that user out. ValidateRefreshToken
		// checks the RS256 signature, the issuer, the audience claim, and
		// that the token really is a refresh token (an access token in
		// the cookie slot is rejected).
		if claims, verr := h.jwtService.ValidateRefreshToken(refreshToken); verr == nil && claims != nil {
			if userUUID == "" {
				userUUID = claims.UserUUID
			}
			return userUUID, claims.DeviceID, sessionID, userUUID != ""
		}
	}

	if userUUID != "" {
		return userUUID, "", sessionID, true
	}
	if uuid, sid, found := h.bearerLogoutIdentity(ctx, r); found {
		return uuid, "", sid, true
	}
	return "", "", "", false
}

// bearerLogoutIdentity verifies the request's Authorization: Bearer access
// token the way RequireAuth would on this tier and returns its subject and
// sid. The same rigour as the cookie path, plus what the middleware adds:
//
//   - ValidateAccessToken checks the RS256 signature, the issuer, expiry,
//     that the token is an access token and that its audience is one this
//     platform issues;
//   - the audience must be THIS handler's tier (operator for the legacy
//     mount): the JWT service deliberately does not pin it, and the mux
//     gate accepts the service audience on the operator host;
//   - a sid already in the revocation set is refused, as RequireAuth
//     refuses it (a Redis error reads as not revoked, the middleware's
//     fail-open).
//
// Any failure returns ok=false and nothing else: the caller answers the
// usual logout success and the reason is never disclosed.
func (h *AuthHandler) bearerLogoutIdentity(ctx context.Context, r *http.Request) (userUUID, sessionID string, ok bool) {
	if h.jwtService == nil {
		return "", "", false
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return "", "", false
	}
	claims, err := h.jwtService.ValidateAccessToken(parts[1])
	if err != nil || claims == nil || claims.UserUUID == "" {
		return "", "", false
	}
	want := h.tier
	if want == "" {
		want = services.AudienceOperator
	}
	if claims.Audience != want {
		return "", "", false
	}
	if claims.SessionID != "" && h.sessionRevocation != nil {
		if revoked, _ := h.sessionRevocation.IsRevoked(ctx, claims.SessionID); revoked {
			return "", "", false
		}
	}
	return claims.UserUUID, claims.SessionID, true
}

const invalidOAuthAuthenticationDetail = "Invalid OAuth authentication"

type oauthErrorResponse struct {
	status     int
	code       string
	humaDetail string
	rawDetail  string
	outcome    string
}

func oauthErrorResponseFor(err error) oauthErrorResponse {
	if errors.Is(err, services.ErrInvalidCredentials) {
		return oauthErrorResponse{
			status:     http.StatusUnauthorized,
			humaDetail: invalidOAuthAuthenticationDetail,
			rawDetail:  invalidOAuthAuthenticationDetail,
			outcome:    "invalid_credentials",
		}
	}
	if errors.Is(err, services.ErrOAuthEmailUnverified) {
		return oauthErrorResponse{
			status:     http.StatusForbidden,
			code:       errcode.AuthOAuthEmailUnverified,
			humaDetail: "The identity provider has not verified this email address",
			rawDetail:  "The identity provider has not verified this email address",
			outcome:    "email_unverified",
		}
	}
	if errors.Is(err, services.ErrAuthPolicyUnavailable) {
		return oauthErrorResponse{
			status:     http.StatusServiceUnavailable,
			code:       errcode.AuthPolicyUnavailable,
			humaDetail: "Sign-in policy is temporarily unavailable; try again shortly",
			rawDetail:  "Sign-in policy is temporarily unavailable; try again shortly",
			outcome:    "policy_unavailable",
		}
	}
	if errors.Is(err, services.ErrOAuthStoreUnavailable) {
		return oauthErrorResponse{
			status:     http.StatusServiceUnavailable,
			code:       errcode.AuthOAuthStoreUnavailable,
			humaDetail: "Social sign-in is temporarily unavailable; try again shortly",
			rawDetail:  "Social sign-in is temporarily unavailable; try again shortly",
			outcome:    "store_unavailable",
		}
	}
	if errors.Is(err, services.ErrOAuthIdentityUnlinked) {
		return oauthErrorResponse{
			status:     http.StatusForbidden,
			code:       errcode.AuthOAuthIdentityUnlinked,
			humaDetail: "This sign-in method was unlinked from your account; sign in another way and re-link it",
			rawDetail:  "This sign-in method was unlinked from your account; sign in another way and re-link it",
			outcome:    "identity_unlinked",
		}
	}
	if errors.Is(err, services.ErrOAuthIdentityClaimedByOther) {
		return oauthErrorResponse{
			status:     http.StatusConflict,
			code:       errcode.AuthOAuthIdentityConflict,
			humaDetail: "This provider account is already linked to a different user",
			rawDetail:  "This provider account is already linked to a different user",
			outcome:    "identity_conflict",
		}
	}
	if errors.Is(err, services.ErrOAuthLinkAlreadyExists) {
		return oauthErrorResponse{
			status:     http.StatusConflict,
			code:       errcode.AuthOAuthProviderAlreadyLinked,
			humaDetail: "This account already has a different identity from this provider linked",
			rawDetail:  "This account already has a different identity from this provider linked",
			outcome:    "provider_already_linked",
		}
	}
	return oauthErrorResponse{
		status:     http.StatusInternalServerError,
		humaDetail: "Failed to process authentication",
		rawDetail:  "Failed to process OAuth callback",
		outcome:    "internal_error",
	}
}

// mapOAuthError collapses account-eligibility failures into the same neutral
// response as an invalid OAuth credential. OAuth must not reveal whether an
// otherwise valid identity belongs to a deactivated local account.
func mapOAuthError(err error) error {
	response := oauthErrorResponseFor(err)
	if response.code != "" {
		return errcode.New(response.status, response.code, response.humaDetail)
	}
	if response.status == http.StatusUnauthorized {
		return huma.Error401Unauthorized(response.humaDetail)
	}
	return huma.Error500InternalServerError(response.humaDetail, err)
}

func logOAuthAuthenticationFailure(provider models.OAuthProvider, outcome string) {
	slog.Default().Warn("oauth_authentication_failed",
		slog.String("provider", string(provider)),
		slog.String("outcome", outcome),
	)
}

// resolveProvider fetches the current config for an OAuth provider from the
// resolver and constructs a provider instance. Returns a 400 equivalent error
// when the provider is not configured in the admin panel.
func (h *AuthHandler) resolveProvider(ctx context.Context, p models.OAuthProvider) (services.OAuthProviderInterface, *services.OAuthProviderConfig, error) {
	cfg, ok := h.oauthResolver.Get(ctx, p)
	if !ok {
		return nil, nil, fmt.Errorf("oauth provider %q is not configured", p)
	}
	provider, err := h.oauthFactory.CreateProvider(p, cfg)
	if err != nil {
		return nil, nil, err
	}
	return provider, cfg, nil
}

// GetAuthPolicyRequest is the empty input for the public policy endpoint —
// declared as a struct so Huma generates the correct zero-arg operation.
type GetAuthPolicyRequest struct{}

// GetAuthPolicyResponse returns the slice of admin-managed auth policy
// the unauthenticated SPA needs to know about so it can hide signup /
// login CTAs and surface password requirements without round-tripping
// through a 403. Audience is implicit in the route prefix.
type GetAuthPolicyResponse struct {
	Body struct {
		RegistrationEnabled   bool `json:"registrationEnabled" doc:"Whether self-service signup is currently accepted on this surface"`
		LoginEnabled          bool `json:"loginEnabled" doc:"Whether interactive login is currently accepted on this surface"`
		OAuthSignupAllowed    bool `json:"oauthSignupAllowed" doc:"Whether an unknown email returning from an OAuth flow may be auto-provisioned on this surface"`
		MFAEnabled            bool `json:"mfaEnabled" doc:"Whether the master MFA switch is on: it obliges privileged users to hold a second factor. It never decides whether a factor a user holds is asked — that factor is asked at every sign-in either way"`
		PasswordMinLength     int  `json:"passwordMinLength" doc:"Minimum password length the signup form should advertise"`
		PasswordMaxLength     int  `json:"passwordMaxLength" doc:"Maximum password length the signup form should accept"`
		PasswordRequireUpper  bool `json:"passwordRequireUpper" doc:"Whether the signup form should advertise an uppercase requirement"`
		PasswordRequireLower  bool `json:"passwordRequireLower" doc:"Whether the signup form should advertise a lowercase requirement"`
		PasswordRequireDigit  bool `json:"passwordRequireDigit" doc:"Whether the signup form should advertise a digit requirement"`
		PasswordRequireSymbol bool `json:"passwordRequireSymbol" doc:"Whether the signup form should advertise a symbol requirement"`

		PasswordLoginEnabled             *bool `json:"passwordLoginEnabled" doc:"Persisted per-surface email/password policy. Null ONLY when the policy store is unreadable while the operator break-glass is active — the emergency case; every ordinary read is non-null."`
		PasswordLoginBreakGlassEffective bool  `json:"passwordLoginBreakGlassEffective" doc:"Operator endpoint only: the boot-time break-glass override is set AND the persisted policy is false or unreadable, so the console must render the labelled emergency login form. Always false on the client endpoint."`

		// PIN sign-in. Lenient on purpose: an
		// unreadable PIN toggle reports false (the app hides the keypad)
		// rather than failing the whole policy read the password form needs.
		PINLoginEnabled          bool `json:"pinLoginEnabled" doc:"Whether username + PIN sign-in is accepted on this surface"`
		PINLength                int  `json:"pinLength" doc:"Digits a NEW PIN must have (4-8). Existing PINs may be shorter or longer, so a sign-in keypad must not auto-submit at this length"`
		PINRequiresTrustedDevice bool `json:"pinRequiresTrustedDevice" doc:"Whether PIN sign-in needs an enrolled device (deviceId + deviceSecret)"`
	}
}

// GetAuthPolicy returns the public-facing slice of the admin-managed
// auth policy for this handler's audience. Public endpoint — no auth
// required — so the unauthenticated login + signup pages can render a
// maintenance banner / hide the CTA before the user types anything.
//
// Read-through: the same AuthPolicyService that gates Register / Login
// already provides nil-safe defaults (registration on, login on,
// passwordMinLength 10). This handler just projects those values into a
// shape the SPA can consume.
func (h *AuthHandler) GetAuthPolicy(ctx context.Context, _ *GetAuthPolicyRequest) (*GetAuthPolicyResponse, error) {
	resp := &GetAuthPolicyResponse{}
	audience := h.policyAudience()
	resp.Body.RegistrationEnabled = h.policy.RegistrationAllowed(ctx, audience)
	resp.Body.LoginEnabled = h.policy.LoginAllowed(ctx, audience)
	resp.Body.OAuthSignupAllowed = h.policy.OAuthAllowSignup(ctx, audience)
	resp.Body.MFAEnabled = h.policy.MFAEnabled(ctx)
	pp := h.policy.PasswordPolicy(ctx)
	resp.Body.PasswordMinLength = pp.MinLength
	resp.Body.PasswordMaxLength = pp.MaxLength
	resp.Body.PasswordRequireUpper = pp.RequireUpper
	resp.Body.PasswordRequireLower = pp.RequireLower
	resp.Body.PasswordRequireDigit = pp.RequireDigit
	resp.Body.PasswordRequireSymbol = pp.RequireSymbol

	// §4.9: the new pair is STRICT — the display contract must never show
	// a working password form because a read failed. A read error without
	// the operator override is a retryable 503; with it, the emergency
	// form must stay reachable, so the unknown state is explicit null.
	operatorSurface := audience == services.PolicyAudienceOperator
	enabled, perr := h.policy.PasswordLoginEnabled(ctx, audience)
	switch {
	case perr == nil:
		resp.Body.PasswordLoginEnabled = &enabled
		if operatorSurface && !enabled && h.policy.OperatorBreakGlassConfigured() {
			resp.Body.PasswordLoginBreakGlassEffective = true
		}
	case operatorSurface && h.policy.OperatorBreakGlassConfigured():
		resp.Body.PasswordLoginBreakGlassEffective = true
	default:
		return nil, errcode.ServiceUnavailable(errcode.AuthPolicyUnavailable,
			"Sign-in policy is temporarily unavailable; try again shortly.")
	}

	if pinOn, err := h.policy.PINLoginEnabled(ctx, audience); err == nil {
		resp.Body.PINLoginEnabled = pinOn
	}
	resp.Body.PINLength = h.policy.PINLength(ctx)
	requires, err := h.policy.PINRequiresTrustedDevice(ctx)
	resp.Body.PINRequiresTrustedDevice = err != nil || requires

	return resp, nil
}

// ListOAuthProvidersRequest is the empty input for the providers endpoint —
// declared as a struct so Huma generates the correct zero-arg operation.
type ListOAuthProvidersRequest struct{}

// ListOAuthProvidersResponse returns only providers that currently have a
// client ID configured. The login UI uses this to decide which social
// buttons to render; never lists a provider the backend can't actually serve.
type ListOAuthProvidersResponse struct {
	Body struct {
		Providers []string `json:"providers" doc:"Provider names that are fully configured and ready to accept logins"`
	}
}

// ListOAuthProviders returns the providers that are USABLE on this
// handler's surface: toggle on, structurally complete (spec §4.4) — from one
// config read. Public endpoint — no auth required — because it's used by
// the unauthenticated login screen. A document-level failure (missing auth
// document, repository error, undecryptable stored secret) is 503 rather
// than an empty list, because "no provider" is a legitimate steady state
// the SPA renders differently from "we could not ask"; a per-provider
// defect only omits that provider (WARN names the key).
func (h *AuthHandler) ListOAuthProviders(ctx context.Context, _ *ListOAuthProvidersRequest) (*ListOAuthProvidersResponse, error) {
	usable, err := h.oauthResolver.UsableWebProviders(ctx, h.policyAudience())
	if err != nil {
		slog.Default().Warn("oauth providers unavailable", slog.String("tier", h.tier), slog.String("outcome", "config_unavailable"))
		return nil, errcode.ServiceUnavailable(errcode.AuthPolicyUnavailable, "Sign-in policy is temporarily unavailable; try again shortly")
	}
	resp := &ListOAuthProvidersResponse{}
	resp.Body.Providers = make([]string, 0, len(usable))
	for _, p := range usable {
		resp.Body.Providers = append(resp.Body.Providers, string(p))
	}
	return resp, nil
}

// OAuth Login Request
type OAuthLoginRequest struct {
	Body struct {
		Provider models.OAuthProvider `json:"provider" enum:"google,apple,discord,github" doc:"OAuth provider name"`
	}
}

// OAuth Login Response
type OAuthLoginResponse struct {
	// SetCookie drops the per-flow CSRF nonce in an HttpOnly cookie so
	// the callback can prove the flow is being completed by the browser
	// that started it. Without it the state alone is transferable and a
	// third party can hand a victim a ready-made authorize URL.
	SetCookie string `header:"Set-Cookie"`
	Body      struct {
		AuthURL string `json:"authUrl" doc:"URL to redirect the user for OAuth authentication"`
		State   string `json:"state" doc:"OAuth state parameter for security"`
	}
}

// InitiateOAuthLogin handles the OAuth login initiation
func (h *AuthHandler) InitiateOAuthLogin(ctx context.Context, req *OAuthLoginRequest) (*OAuthLoginResponse, error) {
	logger := slog.Default()
	logger.Debug("InitiateOAuthLogin called",
		slog.String("provider", string(req.Body.Provider)),
		slog.String("tier", h.tier),
	)

	if !h.loginAllowed(ctx) {
		return nil, errcode.Forbidden(errcode.AuthLoginDisabled,
			"Login is temporarily disabled for this surface. Contact an administrator.")
	}
	// One strict read decides toggle + structure and yields the config the
	// provider is built from below — no check-then-reread (spec §4.4).
	cfg, usable, err := h.oauthResolver.OAuthWebProviderUsable(ctx, h.policyAudience(), req.Body.Provider)
	if err != nil {
		logger.Warn("oauth initiation failed", slog.String("provider", string(req.Body.Provider)), slog.String("outcome", "config_unavailable"))
		return nil, errcode.ServiceUnavailable(errcode.AuthPolicyUnavailable, "Sign-in policy is temporarily unavailable; try again shortly")
	}
	if !usable {
		return nil, errcode.Forbidden(errcode.AuthOAuthProviderDisabled,
			"This OAuth provider is not enabled for this surface. Contact an administrator.")
	}

	if len(h.stateSecret) == 0 {
		// ADR-0003 PR-D D-6: every monolith-issued state JWT must be
		// signable. A missing secret is a wiring bug — surface it
		// loudly rather than minting an unsigned state.
		logger.Error("oauth state secret not configured")
		return nil, huma.Error500InternalServerError("OAuth not available", nil)
	}

	// Stored for state compatibility only; the callback never reads it
	// and it is NEVER derived from the Origin header (spec §4.10).
	frontendRedirectURL := h.spaURL() + oauthCallbackPath

	// Extract device info from context (set by device middleware)
	var deviceInfo *models.DeviceInfo
	if di := ctx.Value("deviceInfo"); di != nil {
		if d, ok := di.(*types.DeviceInfo); ok {
			// Convert types.DeviceInfo to models.DeviceInfo
			deviceInfo = &models.DeviceInfo{
				DeviceID:    d.DeviceID,
				DeviceType:  d.DeviceType,
				Platform:    d.Platform,
				UserAgent:   d.UserAgent,
				Fingerprint: d.Fingerprint,
			}
		}
	}

	// ADR-0003 PR-D D-6: state becomes a signed JWT carrying the tier
	// claim. The CSRF nonce inside the JWT doubles as the Redis key
	// used to look up the per-flow side data on callback, so the JWT
	// itself stays small while the existing one-time-use Redis
	// semantics carry over.
	csrf, err := services.GenerateOAuthCSRF()
	if err != nil {
		logger.Error("oauth initiation failed", slog.String("outcome", "nonce_generation_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}
	signedState, err := services.SignOAuthStateToken(h.stateSecret, h.tier, csrf, requestHost(ctx), oauthStateTTL)
	if err != nil {
		logger.Error("oauth initiation failed", slog.String("outcome", "state_sign_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}

	provider, err := h.oauthFactory.CreateProvider(req.Body.Provider, cfg)
	if err != nil {
		logger.Error("oauth initiation failed", slog.String("outcome", "provider_construct_failed"))
		return nil, huma.Error500InternalServerError("OAuth not available", err)
	}
	// PKCE (spec §4.9 D34): the verifier lives in the state row, the
	// S256 challenge goes to the provider, and the callback threads the
	// stored verifier into the exchange. Only for providers PROVEN to
	// accept it; the others get neither — exactly the pre-D34 request.
	codeVerifier, codeChallenge, err := pkceForProvider(provider)
	if err != nil {
		logger.Error("oauth initiation failed", slog.String("outcome", "pkce_generation_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}
	stateRequest := &services.StoreOAuthStateRequest{
		Provider:       req.Body.Provider,
		Tier:           h.tier,
		State:          csrf,
		RedirectURI:    frontendRedirectURL,
		CodeVerifier:   codeVerifier,
		CodeChallenge:  codeChallenge,
		DeviceInfo:     deviceInfo,
		ExpiryDuration: 10 * time.Minute,
	}

	if _, err := h.oauthStateService.StoreOAuthState(ctx, stateRequest); err != nil {
		logger.Error("oauth initiation failed", slog.String("outcome", "state_store_failed"))
		return nil, huma.Error400BadRequest("Failed to create OAuth state", err)
	}
	// Non-empty by the structural predicate that just passed.
	backendCallbackURL := cfg.AdditionalConfig["redirect_url"]
	authURL := provider.GetAuthURL(signedState, codeChallenge, backendCallbackURL)

	return &OAuthLoginResponse{
		SetCookie: buildOAuthStateCookie(oauthStateCookieName(h.config), csrf, h.config.Auth.Cookie.Secure),
		Body: struct {
			AuthURL string `json:"authUrl" doc:"URL to redirect the user for OAuth authentication"`
			State   string `json:"state" doc:"OAuth state parameter for security"`
		}{
			AuthURL: authURL,
			State:   signedState,
		},
	}, nil
}

// OAuthLinkRequest is path-only — the provider is encoded in the
// URL so the start endpoint mirrors the unlink-self surface
// (DELETE /me/oauth/{provider}).
type OAuthLinkRequest struct {
	Provider string `path:"provider" enum:"google,apple,discord,github" doc:"OAuth provider name"`
}

// InitiateOAuthLink kicks off the self-service "add a sign-in
// provider" flow. Authenticated; the caller's userUUID is stamped
// into the signed-state JWT (Mode=link, LinkUserUUID=caller) so the
// shared callback can bind the new identity without trusting any
// query-string parameter or fresh login result. Returns the
// IdP-redirect URL the SPA should `window.location.assign` to.
func (h *AuthHandler) InitiateOAuthLink(ctx context.Context, req *OAuthLinkRequest) (*OAuthLoginResponse, error) {
	logger := slog.Default()

	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok || userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	provider := models.OAuthProvider(strings.ToLower(req.Provider))
	switch provider {
	case models.OAuthProviderGoogle, models.OAuthProviderApple, models.OAuthProviderGitHub, models.OAuthProviderDiscord:
	default:
		return nil, huma.Error400BadRequest("unsupported provider")
	}
	if !h.loginAllowed(ctx) {
		return nil, errcode.Forbidden(errcode.AuthLoginDisabled,
			"Login is temporarily disabled for this surface. Contact an administrator.")
	}
	// One strict read decides toggle + structure and yields the config the
	// provider is built from below — no check-then-reread (spec §4.4).
	cfg, usable, err := h.oauthResolver.OAuthWebProviderUsable(ctx, h.policyAudience(), provider)
	if err != nil {
		logger.Warn("oauth link initiation failed", slog.String("provider", string(provider)), slog.String("outcome", "config_unavailable"))
		return nil, errcode.ServiceUnavailable(errcode.AuthPolicyUnavailable, "Sign-in policy is temporarily unavailable; try again shortly")
	}
	if !usable {
		return nil, errcode.Forbidden(errcode.AuthOAuthProviderDisabled,
			"This OAuth provider is not enabled for this surface. Contact an administrator.")
	}
	if len(h.stateSecret) == 0 {
		logger.Error("oauth state secret not configured")
		return nil, huma.Error500InternalServerError("OAuth not available", nil)
	}

	// Stored for state compatibility only; the callback never reads it
	// and it is NEVER derived from the Origin header (spec §4.10).
	frontendRedirectURL := h.spaURL() + oauthLinkReturnPath

	csrf, err := services.GenerateOAuthCSRF()
	if err != nil {
		logger.Error("oauth link initiation failed", slog.String("outcome", "nonce_generation_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}
	signedState, err := services.SignOAuthLinkStateToken(h.stateSecret, h.tier, csrf, userUUID, requestHost(ctx), oauthStateTTL)
	if err != nil {
		logger.Error("oauth link initiation failed", slog.String("outcome", "state_sign_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}

	providerSvc, err := h.oauthFactory.CreateProvider(provider, cfg)
	if err != nil {
		logger.Error("oauth link initiation failed", slog.String("outcome", "provider_construct_failed"))
		return nil, huma.Error500InternalServerError("OAuth not available", err)
	}
	// PKCE (spec §4.9 D34), as on the login start.
	codeVerifier, codeChallenge, err := pkceForProvider(providerSvc)
	if err != nil {
		logger.Error("oauth link initiation failed", slog.String("outcome", "pkce_generation_failed"))
		return nil, huma.Error500InternalServerError("Failed to create OAuth state", err)
	}
	stateRequest := &services.StoreOAuthStateRequest{
		Provider:       provider,
		Tier:           h.tier,
		State:          csrf,
		RedirectURI:    frontendRedirectURL,
		CodeVerifier:   codeVerifier,
		CodeChallenge:  codeChallenge,
		ExpiryDuration: 10 * time.Minute,
		Mode:           services.OAuthStateModeLink,
		LinkUserUUID:   userUUID,
	}
	if _, err := h.oauthStateService.StoreOAuthState(ctx, stateRequest); err != nil {
		logger.Error("oauth link initiation failed", slog.String("outcome", "state_store_failed"))
		return nil, huma.Error400BadRequest("Failed to create OAuth state", err)
	}
	// Non-empty by the structural predicate that just passed.
	backendCallbackURL := cfg.AdditionalConfig["redirect_url"]
	authURL := providerSvc.GetAuthURL(signedState, codeChallenge, backendCallbackURL)

	return &OAuthLoginResponse{
		SetCookie: buildOAuthStateCookie(oauthStateCookieName(h.config), csrf, h.config.Auth.Cookie.Secure),
		Body: struct {
			AuthURL string `json:"authUrl" doc:"URL to redirect the user for OAuth authentication"`
			State   string `json:"state" doc:"OAuth state parameter for security"`
		}{
			AuthURL: authURL,
			State:   signedState,
		},
	}, nil
}

// finishOAuthLinkRedirect drives the link-mode branch of the shared
// callback: bind the returning identity to the authenticated user named by
// the signed state, then render the link-mode return contract through the
// target tier's builder. Never mints tokens. Link mode is operator-only
// (the route is mounted on the operator side), so it never relays.
func (h *AuthHandler) finishOAuthLinkRedirect(
	w http.ResponseWriter,
	r *http.Request,
	target *AuthHandler,
	provider models.OAuthProvider,
	userInfo map[string]interface{},
	oauthTokens *models.OAuthProviderTokens,
	linkUserUUID string,
) {
	logger := slog.Default()
	if err := target.authService.SelfLinkOAuthFromCallback(r.Context(), linkUserUUID, iface.OAuthProvider(provider), userInfo, oauthTokens); err != nil {
		code := oauthLinkCodeInternal
		switch {
		case errors.Is(err, services.ErrOAuthLinkClaimedByOther):
			code = oauthLinkCodeAlreadyLinked
		case errors.Is(err, services.ErrOAuthLinkAlreadyExists):
			code = oauthLinkCodeDuplicateProvider
		case errors.Is(err, services.ErrOAuthLinkInvalidUserInfo):
			code = oauthLinkCodeInvalidUserInfo
		}
		logger.Warn("oauth link refused", slog.String("provider", string(provider)), slog.String("outcome", code))
		target.writeOAuthLinkRedirect(w, r, provider, false, code)
		return
	}
	target.writeOAuthLinkRedirect(w, r, provider, true, "")
}

// stateResolution is what a callback learns from a valid state.
type stateResolution struct {
	info   *services.OAuthStateInfo
	claims *services.OAuthStateClaims
	// bindingDeferred is true for a client-tier LOGIN flow: its state cookie
	// lives on the client API host and its refresh cookie can only be set
	// there, so the operator-host callback must hand the flow to the relay
	// endpoint (which verifies the cookie) instead of completing it. Never
	// true for the operator/legacy tiers or for link mode.
	bindingDeferred bool
}

// resolveStateForCallback validates the signed-state JWT presented to a
// callback, binds it to the browser, consumes the one-shot Redis row and
// cross-checks it against the JWT and the endpoint. Order (spec §4.10 v4.3):
// signature/expiry → browser binding → atomic take → tier → PROVIDER →
// link-mode pair. Every failure is one generic error so a caller renders
// the same 400 whatever the reason — an attacker must not learn which
// check rejected them. All of it runs before the IdP `error`, the code or
// any profile is looked at.
func (h *AuthHandler) resolveStateForCallback(ctx context.Context, raw string, provider models.OAuthProvider) (*stateResolution, error) {
	if len(h.stateSecret) == 0 {
		return nil, fmt.Errorf("oauth state secret not configured")
	}
	claims, err := services.ValidateOAuthStateToken(h.stateSecret, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid OAuth state: %w", err)
	}
	r, ok := ctx.Value("http_request").(*http.Request)
	if !ok || r == nil {
		return nil, fmt.Errorf("%w: no request available to verify against", ErrOAuthStateNotBound)
	}
	deferred, err := verifyOAuthStateBinding(r, oauthStateCookieName(h.config), claims)
	if err != nil {
		return nil, err
	}
	clientLogin := claims.Tier == services.AudienceClient && claims.Mode != services.OAuthStateModeLink
	if deferred && !clientLogin {
		return nil, fmt.Errorf("%w: a cross-host callback can only be relayed for a client-tier login", ErrOAuthStateNotBound)
	}
	// A client-tier login ALWAYS completes on the client API host — even
	// when a cookie happens to be present here, the api.* refresh cookie
	// cannot be set from the operator host.
	deferred = clientLogin

	stateInfo, err := h.oauthStateService.ValidateOAuthState(ctx, claims.CSRF) // atomic one-shot take
	if err != nil {
		return nil, fmt.Errorf("OAuth state not found, expired or already used: %w", err)
	}
	if stateInfo.Tier != claims.Tier {
		return nil, fmt.Errorf("OAuth state tier mismatch")
	}
	if stateInfo.Provider != provider {
		return nil, fmt.Errorf("OAuth state provider mismatch")
	}
	// Cross-check the link-mode pair (mode + linkUserUUID) — if either
	// side stamped a link flow but the other didn't, treat it as a forged
	// state. Both empty (login) or both populated (link with matching
	// UUIDs) is fine.
	if stateInfo.Mode != claims.Mode || stateInfo.LinkUserUUID != claims.LinkUserUUID {
		return nil, fmt.Errorf("OAuth state mode mismatch")
	}
	return &stateResolution{info: stateInfo, claims: claims, bindingDeferred: deferred}, nil
}

// dispatchTarget picks the AuthHandler that should drive token issuance
// for a callback whose state-JWT tier claim is `tier`. Returns the
// receiver itself when no dispatch is needed (tier empty, no map, or no
// matching key) so legacy /v1/auth/oauth/* flows keep using the
// callback handler's own authService.
func (h *AuthHandler) dispatchTarget(tier string) *AuthHandler {
	if tier == "" || h.tierDispatch == nil {
		return h
	}
	if target, ok := h.tierDispatch[tier]; ok && target != nil {
		return target
	}
	return h
}

// HandleGoogleCallbackHTTP handles the Google web callback (GET, query).
func (h *AuthHandler) HandleGoogleCallbackHTTP(w http.ResponseWriter, r *http.Request) {
	h.completeOAuthCallback(w, r, models.OAuthProviderGoogle, queryCallbackParams(r), exchangeWithUserInfo())
}

// HandleDiscordCallbackHTTP handles the Discord web callback (GET, query).
func (h *AuthHandler) HandleDiscordCallbackHTTP(w http.ResponseWriter, r *http.Request) {
	h.completeOAuthCallback(w, r, models.OAuthProviderDiscord, queryCallbackParams(r), exchangeWithUserInfo())
}

// HandleGitHubCallbackHTTP handles the GitHub web callback (GET, query).
// Raw chi handler like the others so it can set the refresh cookie — the
// previous Huma operation never did, which left GitHub logins without a
// session.
func (h *AuthHandler) HandleGitHubCallbackHTTP(w http.ResponseWriter, r *http.Request) {
	h.completeOAuthCallback(w, r, models.OAuthProviderGitHub, queryCallbackParams(r), exchangeWithUserInfo())
}

// HandleAppleCallbackHTTP handles Apple's form-post callback. A missing
// state is a terminal 400 in EVERY environment — the former dev-only
// fallback that fabricated state is gone (trust before destination).
func (h *AuthHandler) HandleAppleCallbackHTTP(w http.ResponseWriter, r *http.Request) {
	params, err := formCallbackParams(r)
	if err != nil {
		writeCallbackRejection(w, "Invalid OAuth callback")
		return
	}
	h.completeOAuthCallback(w, r, models.OAuthProviderApple, params, exchangeAppleIDToken())
}

// Refresh Token Request
type RefreshTokenRequest struct {
	RefreshToken string `json:"refreshToken" doc:"Refresh token to exchange for new tokens"`
}

// RefreshTokensResponse simplified response with token in header
type RefreshTokensResponse struct {
	Headers struct {
		XNewAccessToken string `header:"X-New-Access-Token" doc:"New access token"`
	}
	Body struct {
		TokenType string `json:"tokenType"`
		ExpiresIn int64  `json:"expiresIn"`
		Success   bool   `json:"success"`
	}
}

// RefreshTokens handles token refresh
func (h *AuthHandler) RefreshTokens(ctx context.Context, req *RefreshTokenRequest) (*RefreshTokensResponse, error) {
	logger := slog.Default()

	// Extract device info and IP address from request context
	deviceInfo := middleware.GetDeviceInfo(ctx)
	var ipAddress string
	if deviceInfo != nil {
		ipAddress = deviceInfo.IP
	} else {
		ipAddress = "unknown" // Fallback if device info is not available
	}

	// Extract security context from request
	securityCtx := &models.SecurityContext{
		IPAddress: ipAddress,
		Timestamp: time.Now(),
	}

	var refreshToken string

	// First, try to get refresh token from cookie if available (Huma context doesn't have direct HTTP request access)
	// Check if we have access to the raw HTTP request from context
	if rawRequest, ok := ctx.Value("http_request").(*http.Request); ok {
		cookieName := h.config.Auth.Cookie.Name
		if cookieToken, err := utils.GetRefreshTokenFromCookieByName(rawRequest, cookieName); err == nil {
			refreshToken = cookieToken
		}
	}

	// If no token from cookie, use token from request body
	if refreshToken == "" && req.RefreshToken != "" {
		refreshToken = req.RefreshToken
	}

	// If no token found in either place
	if refreshToken == "" {
		return nil, huma.Error401Unauthorized("No refresh token provided", nil)
	}

	// Validate and refresh tokens with risk assessment
	tokenResponse, err := h.authService.RefreshTokensWithRiskAssessment(ctx, refreshToken, securityCtx)
	if err != nil {
		logger.Warn("token refresh failed", slog.String("outcome", refreshFailureOutcome(err)))
		if errors.Is(err, services.ErrRefreshRotationRaced) {
			// Not a sign-out: a concurrent caller rotated first and the
			// family is intact. 409 so a client can tell "retry once with
			// the successor" apart from "your session is gone".
			return nil, huma.Error409Conflict("refresh_rotation_raced: superseded by a concurrent rotation, retry", err)
		}
		if errors.Is(err, services.ErrRefreshTokenReplay) {
			return nil, huma.Error401Unauthorized("refresh_token_replay: session revoked", err)
		}
		return nil, huma.Error401Unauthorized("Invalid refresh token", err)
	}

	return &RefreshTokensResponse{
		Headers: struct {
			XNewAccessToken string `header:"X-New-Access-Token" doc:"New access token"`
		}{
			XNewAccessToken: tokenResponse.AccessToken,
		},
		Body: struct {
			TokenType string `json:"tokenType"`
			ExpiresIn int64  `json:"expiresIn"`
			Success   bool   `json:"success"`
		}{
			TokenType: "Bearer",
			ExpiresIn: tokenResponse.ExpiresIn,
			Success:   true,
		},
	}, nil
}

// RefreshTokensWithHeaderHTTP handles token refresh with access token in X-New-Access-Token header
func (h *AuthHandler) RefreshTokensWithHeaderHTTP(w http.ResponseWriter, r *http.Request) {
	logger := slog.Default()
	ctx := r.Context()

	// Extract device info and IP address from request
	ipAddress := utils.GetClientIP(r)

	// Extract security context from request
	securityCtx := &models.SecurityContext{
		IPAddress: ipAddress,
		Timestamp: time.Now(),
	}

	// Extract refresh token from cookie or request body. The picker
	// classifies every cookie candidate before any mutating call so a
	// stale rotated sibling does not nuke the family behind a valid
	// one — see pickRefreshCandidate for the rationale.
	var tokenSource string
	var tokenResponse *models.TokenResponse
	var err error
	cookieName := h.config.Auth.Cookie.Name
	candidates := utils.GetAllRefreshTokensFromCookies(r, cookieName)
	if len(candidates) > 0 {
		chosen, fallbackRotated, pickErr := h.pickRefreshCandidate(ctx, candidates)
		switch {
		case chosen != "":
			tokenResponse, err = h.authService.RefreshTokensWithRiskAssessment(ctx, chosen, securityCtx)
			if tokenResponse != nil {
				tokenSource = "cookie"
			}
		case pickErr != nil:
			// The store could not classify what the browser sent. Not a
			// sign-out — and NOT the replay fallback, which the picker has
			// already suppressed for this input.
			err = pickErr
		case fallbackRotated != "":
			_, err = h.authService.RefreshTokensWithRiskAssessment(ctx, fallbackRotated, securityCtx)
		default:
			err = services.ErrInvalidRefreshToken
		}
	}

	if tokenResponse == nil {
		// Fall back to body if no cookie path succeeded.
		var req RefreshTokenRequest
		if r.Header.Get("Content-Type") == "application/json" {
			if decodeErr := json.NewDecoder(r.Body).Decode(&req); decodeErr == nil && req.RefreshToken != "" {
				resp, refreshErr := h.authService.RefreshTokensWithRiskAssessment(ctx, req.RefreshToken, securityCtx)
				if refreshErr == nil {
					tokenResponse = resp
					tokenSource = "request_body"
				} else {
					err = refreshErr
				}
			}
		}
	}

	if tokenResponse == nil {
		if err == nil {
			http.Error(w, "No refresh token provided", http.StatusUnauthorized)
			return
		}
		logger.Warn("token refresh failed", slog.String("outcome", refreshFailureOutcome(err)))
		h.clearRefreshCookieOnTerminalRefreshErr(w, cookieName, err)
		writeRefreshErr(w, err)
		return
	}

	// Set new refresh token as cookie if we got the original from a cookie
	if tokenSource == "cookie" {
		cookieDomain := h.cookieDomain
		isSecure := h.config.Auth.Cookie.Secure
		utils.SetRefreshTokenCookie(w, cookieName, tokenResponse.RefreshToken, refreshCookieMaxAgeFor(h.jwtService, tokenResponse), cookieDomain, isSecure)
		if len(candidates) > 1 {
			h.clearStaleParentDomainCookies(w, cookieName)
		}
	}

	// Set the access token in the X-New-Access-Token header
	w.Header().Set("X-New-Access-Token", tokenResponse.AccessToken)

	// Return minimal JSON response
	w.Header().Set("Content-Type", "application/json")
	response := struct {
		TokenType string `json:"tokenType"`
		ExpiresIn int64  `json:"expiresIn"`
		Success   bool   `json:"success"`
	}{
		TokenType: "Bearer",
		ExpiresIn: tokenResponse.ExpiresIn,
		Success:   true,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		logger.Error("Failed to encode response", slog.String("error", err.Error()))
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

// pickRefreshCandidate classifies every cookie candidate the browser
// sent before any mutating call, so a stale rotated sibling cannot
// poison a valid family. Returns:
//   - chosen: a non-revoked, non-expired candidate to refresh with —
//     empty when no candidate is currently valid.
//   - fallbackRotated: a rotated candidate to use ONLY when chosen is
//     empty — calling RefreshTokensWithRiskAssessment on it fires
//     genuine replay detection (the lone token the browser holds is
//     already rotated, which is the real theft signature). Suppressed
//     whenever lookupErr is set.
//   - lookupErr: a candidate could not be CLASSIFIED because the store
//     failed (services.ErrRefreshLookupUnavailable). Returned only when
//     no valid candidate was found, and it replaces fallbackRotated —
//     see the free function below for why.
//
// The two-pass shape is the fix for the PR-D D-9 cookie-domain split
// regression: deployments that migrate the refresh cookie from a
// broad parent domain (e.g. `.orkestra.cc`) to a tier-scoped child
// (e.g. `.staging-api.orkestra.cc`) leave the parent-domain cookie
// frozen at a rotated value, and the browser sends BOTH on every
// request. Processing the stale one first must not revoke the family
// behind the valid sibling.
func (h *AuthHandler) pickRefreshCandidate(ctx context.Context, candidates []string) (chosen, fallbackRotated string, lookupErr error) {
	return pickRefreshCandidate(ctx, h.authService.PeekRefreshToken, candidates)
}

// pickRefreshCandidate is the free-function form of the picker, with the Peek
// dependency injected so unit tests don't need a full AuthService.
//
// The third return is what keeps an OUTAGE from being answered as a sign-out.
// Peek used to fail for exactly one reason the picker cared about — "this is
// not a usable candidate" — so every error was skipped. An unreachable store
// fails the same call, and skipping it left the handler with "no candidate"
// and a synthesised 401, which is the one status the client treats as the end
// of the session. So: a Peek error that IS services.ErrRefreshLookupUnavailable
// is recorded and the loop continues (a valid sibling is proof enough on its
// own); at the end, a valid chosen wins regardless, and otherwise a recorded
// lookup failure is returned INSTEAD of the rotated fallback — a candidate we
// could not classify may have been the valid successor, and firing replay
// detection on that family is the PR-D D-9 regression in a new shape.
func pickRefreshCandidate(
	ctx context.Context,
	peek func(context.Context, string) (*models.RefreshTokenDoc, error),
	candidates []string,
) (chosen, fallbackRotated string, lookupErr error) {
	now := time.Now()
	for _, c := range candidates {
		doc, err := peek(ctx, c)
		if err != nil {
			if errors.Is(err, services.ErrRefreshLookupUnavailable) {
				lookupErr = err
			}
			continue
		}
		if doc == nil {
			continue
		}
		if now.After(doc.ExpiresAt) {
			continue
		}
		if doc.IsRevoked {
			if doc.RevokedReason == models.RevokeReasonRotated && fallbackRotated == "" {
				fallbackRotated = c
			}
			continue
		}
		return c, "", nil
	}
	if lookupErr != nil {
		return "", "", lookupErr
	}
	return "", fallbackRotated, nil
}

// clearStaleParentDomainCookies emits Set-Cookie Max-Age=0 for every
// meaningful parent of the current cookie domain so a browser carrying
// a leftover cookie from a prior deployment evicts it on the next
// response. Only called when the request actually carried multiple
// candidates, since a single-cookie request gives no signal that a
// parent-domain leftover exists.
//
// "Meaningful parent" = strip one DNS label from the left until ≤2
// labels remain (a TLD). Browsers reject Set-Cookie with a TLD-only
// domain, so emitting one for `.cc` is harmless if our walk goes one
// step too far — but stopping at ≥3 labels keeps the response slim.
func (h *AuthHandler) clearStaleParentDomainCookies(w http.ResponseWriter, cookieName string) {
	domain := strings.TrimPrefix(h.cookieDomain, ".")
	if domain == "" {
		return
	}
	isSecure := h.config.Auth.Cookie.Secure
	for {
		idx := strings.Index(domain, ".")
		if idx < 0 {
			return
		}
		parent := domain[idx+1:]
		if strings.Count(parent, ".") < 1 {
			return // parent has ≤1 label → TLD, nothing useful left
		}
		utils.ClearRefreshTokenCookie(w, cookieName, "."+parent, isSecure)
		domain = parent
	}
}

// clearRefreshCookieOnTerminalRefreshErr expires the HttpOnly refresh
// cookie when the failure means the session is durably gone: a cap
// expiry, or a cap logout whose only incomplete step was the short-lived
// Redis denylist. Redux state cleanup is not a substitute — the browser
// would keep presenting the dead cookie on every subsequent request.
//
// Deliberately NOT cleared on ErrSessionEnforcementUnavailable: durable
// logout is not known to have completed, and the client may legitimately
// retry when storage recovers.
func (h *AuthHandler) clearRefreshCookieOnTerminalRefreshErr(w http.ResponseWriter, cookieName string, err error) {
	var degraded *services.SessionRevocationDegradedError
	if errors.Is(err, services.ErrSessionMaxAgeReached) || errors.Is(err, services.ErrRefreshSessionInactive) || errors.As(err, &degraded) {
		utils.ClearRefreshTokenCookie(w, cookieName, h.cookieDomain, h.config.Auth.Cookie.Secure)
	}
}

// GetSessionHTTP handles session initialization for web clients after OAuth callback
// It uses the refresh token from cookie to generate a fresh access token
func (h *AuthHandler) GetSessionHTTP(w http.ResponseWriter, r *http.Request) {
	logger := slog.Default()
	ctx := r.Context()

	// Extract device info and IP address from request
	ipAddress := utils.GetClientIP(r)

	// Extract security context from request
	securityCtx := &models.SecurityContext{
		IPAddress: ipAddress,
		Timestamp: time.Now(),
	}

	// Extract refresh token from cookie. The browser may send multiple
	// cookies under the same name when a prior deployment used a
	// different Path or Domain (e.g. PR-D D-9 cookie-domain split). The
	// picker classifies every candidate before any mutating call so a
	// stale rotated sibling does not nuke the family behind a valid one.
	// See pickRefreshCandidate for the full rationale.
	cookieName := h.config.Auth.Cookie.Name
	candidates := utils.GetAllRefreshTokensFromCookies(r, cookieName)
	if len(candidates) == 0 {
		// Bootstrap probe: no refresh cookie means the browser has never
		// authenticated (or has logged out). This is a normal state at app
		// startup, not an auth failure, so return 200 with
		// authenticated:false. 401 stays reserved for "cookie present but
		// refresh rejected" (expired, revoked, replay) — a real error the
		// client should surface. The frontend's getSession query treats
		// authenticated:false the same as a null session.
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(struct {
			Authenticated bool `json:"authenticated"`
			Success       bool `json:"success"`
		}{Authenticated: false, Success: false}); err != nil {
			logger.Error("Failed to encode unauthenticated session response", slog.String("error", err.Error()))
			http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		}
		return
	}

	// Session bootstrap is read-only by design: it mints an access
	// token but does NOT rotate the refresh cookie. The refresh-cookie
	// endpoint is the single rotation chokepoint. Without this split,
	// a SPA boot that races a 401-driven /refresh-cookie call against
	// the /session call would have both attempt rotation; the loser
	// would land with a now-rotated cookie and trip replay detection,
	// even though the request came from the legitimate session holder.
	// Only valid (non-revoked) candidates are usable here — a lone
	// rotated cookie returns 401 without firing replay (rotation is
	// reserved for the dedicated endpoint).
	chosen, _, pickErr := h.pickRefreshCandidate(ctx, candidates)
	var tokenResponse *models.TokenResponse
	var lastErr error
	switch {
	case chosen != "":
		tokenResponse, lastErr = h.authService.MintAccessTokenFromRefresh(ctx, chosen, securityCtx)
	case pickErr != nil:
		// An unreadable candidate is not an unauthenticated browser: 503, so
		// the console retries instead of dropping the session on boot.
		lastErr = pickErr
	default:
		lastErr = services.ErrInvalidRefreshToken
	}
	if tokenResponse == nil {
		logger.Warn("Session bootstrap failed",
			slog.String("outcome", refreshFailureOutcome(lastErr)),
			slog.Int("candidatesTried", len(candidates)),
		)
		h.clearRefreshCookieOnTerminalRefreshErr(w, cookieName, lastErr)
		writeRefreshErr(w, lastErr)
		return
	}

	// Clear stale parent-domain cookies even on the read-only path —
	// the browser's leftover cookies cost iteration on every future
	// request, so evicting them now is pure win. The current-domain
	// cookie is left untouched (no rotation here).
	if len(candidates) > 1 {
		h.clearStaleParentDomainCookies(w, cookieName)
	}

	// Return the access token and user info in the response body for Redux storage
	w.Header().Set("Content-Type", "application/json")
	response := struct {
		AccessToken    string                        `json:"accessToken"`
		TokenType      string                        `json:"tokenType"`
		ExpiresIn      int64                         `json:"expiresIn"`
		User           *iface.UserManagementResponse `json:"user"`
		OAuthProviders []models.OAuthProviderInfo    `json:"oauthProviders,omitempty"`
		Authenticated  bool                          `json:"authenticated"`
		Success        bool                          `json:"success"`
	}{
		AccessToken:    tokenResponse.AccessToken,
		TokenType:      "Bearer",
		ExpiresIn:      tokenResponse.ExpiresIn,
		User:           tokenResponse.User,
		OAuthProviders: tokenResponse.OAuthProviders,
		Authenticated:  true,
		Success:        true,
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		logger.Error("Failed to encode response", slog.String("error", err.Error()))
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

// MobileGoogleAuthRequest represents the request from mobile app with Google tokens
type MobileGoogleAuthRequest struct {
	Body struct {
		IDToken      string `json:"id_token" form:"id_token" doc:"Google ID token from the platform sign-in SDK, minted with the nonce that begin answered"`
		CodeVerifier string `json:"code_verifier" form:"code_verifier" doc:"PKCE verifier whose S256 challenge was committed at begin"`
	}
}

// MobileGoogleAuthResponse represents the response to mobile app with JWT tokens
type MobileGoogleAuthResponse struct {
	Body struct {
		AccessToken  string `json:"access_token" doc:"JWT access token for API access"`
		RefreshToken string `json:"refresh_token" doc:"JWT refresh token for token renewal"`
		TokenType    string `json:"token_type" doc:"Token type (Bearer)"`
		ExpiresIn    int64  `json:"expires_in" doc:"Access token expiration time in seconds"`
		// A user who holds a second factor gets no token here: the sign-in
		// pauses on the challenge, exactly as the password and web OAuth
		// sign-ins do, and the app completes it on
		// /v1/auth/{tier}/mfa/login/verify (or the passkey login routes).
		RequiresMFA       bool   `json:"requires_mfa,omitempty" doc:"True when the user holds a second factor: no token is issued and the sign-in must be completed with mfa_token on /v1/auth/{tier}/mfa/login/verify"`
		MFAToken          string `json:"mfa_token,omitempty" doc:"Login challenge id to complete with the second factor (present only with requires_mfa)"`
		WebAuthnAvailable bool   `json:"webauthn_available,omitempty" doc:"True when the challenge can also be completed with a passkey"`
		User              struct {
			ID            string `json:"id" doc:"User ID"`
			Email         string `json:"email" doc:"User email"`
			Name          string `json:"name" doc:"User full name"`
			Avatar        string `json:"avatar,omitempty" doc:"User avatar URL"`
			EmailVerified bool   `json:"email_verified" doc:"Email verification status"`
		} `json:"user" doc:"User information"`
	}
}

// MobileAppleAuthRequest represents the request from mobile app with Apple ID token
type MobileAppleAuthRequest struct {
	Body struct {
		IDToken      string `json:"id_token" form:"id_token" doc:"Apple ID token from Sign in with Apple, minted with the SHA-256 of the nonce that begin answered"`
		CodeVerifier string `json:"code_verifier" form:"code_verifier" doc:"PKCE verifier whose S256 challenge was committed at begin"`
	}
}

// MobileAppleAuthResponse represents the response to mobile app with JWT tokens
// Reuses the same structure as Google for consistency
type MobileAppleAuthResponse = MobileGoogleAuthResponse

// RefreshTokensHTTP handles token refresh with cookie support (raw HTTP handler)
func (h *AuthHandler) RefreshTokensHTTP(w http.ResponseWriter, r *http.Request) {
	logger := slog.Default()
	ctx := r.Context()

	// Extract device info and IP address from request
	ipAddress := utils.GetClientIP(r)

	// Extract security context from request
	securityCtx := &models.SecurityContext{
		IPAddress: ipAddress,
		Timestamp: time.Now(),
	}

	// Extract refresh token from cookie or request body. Multiple
	// cookies may share the name when a prior deployment used a
	// different Path or Domain (e.g. PR-D D-9 cookie-domain split). The
	// picker classifies every candidate before any mutating call so a
	// stale rotated sibling does not nuke the family behind a valid
	// one. See pickRefreshCandidate for the full rationale.
	var tokenSource string
	var tokenResponse *models.TokenResponse
	var lastErr error
	cookieName := h.config.Auth.Cookie.Name
	candidates := utils.GetAllRefreshTokensFromCookies(r, cookieName)
	if len(candidates) > 0 {
		chosen, fallbackRotated, pickErr := h.pickRefreshCandidate(ctx, candidates)
		switch {
		case chosen != "":
			tokenResponse, lastErr = h.authService.RefreshTokensWithRiskAssessment(ctx, chosen, securityCtx)
			if tokenResponse != nil {
				tokenSource = "cookie"
			}
		case pickErr != nil:
			// The store could not classify what the browser sent. Not a
			// sign-out — and NOT the replay fallback, which the picker has
			// already suppressed for this input.
			lastErr = pickErr
		case fallbackRotated != "":
			_, lastErr = h.authService.RefreshTokensWithRiskAssessment(ctx, fallbackRotated, securityCtx)
		default:
			lastErr = services.ErrInvalidRefreshToken
		}
	}

	if tokenResponse == nil {
		var req RefreshTokenRequest
		if r.Header.Get("Content-Type") == "application/json" {
			if err := json.NewDecoder(r.Body).Decode(&req); err == nil && req.RefreshToken != "" {
				resp, err := h.authService.RefreshTokensWithRiskAssessment(ctx, req.RefreshToken, securityCtx)
				if err == nil {
					tokenResponse = resp
					tokenSource = "request_body"
				} else {
					lastErr = err
				}
			}
		}
	}

	if tokenResponse == nil {
		if lastErr == nil {
			http.Error(w, "No refresh token provided", http.StatusUnauthorized)
			return
		}
		logger.Warn("token refresh failed",
			slog.String("outcome", refreshFailureOutcome(lastErr)),
			slog.Int("candidatesTried", len(candidates)),
		)
		h.clearRefreshCookieOnTerminalRefreshErr(w, cookieName, lastErr)
		writeRefreshErr(w, lastErr)
		return
	}

	// Set new refresh token as cookie if we got the original from a cookie
	if tokenSource == "cookie" {
		cookieDomain := h.cookieDomain
		isSecure := h.config.Auth.Cookie.Secure
		utils.SetRefreshTokenCookie(w, cookieName, tokenResponse.RefreshToken, refreshCookieMaxAgeFor(h.jwtService, tokenResponse), cookieDomain, isSecure)
		if len(candidates) > 1 {
			h.clearStaleParentDomainCookies(w, cookieName)
		}
	}

	// The body carries the access token and nothing durable. The rotated
	// refresh token travels ONLY in the HttpOnly cookie minted above —
	// encoding the whole TokenResponse used to echo it in the body too,
	// which handed a seven-day rotating credential to any script that
	// could call this endpoint with credentials: 'include', defeating
	// HttpOnly. A caller that supplied the token in the request body has
	// no cookie and gets the successor back in the body; that is the
	// one shape in which the field is written.
	response := refreshCookieBody{
		AccessToken:    tokenResponse.AccessToken,
		TokenType:      tokenResponse.TokenType,
		ExpiresIn:      tokenResponse.ExpiresIn,
		User:           tokenResponse.User,
		OAuthProviders: tokenResponse.OAuthProviders,
		Success:        true,
	}
	if tokenSource == "request_body" {
		response.RefreshToken = tokenResponse.RefreshToken
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		logger.Error("Failed to encode response", slog.String("error", err.Error()))
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

// refreshCookieBody is the closed wire shape of POST /v1/auth/{tier}/refresh-cookie.
// RefreshToken is populated only for a body-sourced caller (see RefreshTokensHTTP).
type refreshCookieBody struct {
	AccessToken    string                        `json:"accessToken"`
	RefreshToken   string                        `json:"refreshToken,omitempty"`
	TokenType      string                        `json:"tokenType"`
	ExpiresIn      int64                         `json:"expiresIn"`
	User           *iface.UserManagementResponse `json:"user,omitempty"`
	OAuthProviders []models.OAuthProviderInfo    `json:"oauthProviders,omitempty"`
	Success        bool                          `json:"success"`
}

// Logout Request
type LogoutRequest struct {
	RefreshToken string `json:"refreshToken,omitempty" doc:"Refresh token to invalidate"`
	AllDevices   bool   `json:"allDevices" doc:"Logout from all devices"`
}

// Logout Response
type LogoutResponse struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

// LogoutHTTP handles user logout with proper cookie clearing (raw HTTP handler).
//
// Mounted on the PUBLIC router, so identity comes from
// resolveLogoutIdentity — which requires a signature-verified refresh
// cookie whenever the request context is anonymous. An unresolvable
// request still clears the cookie and reports success: logout is
// idempotent and must not double as an account-existence oracle.
func (h *AuthHandler) LogoutHTTP(w http.ResponseWriter, r *http.Request) {
	logger := slog.Default()
	ctx := r.Context()

	cookieName := h.config.Auth.Cookie.Name
	respondLoggedOut := func() {
		utils.ClearRefreshTokenCookie(w, cookieName, h.cookieDomain, h.config.Auth.Cookie.Secure)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(struct {
			Success bool   `json:"success"`
			Message string `json:"message"`
		}{Success: true, Message: "Successfully logged out"}); err != nil {
			logger.Error("Failed to encode response", slog.String("error", err.Error()))
		}
	}

	userUUID, deviceID, sessionID, ok := h.resolveLogoutIdentity(ctx, r)
	if !ok {
		// No authenticated context, no verifiable refresh cookie and no
		// verifiable bearer — there is nothing we may act on. Clear and
		// report success.
		respondLoggedOut()
		return
	}

	// Parse request body for logout options
	var req LogoutRequest
	if r.Header.Get("Content-Type") == "application/json" {
		json.NewDecoder(r.Body).Decode(&req) // Ignore errors, use defaults
	}

	// Terminate sessions based on request. The deviceID comes from the
	// verified cookie claims — never from the request body, which no
	// client populates and which carries no proof of ownership.
	if req.AllDevices {
		err := h.authService.TerminateAllSessionsByUUID(ctx, userUUID)
		if err != nil {
			outcome := revocationFailureOutcome(err)
			if outcome == "revocation_store_unavailable" {
				logger.Warn("logout all sessions degraded", slog.String("outcome", outcome))
			} else {
				logger.Error("logout all sessions failed", slog.String("outcome", outcome))
				http.Error(w, "Failed to logout", http.StatusInternalServerError)
				return
			}
		}
	} else if deviceID != "" {
		if err := h.authService.TerminateSessionByUUID(ctx, userUUID, deviceID); err != nil {
			logger.Warn("logout session termination degraded",
				slog.String("outcome", revocationFailureOutcome(err)))
		}
	}

	// A bearer-authenticated logout without a verifiable refresh cookie
	// (typical for mobile) names no device, so the branches above ended
	// nothing. Terminate the bearer's own session doc so every
	// session-ending path flips isActive (push stops with the session).
	if !req.AllDevices {
		if sessionID != "" {
			if err := h.authService.TerminateCurrentSession(ctx, userUUID, sessionID); err != nil {
				logger.Warn("logout current session termination degraded",
					slog.String("outcome", revocationFailureOutcome(err)))
			}
		}
	}

	// Revoke the current access token's sid so the caller cannot keep using
	// it for the remainder of its TTL. Refresh-token invalidation above only
	// prevents new tokens from being minted — without this call, a stolen
	// bearer still works until its exp ticks over. Best-effort: Redis errors
	// log but do not fail the logout response.
	if h.sessionRevocation != nil {
		if sessionID != "" {
			if err := h.sessionRevocation.Revoke(ctx, sessionID, "logout"); err != nil {
				logger.Warn("logout session revocation degraded",
					slog.String("outcome", "revocation_store_unavailable"))
			}
		}
	}

	respondLoggedOut()
}

func refreshFailureOutcome(err error) string {
	switch {
	case errors.Is(err, services.ErrRefreshRotationRaced):
		return "rotation_raced"
	case errors.Is(err, services.ErrRefreshTokenReplay):
		return "replay_detected"
	case errors.Is(err, services.ErrSessionMaxAgeReached):
		return "session_max_age"
	case errors.Is(err, services.ErrRefreshSessionInactive):
		return "session_inactive"
	case errors.Is(err, services.ErrSessionEnforcementUnavailable):
		return "enforcement_unavailable"
	case errors.Is(err, services.ErrRefreshLookupUnavailable):
		return "lookup_unavailable"
	}
	var degraded *services.SessionRevocationDegradedError
	if errors.As(err, &degraded) {
		return "session_max_age_revocation_degraded"
	}
	return "invalid_token"
}

func revocationFailureOutcome(err error) string {
	var degraded *services.SessionRevocationDegradedError
	if errors.As(err, &degraded) {
		return "revocation_store_unavailable"
	}
	return "persistence_error"
}

// Logout handles user logout (Huma handler - deprecated, use LogoutHTTP instead).
//
// Currently mounted nowhere. Kept signature-verifying anyway so that
// wiring it up later can never reintroduce the unverified-claims hole
// that LogoutHTTP had.
func (h *AuthHandler) Logout(ctx context.Context, req *LogoutRequest) (*LogoutResponse, error) {
	// Get user from context
	userUUID, _ := ctxauth.GetUserUUID(ctx)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	if req.AllDevices {
		err := h.authService.TerminateAllSessionsByUUID(ctx, userUUID)
		if err != nil {
			return nil, huma.Error500InternalServerError("Failed to logout", err)
		}
	} else if req.RefreshToken != "" {
		// Terminate specific session. Signature-verified: a body-supplied
		// token carries no proof of ownership on its own.
		claims, err := h.jwtService.ValidateRefreshToken(req.RefreshToken)
		if err == nil && claims.DeviceID != "" {
			err = h.authService.TerminateSessionByUUID(ctx, userUUID, claims.DeviceID)
			if err != nil {
				return nil, huma.Error500InternalServerError("Failed to logout", err)
			}
		}
	}

	if h.sessionRevocation != nil {
		if sid := currentSessionID(ctx); sid != "" {
			_ = h.sessionRevocation.Revoke(ctx, sid, "logout")
		}
	}

	return &LogoutResponse{
		Body: struct {
			Success bool   `json:"success"`
			Message string `json:"message"`
		}{
			Success: true,
			Message: "Successfully logged out",
		},
	}, nil
}

// GetCurrentUser Response
type GetCurrentUserResponse struct {
	Body CurrentUserResponse `json:"body"`
}

// CurrentUserResponse includes user data with OAuth providers
type CurrentUserResponse struct {
	iface.UserManagementResponse
	OAuthProviders []models.OAuthProviderInfo `json:"oauthProviders,omitempty"`
}

// UpdateCurrentUserInput is the request body for PATCH /v1/auth/{tier}/me.
// Self-service preference surface — strictly allowlisted: only the
// fields below are accepted. Adding a new mutable preference (theme,
// notification opt-ins, …) means adding a field here AND honoring it
// explicitly in UpdateCurrentUser; the underlying UpdateUserInput
// shape is wider but is NOT pass-through.
type UpdateCurrentUserInput struct {
	Body struct {
		// Language is the user's preferred BCP-47 language tag. The
		// allowlist mirrors UpdateUserInput.Language in the SDK iface —
		// extend the enum and validate tags in lockstep when adding a
		// new locale.
		Language string `json:"language,omitempty" enum:"en,it" validate:"omitempty,oneof=en it"`
		// FullName is the display name shown across the SPA (profile
		// banner, header dropdown, audit logs). Bounds match
		// iface.UpdateUserInput.FullName so the validator on the wider
		// admin surface stays the single source of truth.
		FullName string `json:"fullName,omitempty" validate:"omitempty,min=1,max=100"`
	}
}

// UpdateCurrentUser writes self-service preferences for the calling
// user. Exposes language + fullName today; the response shape matches
// GET /v1/auth/{tier}/me so the SPA can replace its cached user
// document with the response without an extra round-trip.
func (h *AuthHandler) UpdateCurrentUser(ctx context.Context, in *UpdateCurrentUserInput) (*GetCurrentUserResponse, error) {
	userUUIDValue := ctx.Value("userUUID")
	if userUUIDValue == nil {
		return nil, huma.Error401Unauthorized("Authentication required", nil)
	}
	userUUID, ok := userUUIDValue.(string)
	if !ok {
		return nil, huma.Error401Unauthorized("Invalid authentication context", nil)
	}

	if in.Body.Language != "" {
		if err := h.authService.UpdateLanguageByUUID(ctx, userUUID, in.Body.Language); err != nil {
			return nil, huma.Error500InternalServerError("Failed to update preferences", err)
		}
	}

	if in.Body.FullName != "" {
		if err := h.authService.UpdateFullNameByUUID(ctx, userUUID, in.Body.FullName); err != nil {
			return nil, huma.Error500InternalServerError("Failed to update profile", err)
		}
	}

	return h.GetCurrentUser(ctx, &struct{}{})
}

// GetCurrentUser returns the current authenticated user
func (h *AuthHandler) GetCurrentUser(ctx context.Context, _ *struct{}) (*GetCurrentUserResponse, error) {
	userUUIDValue := ctx.Value("userUUID")
	if userUUIDValue == nil {
		return nil, huma.Error401Unauthorized("Authentication required", nil)
	}

	userUUID, ok := userUUIDValue.(string)
	if !ok {
		return nil, huma.Error401Unauthorized("Invalid authentication context", nil)
	}

	user, err := h.authService.GetUserByUUID(ctx, userUUID)
	if err != nil {
		return nil, huma.Error404NotFound("User not found", err)
	}

	// Fetch OAuth provider information
	oauthProviders, err := h.oauthProviderRepo.GetByUserUUID(ctx, userUUID)
	if err != nil {
		// OAuth providers are optional data - continue without them
		oauthProviders = []*models.OAuthProviderDoc{}
	}

	// Convert OAuth providers to response format
	oauthProvidersInfo := models.ConvertOAuthProvidersToInfo(oauthProviders)

	// Rebuild Avatar via the canonical resolver so /me always returns
	// a fresh presigned GET for uploaded source (1h TTL, Redis-cached
	// to ~50min), the current OAuth provider picture for oauth_*, or
	// "" for initials. Legacy users without an AvatarSource keep
	// whatever the document carries.
	avatarURL := user.Avatar
	if user.AvatarSource != "" {
		avatarURL = blob.ResolveAvatarURL(ctx, user, h.blobStore)
	}

	return &GetCurrentUserResponse{
		Body: CurrentUserResponse{
			UserManagementResponse: iface.UserManagementResponse{
				ID:            user.UUID,
				Email:         user.Email,
				Username:      user.Username,
				FullName:      user.FullName,
				Avatar:        avatarURL,
				AvatarSource:  user.AvatarSource,
				Role:          user.Role,
				IsActive:      user.IsActive,
				EmailVerified: user.EmailVerified,
				LastLogin:     user.LastLogin,
				CreatedAt:     user.CreatedAt,
				UpdatedAt:     user.UpdatedAt,
				Language:      user.Language,
			},
			OAuthProviders: oauthProvidersInfo,
		},
	}, nil
}

// RegisterOAuthRoutes mounts the OAuth callback endpoints. Only the
// dispatcher AuthHandler (operator-mux instance) calls this — the IdP
// has a single registered redirect URI per provider so there is exactly
// one callback per provider regardless of how many audiences exist. On
// every callback the signed-state JWT carries the audience tier and
// dispatchTarget routes the resulting token issuance to the matching
// authService (ADR-0003 PR-D D-6). All four callbacks are raw chi
// handlers so every one of them can set the refresh cookie and the
// redirect headers; client-tier logins are relayed to the client host
// mux (RegisterOAuthRelayRoute).
func (h *AuthHandler) RegisterOAuthRoutes(_ huma.API, _ huma.API, router chi.Router, _ chi.Router) {
	// OAuth callbacks — raw HTTP handlers for proper redirects. Hosted
	// once on the operator host mux; the dispatched target's config
	// owns cookie domain + frontend redirect.
	router.Get("/v1/auth/oauth/google/callback", h.HandleGoogleCallbackHTTP)
	router.Get("/v1/auth/oauth/discord/callback", h.HandleDiscordCallbackHTTP)
	router.Get("/v1/auth/oauth/github/callback", h.HandleGitHubCallbackHTTP)
	router.Post("/v1/auth/oauth/apple/callback", h.HandleAppleCallbackHTTP)

	// Session initialization for web clients after OAuth callback — raw
	// HTTP handler for cookies.
	router.Get("/v1/auth/session", h.GetSessionHTTP)
}

// RegisterOAuthStartRoutes mounts the OAuth start endpoints under the
// given mount prefix. This is the surface that stamps the AuthHandler's
// tier into the signed-state JWT, so per-tier mounts must use a handler
// instance whose tier matches the audience: the operator-bound handler
// for /v1/auth/operator/... and the client-bound handler for
// /v1/auth/client/.... Callbacks are not mounted here — they live on
// the dispatcher AuthHandler exactly once (RegisterOAuthRoutes) so the
// OAuth provider only needs to register a single redirect URI per
// provider regardless of how many audiences exist.
func (h *AuthHandler) RegisterOAuthStartRoutes(publicAPI huma.API, mount RouteMount) {
	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "list-oauth-providers",
		Method:      http.MethodGet,
		Path:        "/v1/auth" + mount.PathPrefix + "/providers",
		Summary:     "List configured OAuth providers",
		Description: "Returns the set of OAuth providers that currently have a client ID configured in the admin panel.",
		Tags:        []string{"Authentication"},
	}, h.ListOAuthProviders)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "get-auth-policy",
		Method:      http.MethodGet,
		Path:        "/v1/auth" + mount.PathPrefix + "/policy",
		Summary:     "Read the public auth policy for this surface",
		Description: "Public endpoint that exposes the slice of admin-managed auth policy the SPA needs before the user authenticates: whether registration / login are accepted on this surface, and the password minimum length to advertise. Audience is implicit in the path prefix.",
		Tags:        []string{"Authentication"},
	}, h.GetAuthPolicy)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "initiate-oauth-login",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/oauth/login",
		Summary:     "Initiate OAuth login",
		Description: "Start the OAuth authentication flow for a specific provider. The returned state encodes the audience tier so the single shared callback can dispatch the resulting session to the matching authService.",
		Tags:        []string{"Authentication"},
	}, h.InitiateOAuthLogin)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "mobile-google-begin",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/google/mobile/begin",
		Summary:     "Begin Google sign-in from a mobile app",
		Description: "Commit a PKCE S256 code_challenge and receive the nonce to hand to the platform sign-in SDK. The backend holds the nonce against the challenge for ten minutes; completion presents the ID token minted with that nonce plus the verifier.",
		Tags:        []string{"Authentication", "Mobile"},
	}, h.HandleMobileGoogleBegin)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "mobile-apple-begin",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/apple/mobile/begin",
		Summary:     "Begin Apple sign-in from a mobile app",
		Description: "Commit a PKCE S256 code_challenge and receive the nonce. Sign in with Apple takes the SHA-256 hex of that nonce; the ID token then carries it. Completion presents the ID token plus the verifier.",
		Tags:        []string{"Authentication", "Mobile"},
	}, h.HandleMobileAppleBegin)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "mobile-google-auth",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/google/mobile",
		Summary:     "Authenticate with Google from mobile app",
		Description: "Complete Google sign-in from a mobile app: the ID token minted with the nonce from begin, plus the PKCE verifier. The record is taken once; any miss is one opaque 401. Tokens are minted with the audience matching this mount.",
		Tags:        []string{"Authentication", "Mobile"},
	}, h.HandleMobileGoogleAuth)

	huma.Register(publicAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "mobile-apple-auth",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/apple/mobile",
		Summary:     "Authenticate with Apple from mobile app",
		Description: "Complete Apple sign-in from a mobile app: the ID token minted with the hashed nonce from begin, plus the PKCE verifier. The record is taken once; any miss is one opaque 401. Tokens are minted with the audience matching this mount.",
		Tags:        []string{"Authentication", "Mobile"},
	}, h.HandleMobileAppleAuth)
}

// RegisterOAuthLinkRoute mounts the authenticated "add a sign-in
// provider" start endpoint at POST /v1/auth{prefix}/me/oauth/link/{provider}.
// Caller wires `RequireGlobal()` (and optionally `RequireStepUp(5m)`)
// around the API instance — link mode adds a credential, so the same
// fresh-MFA gate the unlink path uses applies here.
func (h *AuthHandler) RegisterOAuthLinkRoute(api huma.API, mount RouteMount) {
	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "self-oauth-link-init",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/me/oauth/link/{provider}",
		Summary:     "Initiate OAuth flow to add a sign-in provider to the current account",
		Description: "Returns a redirect URL the SPA should navigate to. The signed-state JWT carries the caller's userUUID so the shared callback can bind the new identity without a fresh login. The callback redirects back to the security page's OAuth tab with link=success|failed.",
		Tags:        []string{"Authentication", "Self-Service"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.InitiateOAuthLink)
}

// RegisterTierMountableRoutes mounts the audience-aware session routes
// — refresh, refresh-cookie, logout, me — under the prefix described by
// mount. Each tier (legacy, operator, client) calls this with a distinct
// AuthHandler instance bound to that tier's authService + JWT issuer so
// the issued tokens carry the matching aud claim. The raw HTTP refresh
// + logout handlers are mounted on the supplied chi.Router (the tier's
// host mux); /v1/auth{prefix}/me is mounted on protectedAPI so the
// surrounding RequireGlobal()/auth chain runs.
func (h *AuthHandler) RegisterTierMountableRoutes(publicAPI huma.API, protectedAPI huma.API, router chi.Router, mount RouteMount) {
	_ = publicAPI // reserved for future tier-mountable public huma routes (D-6 may add per-tier OAuth start endpoints).

	router.Post("/v1/auth"+mount.PathPrefix+"/refresh", h.RefreshTokensWithHeaderHTTP)
	router.Post("/v1/auth"+mount.PathPrefix+"/refresh-cookie", h.RefreshTokensHTTP)
	router.Post("/v1/auth"+mount.PathPrefix+"/logout", h.LogoutHTTP)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "get-current-user",
		Method:      http.MethodGet,
		Path:        "/v1/auth" + mount.PathPrefix + "/me",
		Summary:     "Get current user",
		Description: "Get information about the currently authenticated user",
		Tags:        []string{"Authentication"},
		Security: []map[string][]string{
			{"bearerAuth": {}},
		},
	}, h.GetCurrentUser)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: mount.OpIDPrefix + "update-current-user",
		Method:      http.MethodPatch,
		Path:        "/v1/auth" + mount.PathPrefix + "/me",
		Summary:     "Update current user preferences",
		Description: "Self-service preference update for the calling user. Currently exposes only the `language` field (BCP-47 tag, allowlisted to `en`/`it`); the response mirrors GET /me so the SPA can replace its cached user document with the response.",
		Tags:        []string{"Authentication", "Self-Service"},
		Security: []map[string][]string{
			{"bearerAuth": {}},
		},
	}, h.UpdateCurrentUser)
}

// writeRefreshErr writes the JSON error for a refresh-flow failure.
//
// Seven outcomes are deliberately distinct:
//   - 401 session_revoked — the row is valid but the session it belongs to
//     has been terminated (services.ErrRefreshSessionInactive). The same
//     code RequireAuth emits for the same fact; the cookie is cleared.
//   - 503 session_enforcement_unavailable — the cap could not be
//     evaluated or applied because storage failed. NOT a 401: reporting
//     an outage as an authentication failure would train clients to
//     discard a session that is still perfectly valid, and the caller may
//     retry once storage recovers.
//   - 503 refresh_lookup_unavailable — the rotation could not be
//     COMPLETED because infrastructure failed: the token store or the
//     user store was unreachable, signing failed, the rotating write
//     failed, or the picker in front of the rotation could not classify a
//     cookie candidate. Same 503 argument as its sibling above; a
//     separate code only so the failing subsystem is legible in a
//     support ticket.
//   - 409 refresh_rotation_raced — a sibling rotation won the CAS inside
//     RefreshRotationGrace against a healthy family, so the browser
//     already holds the successor cookie and one retry lands. Kept off
//     the 401 path, where every client reads the answer as a sign-out.
//   - 401 session_max_age_reached — the session hit its configured
//     maximum age and has been logged out. "Revoked" is inaccurate for a
//     session that simply aged out, and the distinction matters to
//     whoever reads the support ticket.
//   - 401 refresh_token_replay — reuse detected, family killed.
//   - 401 with no code — everything else, including a partially degraded
//     cap logout, which must not claim a completely recorded cap expiry.
func writeRefreshErr(w http.ResponseWriter, err error) {
	if errors.Is(err, services.ErrSessionEnforcementUnavailable) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": http.StatusServiceUnavailable,
			"title":  "Service Unavailable",
			"detail": "session enforcement is temporarily unavailable — please retry",
			"code":   "session_enforcement_unavailable",
		})
		return
	}

	if errors.Is(err, services.ErrRefreshLookupUnavailable) {
		// §4.9 / defect C: the rotation could not be COMPLETED because
		// infrastructure failed — inside the rotation, or in the picker that
		// classifies cookies in front of it. Distinct from
		// session_enforcement_unavailable so the failing subsystem is legible
		// in a support ticket; identical on the wire (503) so every existing
		// client already handles it.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": http.StatusServiceUnavailable,
			"title":  "Service Unavailable",
			"detail": "the refresh path is temporarily unavailable — please retry",
			"code":   "refresh_lookup_unavailable",
		})
		return
	}

	if errors.Is(err, services.ErrRefreshRotationRaced) {
		// A sibling tab won the rotation; the family is untouched and the
		// browser already holds the successor cookie. 409 keeps this off
		// the 401 path, where every client treats the answer as a sign-out.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": http.StatusConflict,
			"title":  "Conflict",
			"detail": "refresh token superseded by a concurrent rotation — retry",
			"code":   "refresh_rotation_raced",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	body := map[string]any{
		"status": http.StatusUnauthorized,
		"title":  "Unauthorized",
		"detail": "Invalid refresh token",
	}
	switch {
	case errors.Is(err, services.ErrSessionMaxAgeReached):
		body["code"] = "session_max_age_reached"
		body["detail"] = "session reached its maximum age — please sign in again"
	case errors.Is(err, services.ErrRefreshSessionInactive):
		// The same code RequireAuth emits for the same fact, so both SPAs'
		// terminal-401 handling already covers it. The cookie is cleared
		// by clearRefreshCookieOnTerminalRefreshErr: the session is gone.
		body["code"] = "session_revoked"
		body["detail"] = "this session has been revoked; please sign in again"
	case errors.Is(err, services.ErrRefreshTokenReplay):
		body["code"] = "refresh_token_replay"
		body["detail"] = "refresh token reuse detected — session revoked"
	}
	_ = json.NewEncoder(w).Encode(body)
}
