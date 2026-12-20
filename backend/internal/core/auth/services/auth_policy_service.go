package services

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/internal/shared/utils"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// Defaults applied when the corresponding ConfigSchema key is unset
// or invalid. These match the values that were hardcoded before the
// admin-managed Login & Sessions tab was introduced.
const (
	defaultLockoutThreshold = 5
	defaultLockoutDuration  = 15 * time.Minute
	// The IP pair is deliberately an order of magnitude looser than the
	// account pair. An egress address is not an account: one corporate
	// NAT or VPN carries hundreds of people, so the address threshold
	// exists to catch a stuffing run, not ordinary user error.
	defaultIPLockoutThreshold    = 100
	defaultIPLockoutDuration     = 15 * time.Minute
	defaultPasswordMinLength     = 10
	defaultPasswordMaxLength     = 128
	defaultBreachedPasswordCheck = true
	// defaultAccessTokenTTL is the shared 15-minute fallback for the
	// access-token lifetime. AuthPolicyService.AccessTokenTTL does NOT
	// use it — an unset admin value reports 0 so the env level can be
	// consulted (ADR-0017 D5). The guard that actually applies this
	// default lives in NewJWTService, which is the level "unset all
	// the way down" bottoms out at.
	defaultAccessTokenTTL = 15 * time.Minute
	// Phase 3.1 default — matches the pre-policy hardcoded behaviour so
	// a deployment without the policy key set keeps minting tokens with
	// the reset-token TTL PasswordAuthService always used.
	defaultPasswordResetTokenTTL = 30 * time.Minute
)

// ErrAuthPolicyUnavailable is returned by every STRICT policy accessor when
// the answer cannot be established: nil service, nil reader, missing auth
// document, repository failure, or a present value that is not a canonical
// boolean. Callers map it to 503 auth.policy_unavailable and never
// substitute a default — an outage must not re-enable anything.
//
// It IS iface.ErrAuthPolicyUnavailable: the admin send-password-reset twin
// in the user module matches the sentinel across the module boundary with
// errors.Is, so both packages must share one identity.
var ErrAuthPolicyUnavailable = iface.ErrAuthPolicyUnavailable

// StrictBool accepts only canonical, case-insensitive "true" / "false" after
// trimming. It deliberately does NOT accept readBool's "1"/"yes": an
// out-of-band "treu" or "" must surface as an error, never as a default.
// Exported because the auth module's snapshot validator implements the
// §4.4 invariant with the same parser the runtime accessors use.
func StrictBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("not a canonical boolean")
}

// providerToggleKey maps (audience, provider) to the schema key of the
// per-surface enable toggle. Unknown provider names resolve to nothing —
// admin-managed lookups never fall through to "allow" for a typo.
func providerToggleKey(audience PolicyAudience, provider string) (string, bool) {
	suffix := "Admin"
	if audience == PolicyAudienceClient {
		suffix = "Client"
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "google":
		return "googleEnabled" + suffix, true
	case "apple":
		return "appleEnabled" + suffix, true
	case "github":
		return "githubEnabled" + suffix, true
	case "discord":
		return "discordEnabled" + suffix, true
	}
	return "", false
}

// PolicyAudience names the surface a policy lookup is being performed for.
// "operator" applies to /v1/auth/operator/* (Tier-1 console), "client" to
// /v1/auth/client/* (Tier-2 client SPA / API). The two surfaces share the
// same auth module config document but each schema key has an Admin/Client
// suffix so a single ConfigService read resolves the right value.
type PolicyAudience string

const (
	PolicyAudienceOperator PolicyAudience = "operator"
	PolicyAudienceClient   PolicyAudience = "client"
)

// configValueReader is the slice of ModuleConfigService the policy
// service depends on. Defined as an interface so tests can stub it
// without standing up Mongo+Redis.
type configValueReader interface {
	GetValue(ctx context.Context, moduleName, key string) string
	// GetRawValue reports the stored value together with whether the key
	// is present at all, WITHOUT GetValue's empty-means-absent collapse.
	// SessionAbsoluteTTL needs this: an operator clearing the field must
	// disable the cap, and GetValue cannot distinguish that from the key
	// never having been set. See module.ModuleConfigService.GetRawValue.
	//
	// The error is separate from the presence flag on purpose. Collapsing
	// a failed read into "absent" would make SessionAbsoluteTTL answer
	// with its 30-day default during a module_configs outage, re-enabling
	// a cap the operator had disabled and signing out every session older
	// than 30 days that refreshed in that window.
	GetRawValue(ctx context.Context, moduleName, key string) (string, bool, error)
	// GetRawValueRequiredModule is GetRawValue for a module whose document
	// must exist: a missing document is the ERROR outcome
	// (module.ErrRequiredConfigMissing), never "absent". The strict
	// accessors below read through it so an outage can never be mistaken
	// for "the operator said nothing here".
	GetRawValueRequiredModule(ctx context.Context, moduleName, key string) (string, bool, error)
}

