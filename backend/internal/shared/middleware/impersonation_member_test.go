package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	authModels "github.com/orkestra/backend/internal/core/auth/models"
	authServices "github.com/orkestra/backend/internal/core/auth/services"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// The tests in this file use the claims shape the issuer really mints
// (jwt_service.go GenerateEnhancedAccessToken): an operator token stamps
// ActingTenantID = TenantFallbackID = its home tenant. The older
// impersonation tests build claims with no audience and no acting tenant,
// which is why they never saw a member of one tenant land back in it when
// asking for another.

const (
	homeTenant  = "tenant-A"
	otherTenant = "tenant-B"
	ghostTenant = "tenant-ghost" // no such tenant
)

func homeMembership() authModels.TenantMembership {
	return authModels.TenantMembership{TenantUUID: homeTenant, TenantKind: iface.TenantKindInternal, Roles: []string{"org_owner"}}
}

// operatorClaims mirrors an operator-audience access token. With a home
// membership the issuer stamps it as both the acting and the fallback
// tenant; with none, both stay empty.
func operatorClaims(userUUID, systemRole string, member bool) *authModels.JWTClaims {
	c := &authModels.JWTClaims{
		UserUUID:   userUUID,
		Email:      userUUID + "@example.test",
		SystemRole: systemRole,
		Audience:   authServices.AudienceOperator,
	}
	if member {
		c.Memberships = []authModels.TenantMembership{homeMembership()}
		c.TenantFallbackID = homeTenant
		c.ActingTenantID = homeTenant
		c.ActingTenantKind = iface.TenantKindInternal
	}
	return c
}

func twoTenants() *fakeTenantProvider {
	return &fakeTenantProvider{tenants: map[string]*iface.Tenant{
		homeTenant:  {UUID: homeTenant, Kind: iface.TenantKindInternal, Name: "A", Slug: "a", IsCompany: true},
		otherTenant: {UUID: otherTenant, Kind: iface.TenantKindExternal, Name: "B", Slug: "b", IsCompany: true},
	}}
}

type tenantOutcome struct {
	status        int    // 0 = the handler ran
	tenant        string // resolved tenant seen by the handler ("" = none)
	impersonating bool
	audits        int
}

// runSetUserContext sends X-Tenant-ID = header and, when impersonate is
// given, X-Impersonate-Tenant-ID = impersonate[0] — the explicit opt-in
// without which no request impersonates.
func runSetUserContext(t *testing.T, claims *authModels.JWTClaims, canAdminTenants bool, method, header string, impersonate ...string) tenantOutcome {
	t.Helper()
	sink := &capturingSink{}
	m := newTestMiddleware(&fakeAuthz{allow: canAdminTenants, forPerm: "system.tenants.admin"}, twoTenants(), sink)

	req := httptest.NewRequest(method, "/v1/crm/persons", nil)
	if header != "" {
		req.Header.Set(TenantIDHeader, header)
	}
	if len(impersonate) > 0 && impersonate[0] != "" {
		req.Header.Set(ImpersonateTenantHeader, impersonate[0])
	}
	rec := httptest.NewRecorder()

	var seen context.Context
	m.setUserContext(rec, req, claims, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = r.Context()
	}))

	out := tenantOutcome{audits: len(sink.events)}
	if seen == nil {
		out.status = rec.Code
		return out
	}
	out.tenant, _ = ctxauth.GetTenantID(seen)
	out.impersonating = ctxauth.IsImpersonating(seen)
	return out
}

// TestSetUserContext_OperatorTenantMatrix is the role × header table of the
// tenant resolution and of the explicit impersonation opt-in. The rule it pins: an
// X-Tenant-ID naming a tenant the caller is not a member of enters THAT
// tenant through the audited impersonation bypass only when the request
// also names it in X-Impersonate-Tenant-ID and the caller holds
// system.tenants.admin; otherwise it is refused with 403 — never the
// caller's home tenant. Without the header, or with the header of a tenant
// the caller belongs to, nothing changes, opt-in or not.
func TestSetUserContext_OperatorTenantMatrix(t *testing.T) {
	type user struct {
		name            string
		systemRole      string
		member          bool
		canAdminTenants bool // holds system.tenants.admin (global)
	}
	users := []user{
		{"administrator member of A", "administrator", true, true},
		{"administrator without memberships", "administrator", false, true},
		{"super_admin member of A", "super_admin", true, true},
		{"manager member of A", "manager", true, false},
		{"operator member of A", "operator", true, false},
	}

	for _, u := range users {
		for _, header := range []string{homeTenant, otherTenant, "", ghostTenant} {
			for _, optIn := range []bool{false, true} {
				name := u.name + "/header=" + header
				if header == "" {
					name = u.name + "/no header"
				}
				impersonate := ""
				if optIn {
					name += "/opt-in"
					impersonate = header
				}
				t.Run(name, func(t *testing.T) {
					got := runSetUserContext(t, operatorClaims("u-"+u.systemRole, u.systemRole, u.member), u.canAdminTenants, http.MethodGet, header, impersonate)

					var want tenantOutcome
					switch {
					case header == "" && u.member:
						want = tenantOutcome{tenant: homeTenant}
					case header == "":
						want = tenantOutcome{} // no tenant: only RequireGlobal routes run
					case header == homeTenant && u.member:
						// A member is a member: the opt-in changes nothing.
						want = tenantOutcome{tenant: homeTenant}
					case header == ghostTenant:
						want = tenantOutcome{status: http.StatusForbidden}
					case u.canAdminTenants && optIn:
						want = tenantOutcome{tenant: header, impersonating: true, audits: 1}
					default:
						// Not a member and no explicit opt-in (or no right to
						// it): refused, even for system.tenants.admin.
						want = tenantOutcome{status: http.StatusForbidden}
					}
					if got != want {
						t.Fatalf("got %+v, want %+v", got, want)
					}
				})
			}
		}
	}
}

