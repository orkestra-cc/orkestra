package services

import (
	"context"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// IsAssignableTenantRole is the tenant module's answer to "may a membership
// carry this role name?": only an active role of the global catalog that is
// not a platform system role. Before it existed a tenant invite accepted any
// text as its role, super_admin included.
func TestIsAssignableTenantRole(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	repo.seedRole("r-owner", "org_owner", true, nil, "")
	repo.seedRole("r-member", "org_member", true, nil, "")
	repo.seedRole("r-super", "super_admin", true, []string{"*"}, "")
	repo.seedRole("r-op", "operator", true, nil, "")
	repo.seedRole("r-custom", "sales", false, nil, "tenant-X")
	repo.seedRole("r-off", "org_billing", true, nil, "")
	off := repo.roles["r-off"]
	off.IsActive = false
	repo.roles["r-off"] = off

	for name, want := range map[string]bool{
		"org_owner":   true,
		"org_member":  true,
		"super_admin": false, // platform role
		"operator":    false, // platform role
		"sales":       false, // a tenant custom role is not in the global catalog
		"org_billing": false, // inactive
		"anything":    false, // unknown
		"":            false,
	} {
		got, err := svc.IsAssignableTenantRole(context.Background(), name)
		if err != nil {
			t.Fatalf("IsAssignableTenantRole(%q): %v", name, err)
		}
		if got != want {
			t.Errorf("IsAssignableTenantRole(%q) = %v, want %v", name, got, want)
		}
	}
}

// CanGrantTenantRole applies to a tenant role named by an invite the same
// cascade rule CreateBinding applies: the actor must already hold, in that
// tenant, every permission the role carries. A platform tenant administrator
// (system.tenants.admin, the /v1/admin/tenants gate) may grant any tenant
// role. Without it an org_admin could invite somebody as org_owner, and the
// acceptance — which binds the role as "system" — would grant permissions
// the inviter does not hold.
func TestCanGrantTenantRole(t *testing.T) {
	newSvc := func(actorRole string) *Service {
		svc, repo := newTier1Service(t, staticRoleLookup(actorRole))
		_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
			{Key: "system.tenants.admin", Module: "tenant", System: true},
			{Key: "tenant.read", Module: "tenant"},
			{Key: "tenant.delete", Module: "tenant"},
			{Key: "tenant.member.invite", Module: "tenant"},
		})
		repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "tenant.member.invite"}, "")
		repo.seedRole("r-admin", "org_admin", true, []string{"tenant.read", "tenant.member.invite"}, "")
		repo.seedRole("r-viewer", "org_viewer", true, []string{"tenant.read"}, "")
		repo.seedBinding("b-admin", "u-admin", "t-1", "r-admin")
		repo.seedBinding("b-owner", "u-owner", "t-1", "r-owner")
		return svc
	}
	ctx := context.Background()
	svc := newSvc("operator")
	for _, tc := range []struct {
		actor, role string
		want        bool
	}{
		{"u-admin", "org_viewer", true},
		{"u-admin", "org_admin", true},
		{"u-admin", "org_owner", false}, // lacks tenant.delete
		{"u-owner", "org_owner", true},
		{"u-nobody", "org_viewer", false},
		{"", "org_viewer", false},
	} {
		got, err := svc.CanGrantTenantRole(ctx, tc.actor, "t-1", tc.role)
		if err != nil {
			t.Fatalf("CanGrantTenantRole(%s,%s): %v", tc.actor, tc.role, err)
		}
		if got != tc.want {
			t.Errorf("CanGrantTenantRole(%s,%s) = %v, want %v", tc.actor, tc.role, got, tc.want)
		}
	}
	admin := newSvc("administrator")
	if ok, err := admin.CanGrantTenantRole(ctx, "u-platform", "t-1", "org_owner"); err != nil || !ok {
		t.Errorf("platform administrator: got %v, %v; want true", ok, err)
	}
}