// AuthPolicyService resolves admin-managed authentication policy at
// request time from the auth module's config document. Reads go through
// ModuleConfigService's Redis cache (30s TTL), so calling this on every
// signup is cheap.
//
// A nil receiver — or a non-nil service with a nil reader — is valid, and
// the two accessor families answer it differently:
//
//   - PERMISSIVE (the majority): RegistrationAllowed, LoginAllowed,
//     AllowedEmailDomains/EmailDomainAllowed, the lockout / TTL / MFA /
//     grace / password-policy / recovery-code readers, the notification
//     and IP/geo lists, OAuthProviderEnabled, OAuthAllowSignup,
//     RevokeSessionsOnPasswordChange, InactiveAccountAutoDisableDays,
//     DefaultClientRole … — each returns its schema default, preserving
//     pre-policy behaviour for consumers not yet wired to the service.
//   - STRICT (spec §4.4): PasswordLoginEnabled, PasswordLoginDecision,
//     PasswordReauthAllowed and OAuthAutoLinkByEmailEnabled — each
//     returns an error wrapping ErrAuthPolicyUnavailable instead.
//     Callers map it to 503 auth.policy_unavailable and never substitute
//     a default: missing wiring is an outage, and an outage must not
//     re-enable a method the operator turned off.
//
// SessionAbsoluteTTL (session_cap.go) is a third shape: it defaults on a
// nil receiver but fails closed with ErrSessionEnforcementUnavailable
// when the read itself fails (ADR-0017 D1).
type AuthPolicyService struct {
	cs configValueReader
	// operatorBreakGlass mirrors AUTH_OPERATOR_PASSWORD_LOGIN_BREAK_GLASS,
	// read once at boot and handed here by auth module Init. Consulted
	// ONLY by PasswordLoginDecision (operator audience) and, as a display
	// flag, by the operator /policy endpoint. Never by PasswordLoginEnabled.
	operatorBreakGlass bool
}

// NewAuthPolicyService binds the service to the live ConfigService.
// Passing nil is supported: the permissive accessors then fall through to
// their schema defaults (matching pre-policy behaviour), while the strict
// accessors listed on the type above answer ErrAuthPolicyUnavailable — a
// policy service without a reader can never allow a password sign-in.
func NewAuthPolicyService(cs *module.ModuleConfigService) *AuthPolicyService {
	if cs == nil {
		return &AuthPolicyService{}
	}
	return &AuthPolicyService{cs: cs}
}

// NewAuthPolicyServiceForTest builds a policy service over a fixed value
// map with GetRawValue semantics (absent key = absent; present empty =
// present). For consumer-package tests only — production wiring uses
// NewAuthPolicyService(*module.ModuleConfigService).
func NewAuthPolicyServiceForTest(values map[string]string) *AuthPolicyService {
	return &AuthPolicyService{cs: fixedValueReader{values: values}}
}

// NewAuthPolicyServiceForTestErr builds a policy service whose reads all
// fail with err — the "module_configs unreachable" fixture.
func NewAuthPolicyServiceForTestErr(err error) *AuthPolicyService {
	return &AuthPolicyService{cs: fixedValueReader{err: err}}
}

// fixedValueReader is the minimal configValueReader behind the ForTest
// constructors. A missing document is modelled only through err — a nil
// map simply has every key absent (= legacy defaults).
type fixedValueReader struct {
	values map[string]string
	err    error
}

func (r fixedValueReader) GetValue(_ context.Context, _, key string) string { return r.values[key] }
func (r fixedValueReader) GetRawValue(_ context.Context, _, key string) (string, bool, error) {
	if r.err != nil {
		return "", false, r.err
	}
	v, ok := r.values[key]
	return v, ok, nil
}
func (r fixedValueReader) GetRawValueRequiredModule(ctx context.Context, moduleName, key string) (string, bool, error) {
	return r.GetRawValue(ctx, moduleName, key)
}

// RegistrationAllowed reports whether self-service signup is currently
// enabled for the given audience. Defaults to true when the value is
// unset so existing deployments preserve current behaviour after the
// schema migration.
func (s *AuthPolicyService) RegistrationAllowed(ctx context.Context, audience PolicyAudience) bool {
	if s == nil || s.cs == nil {
		return true
	}
	key := "registrationEnabledAdmin"
	if audience == PolicyAudienceClient {
		key = "registrationEnabledClient"
	}
	v := s.cs.GetValue(ctx, "auth", key)
	if v == "" {
		return true
	}
	return v == "true" || v == "1" || v == "yes"
}

