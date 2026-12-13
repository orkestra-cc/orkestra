package cedar

import (
	"testing"
	"time"
)

// newTestEngine builds an engine pinned to a specific environment. Tests
// that don't care about env can pass "development" which unlocks developer
// wildcards.
func newTestEngine(t *testing.T, env string) *Engine {
	t.Helper()
	e, err := New(env)
	if err != nil {
		t.Fatalf("New(%q): %v", env, err)
	}
	if e.PolicyCount() == 0 {
		t.Fatal("engine loaded zero policies — policies/ directory empty?")
	}
	return e
}

// decidedBy reports whether policyID is among the policies that produced
// this decision.
//
// Assert with this, never with `d.MatchedPolicy == id`. MatchedPolicy is
// only Reasons[0] (engine.go), and cedar-go does not define an order when
// more than one policy matches a request — so an equality assertion over a
// multi-match decision is a coin flip, and a regression that adds a second
// match silently degrades the guard to a 50% catch rate instead of failing.
// Membership is order-insensitive and keeps the assertion's strength.
func decidedBy(d Decision, policyID string) bool {
	for _, r := range d.Reasons {
		if r == policyID {
			return true
		}
	}
	return false
}

func TestPolicyLoadingNonEmpty(t *testing.T) {
	e := newTestEngine(t, "development")
	// Seven files, 28 policies at the time of writing:
	// platform.cedar 4, tenant_scope.cedar 10, tenant_roles.cedar 9
	// (4 legacy + 5 org_*), abac.cedar 2, capability_grants.cedar 1,
	// service_accounts.cedar 1, system_actions.cedar 1. The assertion is
	// deliberately a FLOOR, not an equality: it exists to catch a whole
	// file silently dropping out of the embed, not to be re-tallied
	// every time a policy is added.
	if got := e.PolicyCount(); got < 18 {
		t.Fatalf("policy count too low: got %d, want >= 18", got)
	}
}

func TestSuperAdminWildcardOnInternalTenant(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "super_admin"},
		"tenant.read",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("super_admin should be allowed: %+v", d)
	}
	if d.MatchedPolicy != "platform.super_admin.wildcard" {
		t.Fatalf("matched wrong policy: %s", d.MatchedPolicy)
	}
}

func TestAdministratorAllowedByDefault(t *testing.T) {
	e := newTestEngine(t, "production")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "administrator"},
		"authz.role.create",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("administrator should be allowed: %+v", d)
	}
}

func TestDeveloperProdReadOnly(t *testing.T) {
	e := newTestEngine(t, "production")

	readD := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "developer"},
		"tenant.read",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !readD.Allowed {
		t.Fatalf("developer should read in prod: %+v", readD)
	}

	mutD := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "developer"},
		"tenant.delete",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if mutD.Allowed {
		t.Fatalf("developer must NOT mutate in prod: %+v", mutD)
	}
}

func TestDeveloperNonProdWildcard(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "developer"},
		"tenant.delete",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("developer should have wildcard in dev: %+v", d)
	}
}

// TestSystemActionForbiddenOnExternalTenant proves the ADR-0001 tier guard:
// even a super_admin cannot run system.modules.admin against an external
// (client) tenant. forbid beats permit in Cedar.
func TestSystemActionForbiddenOnExternalTenant(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "super_admin"},
		"system.modules.admin",
		Resource{TenantUUID: "t-external", TenantKind: "external", TenantStatus: "active"},
	)
	if d.Allowed {
		t.Fatalf("super_admin must be forbidden on external tenant: %+v", d)
	}
}

// TestSystemActionAllowedOnInternalTenant mirror of the above — system
// actions on internal tenants remain permitted for an MFA-enrolled
// super_admin. Pre-Commit-C of Section B item #4 the fixture didn't
// set MFAEnrolled; after the MFA ABAC forbid landed, privileged admin-
// suffix actions require a second factor. Enrolling MFA here preserves
// the original intent (permit path works on internal tenants).
func TestSystemActionAllowedOnInternalTenant(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "super_admin", MFAEnrolled: true, AMR: []string{"pwd", "otp"}},
		"system.modules.admin",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("super_admin on internal tenant should be allowed: %+v", d)
	}
}

// TestInactiveTenantRejectsMutations: suspended/archived/purged tenants
// accept reads but deny updates, even for admins.
func TestInactiveTenantRejectsMutations(t *testing.T) {
	e := newTestEngine(t, "development")
	for _, status := range []string{"suspended", "archived", "purged"} {
		t.Run(status+"_blocks_update", func(t *testing.T) {
			d := e.IsAuthorized(
				Principal{UserUUID: "u1", SystemRole: "administrator"},
				"tenant.update",
				Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: status},
			)
			if d.Allowed {
				t.Fatalf("administrator must not mutate %s tenant: %+v", status, d)
			}
		})
		t.Run(status+"_permits_read", func(t *testing.T) {
			d := e.IsAuthorized(
				Principal{UserUUID: "u1", SystemRole: "administrator"},
				"tenant.read",
				Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: status},
			)
			if !d.Allowed {
				t.Fatalf("administrator must be able to read %s tenant: %+v", status, d)
			}
		})
	}
}

