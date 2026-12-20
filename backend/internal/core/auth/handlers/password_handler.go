package handlers

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/internal/shared/jsonbody"
	"github.com/orkestra/backend/internal/shared/utils"
)

// PasswordAuthHandler wraps the PasswordAuthService with HTTP bindings.
type PasswordAuthHandler struct {
	svc          *services.PasswordAuthService
	cookieName   string
	cookieDomain string
	cookieSecure bool
}

func NewPasswordAuthHandler(svc *services.PasswordAuthService, cookieName, cookieDomain string, cookieSecure bool) *PasswordAuthHandler {
	if cookieName == "" {
		cookieName = "access_token"
	}
	return &PasswordAuthHandler{
		svc:          svc,
		cookieName:   cookieName,
		cookieDomain: cookieDomain,
		cookieSecure: cookieSecure,
	}
}

// --- Register ---

type RegisterRequest struct {
	Body struct {
		Email    string `json:"email" doc:"Email address" format:"email"`
		Password string `json:"password" doc:"New password (min 10 chars)"`
		FullName string `json:"fullName" doc:"Full name"`
	}
}

type RegisterResponse struct {
	Body struct {
		Success              bool   `json:"success"`
		UserUUID             string `json:"userUuid"`
		Message              string `json:"message"`
		RequiresVerification bool   `json:"requiresVerification"`
	}
}

func (h *PasswordAuthHandler) Register(ctx context.Context, req *RegisterRequest) (*RegisterResponse, error) {
	ip := clientIPFromCtx(ctx)
	user, err := h.svc.Register(ctx, services.RegisterInput{
		Email:    req.Body.Email,
		Password: req.Body.Password,
		FullName: req.Body.FullName,
		IP:       ip,
	})
	if err != nil {
		return nil, mapPasswordError(err)
	}
	resp := &RegisterResponse{}
	resp.Body.Success = true
	resp.Body.UserUUID = user.UUID
	resp.Body.RequiresVerification = !user.EmailVerified
	if user.EmailVerified {
		resp.Body.Message = "Account created. You can now sign in."
	} else {
		resp.Body.Message = "Account created. Please check your email to verify your address."
	}
	return resp, nil
}

// --- Login ---

type PasswordLoginRequest struct {
	Body struct {
		Email    string `json:"email" doc:"Email address" format:"email"`
		Password string `json:"password" doc:"Password"`
	}
}

type PasswordLoginResponse struct {
	SetCookie string `header:"Set-Cookie"`
	Body      struct {
		Success     bool        `json:"success"`
		AccessToken string      `json:"accessToken,omitempty"`
		TokenType   string      `json:"tokenType,omitempty"`
		ExpiresIn   int64       `json:"expiresIn,omitempty"`
		User        interface{} `json:"user,omitempty"`
		// MFA fields: when RequiresMFA is true, AccessToken is empty and the
		// client must call POST /v1/auth/mfa/login/verify (TOTP/backup code)
		// or POST /v1/auth/mfa/webauthn/login/{begin,finish} (passkey) with
		// MFAToken. WebAuthnAvailable lets the UI offer the passkey button.
		RequiresMFA           bool        `json:"requiresMfa,omitempty"`
		MFAToken              string      `json:"mfaToken,omitempty"`
		WebAuthnAvailable     bool        `json:"webauthnAvailable,omitempty"`
		MFAEnrollmentRequired bool        `json:"mfaEnrollmentRequired,omitempty"`
		MFAGraceExpiresAt     interface{} `json:"mfaGraceExpiresAt,omitempty"`
	}
}