// AllowedEmailDomains returns the lowercased domain allowlist for the
// audience, or an empty slice when the allowlist is not configured (any
// domain accepted). Domains are returned without leading dots.
func (s *AuthPolicyService) AllowedEmailDomains(ctx context.Context, audience PolicyAudience) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	key := "allowedEmailDomainsAdmin"
	if audience == PolicyAudienceClient {
		key = "allowedEmailDomainsClient"
	}
	raw := s.cs.GetValue(ctx, "auth", key)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		d := strings.ToLower(strings.TrimSpace(p))
		d = strings.TrimPrefix(d, ".")
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// EmailDomainAllowed checks an email's domain against the audience's
// allowlist. Returns true when the allowlist is empty (any domain) or
// when the email's domain matches one of the configured entries.
// Subdomain matches are exact — "sub.example.com" does not match an
// "example.com" entry — so operators add every accepted host explicitly.
func (s *AuthPolicyService) EmailDomainAllowed(ctx context.Context, audience PolicyAudience, email string) bool {
	allow := s.AllowedEmailDomains(ctx, audience)
	if len(allow) == 0 {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := strings.ToLower(email[at+1:])
	for _, d := range allow {
		if d == domain {
			return true
		}
	}
	return false
}

// LoginAllowed reports whether interactive login is currently enabled
// for the given audience. Defaults to true when unset so existing
// deployments preserve current behaviour after the schema migration.
func (s *AuthPolicyService) LoginAllowed(ctx context.Context, audience PolicyAudience) bool {
	if s == nil || s.cs == nil {
		return true
	}
	key := "loginEnabledAdmin"
	if audience == PolicyAudienceClient {
		key = "loginEnabledClient"
	}
	v := s.cs.GetValue(ctx, "auth", key)
	if v == "" {
		return true
	}
	return v == "true" || v == "1" || v == "yes"
}

// LockoutThreshold returns the number of failed login attempts (per
// IP and per email) before lockout kicks in. Falls back to 5 when
// unset or invalid.
func (s *AuthPolicyService) LockoutThreshold(ctx context.Context) int {
	if s == nil || s.cs == nil {
		return defaultLockoutThreshold
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "accountLockoutThreshold"))
	if v == "" {
		return defaultLockoutThreshold
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return defaultLockoutThreshold
	}
	return n
}

// AccessTokenTTL returns the admin-managed access-token lifetime, or 0
// when the value is absent. Zero means UNSET, not "use the default":
// jwtService.accessTokenLifetime falls through to the env-derived
// s.accessExpiry on zero, which is the documented
// `admin → JWT_ACCESS_TOKEN_EXPIRY → 15m` chain. Substituting the 15m
// default here is what made the middle level unreachable. The 15m guard
// lives in NewJWTService, which is the level that owns it. ADR-0017 D5.
func (s *AuthPolicyService) AccessTokenTTL(ctx context.Context) time.Duration {
	if s == nil || s.cs == nil {
		return 0
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "accessTokenTTL"))
	if v == "" {
		return 0
	}
	return clampPersistedDuration(v, 0, MinAccessTokenTTL, MaxAccessTokenTTL, "accessTokenTTL", slogDefault())
}