// TestTenantRoleManagerReadWrite: a tenant member with the "manager" role
// can read/update but not delete or admin.
func TestTenantRoleManagerReadWrite(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", SystemRole: "operator", TenantRoles: []string{"manager"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	if d := e.IsAuthorized(p, "tenant.update", r); !d.Allowed {
		t.Fatalf("manager should update: %+v", d)
	}
	if d := e.IsAuthorized(p, "tenant.delete", r); d.Allowed {
		t.Fatalf("manager must not delete: %+v", d)
	}
	if d := e.IsAuthorized(p, "system.modules.admin", r); d.Allowed {
		t.Fatalf("manager must not admin: %+v", d)
	}
}

// TestTenantRoleOperatorReadOnly: operator tenant-role = read + self only.
func TestTenantRoleOperatorReadOnly(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", SystemRole: "operator", TenantRoles: []string{"operator"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	if d := e.IsAuthorized(p, "tenant.read", r); !d.Allowed {
		t.Fatalf("operator should read: %+v", d)
	}
	if d := e.IsAuthorized(p, "tenant.update", r); d.Allowed {
		t.Fatalf("operator must not update: %+v", d)
	}
}

// TestUnknownPrincipalDenied: no system role, no tenant roles, no grant.
func TestUnknownPrincipalDenied(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1"},
		"tenant.read",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if d.Allowed {
		t.Fatalf("unroled principal must be denied: %+v", d)
	}
}

// TestCapabilityGrantInert: when RequiredCapability is empty the
// defense-in-depth forbid rule must not fire — a super_admin still gets
// the wildcard allow even though the tenant has no capabilities wired.
func TestCapabilityGrantInert(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.Evaluate(Request{
		Principal: Principal{UserUUID: "u1", SystemRole: "super_admin"},
		Action:    "rag.query",
		Resource:  Resource{TenantUUID: "t1", TenantKind: "external", TenantStatus: "active"},
	})
	if !d.Allowed {
		t.Fatalf("capability forbid must be inert without RequiredCapability: %+v", d)
	}
}

// TestCapabilityGrantForbidsUnentitled: when RequiredCapability is set
// and the principal lacks that capability, the forbid rule beats every
// permit — even super_admin's wildcard.
func TestCapabilityGrantForbidsUnentitled(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.Evaluate(Request{
		Principal:          Principal{UserUUID: "u1", SystemRole: "super_admin"},
		Action:             "rag.query",
		Resource:           Resource{TenantUUID: "t1", TenantKind: "external", TenantStatus: "active"},
		RequiredCapability: "rag.query",
	})
	if d.Allowed {
		t.Fatalf("unentitled capability must be forbidden: %+v", d)
	}
}

// TestCapabilityGrantPermitsEntitled: same request as above but with the
// capability present on the principal — the forbid rule stays silent and
// an existing permit wins.
func TestCapabilityGrantPermitsEntitled(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.Evaluate(Request{
		Principal: Principal{
			UserUUID:     "u1",
			SystemRole:   "super_admin",
			Capabilities: []string{"rag.query", "agents.run"},
		},
		Action:             "rag.query",
		Resource:           Resource{TenantUUID: "t1", TenantKind: "external", TenantStatus: "active"},
		RequiredCapability: "rag.query",
	})
	if !d.Allowed {
		t.Fatalf("entitled capability must be allowed: %+v", d)
	}
}

// ----- Org-role permits (Section B item #3, 2026-04-24) -----

// TestOrgOwnerAllInTenant: org_owner permits any action on the tenant —
// the org-side mirror of administrator-as-tenant-role. No system role
// needed; the binding alone is sufficient.
func TestOrgOwnerAllInTenant(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", TenantRoles: []string{"org_owner"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	for _, action := range []string{"tenant.read", "tenant.update", "tenant.delete", "billing.invoice.create"} {
		if d := e.IsAuthorized(p, action, r); !d.Allowed {
			t.Errorf("org_owner should be allowed for %s: %+v", action, d)
		}
	}
}

// TestOrgOwnerStillBlockedByTierForbid: even an org_owner cannot trigger
// system.* actions against an external tenant — tier-aware forbid wins.
func TestOrgOwnerStillBlockedByTierForbid(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", TenantRoles: []string{"org_owner"}},
		"system.modules.admin",
		Resource{TenantUUID: "t-ext", TenantKind: "external", TenantStatus: "active"},
	)
	if d.Allowed {
		t.Fatalf("tier-aware forbid must beat org_owner permit on external tenant: %+v", d)
	}
}

// TestOrgAdminBlocksDelete: org_admin permits read/create/update but
// never .delete actions.
func TestOrgAdminBlocksDelete(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", TenantRoles: []string{"org_admin"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	if d := e.IsAuthorized(p, "tenant.update", r); !d.Allowed {
		t.Errorf("org_admin should update: %+v", d)
	}
	if d := e.IsAuthorized(p, "billing.invoice.create", r); !d.Allowed {
		t.Errorf("org_admin should create: %+v", d)
	}
	if d := e.IsAuthorized(p, "billing.invoice.delete", r); d.Allowed {
		t.Errorf("org_admin must NOT delete: %+v", d)
	}
}

// TestOrgMemberReadAndSelf: org_member covers read/view/self/own suffixes
// and rejects everything else.
func TestOrgMemberReadAndSelf(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", TenantRoles: []string{"org_member"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	for _, action := range []string{"tenant.read", "user.self", "billing.invoice.read"} {
		if d := e.IsAuthorized(p, action, r); !d.Allowed {
			t.Errorf("org_member should be allowed for %s: %+v", action, d)
		}
	}
	for _, action := range []string{"tenant.update", "billing.invoice.create", "billing.invoice.delete"} {
		if d := e.IsAuthorized(p, action, r); d.Allowed {
			t.Errorf("org_member must NOT be allowed for %s: %+v", action, d)
		}
	}
}

