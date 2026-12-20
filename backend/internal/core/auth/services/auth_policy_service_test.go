package services

import (
	"context"
	"errors"
	"testing"
	"time"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// stubReader satisfies the configValueReader interface used by
// AuthPolicyService. Tests inject keyed values directly so no Mongo
// or Redis is required.
type stubReader struct {
	values map[string]string
	// rawErr, when set, makes GetRawValue and GetRawValueRequiredModule
	// report a failed read. It stands in for an unreachable module_configs
	// collection.
	rawErr error
	// requiredMissing models the auth document being absent: the strict
	// readers must report it as an outage, never as "absent key".
	requiredMissing bool
}

func (s *stubReader) GetValue(_ context.Context, _, key string) string {
	if s == nil {
		return ""
	}
	return s.values[key]
}

// GetRawValue mirrors ModuleConfigService.GetRawValue's presence contract: a
// map lookup naturally distinguishes "key present with empty value" (ok=true)
// from "key absent" (ok=false), so a nil/missing-key map value expresses
// "absent" and an explicit empty-string entry expresses "operator cleared it".
//
// A non-nil rawErr is the THIRD state the real accessor reports and the two
// above cannot express: the read failed, so nothing is known about the key.
func (s *stubReader) GetRawValue(_ context.Context, _, key string) (string, bool, error) {
	if s == nil {
		return "", false, nil
	}
	if s.rawErr != nil {
		return "", false, s.rawErr
	}
	v, ok := s.values[key]
	return v, ok, nil
}

// GetRawValueRequiredModule mirrors the strict accessor: a missing document
// is the ERROR outcome (module.ErrRequiredConfigMissing), never "absent".
func (s *stubReader) GetRawValueRequiredModule(_ context.Context, _, key string) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("nil reader")
	}
	if s.rawErr != nil {
		return "", false, s.rawErr
	}
	if s.requiredMissing {
		return "", false, module.ErrRequiredConfigMissing
	}
	v, ok := s.values[key]
	return v, ok, nil
}

func newPolicy(values map[string]string) *AuthPolicyService {
	return &AuthPolicyService{cs: &stubReader{values: values}}
}

func TestRegistrationAllowed_NilService_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.RegistrationAllowed(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("nil policy must allow registration")
	}
}

func TestRegistrationAllowed_NoConfig_DefaultsTrue(t *testing.T) {
	p := newPolicy(nil)
	if !p.RegistrationAllowed(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("empty config must allow registration")
	}
	if !p.RegistrationAllowed(context.Background(), PolicyAudienceClient) {
		t.Fatalf("empty config must allow client registration")
	}
}

func TestRegistrationAllowed_PerAudience(t *testing.T) {
	p := newPolicy(map[string]string{
		"registrationEnabledAdmin":  "false",
		"registrationEnabledClient": "true",
	})
	if p.RegistrationAllowed(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("operator registration should be disabled")
	}
	if !p.RegistrationAllowed(context.Background(), PolicyAudienceClient) {
		t.Fatalf("client registration should remain enabled")
	}
}

func TestRegistrationAllowed_Truthy(t *testing.T) {
	for _, v := range []string{"true", "1", "yes"} {
		p := newPolicy(map[string]string{"registrationEnabledClient": v})
		if !p.RegistrationAllowed(context.Background(), PolicyAudienceClient) {
			t.Fatalf("value %q should be truthy", v)
		}
	}
	for _, v := range []string{"false", "0", "no", "off"} {
		p := newPolicy(map[string]string{"registrationEnabledClient": v})
		if p.RegistrationAllowed(context.Background(), PolicyAudienceClient) {
			t.Fatalf("value %q should be falsy", v)
		}
	}
}

func TestEmailDomainAllowed_EmptyAllowlist(t *testing.T) {
	p := newPolicy(nil)
	if !p.EmailDomainAllowed(context.Background(), PolicyAudienceOperator, "anyone@example.com") {
		t.Fatalf("empty allowlist should permit any domain")
	}
}

func TestEmailDomainAllowed_PerAudience(t *testing.T) {
	p := newPolicy(map[string]string{
		"allowedEmailDomainsAdmin":  "Acme.test,  ops.acme.test ",
		"allowedEmailDomainsClient": "client.test",
	})
	ctx := context.Background()

	cases := []struct {
		audience PolicyAudience
		email    string
		want     bool
	}{
		{PolicyAudienceOperator, "alice@acme.test", true},          // case-insensitive match
		{PolicyAudienceOperator, "bob@OPS.ACME.TEST", true},        // case-insensitive match
		{PolicyAudienceOperator, "evil@attacker.test", false},      // not in allowlist
		{PolicyAudienceOperator, "noatsign", false},                // malformed
		{PolicyAudienceOperator, "trailing@", false},               // empty domain
		{PolicyAudienceOperator, "sub.alice@sub.acme.test", false}, // exact match only
		{PolicyAudienceClient, "user@client.test", true},
		{PolicyAudienceClient, "user@acme.test", false}, // different audience
	}
	for _, tc := range cases {
		got := p.EmailDomainAllowed(ctx, tc.audience, tc.email)
		if got != tc.want {
			t.Errorf("EmailDomainAllowed(%s, %q) = %v, want %v", tc.audience, tc.email, got, tc.want)
		}
	}
}

func TestAllowedEmailDomains_TrimmingAndDotPrefix(t *testing.T) {
	p := newPolicy(map[string]string{
		"allowedEmailDomainsAdmin": " .acme.test , ,  beta.test  ",
	})
	got := p.AllowedEmailDomains(context.Background(), PolicyAudienceOperator)
	want := []string{"acme.test", "beta.test"}
	if len(got) != len(want) {
		t.Fatalf("expected %d entries, got %d (%v)", len(want), len(got), got)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("entry %d: got %q, want %q", i, got[i], v)
		}
	}
}