// MFAMethodsAllowed returns the set of MFA factor types the admin
// allows for enrollment. Returns an empty slice when no restriction is
// configured — the caller treats that as "all methods allowed", which
// matches the pre-Phase-3.6 behaviour. Values are normalised to
// lowercase ASCII so a misedit ("TOTP") still matches. Unknown values
// are filtered out at read time so a misedit can't enable an
// nonexistent factor. Phase 3.6 of the auth-policy roadmap.
func (s *AuthPolicyService) MFAMethodsAllowed(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	raw := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "mfaMethods"))
	if raw == "" {
		return nil
	}
	known := map[string]struct{}{
		"totp":         {},
		"webauthn":     {},
		"backup_codes": {},
	}
	seen := make(map[string]struct{}, 3)
	out := make([]string, 0, 3)
	for _, p := range strings.Split(raw, ",") {
		v := strings.ToLower(strings.TrimSpace(p))
		if v == "" {
			continue
		}
		if _, ok := known[v]; !ok {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MFAMethodAllowed is the friendlier check the enroll paths use. Returns
// true when `method` is one of the configured types OR when no
// restriction is set (the unconfigured default is "all methods allowed").
// `method` is matched lowercased.
func (s *AuthPolicyService) MFAMethodAllowed(ctx context.Context, method string) bool {
	allowed := s.MFAMethodsAllowed(ctx)
	if len(allowed) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(method))
	for _, a := range allowed {
		if a == target {
			return true
		}
	}
	return false
}

// PasswordResetTokenTTL returns the admin-managed lifetime of the
// reset-password email token. Empty means "use the 30m default"; a
// persisted out-of-range or unparsable value is clamped and warned
// rather than rejected, so old data cannot make the admin UI unusable.
func (s *AuthPolicyService) PasswordResetTokenTTL(ctx context.Context) time.Duration {
	if s == nil || s.cs == nil {
		return defaultPasswordResetTokenTTL
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "passwordResetTokenTTL"))
	if v == "" {
		return defaultPasswordResetTokenTTL
	}
	return clampPersistedDuration(v, defaultPasswordResetTokenTTL, MinPasswordResetTokenTTL, MaxPasswordResetTokenTTL, "passwordResetTokenTTL", slogDefault())
}

// LockoutDuration returns how long an IP/email stays locked after
// exceeding the threshold. Falls back to 15m when unset or invalid.
func (s *AuthPolicyService) LockoutDuration(ctx context.Context) time.Duration {
	if s == nil || s.cs == nil {
		return defaultLockoutDuration
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "accountLockoutDuration"))
	if v == "" {
		return defaultLockoutDuration
	}
	d, ok := utils.ParseDuration(v)
	if !ok || d <= 0 {
		return defaultLockoutDuration
	}
	return d
}

// IPLockoutThreshold returns the number of failed attempts from one
// source address before that address is locked. Falls back to 100 when
// unset or invalid. Enforced >= LockoutThreshold at config-write time
// (config_validation.go): an IP lock tighter than the account lock turns
// a shared address into the account's existence oracle.
func (s *AuthPolicyService) IPLockoutThreshold(ctx context.Context) int {
	if s == nil || s.cs == nil {
		return defaultIPLockoutThreshold
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "ipLockoutThreshold"))
	if v == "" {
		return defaultIPLockoutThreshold
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return defaultIPLockoutThreshold
	}
	return n
}

// IPLockoutDuration returns how long a source address stays locked.
// Falls back to 15m when unset or invalid.
func (s *AuthPolicyService) IPLockoutDuration(ctx context.Context) time.Duration {
	if s == nil || s.cs == nil {
		return defaultIPLockoutDuration
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "ipLockoutDuration"))
	if v == "" {
		return defaultIPLockoutDuration
	}
	d, ok := utils.ParseDuration(v)
	if !ok || d <= 0 {
		return defaultIPLockoutDuration
	}
	return d
}

// PasswordPolicy is the materialised view of the password-policy
// config keys. Resolved once per ValidatePolicy call so a single
// request reads consistent values across the length and complexity
// checks even if an admin edits the document mid-flight.
type PasswordPolicy struct {
	MinLength             int
	MaxLength             int
	RequireUpper          bool
	RequireLower          bool
	RequireDigit          bool
	RequireSymbol         bool
	BreachedPasswordCheck bool
}

// PasswordPolicy returns the live password policy. Falls back to the
// pre-policy hardcoded defaults when the service is nil or the
// underlying ConfigService is missing — preserving today's behaviour
// for any consumer that hasn't been wired to the policy yet.
func (s *AuthPolicyService) PasswordPolicy(ctx context.Context) PasswordPolicy {
	pp := PasswordPolicy{
		MinLength:             defaultPasswordMinLength,
		MaxLength:             defaultPasswordMaxLength,
		BreachedPasswordCheck: defaultBreachedPasswordCheck,
	}
	if s == nil || s.cs == nil {
		return pp
	}
	if v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "passwordMinLength")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			pp.MinLength = n
		}
	}
	if v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "passwordMaxLength")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			pp.MaxLength = n
		}
	}
	// Defensive ordering — a malformed pair where min > max would let
	// every password fail length validation. Swap so callers always
	// see a usable range.
	if pp.MinLength > pp.MaxLength {
		pp.MinLength, pp.MaxLength = pp.MaxLength, pp.MinLength
	}
	pp.RequireUpper = readBool(s.cs.GetValue(ctx, "auth", "passwordRequireUpper"), false)
	pp.RequireLower = readBool(s.cs.GetValue(ctx, "auth", "passwordRequireLower"), false)
	pp.RequireDigit = readBool(s.cs.GetValue(ctx, "auth", "passwordRequireDigit"), false)
	pp.RequireSymbol = readBool(s.cs.GetValue(ctx, "auth", "passwordRequireSymbol"), false)
	pp.BreachedPasswordCheck = readBool(s.cs.GetValue(ctx, "auth", "breachedPasswordCheck"), defaultBreachedPasswordCheck)
	return pp
}