// TestOrgBillingScopedToFinanceModules: org_billing permits any action
// under billing.*, payments.*, subscriptions.* (via the new action_module
// context field) and denies actions under any other module.
func TestOrgBillingScopedToFinanceModules(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", TenantRoles: []string{"org_billing"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	for _, action := range []string{
		"billing.invoice.create", "billing.invoice.delete", "billing.invoice.send",
		"payments.transaction.refund", "payments.method.manage",
		"subscriptions.client.manage", "subscriptions.subscription.view",
	} {
		if d := e.IsAuthorized(p, action, r); !d.Allowed {
			t.Errorf("org_billing should be allowed for finance action %s: %+v", action, d)
		}
	}
	for _, action := range []string{"tenant.read", "agents.query", "rag.query", "user.self"} {
		if d := e.IsAuthorized(p, action, r); d.Allowed {
			t.Errorf("org_billing must NOT touch non-finance action %s: %+v", action, d)
		}
	}
}

// TestOrgViewerReadOnly: org_viewer covers read+view suffixes only.
func TestOrgViewerReadOnly(t *testing.T) {
	e := newTestEngine(t, "development")
	p := Principal{UserUUID: "u1", TenantRoles: []string{"org_viewer"}}
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	if d := e.IsAuthorized(p, "tenant.read", r); !d.Allowed {
		t.Errorf("org_viewer should read: %+v", d)
	}
	if d := e.IsAuthorized(p, "billing.invoice.read", r); !d.Allowed {
		t.Errorf("org_viewer should view billing read action: %+v", d)
	}
	if d := e.IsAuthorized(p, "tenant.update", r); d.Allowed {
		t.Errorf("org_viewer must NOT update: %+v", d)
	}
}

// ----- ABAC attribute plumbing (Section B item #4, Commit A) -----

// TestPrincipalMFAAttributesDoNotBreakExistingPolicies: adding the
// mfa_enrolled + amr attributes must not change the outcome of any
// existing policy. The two signals exist only for new ABAC rules; legacy
// permits and forbids ignore them. Verifies by evaluating a representative
// slice with and without the attrs populated.
func TestPrincipalMFAAttributesDoNotBreakExistingPolicies(t *testing.T) {
	e := newTestEngine(t, "development")
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	cases := []struct {
		name  string
		p     Principal
		act   string
		allow bool
	}{
		{"super_admin_wildcard", Principal{UserUUID: "u", SystemRole: "super_admin"}, "tenant.read", true},
		{"org_owner_tenant_update", Principal{UserUUID: "u", TenantRoles: []string{"org_owner"}}, "tenant.update", true},
		{"org_viewer_denies_write", Principal{UserUUID: "u", TenantRoles: []string{"org_viewer"}}, "tenant.update", false},
		{"unknown_principal_denied", Principal{UserUUID: "u"}, "tenant.read", false},
	}
	for _, tc := range cases {
		t.Run(tc.name+"_no_mfa", func(t *testing.T) {
			d := e.IsAuthorized(tc.p, tc.act, r)
			if d.Allowed != tc.allow {
				t.Fatalf("without MFA attrs: want allow=%v, got %+v", tc.allow, d)
			}
		})
		t.Run(tc.name+"_with_mfa", func(t *testing.T) {
			p := tc.p
			p.MFAEnrolled = true
			p.AMR = []string{"pwd", "otp"}
			d := e.IsAuthorized(p, tc.act, r)
			if d.Allowed != tc.allow {
				t.Fatalf("with MFA attrs: want allow=%v, got %+v", tc.allow, d)
			}
			if len(d.Errors) > 0 {
				t.Fatalf("MFA attrs must not produce Cedar errors: %+v", d.Errors)
			}
		})
	}
}

// TestPrincipalRiskAttributesStamped: risk_score stamps as Long
// (multiplied by 100 since Cedar has no floats) and risk_level stamps
// as String when non-empty. Neither affects existing policies, which
// don't reference the attributes yet.
func TestPrincipalRiskAttributesStamped(t *testing.T) {
	e := newTestEngine(t, "development")
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	cases := []struct {
		name  string
		p     Principal
		allow bool
	}{
		{"score_zero_level_empty", Principal{UserUUID: "u", SystemRole: "super_admin"}, true},
		{"score_below_threshold", Principal{UserUUID: "u", SystemRole: "super_admin", RiskScore: 0.2, RiskLevel: "low"}, true},
		{"score_critical", Principal{UserUUID: "u", SystemRole: "super_admin", RiskScore: 0.95, RiskLevel: "critical", MFAEnrolled: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := e.IsAuthorized(tc.p, "tenant.read", r)
			if d.Allowed != tc.allow {
				t.Fatalf("want allow=%v, got %+v", tc.allow, d)
			}
			if len(d.Errors) > 0 {
				t.Fatalf("risk attributes must not produce Cedar errors: %+v", d.Errors)
			}
		})
	}
}

