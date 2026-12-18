package cedar

import "testing"

// The tenant member list (tenant.member.read) is read only by who manages
// the tenant. Cedar mirrors SeedSystemRoles: org_owner and org_admin keep
// it, the org_member and org_viewer suffix permits no longer cover it. A
// principal holding org_member together with org_admin still reads it (the
// admin permit).
func TestTenantMemberListOnlyForWhoManagesTheTenant(t *testing.T) {
	e := newTestEngine(t, "production")
	tenant := Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}
	for _, tc := range []struct {
		roles []string
		want  bool
	}{
		{[]string{"org_owner"}, true},
		{[]string{"org_admin"}, true},
		{[]string{"org_member"}, false},
		{[]string{"org_viewer"}, false},
		{[]string{"org_member", "org_admin"}, true},
		// Legacy pre-split membership names read like org_member/org_viewer.
		{[]string{"operator"}, false},
		{[]string{"guest"}, false},
	} {
		p := Principal{UserUUID: "u1", SystemRole: "operator", TenantRoles: tc.roles}
		if d := e.IsAuthorized(p, "tenant.member.read", tenant); d.Allowed != tc.want {
			t.Errorf("%v: tenant.member.read allowed = %v, want %v (%+v)", tc.roles, d.Allowed, tc.want, d)
		}
		// The other reads are untouched.
		if d := e.IsAuthorized(p, "tenant.read", tenant); !d.Allowed {
			t.Errorf("%v: tenant.read must stay allowed: %+v", tc.roles, d)
		}
	}
}