// TestSetUserContext_ImpersonationOptInMustNameTheRequestedTenant: the
// opt-in names the tenant it consents to. One that names another tenant
// than X-Tenant-ID, or comes without X-Tenant-ID, consents to nothing the
// request asks for: 403, no impersonation, no audit row — and never the
// home tenant.
func TestSetUserContext_ImpersonationOptInMustNameTheRequestedTenant(t *testing.T) {
	admin := operatorClaims("u-admin", "administrator", true)
	for _, tc := range []struct {
		name, header, impersonate string
	}{
		{"opt-in for another tenant", otherTenant, ghostTenant},
		{"opt-in for the home tenant, header of another", otherTenant, homeTenant},
		{"opt-in without X-Tenant-ID", "", otherTenant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runSetUserContext(t, admin, true, http.MethodGet, tc.header, tc.impersonate)
			if want := (tenantOutcome{status: http.StatusForbidden}); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

// TestSetUserContext_WriteWithOtherTenantHeaderNeverLandsInHomeTenant is the
// write half of the tenant resolution: a POST that a member of A sends with the header of B must
// either run in B (impersonation, audited) or not run at all. Before the fix
// it ran in A, and the created record carried tenantId = A.
func TestSetUserContext_WriteWithOtherTenantHeaderNeverLandsInHomeTenant(t *testing.T) {
	for _, tc := range []struct {
		name            string
		systemRole      string
		canAdminTenants bool
	}{
		{"administrator", "administrator", true},
		{"manager", "manager", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runSetUserContext(t, operatorClaims("u-"+tc.systemRole, tc.systemRole, true), tc.canAdminTenants, http.MethodPost, otherTenant, otherTenant)
			if got.status == 0 && got.tenant == homeTenant {
				t.Fatalf("a write sent with X-Tenant-ID=%s ran in the home tenant %s", otherTenant, homeTenant)
			}
			if got.status == 0 && (got.tenant != otherTenant || !got.impersonating || got.audits != 1) {
				t.Fatalf("a write sent with X-Tenant-ID=%s ran as %+v, want the audited impersonation of %s", otherTenant, got, otherTenant)
			}
		})
	}
}

// TestSetUserContext_PINSessionNeverImpersonates: a PIN session never uses
// a system.* key (pinSessionForbidden, applied by RequirePermission and
// RequireSystemPermission), and the impersonation bypass is the use of
// system.tenants.admin. PIN is for operator/guest only, but authz reads the
// system role from the user record, not the token: a PIN session whose
// user was later made administrator must still get 403, not the tenant.
func TestSetUserContext_PINSessionNeverImpersonates(t *testing.T) {
	for _, member := range []bool{true, false} {
		claims := operatorClaims("u-pin", "administrator", member)
		claims.AMR = []string{"pin"}
		// With the explicit opt-in too: a PIN session never impersonates.
		got := runSetUserContext(t, claims, true, http.MethodGet, otherTenant, otherTenant)
		if want := (tenantOutcome{status: http.StatusForbidden}); got != want {
			t.Fatalf("member=%v: got %+v, want %+v", member, got, want)
		}
	}
}

// TestSetUserContext_ClientAudienceIgnoresTheHeader: a client-portal token
// resolves the tenant its issuer pinned whatever header it sends, member or
// not, and never reaches the impersonation bypass — not even when the
// subject would hold system.tenants.admin. That is the design (ADR-0001
// Phase 3): the issuer pins it to one tenant.
func TestSetUserContext_ClientAudienceIgnoresTheHeader(t *testing.T) {
	for _, header := range []string{homeTenant, otherTenant, "", ghostTenant} {
		t.Run("header="+header, func(t *testing.T) {
			claims := operatorClaims("u-client", "administrator", true)
			claims.Audience = authServices.AudienceClient
			got := runSetUserContext(t, claims, true, http.MethodPost, header)
			want := tenantOutcome{tenant: homeTenant}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

// serviceClaims mirrors a service-account access token: minted like an
// operator token (every membership, ActingTenantID = the fallback), with
// the service audience and the guest system role (ADR-0014 D1).
func serviceClaims(memberships ...authModels.TenantMembership) *authModels.JWTClaims {
	c := &authModels.JWTClaims{
		UserUUID:   "u-service",
		Email:      "sa-test@service.invalid",
		SystemRole: "guest",
		Audience:   authServices.AudienceService,
		Scope:      []string{"profile", "email", "api"},
	}
	if len(memberships) > 0 {
		c.Memberships = memberships
		c.TenantFallbackID = memberships[0].TenantUUID
		c.ActingTenantID = memberships[0].TenantUUID
		c.ActingTenantKind = memberships[0].TenantKind
	}
	return c
}

// TestSetUserContext_ServiceAccountTenantHeader pins the rule for a
// service account that sends X-Tenant-ID is served THAT tenant when it is
// a member of it, and refused with 403 tenant.not_member otherwise (a
// tenant it does not belong to, one that does not exist) — never its
// fallback tenant under another tenant's header, which is what it got
// before. Without the header nothing changes: the fallback tenant, or
// none. It never reaches the impersonation bypass, opt-in or not, even if
// its subject held system.tenants.admin.
func TestSetUserContext_ServiceAccountTenantHeader(t *testing.T) {
	other := authModels.TenantMembership{TenantUUID: otherTenant, TenantKind: iface.TenantKindExternal, Roles: []string{"org_member"}}
	cases := []struct {
		name        string
		memberships []authModels.TenantMembership
		header      string
		impersonate string
		want        tenantOutcome
	}{
		{"member of A, no header", []authModels.TenantMembership{homeMembership()}, "", "", tenantOutcome{tenant: homeTenant}},
		{"member of A, header A", []authModels.TenantMembership{homeMembership()}, homeTenant, "", tenantOutcome{tenant: homeTenant}},
		{"member of A, header B", []authModels.TenantMembership{homeMembership()}, otherTenant, "", tenantOutcome{status: http.StatusForbidden}},
		{"member of A, header of no tenant", []authModels.TenantMembership{homeMembership()}, ghostTenant, "", tenantOutcome{status: http.StatusForbidden}},
		{"member of A and B, header B", []authModels.TenantMembership{homeMembership(), other}, otherTenant, "", tenantOutcome{tenant: otherTenant}},
		{"member of A and B, no header", []authModels.TenantMembership{homeMembership(), other}, "", "", tenantOutcome{tenant: homeTenant}},
		{"member of none, no header", nil, "", "", tenantOutcome{}},
		{"member of none, header A", nil, homeTenant, "", tenantOutcome{status: http.StatusForbidden}},
		{"member of A, header B with impersonation opt-in", []authModels.TenantMembership{homeMembership()}, otherTenant, otherTenant, tenantOutcome{status: http.StatusForbidden}},
		{"member of none, header B with impersonation opt-in", nil, otherTenant, otherTenant, tenantOutcome{status: http.StatusForbidden}},
	}
	for _, c := range cases {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(c.name+"/"+method, func(t *testing.T) {
				// canAdminTenants=true: even a subject that would pass the
				// system.tenants.admin check never impersonates with a
				// service token.
				got := runSetUserContext(t, serviceClaims(c.memberships...), true, method, c.header, c.impersonate)
				if got != c.want {
					t.Fatalf("got %+v, want %+v", got, c.want)
				}
				if c.want.status == http.StatusForbidden {
					if code := refusalCode(t, serviceClaims(c.memberships...), method, c.header, c.impersonate); code != errcode.TenantNotMember {
						t.Fatalf("403 code = %q, want %q", code, errcode.TenantNotMember)
					}
				}
			})
		}
	}
}

// refusalCode replays a refused request and returns the code of its 403
// body: a service account, like an operator, can tell "the tenant I sent
// is not mine" from any other refusal.
func refusalCode(t *testing.T, claims *authModels.JWTClaims, method, header, impersonate string) string {
	t.Helper()
	m := newTestMiddleware(&fakeAuthz{allow: true, forPerm: "system.tenants.admin"}, twoTenants(), &capturingSink{})
	req := httptest.NewRequest(method, "/v1/crm/persons", nil)
	if header != "" {
		req.Header.Set(TenantIDHeader, header)
	}
	if impersonate != "" {
		req.Header.Set(ImpersonateTenantHeader, impersonate)
	}
	rec := httptest.NewRecorder()
	m.setUserContext(rec, req, claims, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler must not run")
	}))
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 403 body: %v", err)
	}
	return body.Code
}