// TestInactiveTenantStatusFlowsThrough: sanity checks that the resource's
// TenantStatus really drives tenant_scope.cedar now that the shadow
// evaluator threads the real value instead of hardcoding "active". Cedar
// engine tests have always been able to set status directly; this is a
// redundant assertion in the engine layer. The service-layer test in
// services/service_test.go covers the lookup wiring.
func TestInactiveTenantStatusFlowsThrough(t *testing.T) {
	e := newTestEngine(t, "development")
	suspended := e.IsAuthorized(
		Principal{UserUUID: "u", SystemRole: "administrator"},
		"tenant.update",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "suspended"},
	)
	if suspended.Allowed {
		t.Errorf("suspended tenant must reject update: %+v", suspended)
	}
	active := e.IsAuthorized(
		Principal{UserUUID: "u", SystemRole: "administrator"},
		"tenant.update",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !active.Allowed {
		t.Errorf("active tenant must permit update: %+v", active)
	}
}

// ----- ABAC context plumbing (Section B item #4, Commit B) -----

func TestClassifyIP(t *testing.T) {
	cases := map[string]string{
		"":                "unknown",
		"not-an-ip":       "unknown",
		"127.0.0.1":       "loopback",
		"::1":             "loopback",
		"10.0.0.1":        "private",
		"192.168.1.1":     "private",
		"172.16.4.5":      "private",
		"169.254.1.1":     "private", // link-local
		"fd00::1":         "private",
		"8.8.8.8":         "public",
		"1.1.1.1":         "public",
		"203.0.113.5":     "public",
		"203.0.113.5:443": "public", // host:port strips correctly
		"[::1]:8080":      "loopback",
	}
	for in, want := range cases {
		if got := classifyIP(in); got != want {
			t.Errorf("classifyIP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWeekdayShort(t *testing.T) {
	cases := map[time.Weekday]string{
		time.Sunday:    "sun",
		time.Monday:    "mon",
		time.Tuesday:   "tue",
		time.Wednesday: "wed",
		time.Thursday:  "thu",
		time.Friday:    "fri",
		time.Saturday:  "sat",
	}
	for d, want := range cases {
		if got := weekdayShort(d); got != want {
			t.Errorf("weekdayShort(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestContextAttributesDoNotBreakExistingPolicies: stamping hour_utc,
// weekday, ip_bucket on every request must not change the outcome of any
// existing policy. Exercises the same representative slice as the MFA
// smoke test (Commit A) through a deterministic clock and a set of IPs
// covering each bucket.
func TestContextAttributesDoNotBreakExistingPolicies(t *testing.T) {
	e := newTestEngine(t, "development")
	// Pin the clock to a Tuesday 10:00 UTC so the output is reproducible.
	e.clock = func() time.Time { return time.Date(2026, 4, 21, 10, 0, 0, 0, time.UTC) }
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	cases := []struct {
		name  string
		p     Principal
		act   string
		ip    string
		allow bool
	}{
		{"super_admin_loopback", Principal{UserUUID: "u", SystemRole: "super_admin"}, "tenant.read", "127.0.0.1", true},
		{"org_owner_private", Principal{UserUUID: "u", TenantRoles: []string{"org_owner"}}, "tenant.update", "10.0.0.1", true},
		{"org_viewer_public_denies_write", Principal{UserUUID: "u", TenantRoles: []string{"org_viewer"}}, "tenant.update", "8.8.8.8", false},
		{"unknown_principal_denied_regardless_of_ip", Principal{UserUUID: "u"}, "tenant.read", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := e.Evaluate(Request{
				Principal: tc.p,
				Action:    tc.act,
				Resource:  r,
				ClientIP:  tc.ip,
			})
			if d.Allowed != tc.allow {
				t.Fatalf("want allow=%v, got %+v", tc.allow, d)
			}
			if len(d.Errors) > 0 {
				t.Fatalf("context attributes must not produce Cedar errors: %+v", d.Errors)
			}
		})
	}
}

// ----- ABAC policy behavior (Section B item #4, Commit C) -----

// TestABACRequireMFAForAdminSuffix_BlocksPrivilegedWithoutMFA: a
// super_admin hitting a .admin action without a second factor is
// denied by abac.require_mfa_for_admin_suffix. The forbid wins over
// platform.super_admin.wildcard.
func TestABACRequireMFAForAdminSuffix_BlocksPrivilegedWithoutMFA(t *testing.T) {
	e := newTestEngine(t, "development")
	for _, role := range []string{"super_admin", "administrator"} {
		t.Run(role, func(t *testing.T) {
			d := e.IsAuthorized(
				Principal{UserUUID: "u", SystemRole: role, MFAEnrolled: false},
				"system.users.admin",
				Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
			)
			if d.Allowed {
				t.Fatalf("%s without MFA must be forbidden on admin action: %+v", role, d)
			}
			if d.MatchedPolicy != "abac.require_mfa_for_admin_suffix" {
				t.Errorf("expected abac MFA forbid, got %q", d.MatchedPolicy)
			}
		})
	}
}

// TestABACRequireMFAForAdminSuffix_PermitsWithMFA: same principal and
// action as above, but MFAEnrolled=true. The forbid stays silent and
// the wildcard permits. Captures the intended "enrolled session gets
// through" contract.
func TestABACRequireMFAForAdminSuffix_PermitsWithMFA(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true, AMR: []string{"pwd", "otp"}},
		"system.users.admin",
		Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("super_admin with MFA must be allowed: %+v", d)
	}
}

// TestABACRequireMFAForAdminSuffix_IgnoresNonAdminSuffix: the forbid is
// scoped to action_suffix == "admin" — a super_admin without MFA on a
// read action is not impacted.
func TestABACRequireMFAForAdminSuffix_IgnoresNonAdminSuffix(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: false},
		"tenant.read",
		Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("non-admin suffix must not trigger MFA forbid: %+v", d)
	}
}

// TestABACRequireMFAForAdminSuffix_IgnoresNonPrivilegedRole: operator
// (not administrator/super_admin) on a .admin action is not blocked by
// this specific forbid — the existing RBAC gate is what denies them.
// This test documents the scope; a regression that widened the rule to
// all principals would break it.
func TestABACRequireMFAForAdminSuffix_IgnoresNonPrivilegedRole(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u", SystemRole: "operator", MFAEnrolled: false},
		"system.users.admin",
		Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
	)
	// operator reaches system.users.admin through no permit, and since
	// system_actions.cedar landed the deny is stated outright by
	// system_actions.require_platform_role — either way it must NOT be
	// via abac.require_mfa_for_admin_suffix.
	//
	// The assertion is membership in Reasons, not equality on
	// MatchedPolicy: with a second forbid now matching this request,
	// equality would let the very regression this test exists to catch —
	// widening the MFA rule to all principals — pass whenever cedar-go
	// happened to order the other forbid first. Measured at review: 3 of
	// 6 runs. Membership fails it every time.
	if d.Allowed {
		t.Fatalf("operator should not reach system.users.admin: %+v", d)
	}
	if decidedBy(d, "abac.require_mfa_for_admin_suffix") {
		t.Errorf("non-privileged role must not trip the MFA forbid, reasons=%v", d.Reasons)
	}
}

// TestABACDenySystemFromPublicIP_ProdBlocks: the four system.* actions
// originating from a public IP in production are forbidden. Checks each
// action in turn so a drift between the list in the policy and the one
// in tenant_scope.cedar shows up as a specific failure.
func TestABACDenySystemFromPublicIP_ProdBlocks(t *testing.T) {
	e := newTestEngine(t, "production")
	for _, act := range []string{
		"system.modules.admin",
		"system.tenants.admin",
		"system.users.admin",
		"system.users.mfa_reset",
	} {
		t.Run(act, func(t *testing.T) {
			d := e.Evaluate(Request{
				Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
				Action:    act,
				Resource:  Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
				ClientIP:  "8.8.8.8",
			})
			if d.Allowed {
				t.Fatalf("public-IP %s in prod must be forbidden: %+v", act, d)
			}
			if d.MatchedPolicy != "abac.deny_system_actions_from_public_ip_in_prod" {
				t.Errorf("expected abac IP forbid, got %q", d.MatchedPolicy)
			}
		})
	}
}

// TestABACDenySystemFromPublicIP_NonProdPermits: outside production the
// rule is inert. A super_admin on 8.8.8.8 calling system.modules.admin
// in development is allowed (subject to other policies).
func TestABACDenySystemFromPublicIP_NonProdPermits(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.Evaluate(Request{
		Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
		Action:    "system.modules.admin",
		Resource:  Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
		ClientIP:  "8.8.8.8",
	})
	if !d.Allowed {
		t.Fatalf("public-IP in dev must not trip the prod-only forbid: %+v", d)
	}
}

// TestABACDenySystemFromPublicIP_PrivateIPPermits: an operator coming
// in over the office VPN in production is permitted; the forbid is
// public-IP-only by design so internal mesh traffic isn't blocked.
func TestABACDenySystemFromPublicIP_PrivateIPPermits(t *testing.T) {
	e := newTestEngine(t, "production")
	d := e.Evaluate(Request{
		Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
		Action:    "system.modules.admin",
		Resource:  Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
		ClientIP:  "10.0.0.5",
	})
	if !d.Allowed {
		t.Fatalf("private-IP in prod must be allowed: %+v", d)
	}
}

// TestABACDenySystemFromPublicIP_UnknownBucketPermits: no IP on the
// request (background jobs, AI sidecar S2S) buckets as "unknown" and
// must not be blocked — only explicit "public" trips the forbid.
func TestABACDenySystemFromPublicIP_UnknownBucketPermits(t *testing.T) {
	e := newTestEngine(t, "production")
	d := e.Evaluate(Request{
		Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
		Action:    "system.modules.admin",
		Resource:  Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"},
		ClientIP:  "", // unknown bucket
	})
	if !d.Allowed {
		t.Fatalf("unknown-bucket in prod must be allowed: %+v", d)
	}
}

// TestCapabilityGrantForbidsWhenWrongCapabilityHeld: holding a different
// capability than the one the request requires still trips forbid.
func TestCapabilityGrantForbidsWhenWrongCapabilityHeld(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.Evaluate(Request{
		Principal: Principal{
			UserUUID:     "u1",
			SystemRole:   "administrator",
			Capabilities: []string{"agents.run"},
		},
		Action:             "rag.query",
		Resource:           Resource{TenantUUID: "t1", TenantKind: "external", TenantStatus: "active"},
		RequiredCapability: "rag.query",
	})
	if d.Allowed {
		t.Fatalf("mismatched capability must be forbidden: %+v", d)
	}
}

// ----- Platform-reserved system.* actions (PR C, spec D23 / audit H-5) -----

// TestSystemActions_TenantRolesCannotHoldSystemActions: every permit in
// tenant_roles.cedar is written for a tenant RESOURCE with no constraint
// on the action, so on an internal tenant those permits fire on system.*
// actions too. Under CEDAR_ENFORCE_ACTIONS that is how an org_owner — a
// TENANT role — would come to hold system.users.admin. Cedar forbids
// outrank permits, so system_actions.cedar closes every one of them,
// present and future, with a single rule.
//
// SystemRole: "" is load-bearing here, not incidental: the engine stamps
// system_role only when non-empty, so these principals carry NO
// system_role attribute at all. The cases therefore also pin the `has`
// guard — inverting it to `principal has system_role && …` would make
// the forbid inert for exactly the principals it exists to stop.
func TestSystemActions_TenantRolesCannotHoldSystemActions(t *testing.T) {
	e := newTestEngine(t, "development")
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	cases := []struct {
		name        string
		systemRole  string
		tenantRoles []string
		action      string
	}{
		{"org_owner + system.users.admin", "", []string{"org_owner"}, "system.users.admin"},
		{"org_admin + system.modules.admin", "", []string{"org_admin"}, "system.modules.admin"},
		{"legacy administrator tenant role", "", []string{"administrator"}, "system.users.admin"},
		{"org_member", "", []string{"org_member"}, "system.users.admin"},
		// A present-but-unprivileged system_role exercises the other
		// branch of the guard: the attribute exists, its value is not
		// one of the three platform roles.
		{"operator system role + org_owner", "operator", []string{"org_owner"}, "system.users.admin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := e.IsAuthorized(
				Principal{UserUUID: "u1", SystemRole: tc.systemRole, TenantRoles: tc.tenantRoles},
				tc.action, r,
			)
			if d.Allowed {
				t.Fatalf("%s must be DENIED: a tenant role is not a platform role (matched=%q)", tc.action, d.MatchedPolicy)
			}
			if !decidedBy(d, "system_actions.require_platform_role") {
				t.Errorf("expected the system-action forbid among the reasons, got %v", d.Reasons)
			}
			// An absent system_role attribute must not produce a Cedar
			// evaluation error — the `has` guard short-circuits before
			// the attribute is read.
			if len(d.Errors) > 0 {
				t.Errorf("forbid must not produce Cedar errors: %+v", d.Errors)
			}
		})
	}
}

