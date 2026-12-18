package services

import (
	"context"
	"testing"
	"time"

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
			{Key: "authz.binding.admin", Module: "authz"},
		})
		repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "tenant.member.invite", "authz.binding.admin"}, "")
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
		// org_admin runs members and roles, so only a holder of
		// authz.binding.admin (org_owner) names one.
		{"u-admin", "org_admin", false},
		{"u-admin", "org_owner", false}, // lacks tenant.delete and authz.binding.admin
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

// CanRemoveTenantMember is the cascade rule read backwards: an actor may take
// a member out of a tenant only if they could have granted every tenant role
// that member holds there. Without it an org_admin, who cannot grant
// org_owner, could still remove an org_owner from the tenant. A member may
// always remove themselves, and a platform tenant administrator
// (system.tenants.admin) may remove anyone.
func TestCanRemoveTenantMember(t *testing.T) {
	newSvc := func(actorRole string) *Service {
		svc, repo := newTier1Service(t, staticRoleLookup(actorRole))
		_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
			{Key: "system.tenants.admin", Module: "tenant", System: true},
			{Key: "tenant.read", Module: "tenant"},
			{Key: "tenant.delete", Module: "tenant"},
			{Key: "tenant.member.remove", Module: "tenant"},
			{Key: "authz.binding.admin", Module: "authz"},
		})
		repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "tenant.member.remove", "authz.binding.admin"}, "")
		repo.seedRole("r-admin", "org_admin", true, []string{"tenant.read", "tenant.member.remove"}, "")
		repo.seedRole("r-viewer", "org_viewer", true, []string{"tenant.read"}, "")
		repo.seedBinding("b-owner", "u-owner", "t-1", "r-owner")
		repo.seedBinding("b-owner2", "u-owner2", "t-1", "r-owner")
		repo.seedBinding("b-admin", "u-admin", "t-1", "r-admin")
		repo.seedBinding("b-admin2", "u-admin2", "t-1", "r-admin")
		repo.seedBinding("b-viewer", "u-viewer", "t-1", "r-viewer")
		// u-mixed holds org_viewer here and org_owner in another tenant:
		// only the roles held in t-1 count.
		repo.seedBinding("b-mixed", "u-mixed", "t-1", "r-viewer")
		repo.seedBinding("b-mixed-other", "u-mixed", "t-2", "r-owner")
		// u-both holds org_viewer and org_owner in t-1: the strongest counts.
		repo.seedBinding("b-both-v", "u-both", "t-1", "r-viewer")
		repo.seedBinding("b-both-o", "u-both", "t-1", "r-owner")
		return svc
	}
	ctx := context.Background()
	svc := newSvc("operator")
	for _, tc := range []struct {
		actor, target string
		want          bool
	}{
		{"u-admin", "u-owner2", false}, // org_admin lacks tenant.delete
		{"u-admin", "u-both", false},
		{"u-admin", "u-admin2", false}, // a peer: only org_owner removes an org_admin
		{"u-admin", "u-viewer", true},
		{"u-admin", "u-mixed", true},
		{"u-admin", "u-admin", true}, // themselves
		{"u-owner", "u-owner2", true},
		{"u-owner", "u-admin", true},
		{"u-owner2", "u-owner2", true},
		{"u-viewer", "u-viewer", true}, // leaving is always allowed here
		{"u-viewer", "u-admin", false}, // lacks tenant.member.remove
		{"u-admin", "u-nobody", true},  // no role in the tenant: nothing to outrank
		{"", "u-viewer", false},
		{"system", "u-viewer", false},
	} {
		got, err := svc.CanRemoveTenantMember(ctx, tc.actor, "t-1", tc.target)
		if err != nil {
			t.Fatalf("CanRemoveTenantMember(%s,%s): %v", tc.actor, tc.target, err)
		}
		if got != tc.want {
			t.Errorf("CanRemoveTenantMember(%s,%s) = %v, want %v", tc.actor, tc.target, got, tc.want)
		}
	}
	admin := newSvc("administrator")
	if ok, err := admin.CanRemoveTenantMember(ctx, "u-platform", "t-1", "u-owner2"); err != nil || !ok {
		t.Errorf("platform administrator: got %v, %v; want true", ok, err)
	}
}

// The roles CanRemoveTenantMember weighs are the ones that can confer
// something in the tenant, judged as the evaluator judges them: an inactive
// role still counts (re-activating it hands its permissions back), a binding
// to a deleted role or an expired binding confers nothing, a custom tenant
// role is weighed like any other, and the keys the evaluator drops from a
// tenant-scoped binding (platform-only keys, "*") cannot make a member
// unremovable — otherwise stale data would lock out even an org_owner.
func TestCanRemoveTenantMember_RoleShapes(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "tenant.member.remove", Module: "tenant"},
	})
	repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "tenant.member.remove"}, "")
	repo.seedRole("r-admin", "org_admin", true, []string{"tenant.read", "tenant.member.remove"}, "")
	repo.seedRole("r-off", "org_billing", true, []string{"tenant.read", "tenant.delete"}, "")
	off := repo.roles["r-off"]
	off.IsActive = false
	repo.roles["r-off"] = off
	repo.seedRole("r-custom-low", "reader", false, []string{"tenant.read"}, "t-1")
	repo.seedRole("r-custom-high", "closer", false, []string{"tenant.read", "tenant.delete"}, "t-1")
	repo.seedRole("r-stale", "legacy", false, []string{"tenant.read", "system.tenants.admin", "*"}, "t-1")
	repo.seedBinding("b-admin", "u-admin", "t-1", "r-admin")
	repo.seedBinding("b-off", "u-off", "t-1", "r-off")
	repo.seedBinding("b-gone", "u-gone", "t-1", "r-deleted")
	repo.seedBinding("b-low", "u-low", "t-1", "r-custom-low")
	repo.seedBinding("b-high", "u-high", "t-1", "r-custom-high")
	repo.seedBinding("b-stale", "u-stale", "t-1", "r-stale")
	repo.seedBinding("b-expired", "u-expired", "t-1", "r-owner")
	repo.seedRole("r-residue", "residue", false, []string{"tenant.read", "removed.module.delete"}, "t-1")
	repo.seedBinding("b-residue", "u-residue", "t-1", "r-residue")
	past := time.Now().Add(-time.Hour)
	expired := repo.bindings["b-expired"]
	expired.ExpiresAt = &past
	repo.bindings["b-expired"] = expired

	ctx := context.Background()
	for target, want := range map[string]bool{
		"u-off":     false, // inactive org_billing carrying tenant.delete still counts
		"u-gone":    true,  // the role no longer exists
		"u-low":     true,
		"u-high":    false, // custom role carrying tenant.delete
		"u-stale":   true,  // platform key and "*" confer nothing in a tenant
		"u-expired": true,  // expired org_owner binding confers nothing
		"u-residue": true,  // a key no module registers confers nothing
	} {
		got, err := svc.CanRemoveTenantMember(ctx, "u-admin", "t-1", target)
		if err != nil {
			t.Fatalf("CanRemoveTenantMember(u-admin,%s): %v", target, err)
		}
		if got != want {
			t.Errorf("CanRemoveTenantMember(u-admin,%s) = %v, want %v", target, got, want)
		}
	}
}