func (h *PasswordAuthHandler) Login(ctx context.Context, req *PasswordLoginRequest) (*PasswordLoginResponse, error) {
	ip := clientIPFromCtx(ctx)
	tokens, err := h.svc.Login(ctx, services.LoginInput{
		Email:    req.Body.Email,
		Password: req.Body.Password,
		IP:       ip,
		Platform: "web",
	})
	if err != nil {
		return nil, mapPasswordError(err)
	}

	resp := &PasswordLoginResponse{}
	resp.Body.Success = true

	// Partial response — caller must complete MFA before receiving tokens.
	if tokens.RequiresMFA {
		resp.Body.RequiresMFA = true
		resp.Body.MFAToken = tokens.MFAToken
		resp.Body.WebAuthnAvailable = tokens.WebAuthnAvailable
		resp.Body.User = tokens.User
		return resp, nil
	}

	resp.SetCookie = buildRefreshCookie(h.cookieName, tokens.RefreshToken, h.cookieDomain, h.cookieSecure,
		int(h.svc.RefreshTokenTTL().Seconds()))
	resp.Body.AccessToken = tokens.AccessToken
	resp.Body.TokenType = tokens.TokenType
	resp.Body.ExpiresIn = tokens.ExpiresIn
	resp.Body.User = tokens.User
	if tokens.MFAEnrollmentRequired {
		resp.Body.MFAEnrollmentRequired = true
		resp.Body.MFAGraceExpiresAt = tokens.MFAGraceExpiresAt
	}
	return resp, nil
}

// --- Verify email ---

type VerifyEmailRequest struct {
	Body struct {
		Token string `json:"token" doc:"Verification token from email"`
	}
}

type VerifyEmailResponse struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

func (h *PasswordAuthHandler) VerifyEmail(ctx context.Context, req *VerifyEmailRequest) (*VerifyEmailResponse, error) {
	if err := h.svc.VerifyEmail(ctx, req.Body.Token); err != nil {
		return nil, huma.Error400BadRequest("Invalid or expired verification token")
	}
	resp := &VerifyEmailResponse{}
	resp.Body.Success = true
	resp.Body.Message = "Email verified. You can now sign in."
	return resp, nil
}

type ResendVerificationRequest struct {
	Body struct {
		Email string `json:"email" doc:"Email address" format:"email"`
	}
}

func (h *PasswordAuthHandler) ResendVerification(ctx context.Context, req *ResendVerificationRequest) (*VerifyEmailResponse, error) {
	ip := clientIPFromCtx(ctx)
	_ = h.svc.ResendVerification(ctx, req.Body.Email, ip)
	resp := &VerifyEmailResponse{}
	resp.Body.Success = true
	resp.Body.Message = "If an account with that email exists and is unverified, a new verification email has been sent."
	return resp, nil
}

// --- Forgot / reset password ---

type ForgotPasswordRequest struct {
	Body struct {
		Email string `json:"email" doc:"Email address" format:"email"`
	}
}

type ForgotPasswordResponse struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

func (h *PasswordAuthHandler) ForgotPassword(ctx context.Context, req *ForgotPasswordRequest) (*ForgotPasswordResponse, error) {
	ip := clientIPFromCtx(ctx)
	// Spec §4.3: this endpoint propagates ONLY the two per-surface policy
	// sentinels. They are decided before the user lookup, so neither can
	// carry account information. The service swallows every
	// account-specific outcome itself; enforcing the contract here as
	// well means a future service-side error cannot turn the generic body
	// into an enumeration oracle by answering differently for some
	// addresses — anything else falls through to the same success body
	// the pre-toggle handler always returned.
	if err := h.svc.ForgotPassword(ctx, req.Body.Email, ip); err != nil {
		if errors.Is(err, services.ErrPasswordLoginDisabled) ||
			errors.Is(err, services.ErrAuthPolicyUnavailable) {
			return nil, mapPasswordError(err)
		}
		// A bug or an infrastructure failure. Logged for an operator —
		// never with the address, which is the thing being protected.
		slog.Default().Warn("forgot password: unexpected service error, answering generically",
			slog.String("error", err.Error()))
	}
	resp := &ForgotPasswordResponse{}
	resp.Body.Success = true
	resp.Body.Message = "If an account with that email exists, a password reset email has been sent."
	return resp, nil
}

type ResetPasswordRequest struct {
	Body struct {
		Token       string `json:"token" doc:"Reset token from email"`
		NewPassword string `json:"newPassword" doc:"New password"`
	}
}