// TestSystemActions_PlatformRolesStillAllowed: the three platform system
// roles keep their system actions. MFA is enrolled because
// abac.require_mfa_for_admin_suffix independently forbids an admin-suffix
// action for super_admin/administrator without a second factor — without
// it this test would pass for the wrong reason.
func TestSystemActions_PlatformRolesStillAllowed(t *testing.T) {
	e := newTestEngine(t, "development")
	r := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	for _, role := range []string{"super_admin", "administrator", "developer"} {
		t.Run(role, func(t *testing.T) {
			d := e.IsAuthorized(
				Principal{UserUUID: "u1", SystemRole: role, MFAEnrolled: true, AMR: []string{"pwd", "otp"}},
				"system.users.admin", r,
			)
			if !d.Allowed {
				t.Fatalf("%s must keep system.users.admin (matched=%q)", role, d.MatchedPolicy)
			}
		})
	}
}

// TestSystemActions_DeveloperUnchangedInNonProd: developer stays in the
// exempt set. The role table already bounds it to read-only in
// production and platform.developer.prod_readonly mirrors that — the
// forbid governs WHO may hold system actions, the permits govern WHICH.
// Env is an engine construction parameter, hence a second engine.
func TestSystemActions_DeveloperUnchangedInNonProd(t *testing.T) {
	e := newTestEngine(t, "staging")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", SystemRole: "developer"},
		"system.modules.admin",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("developer's non-prod behaviour is unchanged by this rule (matched=%q)", d.MatchedPolicy)
	}
}