// readBool parses a config string the same way RegistrationAllowed/
// LoginAllowed do, with an explicit default for unset/empty values.
func readBool(v string, def bool) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return def
	}
	switch v {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	}
	return def
}

// MFAEnabled reports whether the master MFA switch is on. Defaults to
// true when unset so existing deployments preserve behaviour after the
// schema migration. The accessor is nil-safe.
func (s *AuthPolicyService) MFAEnabled(ctx context.Context) bool {
	if s == nil || s.cs == nil {
		return true
	}
	return readBool(s.cs.GetValue(ctx, "auth", "mfaEnabled"), true)
}

// MFAGraceWindow returns the configured grace period a newly privileged
// user has to enroll a second factor. Falls back to the legacy 7-day
// hardcoded window when unset, malformed, or non-positive.
func (s *AuthPolicyService) MFAGraceWindow(ctx context.Context) time.Duration {
	const def = MFAEnrollmentGraceWindow
	if s == nil || s.cs == nil {
		return def
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "mfaEnrollmentGraceDays"))
	if v == "" {
		return def
	}
	days, err := strconv.Atoi(v)
	if err != nil || days < 1 {
		return def
	}
	return time.Duration(days) * 24 * time.Hour
}

// MFARequired combines the master mfaEnabled flag with the configured
// privileged-role list. Callers replace direct uses of the
// RoleRequiresMFA free function with this so the kill switch + admin
// list are centrally honoured. Nil receiver inherits legacy behaviour
// (master switch on, role list unchanged).
//
// Phase 9: when the admin sets `mfaRequiredForRoles` to a non-empty
// list, that overrides the built-in (super_admin, administrator,
// org_owner, org_admin) list. Empty falls back to the built-in.
func (s *AuthPolicyService) MFARequired(user *iface.User, memberships []authModels.OrgMembership) bool {
	if user == nil {
		return false
	}
	ctx := context.Background()
	if s != nil && s.cs != nil {
		// Use a Background context — this method is called from hot
		// paths that already cache the policy read via the live
		// service. Keeping the call cheap matters more than honouring
		// per-request cancellation for a config lookup.
		if !s.MFAEnabled(ctx) {
			return false
		}
		if configured := s.MFARequiredRoles(ctx); len(configured) > 0 {
			return userHoldsAnyRole(user, memberships, configured)
		}
	}
	return RoleRequiresMFA(user, memberships)
}

// userHoldsAnyRole reports whether the user's system role or any of
// their org-membership roles match one of the configured names.
// Comparison is case-insensitive — the admin list is lowercased on
// read, and we lowercase the user's roles here so a typo'd casing
// in the role catalog doesn't silently bypass the gate.
func userHoldsAnyRole(user *iface.User, memberships []authModels.OrgMembership, want []string) bool {
	if user == nil || len(want) == 0 {
		return false
	}
	wantSet := make(map[string]struct{}, len(want))
	for _, r := range want {
		wantSet[strings.ToLower(strings.TrimSpace(r))] = struct{}{}
	}
	if _, ok := wantSet[strings.ToLower(strings.TrimSpace(user.Role))]; ok {
		return true
	}
	for _, m := range memberships {
		for _, r := range m.Roles {
			if _, ok := wantSet[strings.ToLower(strings.TrimSpace(r))]; ok {
				return true
			}
		}
	}
	return false
}

// MFAGraceExpired wraps GraceExpired with the configured grace window.
// Nil receiver falls back to the legacy 7-day constant.
func (s *AuthPolicyService) MFAGraceExpired(ctx context.Context, user *iface.User, now time.Time) bool {
	if user == nil || user.MFAGraceStartedAt == nil {
		return false
	}
	return now.Sub(*user.MFAGraceStartedAt) > s.MFAGraceWindow(ctx)
}

// MFAGraceExpiresAt returns the absolute deadline a user must enroll
// by, computed against the configured grace window. Zero time when the
// grace clock hasn't started.
func (s *AuthPolicyService) MFAGraceExpiresAt(ctx context.Context, user *iface.User) time.Time {
	if user == nil || user.MFAGraceStartedAt == nil {
		return time.Time{}
	}
	return user.MFAGraceStartedAt.Add(s.MFAGraceWindow(ctx))
}