func (h *PasswordAuthHandler) ResetPassword(ctx context.Context, req *ResetPasswordRequest) (*ForgotPasswordResponse, error) {
	if err := h.svc.ResetPassword(ctx, req.Body.Token, req.Body.NewPassword); err != nil {
		return nil, mapPasswordError(err)
	}
	resp := &ForgotPasswordResponse{}
	resp.Body.Success = true
	resp.Body.Message = "Password updated. You can now sign in with your new password."
	return resp, nil
}

// AcceptInviteRequest is the redemption payload for the admin_invite
// flow — same shape as ResetPassword but a different purpose claim.
type AcceptInviteRequest struct {
	Body struct {
		Token       string `json:"token" doc:"Invite token from the admin invite email"`
		NewPassword string `json:"newPassword" doc:"Password the new user picks"`
	}
}

// AcceptInvite redeems an admin_invite email token: sets the user's
// password and marks the email verified in one step.
func (h *PasswordAuthHandler) AcceptInvite(ctx context.Context, req *AcceptInviteRequest) (*ForgotPasswordResponse, error) {
	if err := h.svc.ConsumeInvite(ctx, req.Body.Token, req.Body.NewPassword); err != nil {
		return nil, mapPasswordError(err)
	}
	resp := &ForgotPasswordResponse{}
	resp.Body.Success = true
	resp.Body.Message = "Welcome — your account is ready. You can now sign in."
	return resp, nil
}

// --- Add initial password (authenticated operator) ---

type SetInitialPasswordRequest struct {
	Body struct {
		NewPassword string `json:"newPassword" doc:"New password"`
	}
}

type SetInitialPasswordResponse struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

func (h *PasswordAuthHandler) SetInitialPassword(ctx context.Context, req *SetInitialPasswordRequest) (*SetInitialPasswordResponse, error) {
	userUUID, _ := ctx.Value("userUUID").(string)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.svc.SetInitialPassword(ctx, services.SetInitialPasswordInput{
		UserUUID: userUUID, CurrentSID: currentSessionID(ctx), New: req.Body.NewPassword,
	}); err != nil {
		return nil, mapPasswordError(err)
	}
	resp := &SetInitialPasswordResponse{}
	resp.Body.Success = true
	resp.Body.Message = "Password sign-in added."
	return resp, nil
}

// RegisterInitialPasswordRoute is deliberately separate from the tier-mountable
// protected routes: initial password enrollment serves operators only.
func (h *PasswordAuthHandler) RegisterInitialPasswordRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "operator-password-set-initial",
		Method:      http.MethodPost,
		Path:        "/v1/auth/operator/me/password",
		Summary:     "Add password sign-in to the current operator account",
		Tags:        []string{"Authentication", "Self-Service"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.SetInitialPassword)
}

// --- Change password (authenticated) ---

type ChangePasswordRequest struct {
	Body struct {
		CurrentPassword string `json:"currentPassword" doc:"Current password"`
		NewPassword     string `json:"newPassword" doc:"New password"`
	}
}

func (h *PasswordAuthHandler) ChangePassword(ctx context.Context, req *ChangePasswordRequest) (*ForgotPasswordResponse, error) {
	userUUID, _ := ctx.Value("userUUID").(string)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.svc.ChangePassword(ctx, services.ChangePasswordInput{
		UserUUID:   userUUID,
		CurrentSID: currentSessionID(ctx),
		Current:    req.Body.CurrentPassword,
		New:        req.Body.NewPassword,
		IP:         clientIPFromCtx(ctx),
	}); err != nil {
		return nil, mapPasswordError(err)
	}
	// Session eviction lives in the service (see
	// revokeSessionsAfterCredentialChange): it signs out every OTHER
	// device and keeps the caller's own session, still gated on the
	// revokeSessionsOnPasswordChange policy. This handler used to do the
	// exact inverse — revoke the caller's own sid and leave every other
	// device running — so nothing is left to do here.
	resp := &ForgotPasswordResponse{}
	resp.Body.Success = true
	resp.Body.Message = "Password updated."
	return resp, nil
}