// TestSystemActions_NonSystemActionsUnaffected: the forbid keys on
// context.action_module == "system", so an org_owner still owns its
// tenant. The full Resource fixture matters — the engine adds the
// resource entity only when TenantUUID != "", and the org_owner permit
// requires `resource is Orkestra::Tenant`.
func TestSystemActions_NonSystemActionsUnaffected(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(
		Principal{UserUUID: "u1", TenantRoles: []string{"org_owner"}},
		"tenant.update",
		Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"},
	)
	if !d.Allowed {
		t.Fatalf("the forbid must fire only on system.* actions (matched=%q)", d.MatchedPolicy)
	}
	if !decidedBy(d, "tenant_roles.org_owner.all_in_tenant") {
		t.Errorf("expected the org_owner permit among the reasons, got %v", d.Reasons)
	}
}

// --- platform roles at global scope (evaluator rule 2b) -----------------

// A platform manager holds read/create/update when no tenant is in scope,
// never delete, never a system.* action, and never the platform
// user-management keys; inside a tenant the system role conveys nothing
// (tenant_roles decide).
func TestPlatformManagerGlobalScope(t *testing.T) {
	e := newTestEngine(t, "production")
	p := Principal{UserUUID: "u1", SystemRole: "manager", MFAEnrolled: true}
	global := Resource{}
	tenant := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}

	for _, action := range []string{"crm.contact.read", "billing.invoice.create", "reports.definition.update", "user.self", "user.avatar.self"} {
		if d := e.IsAuthorized(p, action, global); !d.Allowed {
			t.Errorf("manager at global scope should be allowed %s: %+v", action, d)
		}
		if d := e.IsAuthorized(p, action, tenant); d.Allowed {
			t.Errorf("manager inside a tenant must NOT be allowed %s from the system role: %+v", action, d)
		}
	}
	for _, action := range []string{"user.read", "user.create", "user.update", "user.delete", "system.users.admin", "system.modules.admin", "billing.invoice.delete"} {
		if d := e.IsAuthorized(p, action, global); d.Allowed {
			t.Errorf("manager at global scope must NOT be allowed %s: %+v", action, d)
		}
	}
}