func TestLoginAllowed_NilService_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.LoginAllowed(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("nil policy must allow login")
	}
}

func TestLoginAllowed_PerAudience(t *testing.T) {
	p := newPolicy(map[string]string{
		"loginEnabledAdmin":  "false",
		"loginEnabledClient": "true",
	})
	if p.LoginAllowed(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("operator login should be disabled")
	}
	if !p.LoginAllowed(context.Background(), PolicyAudienceClient) {
		t.Fatalf("client login should remain enabled")
	}
}

func TestLockoutThreshold(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want int
	}{
		{"unset falls back", nil, 5},
		{"empty falls back", map[string]string{"accountLockoutThreshold": ""}, 5},
		{"valid value", map[string]string{"accountLockoutThreshold": "10"}, 10},
		{"non-numeric falls back", map[string]string{"accountLockoutThreshold": "many"}, 5},
		{"zero rejected", map[string]string{"accountLockoutThreshold": "0"}, 5},
		{"negative rejected", map[string]string{"accountLockoutThreshold": "-3"}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.LockoutThreshold(context.Background()); got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLockoutDuration(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want time.Duration
	}{
		{"unset falls back", nil, 15 * time.Minute},
		{"empty falls back", map[string]string{"accountLockoutDuration": ""}, 15 * time.Minute},
		{"valid 30m", map[string]string{"accountLockoutDuration": "30m"}, 30 * time.Minute},
		{"valid 1h", map[string]string{"accountLockoutDuration": "1h"}, time.Hour},
		{"malformed falls back", map[string]string{"accountLockoutDuration": "forever"}, 15 * time.Minute},
		{"zero falls back", map[string]string{"accountLockoutDuration": "0s"}, 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.LockoutDuration(context.Background()); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Phase 3.1 — accessTokenTTL + passwordResetTokenTTL live reads.
// Mirror the LockoutDuration test shape: legacy default on
// unset/empty/malformed/zero; honored when a valid value is set.

func TestAccessTokenTTL(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want time.Duration
	}{
		{"unset reports zero", nil, 0},
		{"empty reports zero", map[string]string{"accessTokenTTL": ""}, 0},
		{"valid 5m", map[string]string{"accessTokenTTL": "5m"}, 5 * time.Minute},
		{"valid 1h", map[string]string{"accessTokenTTL": "1h"}, time.Hour},
		{"malformed reports zero", map[string]string{"accessTokenTTL": "forever"}, 0},
		{"zero reports zero", map[string]string{"accessTokenTTL": "0s"}, 0},
		{"negative reports zero", map[string]string{"accessTokenTTL": "-5m"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.AccessTokenTTL(context.Background()); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAccessTokenTTL_NilService_ReportsUnset(t *testing.T) {
	var p *AuthPolicyService
	if got := p.AccessTokenTTL(context.Background()); got != 0 {
		t.Errorf("nil policy = %v, want 0", got)
	}
}

func TestPasswordResetTokenTTL(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want time.Duration
	}{
		{"unset falls back", nil, 30 * time.Minute},
		{"empty falls back", map[string]string{"passwordResetTokenTTL": ""}, 30 * time.Minute},
		{"valid 5m", map[string]string{"passwordResetTokenTTL": "5m"}, 5 * time.Minute},
		{"valid 24h", map[string]string{"passwordResetTokenTTL": "24h"}, 24 * time.Hour},
		{"malformed falls back", map[string]string{"passwordResetTokenTTL": "forever"}, 30 * time.Minute},
		{"zero falls back", map[string]string{"passwordResetTokenTTL": "0s"}, 30 * time.Minute},
		{"below minimum clamps", map[string]string{"passwordResetTokenTTL": "1m"}, 5 * time.Minute},
		{"above maximum clamps", map[string]string{"passwordResetTokenTTL": "72h"}, 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.PasswordResetTokenTTL(context.Background()); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Phase 3.6 — mfaMethods allow-list.

func TestMFAMethodsAllowed_EmptyOrUnset_NoRestriction(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
	}{
		{"unset", nil},
		{"empty", map[string]string{"mfaMethods": ""}},
		{"whitespace only", map[string]string{"mfaMethods": "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.MFAMethodsAllowed(context.Background()); len(got) != 0 {
				t.Errorf("got %v, want empty (no restriction)", got)
			}
			// MFAMethodAllowed must say "yes" for every known type when
			// the list is empty.
			for _, m := range []string{"totp", "webauthn", "backup_codes"} {
				if !p.MFAMethodAllowed(context.Background(), m) {
					t.Errorf("MFAMethodAllowed(%q) = false with empty list", m)
				}
			}
		})
	}
}

func TestMFAMethodsAllowed_FiltersKnown(t *testing.T) {
	p := newPolicy(map[string]string{"mfaMethods": "TOTP, webauthn, garbage, ,totp"})
	allowed := p.MFAMethodsAllowed(context.Background())
	if len(allowed) != 2 {
		t.Fatalf("want 2 entries (totp, webauthn), got %v", allowed)
	}
	if allowed[0] != "totp" || allowed[1] != "webauthn" {
		t.Errorf("normalisation broken: %v", allowed)
	}
	if !p.MFAMethodAllowed(context.Background(), "totp") {
		t.Errorf("totp must be allowed")
	}
	if !p.MFAMethodAllowed(context.Background(), "WEBAUTHN") {
		t.Errorf("case-insensitive match broken")
	}
	if p.MFAMethodAllowed(context.Background(), "backup_codes") {
		t.Errorf("backup_codes must be rejected — not in the list")
	}
}

func TestMFAMethodsAllowed_OnlyUnknownValuesFallsBackToNoRestriction(t *testing.T) {
	// All entries are unknown — the policy strips them all and
	// returns an empty list, which the caller treats as "no
	// restriction". This is a defensible interpretation (a misedit
	// can never silently disable every factor) but the test pins it.
	p := newPolicy(map[string]string{"mfaMethods": "fingerprint, retina"})
	if got := p.MFAMethodsAllowed(context.Background()); len(got) != 0 {
		t.Errorf("want empty list after filtering unknowns, got %v", got)
	}
	if !p.MFAMethodAllowed(context.Background(), "totp") {
		t.Errorf("after all-unknowns filter, every known method must still be allowed")
	}
}

func TestMFAMethodsAllowed_NilService_NoRestriction(t *testing.T) {
	var p *AuthPolicyService
	if got := p.MFAMethodsAllowed(context.Background()); len(got) != 0 {
		t.Errorf("nil policy = %v, want empty", got)
	}
	if !p.MFAMethodAllowed(context.Background(), "totp") {
		t.Errorf("nil policy must allow every method")
	}
}

func TestPasswordResetTokenTTL_NilService_LegacyDefault(t *testing.T) {
	var p *AuthPolicyService
	if got := p.PasswordResetTokenTTL(context.Background()); got != 30*time.Minute {
		t.Errorf("nil policy = %v, want 30m", got)
	}
}

func TestPasswordPolicy_NilService_LegacyDefaults(t *testing.T) {
	var p *AuthPolicyService
	pp := p.PasswordPolicy(context.Background())
	if pp.MinLength != 10 || pp.MaxLength != 128 {
		t.Fatalf("nil policy must return legacy 10..128, got %d..%d", pp.MinLength, pp.MaxLength)
	}
	if !pp.BreachedPasswordCheck {
		t.Fatalf("HIBP must default to true")
	}
	if pp.RequireUpper || pp.RequireLower || pp.RequireDigit || pp.RequireSymbol {
		t.Fatalf("complexity flags must default to false")
	}
}

func TestPasswordPolicy_OverrideAndSwap(t *testing.T) {
	p := newPolicy(map[string]string{
		"passwordMinLength":     "16",
		"passwordMaxLength":     "64",
		"passwordRequireUpper":  "true",
		"passwordRequireSymbol": "yes",
		"breachedPasswordCheck": "false",
	})
	pp := p.PasswordPolicy(context.Background())
	if pp.MinLength != 16 || pp.MaxLength != 64 {
		t.Errorf("min/max: got %d..%d, want 16..64", pp.MinLength, pp.MaxLength)
	}
	if !pp.RequireUpper || !pp.RequireSymbol {
		t.Errorf("complexity flags not honored: %+v", pp)
	}
	if pp.RequireLower || pp.RequireDigit {
		t.Errorf("unset complexity flags should remain false: %+v", pp)
	}
	if pp.BreachedPasswordCheck {
		t.Errorf("HIBP should be off")
	}
}

func TestPasswordPolicy_MalformedFallsBackThenSwapsRange(t *testing.T) {
	// Malformed/zero values are ignored; an inverted range is swapped
	// so callers always see a usable [min, max].
	p := newPolicy(map[string]string{
		"passwordMinLength": "200",
		"passwordMaxLength": "20",
	})
	pp := p.PasswordPolicy(context.Background())
	if pp.MinLength != 20 || pp.MaxLength != 200 {
		t.Errorf("inverted range should be swapped, got %d..%d", pp.MinLength, pp.MaxLength)
	}

	p2 := newPolicy(map[string]string{
		"passwordMinLength": "garbage",
		"passwordMaxLength": "0",
	})
	pp2 := p2.PasswordPolicy(context.Background())
	if pp2.MinLength != 10 || pp2.MaxLength != 128 {
		t.Errorf("malformed values should fall back to legacy defaults, got %d..%d", pp2.MinLength, pp2.MaxLength)
	}
}

func TestOAuthProviderEnabled_NilService_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	for _, prov := range []string{"google", "apple", "github", "discord"} {
		if !p.OAuthProviderEnabled(context.Background(), PolicyAudienceOperator, prov) {
			t.Errorf("nil policy must allow %q", prov)
		}
	}
}

func TestOAuthProviderEnabled_UnknownProviderRejected(t *testing.T) {
	// An unknown provider name has no schema key — must always return
	// false rather than fall through to a permissive default.
	var p *AuthPolicyService
	if p.OAuthProviderEnabled(context.Background(), PolicyAudienceOperator, "facebook") {
		t.Fatalf("unknown provider must return false even with nil policy")
	}
	p2 := newPolicy(map[string]string{"googleEnabledAdmin": "true"})
	if p2.OAuthProviderEnabled(context.Background(), PolicyAudienceOperator, "wizard") {
		t.Fatalf("unknown provider must return false even with policy wired")
	}
}

func TestOAuthProviderEnabled_PerAudience(t *testing.T) {
	p := newPolicy(map[string]string{
		"googleEnabledAdmin":  "false",
		"googleEnabledClient": "true",
		"appleEnabledAdmin":   "true",
		"appleEnabledClient":  "false",
	})
	ctx := context.Background()
	cases := []struct {
		audience PolicyAudience
		provider string
		want     bool
	}{
		{PolicyAudienceOperator, "google", false},
		{PolicyAudienceClient, "google", true},
		{PolicyAudienceOperator, "apple", true},
		{PolicyAudienceClient, "apple", false},
		// Unset providers default to true so existing deployments
		// preserve behaviour after the schema migration.
		{PolicyAudienceOperator, "github", true},
		{PolicyAudienceClient, "discord", true},
	}
	for _, tc := range cases {
		got := p.OAuthProviderEnabled(ctx, tc.audience, tc.provider)
		if got != tc.want {
			t.Errorf("audience=%s provider=%s: got %v, want %v", tc.audience, tc.provider, got, tc.want)
		}
	}
}

func TestOAuthProviderEnabled_CaseInsensitiveProvider(t *testing.T) {
	p := newPolicy(map[string]string{"googleEnabledAdmin": "false"})
	ctx := context.Background()
	for _, name := range []string{"google", "Google", "GOOGLE", " google "} {
		if p.OAuthProviderEnabled(ctx, PolicyAudienceOperator, name) {
			t.Errorf("expected %q to be disabled (case/space-insensitive)", name)
		}
	}
}

func TestMFAEnabled_NilService_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.MFAEnabled(context.Background()) {
		t.Fatalf("nil policy must report MFA enabled")
	}
}

func TestMFAEnabled_OffPath(t *testing.T) {
	p := newPolicy(map[string]string{"mfaEnabled": "false"})
	if p.MFAEnabled(context.Background()) {
		t.Fatalf("mfaEnabled=false must report MFA disabled")
	}
}

func TestMFAGraceWindow(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want time.Duration
	}{
		{"unset falls back to 7d", nil, 7 * 24 * time.Hour},
		{"empty falls back to 7d", map[string]string{"mfaEnrollmentGraceDays": ""}, 7 * 24 * time.Hour},
		{"3 days", map[string]string{"mfaEnrollmentGraceDays": "3"}, 3 * 24 * time.Hour},
		{"30 days", map[string]string{"mfaEnrollmentGraceDays": "30"}, 30 * 24 * time.Hour},
		{"non-numeric falls back", map[string]string{"mfaEnrollmentGraceDays": "abc"}, 7 * 24 * time.Hour},
		{"zero rejected", map[string]string{"mfaEnrollmentGraceDays": "0"}, 7 * 24 * time.Hour},
		{"negative rejected", map[string]string{"mfaEnrollmentGraceDays": "-5"}, 7 * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.MFAGraceWindow(context.Background()); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMFARequired_KillSwitchSuppressesPrivilegedRole(t *testing.T) {
	admin := &iface.User{Role: SystemRoleAdministrator}
	// Sanity: with no policy, privileged role still requires MFA.
	var nilPolicy *AuthPolicyService
	if !nilPolicy.MFARequired(admin, nil) {
		t.Fatalf("nil policy: administrator must require MFA")
	}
	// With mfaEnabled=false, the kill switch suppresses the requirement.
	p := newPolicy(map[string]string{"mfaEnabled": "false"})
	if p.MFARequired(admin, nil) {
		t.Fatalf("mfaEnabled=false: administrator must NOT require MFA")
	}
	// With mfaEnabled=true, behaves like the legacy free function.
	p2 := newPolicy(map[string]string{"mfaEnabled": "true"})
	if !p2.MFARequired(admin, nil) {
		t.Fatalf("mfaEnabled=true: administrator must require MFA")
	}
}

func TestMFAGraceExpired_UsesConfiguredWindow(t *testing.T) {
	now := time.Now()
	// User started grace 5 days ago.
	started := now.Add(-5 * 24 * time.Hour)
	user := &iface.User{MFAGraceStartedAt: &started}

	// Default 7-day window: not expired.
	var nilPolicy *AuthPolicyService
	if nilPolicy.MFAGraceExpired(context.Background(), user, now) {
		t.Fatalf("legacy 7-day window: 5d-old grace must not be expired")
	}
	// Tighten to 3 days: expired.
	tight := newPolicy(map[string]string{"mfaEnrollmentGraceDays": "3"})
	if !tight.MFAGraceExpired(context.Background(), user, now) {
		t.Fatalf("3-day window: 5d-old grace must be expired")
	}
	// Loosen to 30 days: not expired.
	loose := newPolicy(map[string]string{"mfaEnrollmentGraceDays": "30"})
	if loose.MFAGraceExpired(context.Background(), user, now) {
		t.Fatalf("30-day window: 5d-old grace must not be expired")
	}
}

func TestMFAGraceExpiresAt_NilUser(t *testing.T) {
	p := newPolicy(map[string]string{"mfaEnrollmentGraceDays": "10"})
	if got := p.MFAGraceExpiresAt(context.Background(), nil); !got.IsZero() {
		t.Errorf("nil user must return zero time, got %v", got)
	}
	user := &iface.User{} // no grace start
	if got := p.MFAGraceExpiresAt(context.Background(), user); !got.IsZero() {
		t.Errorf("user without grace start must return zero time, got %v", got)
	}
}

// Phase 9: oauth-signup gate + admin-managed MFA role list.

func TestOAuthAllowSignup_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.OAuthAllowSignup(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("nil policy must default to true")
	}
	if !newPolicy(nil).OAuthAllowSignup(context.Background(), PolicyAudienceClient) {
		t.Fatalf("empty config must default to true")
	}
}

func TestOAuthAllowSignup_PerAudience(t *testing.T) {
	p := newPolicy(map[string]string{
		"oauthAllowSignupAdmin":  "false",
		"oauthAllowSignupClient": "true",
	})
	if p.OAuthAllowSignup(context.Background(), PolicyAudienceOperator) {
		t.Fatalf("operator audience must be off")
	}
	if !p.OAuthAllowSignup(context.Background(), PolicyAudienceClient) {
		t.Fatalf("client audience must be on")
	}
}

func TestMFARequiredRoles_LowercasedAndTrimmed(t *testing.T) {
	p := newPolicy(map[string]string{
		"mfaRequiredForRoles": " Super_Admin , administrator ,, MANAGER ",
	})
	got := p.MFARequiredRoles(context.Background())
	want := []string{"super_admin", "administrator", "manager"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("entry %d: got %q want %q", i, got[i], v)
		}
	}
}

func TestMFARequired_AdminRoleListExtendsBuiltIn(t *testing.T) {
	// "manager" is NOT in the built-in privileged list; the admin can
	// add it via the policy. Existing privileged users (administrator)
	// stay covered when the list overrides the default.
	manager := &iface.User{Role: "manager"}
	admin := &iface.User{Role: SystemRoleAdministrator}

	// Without the policy override → manager doesn't require MFA.
	var nilP *AuthPolicyService
	if nilP.MFARequired(manager, nil) {
		t.Fatalf("nil policy: manager should NOT require MFA")
	}

	// Policy overrides built-in: manager now requires MFA.
	p := newPolicy(map[string]string{"mfaRequiredForRoles": "manager"})
	if !p.MFARequired(manager, nil) {
		t.Fatalf("policy override: manager must require MFA")
	}
	// Administrator no longer covered because the override replaces
	// (not extends) the default — the operator must list every role
	// they want gated. This is the documented behaviour.
	if p.MFARequired(admin, nil) {
		t.Fatalf("policy override: administrator NOT in list, must NOT require MFA")
	}
}

func TestMFARequired_AdminRoleListEmptyFallsBackToBuiltIn(t *testing.T) {
	admin := &iface.User{Role: SystemRoleAdministrator}
	manager := &iface.User{Role: "manager"}
	// Empty list = "use the built-in (super_admin / administrator / org_*)".
	p := newPolicy(map[string]string{"mfaRequiredForRoles": ""})
	if !p.MFARequired(admin, nil) {
		t.Fatalf("empty list must fall back to built-in (administrator → MFA)")
	}
	if p.MFARequired(manager, nil) {
		t.Fatalf("empty list must fall back to built-in (manager → no MFA)")
	}
}

func TestMFARequired_KillSwitchBeatsRoleList(t *testing.T) {
	// Even with a configured list that names the user's role, the kill
	// switch wins. Mirrors the existing kill-switch test for the
	// built-in role list.
	manager := &iface.User{Role: "manager"}
	p := newPolicy(map[string]string{
		"mfaEnabled":          "false",
		"mfaRequiredForRoles": "manager",
	})
	if p.MFARequired(manager, nil) {
		t.Fatalf("mfaEnabled=false must override the role list")
	}
}

// Phase 10: recovery codes count + oauthAutoLinkByEmail.

func TestRecoveryCodesCount(t *testing.T) {
	// Unset / out-of-range returns 0 so the caller can fall through to
	// its hardcoded default. Valid values pass through unchanged.
	cases := []struct {
		name string
		set  map[string]string
		want int
	}{
		{"unset → 0", nil, 0},
		{"empty → 0", map[string]string{"recoveryCodesCount": ""}, 0},
		{"valid 12", map[string]string{"recoveryCodesCount": "12"}, 12},
		{"valid 1", map[string]string{"recoveryCodesCount": "1"}, 1},
		{"non-numeric → 0", map[string]string{"recoveryCodesCount": "abc"}, 0},
		{"zero → 0", map[string]string{"recoveryCodesCount": "0"}, 0},
		{"negative → 0", map[string]string{"recoveryCodesCount": "-3"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.RecoveryCodesCount(context.Background()); got != tc.want {
				t.Errorf("got %d want %d", got, tc.want)
			}
		})
	}
}

func TestOAuthAutoLinkByEmailEnabled_Strict(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		policy  *AuthPolicyService
		want    bool
		wantErr bool
	}{
		{"nil policy is an outage, never true", nil, false, true},
		{"absent key → schema default true", newPolicy(nil), true, false},
		{"explicit false", newPolicy(map[string]string{"oauthAutoLinkByEmail": "false"}), false, false},
		{"canonical true with case and space", newPolicy(map[string]string{"oauthAutoLinkByEmail": " TRUE "}), true, false},
		{"malformed value is an error, not the default", newPolicy(map[string]string{"oauthAutoLinkByEmail": "treu"}), false, true},
		{"present-empty is an error", newPolicy(map[string]string{"oauthAutoLinkByEmail": ""}), false, true},
		{"readBool's '1'/'yes' are NOT accepted", newPolicy(map[string]string{"oauthAutoLinkByEmail": "yes"}), false, true},
		{"read failure", &AuthPolicyService{cs: &stubReader{rawErr: errors.New("mongo down")}}, false, true},
		{"missing auth document", &AuthPolicyService{cs: &stubReader{requiredMissing: true}}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.policy.OAuthAutoLinkByEmailEnabled(ctx)
			if tc.wantErr {
				if !errors.Is(err, ErrAuthPolicyUnavailable) {
					t.Fatalf("err = %v, want ErrAuthPolicyUnavailable", err)
				}
				if got {
					t.Fatal("an error must never come with true")
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v, nil", got, err, tc.want)
			}
		})
	}
}

func TestStrictBool(t *testing.T) {
	for raw, want := range map[string]bool{"true": true, "TRUE": true, " False ": false, "false": false} {
		got, err := StrictBool(raw)
		if err != nil || got != want {
			t.Errorf("StrictBool(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "1", "0", "yes", "no", "treu", "t"} {
		if _, err := StrictBool(raw); err == nil {
			t.Errorf("StrictBool(%q) must reject", raw)
		}
	}
}

func TestProviderToggleKey(t *testing.T) {
	if k, ok := providerToggleKey(PolicyAudienceOperator, " GitHub "); !ok || k != "githubEnabledAdmin" {
		t.Fatalf("got %q,%v", k, ok)
	}
	if k, ok := providerToggleKey(PolicyAudienceClient, "apple"); !ok || k != "appleEnabledClient" {
		t.Fatalf("got %q,%v", k, ok)
	}
	if _, ok := providerToggleKey(PolicyAudienceOperator, "facebook"); ok {
		t.Fatal("unknown provider must not resolve to a key")
	}
}

// TestMFARequired_OrgRoleStillRequiresMFA pins behaviour: even when only
// an org_owner membership grants the privilege, the kill switch must
// still suppress the requirement — guards against a regression where
// the kill switch was bypassed via the role-list path.
func TestMFARequired_OrgRoleHonoursKillSwitch(t *testing.T) {
	user := &iface.User{Role: "operator"} // non-privileged system role
	memberships := []authModels.OrgMembership{
		{Roles: []string{OrgRoleOwner}},
	}
	if !(*AuthPolicyService)(nil).MFARequired(user, memberships) {
		t.Fatalf("nil policy: org_owner must require MFA via legacy path")
	}
	p := newPolicy(map[string]string{"mfaEnabled": "false"})
	if p.MFARequired(user, memberships) {
		t.Fatalf("mfaEnabled=false: org_owner must NOT require MFA")
	}
}

// Phase 7: Anti-abuse & Notifications policy accessors.

func TestNotifyUserOnNewDeviceLogin_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.NotifyUserOnNewDeviceLogin(context.Background()) {
		t.Fatalf("nil policy must default to notify=true")
	}
	if !newPolicy(nil).NotifyUserOnNewDeviceLogin(context.Background()) {
		t.Fatalf("empty config must default to notify=true")
	}
	off := newPolicy(map[string]string{"notifyUserOnNewDeviceLogin": "false"})
	if off.NotifyUserOnNewDeviceLogin(context.Background()) {
		t.Fatalf("explicit false must disable")
	}
}

func TestNotifyAdminOnSuspiciousLogin_DefaultsFalse(t *testing.T) {
	var p *AuthPolicyService
	if p.NotifyAdminOnSuspiciousLogin(context.Background()) {
		t.Fatalf("nil policy must default to false (no admin emails)")
	}
	on := newPolicy(map[string]string{"notifyAdminOnSuspiciousLogin": "yes"})
	if !on.NotifyAdminOnSuspiciousLogin(context.Background()) {
		t.Fatalf("yes must enable admin emails")
	}
}

func TestSuspiciousLoginRecipients_LowercasedAndTrimmed(t *testing.T) {
	p := newPolicy(map[string]string{
		"suspiciousLoginRecipients": "Alice@Example.com,  ,bob@beta.test  ",
	})
	got := p.SuspiciousLoginRecipients(context.Background())
	want := []string{"alice@example.com", "bob@beta.test"}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d (%v)", len(got), len(want), got)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("entry %d: got %q want %q", i, got[i], v)
		}
	}
}

func TestSuspiciousLoginRecipients_NilWhenUnset(t *testing.T) {
	if got := newPolicy(nil).SuspiciousLoginRecipients(context.Background()); len(got) != 0 {
		t.Fatalf("unset must return empty, got %v", got)
	}
}

func TestIPLists_TrimAndDropEmpty(t *testing.T) {
	p := newPolicy(map[string]string{
		"ipAllowlistAdmin": " 10.0.0.0/8 ,, 192.0.2.5/32",
		"ipBlocklistAdmin": "203.0.113.0/24",
	})
	allow := p.IPAllowlistOperator(context.Background())
	block := p.IPBlocklistOperator(context.Background())
	if len(allow) != 2 || allow[0] != "10.0.0.0/8" || allow[1] != "192.0.2.5/32" {
		t.Errorf("allow: got %v", allow)
	}
	if len(block) != 1 || block[0] != "203.0.113.0/24" {
		t.Errorf("block: got %v", block)
	}
}

func TestGeoBlockCountries_UppercasedAndTrimmed(t *testing.T) {
	p := newPolicy(map[string]string{
		"geoBlockCountries": " ru, kp ,, Cn ",
	})
	got := p.GeoBlockCountries(context.Background())
	want := []string{"RU", "KP", "CN"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("entry %d: got %q want %q", i, got[i], v)
		}
	}
}

func TestCountryBlocked(t *testing.T) {
	p := newPolicy(map[string]string{"geoBlockCountries": "ru, kp"})
	ctx := context.Background()
	cases := []struct {
		input string
		want  bool
	}{
		{"RU", true},
		{"ru", true}, // case-insensitive
		{" RU ", true},
		{"US", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := p.CountryBlocked(ctx, tc.input); got != tc.want {
			t.Errorf("CountryBlocked(%q) = %v want %v", tc.input, got, tc.want)
		}
	}
	// Nil policy and empty list both fail open.
	var nilP *AuthPolicyService
	if nilP.CountryBlocked(ctx, "RU") {
		t.Errorf("nil policy must not block")
	}
	if newPolicy(nil).CountryBlocked(ctx, "RU") {
		t.Errorf("empty list must not block")
	}
}

func TestInactiveAccountAutoDisableDays(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want int
	}{
		{"unset → 0 (disabled)", nil, 0},
		{"empty → 0", map[string]string{"inactiveAccountAutoDisableDays": ""}, 0},
		{"valid 30", map[string]string{"inactiveAccountAutoDisableDays": "30"}, 30},
		{"non-numeric → 0", map[string]string{"inactiveAccountAutoDisableDays": "abc"}, 0},
		{"zero → 0", map[string]string{"inactiveAccountAutoDisableDays": "0"}, 0},
		{"negative → 0", map[string]string{"inactiveAccountAutoDisableDays": "-5"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.InactiveAccountAutoDisableDays(context.Background()); got != tc.want {
				t.Errorf("got %d want %d", got, tc.want)
			}
		})
	}
}

// Phase 8: trivial toggles.

func TestRevokeSessionsOnPasswordChange_DefaultsTrue(t *testing.T) {
	var p *AuthPolicyService
	if !p.RevokeSessionsOnPasswordChange(context.Background()) {
		t.Fatalf("nil policy must default to true (preserve current behaviour)")
	}
	if !newPolicy(nil).RevokeSessionsOnPasswordChange(context.Background()) {
		t.Fatalf("empty config must default to true")
	}
	off := newPolicy(map[string]string{"revokeSessionsOnPasswordChange": "false"})
	if off.RevokeSessionsOnPasswordChange(context.Background()) {
		t.Fatalf("explicit false must opt out")
	}
}

func TestSelfServiceAccountDeletionClient_DefaultsFalse(t *testing.T) {
	var p *AuthPolicyService
	if p.SelfServiceAccountDeletionClient(context.Background()) {
		t.Fatalf("nil policy must default to false (operator-only deletion)")
	}
	on := newPolicy(map[string]string{"selfServiceAccountDeletionClient": "yes"})
	if !on.SelfServiceAccountDeletionClient(context.Background()) {
		t.Fatalf("yes must enable the client surface")
	}
}

func TestDefaultClientRole_FallbackAndOverride(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want string
	}{
		{"unset falls back to operator", nil, "operator"},
		{"empty falls back to operator", map[string]string{"defaultRoleClient": ""}, "operator"},
		{"valid manager", map[string]string{"defaultRoleClient": "manager"}, "manager"},
		{"valid guest", map[string]string{"defaultRoleClient": "guest"}, "guest"},
		{"invalid role rejected", map[string]string{"defaultRoleClient": "super_admin"}, "operator"},
		{"unknown role rejected", map[string]string{"defaultRoleClient": "wizard"}, "operator"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPolicy(tc.set)
			if got := p.DefaultClientRole(context.Background()); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// --- PR 3: strict per-surface password-login policy (spec §4.2) ---

func TestPasswordLoginEnabled_Strict(t *testing.T) {
	ctx := context.Background()
	repoErr := errors.New("mongo down")
	cases := []struct {
		name     string
		policy   *AuthPolicyService
		audience PolicyAudience
		want     bool
		wantErr  bool
	}{
		// Compatibility applies to the KEY, not the document: an absent key
		// in an existing auth document means legacy true (G6).
		{"absent key means true (operator)", newPolicy(map[string]string{}), PolicyAudienceOperator, true, false},
		{"absent key means true (client)", newPolicy(map[string]string{}), PolicyAudienceClient, true, false},
		{"explicit true", newPolicy(map[string]string{"passwordLoginEnabledAdmin": "true"}), PolicyAudienceOperator, true, false},
		{"explicit false", newPolicy(map[string]string{"passwordLoginEnabledAdmin": "false"}), PolicyAudienceOperator, false, false},
		{"canonical is case-insensitive and trimmed", newPolicy(map[string]string{"passwordLoginEnabledClient": "  False "}), PolicyAudienceClient, false, false},
		// Audience isolation: the client key never answers an operator read.
		{"audience isolation", newPolicy(map[string]string{"passwordLoginEnabledClient": "false"}), PolicyAudienceOperator, true, false},
		// Strictness: a PRESENT malformed or empty value is an outage, not a default.
		{"malformed present value", newPolicy(map[string]string{"passwordLoginEnabledAdmin": "treu"}), PolicyAudienceOperator, false, true},
		{"readBool truthiness is rejected", newPolicy(map[string]string{"passwordLoginEnabledAdmin": "1"}), PolicyAudienceOperator, false, true},
		{"empty present value", newPolicy(map[string]string{"passwordLoginEnabledAdmin": ""}), PolicyAudienceOperator, false, true},
		// Outages: missing document, read failure, nil wiring, unknown audience.
		{"missing auth document", &AuthPolicyService{cs: &stubReader{requiredMissing: true}}, PolicyAudienceOperator, false, true},
		{"repository failure", &AuthPolicyService{cs: &stubReader{rawErr: repoErr}}, PolicyAudienceOperator, false, true},
		{"nil service", nil, PolicyAudienceOperator, false, true},
		{"nil reader", &AuthPolicyService{}, PolicyAudienceOperator, false, true},
		{"unknown audience", newPolicy(map[string]string{}), PolicyAudience("service"), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.policy.PasswordLoginEnabled(ctx, tc.audience)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got (%v, nil)", got)
				}
				if !errors.Is(err, ErrAuthPolicyUnavailable) {
					t.Fatalf("error must wrap ErrAuthPolicyUnavailable, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// The sentinel must keep one identity across the iface boundary — the
// user module's client-user reset twin matches it with errors.Is.
func TestAuthPolicySentinels_IfaceIdentity(t *testing.T) {
	if !errors.Is(ErrAuthPolicyUnavailable, iface.ErrAuthPolicyUnavailable) {
		t.Fatal("services.ErrAuthPolicyUnavailable must BE iface.ErrAuthPolicyUnavailable")
	}
	if !errors.Is(ErrPasswordLoginDisabled, iface.ErrPasswordLoginDisabled) {
		t.Fatal("services.ErrPasswordLoginDisabled must BE iface.ErrPasswordLoginDisabled")
	}
}

func TestPasswordLoginDecision_BreakGlassIsOperatorOnly(t *testing.T) {
	ctx := context.Background()
	offBoth := map[string]string{
		"passwordLoginEnabledAdmin":  "false",
		"passwordLoginEnabledClient": "false",
	}

	t.Run("stored true is an ordinary allow, no break-glass claimed", func(t *testing.T) {
		p := newPolicy(map[string]string{"passwordLoginEnabledAdmin": "true"})
		p.SetOperatorBreakGlass(true)
		d, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator)
		if err != nil || !d.Allowed || d.BreakGlassUsed {
			t.Fatalf("want ordinary allow, got (%+v, %v)", d, err)
		}
	})
	t.Run("stored false without override stays false", func(t *testing.T) {
		p := newPolicy(offBoth)
		d, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator)
		if err != nil || d.Allowed || d.BreakGlassUsed {
			t.Fatalf("want plain deny, got (%+v, %v)", d, err)
		}
	})
	t.Run("override converts stored false, operator only", func(t *testing.T) {
		p := newPolicy(offBoth)
		p.SetOperatorBreakGlass(true)
		d, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator)
		if err != nil || !d.Allowed || !d.BreakGlassUsed {
			t.Fatalf("operator: want rescued allow, got (%+v, %v)", d, err)
		}
		cd, err := p.PasswordLoginDecision(ctx, PolicyAudienceClient)
		if err != nil || cd.Allowed || cd.BreakGlassUsed {
			t.Fatalf("client must never see the override, got (%+v, %v)", cd, err)
		}
	})
	t.Run("override converts a read failure, operator only", func(t *testing.T) {
		p := &AuthPolicyService{cs: &stubReader{rawErr: errors.New("mongo down")}}
		p.SetOperatorBreakGlass(true)
		d, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator)
		if err != nil || !d.Allowed || !d.BreakGlassUsed {
			t.Fatalf("operator outage under break-glass must rescue, got (%+v, %v)", d, err)
		}
		if _, err := p.PasswordLoginDecision(ctx, PolicyAudienceClient); err == nil {
			t.Fatal("client outage must stay an error under break-glass")
		}
	})
	t.Run("override never rescues an unknown audience", func(t *testing.T) {
		// The rescue is keyed on PolicyAudienceOperator specifically, not on
		// "the read failed and the override is set": an audience the key map
		// does not know must stay an outage even with break-glass armed.
		p := newPolicy(offBoth)
		p.SetOperatorBreakGlass(true)
		d, err := p.PasswordLoginDecision(ctx, PolicyAudience("service"))
		if !errors.Is(err, ErrAuthPolicyUnavailable) {
			t.Fatalf("want ErrAuthPolicyUnavailable, got %v", err)
		}
		if d.Allowed || d.BreakGlassUsed {
			t.Fatalf("want the zero decision, got %+v", d)
		}
	})
	t.Run("outage without override stays an error — never fails open", func(t *testing.T) {
		p := &AuthPolicyService{cs: &stubReader{requiredMissing: true}}
		if _, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator); !errors.Is(err, ErrAuthPolicyUnavailable) {
			t.Fatalf("want ErrAuthPolicyUnavailable, got %v", err)
		}
	})
	t.Run("nil service cannot be rescued", func(t *testing.T) {
		var p *AuthPolicyService
		if _, err := p.PasswordLoginDecision(ctx, PolicyAudienceOperator); !errors.Is(err, ErrAuthPolicyUnavailable) {
			t.Fatalf("want ErrAuthPolicyUnavailable, got %v", err)
		}
	})
	t.Run("OperatorBreakGlassConfigured is nil-safe and reports the flag", func(t *testing.T) {
		var pnil *AuthPolicyService
		if pnil.OperatorBreakGlassConfigured() {
			t.Fatal("nil service must report false")
		}
		p := newPolicy(nil)
		if p.OperatorBreakGlassConfigured() {
			t.Fatal("default must be false")
		}
		p.SetOperatorBreakGlass(true)
		if !p.OperatorBreakGlassConfigured() {
			t.Fatal("flag must latch")
		}
	})
}

// PR 3 §4.6: the middleware's StepUpPolicy adapter. It is a thin, strict
// projection of PasswordLoginEnabled onto the middleware's string-typed
// audience — including the two ways it must refuse: an audience it does
// not own, and a break-glass override it must not honour.
func TestPasswordReauthAllowed_AdapterContract(t *testing.T) {
	ctx := context.Background()
	p := newPolicy(map[string]string{"passwordLoginEnabledAdmin": "false"})
	if ok, err := p.PasswordReauthAllowed(ctx, "operator"); err != nil || ok {
		t.Fatalf("operator off → (false, nil), got (%v, %v)", ok, err)
	}
	if ok, err := p.PasswordReauthAllowed(ctx, "client"); err != nil || !ok {
		t.Fatalf("client untouched → (true, nil), got (%v, %v)", ok, err)
	}
	if _, err := p.PasswordReauthAllowed(ctx, "service"); !errors.Is(err, ErrAuthPolicyUnavailable) {
		t.Fatalf("unknown audience must be an outage, got %v", err)
	}
	p.SetOperatorBreakGlass(true)
	if ok, _ := p.PasswordReauthAllowed(ctx, "operator"); ok {
		t.Fatal("break-glass must never count as a durable method")
	}
}

// The IP scope carries its OWN pair, and it is much looser than the
// account pair: an egress address is not an account. Five wrong
// passwords among the hundreds of people behind one office NAT must not
// lock the office out for fifteen minutes.
func TestIPLockoutThreshold(t *testing.T) {
	cases := []struct {
		name string
		val  string
		want int
	}{
		{"absent", "", 100},
		{"blank", "   ", 100},
		{"malformed", "many", 100},
		{"zero", "0", 100},
		{"negative", "-4", 100},
		{"valid", "250", 250},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newPolicy(map[string]string{"ipLockoutThreshold": tc.val})
			if got := svc.IPLockoutThreshold(context.Background()); got != tc.want {
				t.Errorf("IPLockoutThreshold = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestIPLockoutDuration(t *testing.T) {
	cases := []struct {
		name string
		val  string
		want time.Duration
	}{
		{"absent", "", 15 * time.Minute},
		{"malformed", "soon", 15 * time.Minute},
		{"zero", "0s", 15 * time.Minute},
		{"valid", "1h", time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newPolicy(map[string]string{"ipLockoutDuration": tc.val})
			if got := svc.IPLockoutDuration(context.Background()); got != tc.want {
				t.Errorf("IPLockoutDuration = %v, want %v", got, tc.want)
			}
		})
	}
}

// A nil service / nil config service must answer the defaults, not
// panic — the same nil-tolerance every other accessor has.
func TestIPLockoutAccessors_NilTolerant(t *testing.T) {
	var svc *AuthPolicyService
	if got := svc.IPLockoutThreshold(context.Background()); got != 100 {
		t.Errorf("threshold on nil service = %d, want 100", got)
	}
	if got := svc.IPLockoutDuration(context.Background()); got != 15*time.Minute {
		t.Errorf("duration on nil service = %v, want 15m", got)
	}
}