// --- Password confirm (reauth for users without MFA) ---

type PasswordConfirmRequest struct {
	Body struct {
		Password string `json:"password" doc:"Current password"`
	}
}

type PasswordConfirmResponse struct {
	Body struct {
		Success     bool   `json:"success"`
		AccessToken string `json:"accessToken"`
		TokenType   string `json:"tokenType"`
		ExpiresIn   int64  `json:"expiresIn"`
	}
}

// PasswordConfirm mints a stepped-up access token after re-verifying
// the caller's password. Used as the fallback step-up path for users
// who have no MFA factor enrolled — they hit
// password_confirm_required from the gate, submit their password
// here, and the resulting token (amr += "reauth", last_otp_at = now)
// satisfies RequireStepUp on the replay.
//
// Routes that mount this handler must apply RequireGlobal() but NOT
// RequireStepUp() — the endpoint is the bypass, gating it on the same
// freshness check would create a chicken-and-egg loop.
func (h *PasswordAuthHandler) PasswordConfirm(ctx context.Context, req *PasswordConfirmRequest) (*PasswordConfirmResponse, error) {
	userUUID, _ := ctx.Value("userUUID").(string)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if req.Body.Password == "" {
		return nil, huma.Error400BadRequest("password is required")
	}
	priorAMR := priorAMRFromCtx(ctx)
	device, security, ok := currentSessionSecurity(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	res, err := h.svc.ConfirmPasswordWithSecurity(ctx, userUUID, req.Body.Password, priorAMR, device, security)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrInvalidCredentials):
			// A VERDICT 401 on a route the console calls with a live
			// bearer, so it names itself — see the block comment above
			// AuthInvalidCredentials in internal/shared/errcode/codes.go.
			return nil, errcode.Unauthorized(errcode.AuthInvalidCredentials, "Invalid password")
		case errors.Is(err, services.ErrPasswordConfirmUnavailable):
			return nil, errcode.Conflict(errcode.AuthPasswordConfirmUnavailable,
				"This account cannot reconfirm with a password — use MFA or reauthenticate via OAuth.")
		}
		return nil, mapPasswordError(err)
	}
	resp := &PasswordConfirmResponse{}
	resp.Body.Success = true
	resp.Body.AccessToken = res.AccessToken
	resp.Body.TokenType = res.TokenType
	resp.Body.ExpiresIn = res.ExpiresIn
	return resp, nil
}

// priorAMRFromCtx pulls the caller's existing AMR off the JWT claims so
// ConfirmPassword can build amr ∪ {"reauth"}. Empty slice when the token
// has no amr (legacy dev tokens) — the service then defaults to ["pwd"].
//
// The epoch-governed markers are stripped first, and that is load-bearing
// rather than defensive. This endpoint mints under the user's CURRENT
// epoch with last_otp_at=now, so carrying a marker forward from the raw
// claim would launder authority a removed factor no longer backs:
//
//	amr ["pwd","otp"] mfae 3 → user self-removes their factor (epoch → 4;
//	D16 spares the caller's own session) → the next request correctly
//	loses "otp" → one password reconfirm returns ["pwd","otp","reauth"] at
//	mfae 4, which passes RequireMFA, RequireStepUp, the enrolment gate,
//	Cedar's principal.mfa_enrolled and the personal-tenant impersonation
//	bypass. That falsifies D16's headline property on the self-removal
//	path.
//
// ConfirmPassword's own refusal does not cover it: it refuses callers with
// an enrolled factor, and by this point the factor has just been deleted.
// Stripping is independently correct anyway — a reauth token is minted
// only for callers who hold no second factor, so it has no business
// carrying a second-factor marker whatever the epoch says.
func priorAMRFromCtx(ctx context.Context) []string {
	if claims, ok := ctx.Value("claims").(*authModels.JWTClaims); ok && claims != nil {
		return authModels.WithoutEpochBoundAMR(claims.AMR)
	}
	return nil
}

