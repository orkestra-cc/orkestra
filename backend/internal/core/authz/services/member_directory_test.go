package services

import (
	"context"
	"slices"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// ===== The tenant member list =====
//
// GET /v1/tenants/{id}/members returns every member with their e-mail, and
// is gated by tenant.member.read. Only who manages the tenant reads it:
// org_owner and org_admin, plus the platform tenant administrators (they
// reach the members through /v1/admin/tenants, system.tenants.admin).
// org_member and org_viewer no longer get the key from their ".read"
// suffix rule. The seeded rows are rewritten at every boot, so a database
// seeded before the decision loses the key on the next restart.

func memberDirectorySpecs() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.member.read", Module: "tenant"},
		{Key: "tenant.member.invite", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "crm.contact.read", Module: "crm"},
		{Key: "crm.contact.write", Module: "crm"},
		{Key: "user.self", Module: "user"},
		{Key: "system.tenants.admin", Module: "tenant", System: true},
	}
}

func TestSeedSystemRoles_MemberListOnlyForWhoManagesTheTenant(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	if err := svc.RegisterPermissions(context.Background(), memberDirectorySpecs()); err != nil {
		t.Fatalf("RegisterPermissions: %v", err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	for role, want := range map[string]bool{
		"org_owner":  true,
		"org_admin":  true,
		"org_member": false,
		"org_viewer": false,
	} {
		row := repo.roleByName(role)
		if row == nil {
			t.Fatalf("%s not seeded", role)
		}
		if got := slices.Contains(row.Permissions, "tenant.member.read"); got != want {
			t.Errorf("%s carries tenant.member.read = %v, want %v (%v)", role, got, want, row.Permissions)
		}
		// Everything else the ".read" rule gives stays where it was.
		if !slices.Contains(row.Permissions, "tenant.read") || !slices.Contains(row.Permissions, "crm.contact.read") {
			t.Errorf("%s lost a read key it held before: %v", role, row.Permissions)
		}
	}
}

// The effective verdict, through a tenant binding: an operator bound
// org_member or org_viewer is refused the member list, org_owner and
// org_admin keep it.
func TestHasPermission_MemberListFollowsTheTenantRole(t *testing.T) {
	for role, want := range map[string]bool{
		"org_owner":  true,
		"org_admin":  true,
		"org_member": false,
		"org_viewer": false,
	} {
		svc, repo := newTier1Service(t, staticRoleLookup("operator"))
		_ = svc.RegisterPermissions(context.Background(), memberDirectorySpecs())
		if err := svc.SeedSystemRoles(context.Background()); err != nil {
			t.Fatalf("SeedSystemRoles: %v", err)
		}
		repo.seedBinding("b-"+role, "u-1", "tenant-X", repo.roleByName(role).UUID)
		ok, err := svc.HasPermission(context.Background(), "u-1", "tenant-X", "tenant.member.read")
		if err != nil {
			t.Fatalf("HasPermission: %v", err)
		}
		if ok != want {
			t.Errorf("operator bound %s: tenant.member.read = %v, want %v", role, ok, want)
		}
		if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "tenant.read"); !ok {
			t.Errorf("operator bound %s lost tenant.read", role)
		}
	}
}

// The binding list (GET /v1/tenants/{id}/authz/bindings) names every member
// of the tenant with their role: the same roster as the member list, minus
// the e-mails, so it follows the same rule. CanReadTenantRoster answers it:
// tenant.member.read in the tenant, or system.tenants.admin.
func TestCanReadTenantRoster(t *testing.T) {
	for _, tc := range []struct {
		system, role string
		want         bool
	}{
		{"operator", "org_owner", true},
		{"operator", "org_admin", true},
		{"operator", "org_member", false},
		{"operator", "org_viewer", false},
		{"guest", "org_owner", false},
		{"administrator", "org_member", true}, // system.tenants.admin
		{"manager", "org_member", false},
	} {
		svc, repo := newTier1Service(t, staticRoleLookup(tc.system))
		_ = svc.RegisterPermissions(context.Background(), memberDirectorySpecs())
		if err := svc.SeedSystemRoles(context.Background()); err != nil {
			t.Fatalf("SeedSystemRoles: %v", err)
		}
		repo.seedBinding("b-1", "u-1", "tenant-X", repo.roleByName(tc.role).UUID)
		got, err := svc.CanReadTenantRoster(context.Background(), "u-1", "tenant-X")
		if err != nil {
			t.Fatalf("%s + %s: %v", tc.system, tc.role, err)
		}
		if got != tc.want {
			t.Errorf("%s + %s: CanReadTenantRoster = %v, want %v", tc.system, tc.role, got, tc.want)
		}
	}
}