// Operator and guest keep their read (and, for operator, self-service)
// keys at global scope, except user.read: the platform user directory
// (/v1/users, /v1/admin/client-users) is not theirs to read (personal
// data).
func TestPlatformOperatorAndGuestGlobalScope(t *testing.T) {
	e := newTestEngine(t, "production")
	global := Resource{}

	op := Principal{UserUUID: "u1", SystemRole: "operator"}
	for _, action := range []string{"crm.contact.read", "user.self", "user.avatar.self"} {
		if d := e.IsAuthorized(op, action, global); !d.Allowed {
			t.Errorf("operator at global scope should be allowed %s: %+v", action, d)
		}
	}
	for _, action := range []string{"user.read", "user.create", "user.update", "user.delete", "system.users.admin"} {
		if d := e.IsAuthorized(op, action, global); d.Allowed {
			t.Errorf("operator at global scope must NOT be allowed %s: %+v", action, d)
		}
	}

	guest := Principal{UserUUID: "u2", SystemRole: "guest"}
	if d := e.IsAuthorized(guest, "crm.contact.read", global); !d.Allowed {
		t.Errorf("guest at global scope should keep the other read keys: %+v", d)
	}
	for _, action := range []string{"user.read", "user.self", "user.create", "user.update", "user.delete"} {
		if d := e.IsAuthorized(guest, action, global); d.Allowed {
			t.Errorf("guest at global scope must NOT be allowed %s: %+v", action, d)
		}
	}
}

// The explicit user.* permits agree with the matrix for every platform role.
func TestUserKeysPerPlatformRole(t *testing.T) {
	e := newTestEngine(t, "production")
	global := Resource{}
	want := map[string]map[string]bool{
		"super_admin":   {"user.read": true, "user.create": true, "user.update": true, "user.delete": true},
		"administrator": {"user.read": true, "user.create": true, "user.update": true, "user.delete": true},
		"manager":       {"user.read": false, "user.create": false, "user.update": false, "user.delete": false},
		"operator":      {"user.read": false, "user.create": false, "user.update": false, "user.delete": false},
		"guest":         {"user.read": false, "user.create": false, "user.update": false, "user.delete": false},
	}
	for role, actions := range want {
		p := Principal{UserUUID: "u-" + role, SystemRole: role, MFAEnrolled: true}
		for action, allowed := range actions {
			if d := e.IsAuthorized(p, action, global); d.Allowed != allowed {
				t.Errorf("%s / %s at global scope = %v, want %v: %+v", role, action, d.Allowed, allowed, d)
			}
		}
	}
}

// --- user-admin keys keep the system.users.admin restrictions ----------

// The user.* keys replaced system.users.admin on the user routes; a
// deployment enforcing them must keep the MFA and public-IP forbids that
// gate had.
func TestABACUserAdminRequiresMFA(t *testing.T) {
	e := newTestEngine(t, "development")
	global := Resource{}
	for _, role := range []string{"super_admin", "administrator"} {
		for _, act := range []string{"user.read", "user.create", "user.update", "user.delete"} {
			d := e.IsAuthorized(Principal{UserUUID: "u", SystemRole: role, MFAEnrolled: false}, act, global)
			if d.Allowed || !decidedBy(d, "abac.require_mfa_for_user_admin") {
				t.Errorf("%s without MFA on %s: want the MFA forbid, got %+v", role, act, d)
			}
		}
	}
	d := e.IsAuthorized(Principal{UserUUID: "u", SystemRole: "administrator", MFAEnrolled: true, AMR: []string{"pwd", "otp"}}, "user.update", global)
	if !d.Allowed {
		t.Fatalf("administrator with MFA must keep user.update at global scope: %+v", d)
	}
	// The manager holds no user-admin key, with or without MFA.
	for _, act := range []string{"user.read", "user.create", "user.update"} {
		d := e.IsAuthorized(Principal{UserUUID: "u", SystemRole: "manager", MFAEnrolled: true, AMR: []string{"pwd", "otp"}}, act, global)
		if d.Allowed {
			t.Errorf("manager with MFA must not hold %s at global scope: %+v", act, d)
		}
	}
	d = e.IsAuthorized(Principal{UserUUID: "u", SystemRole: "operator", MFAEnrolled: false}, "user.read", global)
	if decidedBy(d, "abac.require_mfa_for_user_admin") {
		t.Errorf("a read-only role must not trip the user-admin MFA forbid: %v", d.Reasons)
	}
}