func currentSessionIdentity(ctx context.Context) (string, string, bool) {
	device, security, ok := currentSessionSecurity(ctx)
	if !ok {
		return "", "", false
	}
	return security.SessionID, device.DeviceID, true
}

func currentSessionSecurity(ctx context.Context) (*authModels.DeviceInfo, *authModels.SecurityContext, bool) {
	claims, ok := ctx.Value("claims").(*authModels.JWTClaims)
	if !ok || claims == nil || claims.SessionID == "" {
		return nil, nil, false
	}
	ip := clientIPFromCtx(ctx)
	if ip == "" {
		ip = claims.IPAddress
	}
	return &authModels.DeviceInfo{
		DeviceID:    claims.DeviceID,
		Fingerprint: claims.Fingerprint,
	}, &authModels.SecurityContext{
		SessionID:   claims.SessionID,
		IPAddress:   ip,
		RiskScore:   claims.RiskScore,
		Fingerprint: claims.Fingerprint,
		Timestamp:   time.Now(),
		// Carried from the caller's token. Every re-mint fed by this
		// seam — the MFA step-up, the passkey step-up and the
		// password reconfirm — proves a factor against an EXISTING
		// session; none of them creates one, so none may re-stamp
		// auth_time.
		AuthTime: claims.AuthTime,
	}, true
}

// --- helpers ---

// expiresInOf reports a freshly minted access token's remaining life in
// seconds, read from its own exp claim: a re-mint may carry a lifetime
// other than the configured default (a PIN session's). Falls back to
// fallback when the token cannot be read back.
func expiresInOf(jwt services.JWTService, token string, fallback time.Duration) int64 {
	if claims, err := jwt.ValidateAccessToken(token); err == nil && claims.ExpiresAt > 0 {
		if d := time.Until(time.Unix(claims.ExpiresAt, 0)); d > 0 {
			return int64(d.Round(time.Second).Seconds())
		}
	}
	return int64(fallback.Seconds())
}

func clientIPFromCtx(ctx context.Context) string {
	if r, ok := ctx.Value("http_request").(*http.Request); ok && r != nil {
		return utils.GetClientIP(r)
	}
	return ""
}

// lockoutRetryAfterFallback is what a lockout answers when the caller
// could not supply a window remainder — the counter was unavailable and
// the durable rule fired, or the sentinel arrived through a path that
// does not carry a verdict. One minute is short enough to be a real
// retry hint and long enough not to be an invitation to hot-loop.
const lockoutRetryAfterFallback = time.Minute