// OAuthProviderEnabled reports whether the given provider is exposed
// on the audience's surface. Defaults to true when unset so existing
// deployments preserve behaviour after the schema migration. Unknown
// provider names always return false — admin-managed lookups do not
// fall through to "allow" for typos.
//
// PERMISSIVE by design and kept for the native/mobile ID-token endpoints
// only. The web flow (provider list, OAuth start, callback) uses
// OAuthConfigResolver.OAuthWebProviderUsable, which parses the same key
// strictly with the schema default (false) for an absent key.
func (s *AuthPolicyService) OAuthProviderEnabled(ctx context.Context, audience PolicyAudience, provider string) bool {
	key, known := providerToggleKey(audience, provider)
	if !known {
		return false
	}
	if s == nil || s.cs == nil {
		return true
	}
	return readBool(s.cs.GetValue(ctx, "auth", key), true)
}

// NotifyUserOnNewDeviceLogin reports whether the user should be
// emailed the first time we see a (deviceId, userUUID) pair. Default
// true so deployments that don't touch the toggle still inherit the
// safer-by-default posture.
func (s *AuthPolicyService) NotifyUserOnNewDeviceLogin(ctx context.Context) bool {
	if s == nil || s.cs == nil {
		return true
	}
	return readBool(s.cs.GetValue(ctx, "auth", "notifyUserOnNewDeviceLogin"), true)
}

// NotifyAdminOnSuspiciousLogin reports whether admins should be
// emailed in addition to the user when the risk scorer flags a login
// as high-risk. Default false so the admin email half stays inert
// until recipients are explicitly configured.
func (s *AuthPolicyService) NotifyAdminOnSuspiciousLogin(ctx context.Context) bool {
	if s == nil || s.cs == nil {
		return false
	}
	return readBool(s.cs.GetValue(ctx, "auth", "notifyAdminOnSuspiciousLogin"), false)
}

// SuspiciousLoginRecipients returns the lowercased list of admin email
// addresses to notify on high-risk login. Empty when the list is
// unset — the admin-email half short-circuits in that case so a stray
// toggle without a recipient list never silently swallows alerts.
func (s *AuthPolicyService) SuspiciousLoginRecipients(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	return splitTrimLower(s.cs.GetValue(ctx, "auth", "suspiciousLoginRecipients"))
}

// IPAllowlistOperator returns the configured CIDR allowlist for the
// operator host. The middleware compiles these strings to net.IPNet
// values; empty here means the allowlist is open (every IP is
// accepted unless caught by the blocklist).
func (s *AuthPolicyService) IPAllowlistOperator(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	return splitTrim(s.cs.GetValue(ctx, "auth", "ipAllowlistAdmin"))
}

// IPBlocklistOperator returns the configured CIDR blocklist for the
// operator host. Evaluated after the allowlist — a blocked entry
// rejects regardless of allowlist membership.
func (s *AuthPolicyService) IPBlocklistOperator(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	return splitTrim(s.cs.GetValue(ctx, "auth", "ipBlocklistAdmin"))
}