func TestABACUserAdminFromPublicIPInProd(t *testing.T) {
	e := newTestEngine(t, "production")
	for _, act := range []string{"user.read", "user.create", "user.update", "user.delete"} {
		d := e.Evaluate(Request{
			Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
			Action:    act,
			Resource:  Resource{},
			ClientIP:  "8.8.8.8",
		})
		if d.Allowed || !decidedBy(d, "abac.deny_user_admin_from_public_ip_in_prod") {
			t.Errorf("public-IP %s in prod: want the IP forbid, got %+v", act, d)
		}
	}
	d := newTestEngine(t, "development").Evaluate(Request{
		Principal: Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true},
		Action:    "user.update",
		Resource:  Resource{},
		ClientIP:  "8.8.8.8",
	})
	if !d.Allowed {
		t.Fatalf("outside production the IP forbid is inert: %+v", d)
	}
}

// The manager's seeded row carries no tenant administration key (authz.*,
// tenant.*); the global manager permit mirrors it, as it mirrors the
// user-management exclusion. Work keys stay.
func TestManagerGlobalPermitMirrorsTheRowWithoutTenantAdministration(t *testing.T) {
	e := newTestEngine(t, "production")
	p := Principal{UserUUID: "u-m", SystemRole: "manager", MFAEnrolled: true}
	global := Resource{}
	for _, act := range []string{"tenant.update", "tenant.member.invite", "tenant.read", "authz.role.create", "authz.binding.create", "authz.role.read"} {
		if d := e.IsAuthorized(p, act, global); d.Allowed {
			t.Errorf("manager / %s at global scope = allowed, want denied: %+v", act, d)
		}
	}
	for _, act := range []string{"crm.contact.write", "crm.contact.read", "sample.run.create"} {
		if d := e.IsAuthorized(p, act, global); !d.Allowed {
			t.Errorf("manager / %s at global scope = denied, want allowed: %+v", act, d)
		}
	}
}

// The operator and guest rows carry no platform-reserved (System) key
// their module does not mark PlatformRoleGrant, because evaluator rule
// 2b never conveyed one. The global permits mirror the rows through
// context.platform_reserved and context.platform_role_grant, so a
// reserved key outside the "system" module (notification.log.read,
// llm.usage.read, retrieval.corpus.read, auth.service_accounts.read) is
// no longer a Cedar-only allow — which in production logged a divergence
// at Error level on every such check. A marked key the suffix rule
// admits stays allowed, as on the row; an unreserved key is unchanged.
func TestPlatformOperatorAndGuestGlobalScope_ReservedKeysFollowTheRow(t *testing.T) {
	e := newTestEngine(t, "production")
	for _, role := range []string{"operator", "guest"} {
		p := Principal{UserUUID: "u-" + role, SystemRole: role}
		for _, action := range []string{"notification.log.read", "llm.usage.read", "llm.admin.read", "retrieval.corpus.read", "auth.service_accounts.read"} {
			d := e.Evaluate(Request{Principal: p, Action: action, PlatformReserved: true})
			if d.Allowed {
				t.Errorf("%s at global scope must NOT be allowed the reserved %s: %+v", role, action, d)
			}
		}
		marked := e.Evaluate(Request{Principal: p, Action: "rep.definition.read", PlatformReserved: true, PlatformRoleGrant: true})
		if !marked.Allowed {
			t.Errorf("%s at global scope keeps a reserved key marked PlatformRoleGrant: %+v", role, marked)
		}
		plain := e.Evaluate(Request{Principal: p, Action: "crm.contact.read"})
		if !plain.Allowed {
			t.Errorf("%s at global scope keeps an unreserved read key: %+v", role, plain)
		}
	}
}

// TestPINLoginPermitForOperatorAtGlobalScope mirrors the SeedSystemRoles
// grant of auth.pin_login to operator.
func TestPINLoginPermitForOperatorAtGlobalScope(t *testing.T) {
	e := newTestEngine(t, "development")
	d := e.IsAuthorized(Principal{UserUUID: "u", SystemRole: "operator"}, "auth.pin_login", Resource{})
	if !d.Allowed || d.MatchedPolicy != "platform.operator.global_pin_login" {
		t.Fatalf("operator at global scope: %+v", d)
	}
	g := e.IsAuthorized(Principal{UserUUID: "u", SystemRole: "guest"}, "auth.pin_login", Resource{})
	if g.Allowed {
		t.Fatalf("guest must not hold auth.pin_login: %+v", g)
	}
}

// TestABACPINSessionForbids: a PIN session never reaches a destructive,
// administrative or system action, even for a role the table would allow.
func TestABACPINSessionForbids(t *testing.T) {
	e := newTestEngine(t, "development")
	pin := Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true, AMR: []string{"pin"}}
	for action, policy := range map[string]string{
		"user.delete":                  "abac.pin_session_no_destructive",
		"auth.service_accounts.manage": "abac.pin_session_no_destructive",
		"system.users.read":            "abac.pin_session_no_system",
	} {
		d := e.IsAuthorized(pin, action, Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"})
		if d.Allowed || d.MatchedPolicy != policy {
			t.Fatalf("%s: %+v, want forbidden by %s", action, d, policy)
		}
	}
	if d := e.IsAuthorized(pin, "user.read", Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"}); !d.Allowed {
		t.Fatalf("a PIN session may still read: %+v", d)
	}
	pwd := Principal{UserUUID: "u", SystemRole: "super_admin", MFAEnrolled: true, AMR: []string{"pwd", "otp"}}
	if d := e.IsAuthorized(pwd, "user.delete", Resource{TenantUUID: "t", TenantKind: "internal", TenantStatus: "active"}); !d.Allowed {
		t.Fatalf("the forbid must not touch a non-PIN session: %+v", d)
	}
}