// lockoutError renders the single 429 answer every attempt-counter and
// durable-lock branch returns. retryAfter is rounded UP to whole
// seconds and floored at 1: a "Retry-After: 0" is worse than none.
func lockoutError(retryAfter time.Duration) error {
	if retryAfter <= 0 {
		retryAfter = lockoutRetryAfterFallback
	}
	secs := int(math.Ceil(retryAfter.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return errcode.TooManyRequests(errcode.AuthTooManyAttempts,
		"Too many failed attempts. Please try again later.").
		WithHeader("Retry-After", strconv.Itoa(secs))
}

// buildRefreshCookie assembles a Set-Cookie header value for the refresh
// token cookie with secure defaults.
// maxAgeSeconds must be the refresh token's own TTL — see
// refreshCookieMaxAge. A cookie that outlives its token strands the
// browser with a dead credential; one that dies first logs the user out
// early.
func buildRefreshCookie(name, value, domain string, secure bool, maxAgeSeconds int) string {
	maxAge := maxAgeSeconds
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Domain:   domain,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
	return c.String()
}

func mapPasswordError(err error) error {
	switch {
	case errors.Is(err, services.ErrPasswordAlreadySet):
		return errcode.Conflict(errcode.AuthPasswordAlreadySet,
			"This account already has a password. Use change password instead.")
	case errors.Is(err, services.ErrInitialPasswordUnavailable):
		return errcode.ServiceUnavailable(errcode.AuthUnavailable,
			"Password enrollment is temporarily unavailable; try again shortly.")
	// A VERDICT 401 — it names itself for the same reason the MFA and
	// passkey verdicts do (errcode/codes.go, AuthInvalidCredentials). The
	// detail stays the one neutral sentence both the unknown-address and
	// the wrong-password branch answer with, and so does the code: one
	// situation, one identity, no existence oracle. Reached from `Login`
	// (a public route the console excludes from that arm anyway) and from
	// `change-password`, which is the one that was rotating.
	case errors.Is(err, services.ErrInvalidCredentials):
		return errcode.Unauthorized(errcode.AuthInvalidCredentials, "Invalid email or password")
	case errors.Is(err, services.ErrEmailNotVerified):
		return errcode.Forbidden(errcode.AuthEmailNotVerified,
			"Email address not verified. Please check your inbox for the verification email.")
	case errors.Is(err, services.ErrAccountLocked):
		return lockoutError(services.RetryAfterFor(err))
	case errors.Is(err, services.ErrUserInactive):
		return huma.Error403Forbidden("Account is not active")
	case errors.Is(err, services.ErrPasswordReused):
		return huma.Error400BadRequest("New password must differ from the current one")
	case errors.Is(err, services.ErrNotificationDown):
		return huma.Error503ServiceUnavailable("Email delivery is not configured — signups are temporarily unavailable. Please contact an administrator.")
	case errors.Is(err, services.ErrMFAEnrollmentRequired):
		return huma.Error403Forbidden("MFA enrollment required — the grace period for this account has expired. Please complete MFA setup via an admin before signing in.")
	// Spec §4.3 D19. The code is the middleware's own unprefixed
	// `mfa_enrollment_required` envelope code, NOT an errcode const
	// (ruling R8): `internal/shared/errcode/codes.go` is the
	// `<module>.<situation>` namespace pinned by an AST golden, and this
	// value belongs to a different vocabulary — the one
	// AuthMiddleware.sendMFAEnrollmentRequired already emits, which both
	// SPAs already switch on. One situation, one code, whether the caller
	// meets it at the gate or at this endpoint.
	case errors.Is(err, services.ErrPasswordConfirmEnrollmentRequired):
		return errcode.Forbidden("mfa_enrollment_required",
			"Your role requires a second factor; enroll one before performing this action.")
	case errors.Is(err, services.ErrRegistrationDisabled):
		return errcode.Forbidden(errcode.AuthRegistrationDisabled,
			"Self-service registration is disabled for this surface. Contact an administrator.")
	case errors.Is(err, services.ErrEmailDomainNotAllowed):
		return errcode.Forbidden(errcode.AuthEmailDomainNotAllowed,
			"Registrations from this email domain are not allowed.")
	case errors.Is(err, services.ErrLoginDisabled):
		return errcode.Forbidden(errcode.AuthLoginDisabled,
			"Login is temporarily disabled for this surface. Contact an administrator.")
	case errors.Is(err, services.ErrPasswordLoginDisabled):
		return errcode.Forbidden(errcode.AuthPasswordLoginDisabled,
			"Email/password sign-in is disabled on this surface. Use a configured sign-in provider, or contact an administrator.")
	case errors.Is(err, services.ErrAuthPolicyUnavailable):
		return errcode.ServiceUnavailable(errcode.AuthPolicyUnavailable,
			"Sign-in policy is temporarily unavailable; try again shortly.")
	case errors.Is(err, services.ErrCountryBlocked):
		return errcode.Forbidden(errcode.AuthCountryBlocked,
			"Access from your country is not permitted.")
	// Each password-policy sentinel already carries a hand-written,
	// human-safe sentence (services/password_service.go) — the case is
	// unrolled per-error rather than sharing err.Error() so the client
	// keeps that specific, actionable reason without the response
	// depending on how the sentinel's wording evolves upstream.
	case errors.Is(err, services.ErrPasswordTooShort):
		return huma.Error400BadRequest("Password is shorter than the configured minimum.")
	case errors.Is(err, services.ErrPasswordTooLong):
		return huma.Error400BadRequest("Password is longer than the configured maximum.")
	case errors.Is(err, services.ErrPasswordContainsEmail):
		return huma.Error400BadRequest("Password must not contain your email.")
	case errors.Is(err, services.ErrPasswordBreached):
		return huma.Error400BadRequest("Password has appeared in a known data breach.")
	case errors.Is(err, services.ErrPasswordMissingUpper):
		return huma.Error400BadRequest("Password must contain an uppercase letter.")
	case errors.Is(err, services.ErrPasswordMissingLower):
		return huma.Error400BadRequest("Password must contain a lowercase letter.")
	case errors.Is(err, services.ErrPasswordMissingDigit):
		return huma.Error400BadRequest("Password must contain a digit.")
	case errors.Is(err, services.ErrPasswordMissingSymbol):
		return huma.Error400BadRequest("Password must contain a symbol.")
	case errors.Is(err, services.ErrJWTKeysNotLoaded):
		return errcode.ServiceUnavailable(errcode.AuthJWTNotConfigured,
			"Sign-in is unavailable: the server cannot read its signing keys. An administrator must restore them.")
	default:
		slog.Default().Error("unmapped password auth error", slog.String("error", err.Error()))
		return errcode.Internal(errcode.AuthUnavailable,
			"Sign-in failed for an unexpected reason. The failure has been logged for an administrator.")
	}
}

// RegisterPublicRoutes registers the endpoints that don't require auth.
// mount controls the path + operation-ID prefix; LegacyMount preserves
// the pre-PR-D /v1/auth/... layout while OperatorMount/ClientMount mount
// the same handlers under /v1/auth/operator/... and /v1/auth/client/...
// for the ADR-0003 audience-split surfaces.
func (h *PasswordAuthHandler) RegisterPublicRoutes(api huma.API, mount RouteMount) {
	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-register",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/register",
		Summary:     "Register a new account with email and password",
		Tags:        []string{"Authentication"},
	}, h.Register)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-login",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/login",
		Summary:     "Log in with email and password",
		Tags:        []string{"Authentication"},
		Middlewares: huma.Middlewares{jsonbody.Require(api)}, // refresh cookie set from the body: JSON only (ADR-0025)
	}, h.Login)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-verify-email",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/verify-email",
		Summary:     "Verify an email address with a token",
		Tags:        []string{"Authentication"},
	}, h.VerifyEmail)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-resend-verification",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/verify-email/resend",
		Summary:     "Resend email verification",
		Tags:        []string{"Authentication"},
	}, h.ResendVerification)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-forgot",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/forgot-password",
		Summary:     "Request a password reset email",
		Tags:        []string{"Authentication"},
	}, h.ForgotPassword)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-reset",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/reset-password",
		Summary:     "Reset a password with a token",
		Tags:        []string{"Authentication"},
	}, h.ResetPassword)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-accept-invite",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/accept-invite",
		Summary:     "Redeem an admin invite token: set password + verify email",
		Tags:        []string{"Authentication"},
	}, h.AcceptInvite)
}

// RegisterProtectedRoutes registers the change-password endpoint and the
// password-confirm reauth endpoint. Both routes assume RequireGlobal() —
// password-confirm explicitly does NOT take RequireStepUp() because it's
// the bypass path for users who can't satisfy step-up via MFA.
func (h *PasswordAuthHandler) RegisterProtectedRoutes(api huma.API, mount RouteMount) {
	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-change",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/change-password",
		Summary:     "Change the current user's password",
		Tags:        []string{"Authentication"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.ChangePassword)

	huma.Register(api, huma.Operation{
		OperationID: mount.OpIDPrefix + "password-confirm",
		Method:      http.MethodPost,
		Path:        "/v1/auth" + mount.PathPrefix + "/me/password-confirm",
		Summary:     "Reconfirm password to satisfy step-up when no MFA factor is enrolled",
		Description: "Returns a fresh access token with amr += \"reauth\" so the next destructive request passes RequireStepUp. Refuses with 409 auth.password_confirm_unavailable when the user has any MFA factor or no password.",
		Tags:        []string{"Authentication", "Self-Service"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.PasswordConfirm)
}