// GeoBlockCountries returns the uppercased ISO-3166-1 alpha-2 country
// codes that should be denied at login time. Returns an empty slice
// when unset or when the policy or its config-service is missing — the
// caller treats that as "no geo gate".
func (s *AuthPolicyService) GeoBlockCountries(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	raw := splitTrim(s.cs.GetValue(ctx, "auth", "geoBlockCountries"))
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		c := strings.ToUpper(r)
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

// CountryBlocked reports whether the given ISO country code is on the
// configured blocklist. Empty input or empty list always returns
// false (= not blocked) so an unresolved IP doesn't lock anyone out.
func (s *AuthPolicyService) CountryBlocked(ctx context.Context, country string) bool {
	c := strings.ToUpper(strings.TrimSpace(country))
	if c == "" {
		return false
	}
	for _, b := range s.GeoBlockCountries(ctx) {
		if b == c {
			return true
		}
	}
	return false
}

// OAuthAllowSignup reports whether an OAuth callback resolving to an
// unknown email should provision a new account on the given audience.
// Default true preserves today's behaviour; an admin can flip it off
// to keep signups invitation-only while OAuth login still works for
// existing accounts.
func (s *AuthPolicyService) OAuthAllowSignup(ctx context.Context, audience PolicyAudience) bool {
	if s == nil || s.cs == nil {
		return true
	}
	key := "oauthAllowSignupAdmin"
	if audience == PolicyAudienceClient {
		key = "oauthAllowSignupClient"
	}
	return readBool(s.cs.GetValue(ctx, "auth", key), true)
}

// RecoveryCodesCount returns the configured number of one-shot
// backup codes to issue on TOTP enrollment. 0 / unset / out-of-range
// returns 0 — callers fall back to their own default in that case.
func (s *AuthPolicyService) RecoveryCodesCount(ctx context.Context) int {
	if s == nil || s.cs == nil {
		return 0
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "recoveryCodesCount"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// OAuthAutoLinkByEmailEnabled reports whether the OAuth callback may
// auto-attach a provider to an existing account with the same VERIFIED
// email. STRICT (spec §4.4): a nil service, a missing auth document, a
// read failure or a malformed/empty present value is ErrAuthPolicyUnavailable
// — the callback then answers 503 before any lookup, link or token
// issuance. An absent key means the schema default, true (possible only for
// a fork that skips boot seeding).
func (s *AuthPolicyService) OAuthAutoLinkByEmailEnabled(ctx context.Context) (bool, error) {
	if s == nil || s.cs == nil {
		return false, fmt.Errorf("%w: policy service not wired", ErrAuthPolicyUnavailable)
	}
	raw, ok, err := s.cs.GetRawValueRequiredModule(ctx, "auth", "oauthAutoLinkByEmail")
	if err != nil {
		return false, fmt.Errorf("%w: read oauthAutoLinkByEmail: %w", ErrAuthPolicyUnavailable, err)
	}
	if !ok {
		return true, nil
	}
	v, err := StrictBool(raw)
	if err != nil {
		return false, fmt.Errorf("%w: oauthAutoLinkByEmail is not a canonical boolean", ErrAuthPolicyUnavailable)
	}
	return v, nil
}

// SetOperatorBreakGlass records the boot-time emergency override. Called
// once from auth module Init before traffic; there is no unset path short
// of a restart, matching the env var's boot-time semantics.
func (s *AuthPolicyService) SetOperatorBreakGlass(active bool) {
	if s == nil {
		return
	}
	s.operatorBreakGlass = active
}

// OperatorBreakGlassConfigured reports whether the boot-time override is
// set. Display-flag input for the operator /policy endpoint (§4.9) — it
// says nothing about whether the override was ever NEEDED.
func (s *AuthPolicyService) OperatorBreakGlassConfigured() bool {
	return s != nil && s.operatorBreakGlass
}

// passwordLoginKeyFor maps the audience to its schema key. Unknown
// audiences are an error — a policy read must never guess a surface.
func passwordLoginKeyFor(audience PolicyAudience) (string, error) {
	switch audience {
	case PolicyAudienceOperator:
		return "passwordLoginEnabledAdmin", nil
	case PolicyAudienceClient:
		return "passwordLoginEnabledClient", nil
	}
	return "", fmt.Errorf("%w: unknown policy audience %q", ErrAuthPolicyUnavailable, string(audience))
}

// PasswordLoginEnabled returns the persisted per-surface method policy
// (spec §4.2). Compatibility applies to the key, not to the document: an
// absent key in an existing auth document means true; a missing document,
// malformed value, invalid audience or unavailable reader returns an error
// wrapping ErrAuthPolicyUnavailable. It never sees the break-glass:
// registration/reset gates, auth-method views and unlink protection must
// treat the override as invisible.
func (s *AuthPolicyService) PasswordLoginEnabled(ctx context.Context, audience PolicyAudience) (bool, error) {
	if s == nil || s.cs == nil {
		return false, fmt.Errorf("%w: policy service not wired", ErrAuthPolicyUnavailable)
	}
	key, err := passwordLoginKeyFor(audience)
	if err != nil {
		return false, err
	}
	raw, present, err := s.cs.GetRawValueRequiredModule(ctx, "auth", key)
	if err != nil {
		return false, fmt.Errorf("%w: read %s: %w", ErrAuthPolicyUnavailable, key, err)
	}
	if !present {
		return true, nil
	}
	v, err := StrictBool(raw)
	if err != nil {
		return false, fmt.Errorf("%w: %s is not a canonical boolean", ErrAuthPolicyUnavailable, key)
	}
	return v, nil
}

// PasswordReauthAllowed adapts strict PasswordLoginEnabled to the
// middleware's StepUpPolicy shape (§4.6). The name differs from the
// service method deliberately: Go has no overloading and the middleware
// cannot import PolicyAudience. Never break-glass: a temporary override
// is not a durable login method.
func (s *AuthPolicyService) PasswordReauthAllowed(ctx context.Context, audience string) (bool, error) {
	switch audience {
	case string(PolicyAudienceOperator):
		return s.PasswordLoginEnabled(ctx, PolicyAudienceOperator)
	case string(PolicyAudienceClient):
		return s.PasswordLoginEnabled(ctx, PolicyAudienceClient)
	}
	return false, fmt.Errorf("%w: unknown audience %q for password reauth", ErrAuthPolicyUnavailable, audience)
}

// PasswordAuthDecision is PasswordLoginDecision's answer: whether the
// password may authenticate now, and whether the boot-time break-glass —
// not the persisted policy — is what allowed it (audit context).
type PasswordAuthDecision struct {
	Allowed        bool
	BreakGlassUsed bool
}

// PasswordLoginDecision is used ONLY by Login and by completion of the
// MFA/WebAuthn challenge it created (spec §4.2). It first evaluates the
// persisted policy; a stored true is an ordinary allow. For the operator
// audience only, the boot-time override converts a stored false OR a
// policy read/parse failure into {Allowed:true, BreakGlassUsed:true} —
// so an outage never silently fails open, while the recovery switch still
// works when ConfigService itself is the outage. It does not consult the
// separate loginEnabledAdmin maintenance switch.
func (s *AuthPolicyService) PasswordLoginDecision(ctx context.Context, audience PolicyAudience) (PasswordAuthDecision, error) {
	allowed, err := s.PasswordLoginEnabled(ctx, audience)
	if err == nil && allowed {
		return PasswordAuthDecision{Allowed: true}, nil
	}
	if audience == PolicyAudienceOperator && s.OperatorBreakGlassConfigured() {
		return PasswordAuthDecision{Allowed: true, BreakGlassUsed: true}, nil
	}
	if err != nil {
		return PasswordAuthDecision{}, err
	}
	return PasswordAuthDecision{Allowed: false}, nil
}

// MFARequiredRoles returns the admin-managed list of role names that
// mandate a second factor. Each entry is lowercased + trimmed so the
// caller can do a direct case-insensitive comparison. Empty (the
// default when unset) signals "fall back to the built-in role list" —
// callers should treat it as a "policy not configured" signal.
func (s *AuthPolicyService) MFARequiredRoles(ctx context.Context) []string {
	if s == nil || s.cs == nil {
		return nil
	}
	return splitTrimLower(s.cs.GetValue(ctx, "auth", "mfaRequiredForRoles"))
}

// RevokeSessionsOnPasswordChange reports whether a successful password
// change should also revoke the caller's session id + device-trust
// grants. Defaults to true so today's behaviour is preserved when the
// toggle isn't configured.
func (s *AuthPolicyService) RevokeSessionsOnPasswordChange(ctx context.Context) bool {
	if s == nil || s.cs == nil {
		return true
	}
	return readBool(s.cs.GetValue(ctx, "auth", "revokeSessionsOnPasswordChange"), true)
}

// SelfServiceAccountDeletionClient reports whether Tier-2 client users
// can call /v1/me/dsr/erase. Defaults to false so today's behaviour
// (operator-only erasure) is preserved unless an admin explicitly
// opens the surface up.
func (s *AuthPolicyService) SelfServiceAccountDeletionClient(ctx context.Context) bool {
	if s == nil || s.cs == nil {
		return false
	}
	return readBool(s.cs.GetValue(ctx, "auth", "selfServiceAccountDeletionClient"), false)
}

// InactiveAccountAutoDisableDays returns the configured stale-login
// threshold in days. 0 (or unset / negative / malformed) means the
// inactive-account-disable feature is off.
func (s *AuthPolicyService) InactiveAccountAutoDisableDays(ctx context.Context) int {
	if s == nil || s.cs == nil {
		return 0
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "inactiveAccountAutoDisableDays"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// splitTrim splits a comma-separated config value, trims whitespace,
// and drops empty entries. Used for stringList accessors that don't
// need case folding.
func splitTrim(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := strings.TrimSpace(p)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// splitTrimLower is splitTrim plus ToLower — used for case-insensitive
// list values like email addresses where Example.com and example.com must
// compare equal.
func splitTrimLower(raw string) []string {
	out := splitTrim(raw)
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	return out
}

// DefaultClientRole returns the system role assigned to a new Tier-2
// client signup. Falls back to "operator" (today's hard-coded default
// in PasswordAuthService.Register) when unset or invalid.
func (s *AuthPolicyService) DefaultClientRole(ctx context.Context) string {
	const fallback = "operator"
	if s == nil || s.cs == nil {
		return fallback
	}
	v := strings.TrimSpace(s.cs.GetValue(ctx, "auth", "defaultRoleClient"))
	switch v {
	case "operator", "manager", "guest":
		return v
	}
	return fallback
}
