package services

// org_owner can do everything, and also name other members org_admin,
// which org_admin cannot do. Once org_admin
// deletes, org_admin and org_owner differ only by the owner-only keys, so the
// cascade rule alone would let an org_admin name another org_admin.
// authz.binding.admin (owner-only) is now required to hand out, change or
// take away any role that runs members and roles — by its keys, not its
// name, so a custom role with org_admin's powers is no way around it.

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// tenantAdminSpecs is the core tenant catalog as its modules declare it,
// plus one work key, classed as in the code.
func tenantAdminSpecs() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "tenant.read", Module: "tenant", TenantAccess: iface.TenantAccessRead},
		{Key: "tenant.update", Module: "tenant", TenantAccess: iface.TenantAccessManage},
		{Key: "tenant.delete", Module: "tenant", TenantAccess: iface.TenantAccessOwner},
		{Key: "tenant.member.read", Module: "tenant", TenantAccess: iface.TenantAccessManage},
		{Key: "tenant.member.invite", Module: "tenant", TenantAccess: iface.TenantAccessManage},
		{Key: "tenant.member.remove", Module: "tenant", TenantAccess: iface.TenantAccessManage},
		{Key: "authz.role.read", Module: "authz", TenantAccess: iface.TenantAccessRead},
		{Key: "authz.role.create", Module: "authz", TenantAccess: iface.TenantAccessManage},
		{Key: "authz.role.update", Module: "authz", TenantAccess: iface.TenantAccessManage},
		{Key: "authz.role.delete", Module: "authz", TenantAccess: iface.TenantAccessDelete},
		{Key: "authz.binding.read", Module: "authz", TenantAccess: iface.TenantAccessRead},
		{Key: "authz.binding.create", Module: "authz", TenantAccess: iface.TenantAccessManage},
		{Key: "authz.binding.delete", Module: "authz", TenantAccess: iface.TenantAccessDelete},
		{Key: tenantAdminGrantKey, Module: "authz", TenantAccess: iface.TenantAccessOwner},
		{Key: "crm.contact.write", Module: "crm", TenantAccess: iface.TenantAccessWork},
		{Key: "crm.contact.delete", Module: "crm", TenantAccess: iface.TenantAccessDelete},
	}
}

const grantTenant = "t-1"

// newTenantAdminFixture seeds the real tenant rows from tenantAdminSpecs and
// binds: u-owner and u-owner2 org_owner, u-admin and u-admin2 org_admin,
// u-member org_member, u-viewer org_viewer.
func newTenantAdminFixture(t *testing.T) (*Service, *fakeRepo, *recordingSink) {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	if err := svc.RegisterPermissions(context.Background(), tenantAdminSpecs()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	svc.SetAuditSink(sink)
	for user, role := range map[string]string{
		"u-owner": roleOrgOwner, "u-owner2": roleOrgOwner,
		"u-admin": roleOrgAdmin, "u-admin2": roleOrgAdmin,
		"u-member": roleOrgMember, "u-viewer": roleOrgViewer,
	} {
		repo.seedBinding("b-"+user, user, grantTenant, repo.roleByName(role).UUID)
	}
	return svc, repo, sink
}

func TestTenantAdminGrant_Bindings(t *testing.T) {
	for _, tc := range []struct {
		actor, role string
		want        error
	}{
		{"u-admin", roleOrgViewer, nil},
		{"u-admin", roleOrgMember, nil},
		{"u-admin", roleOrgAdmin, ErrTenantAdminGrantReserved},
		{"u-admin", roleOrgOwner, ErrInsufficientPermissionsToGrant},
		{"u-owner", roleOrgAdmin, nil},
		{"u-owner", roleOrgOwner, nil},
	} {
		svc, repo, _ := newTenantAdminFixture(t)
		_, err := svc.CreateBinding(context.Background(), grantTenant, tc.actor,
			models.CreateBindingInput{UserUUID: "u-new", RoleUUID: repo.roleByName(tc.role).UUID})
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s grants %s: %v, want %v", tc.actor, tc.role, err, tc.want)
		}
	}
}

// The admin cannot promote themselves either: they already hold org_admin,
// and org_owner is refused.
func TestTenantAdminGrant_NoSelfPromotion(t *testing.T) {
	svc, repo, _ := newTenantAdminFixture(t)
	_, err := svc.CreateBinding(context.Background(), grantTenant, "u-admin",
		models.CreateBindingInput{UserUUID: "u-admin", RoleUUID: repo.roleByName(roleOrgOwner).UUID})
	if !errors.Is(err, ErrInsufficientPermissionsToGrant) {
		t.Fatalf("self-promotion to org_owner: %v", err)
	}
}

// A refused grant leaves its denied row, with the new code.
func TestTenantAdminGrant_RefusalIsAudited(t *testing.T) {
	svc, repo, sink := newTenantAdminFixture(t)
	_, err := svc.CreateBinding(context.Background(), grantTenant, "u-admin",
		models.CreateBindingInput{UserUUID: "u-new", RoleUUID: repo.roleByName(roleOrgAdmin).UUID})
	if !errors.Is(err, ErrTenantAdminGrantReserved) {
		t.Fatalf("err = %v", err)
	}
	e := sink.only(t)
	if e.Outcome != "denied" || e.Action != "authz.binding.granted" || e.Metadata["code"] != "authz.tenant_admin_grant_reserved" {
		t.Fatalf("denied row = %+v", e)
	}
}

func TestTenantAdminGrant_Revocations(t *testing.T) {
	for _, tc := range []struct {
		actor, binding string
		want           error
	}{
		{"u-admin", "b-u-member", nil},
		{"u-admin", "b-u-viewer", nil},
		{"u-admin", "b-u-admin2", ErrBindingNotRevocable},
		{"u-admin", "b-u-owner2", ErrBindingNotRevocable},
		{"u-admin", "b-u-admin", nil}, // giving up one's own role
		{"u-owner", "b-u-admin", nil},
		{"u-owner", "b-u-owner2", nil},
	} {
		svc, _, _ := newTenantAdminFixture(t)
		err := svc.DeleteBinding(context.Background(), grantTenant, tc.binding, tc.actor)
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s revokes %s: %v, want %v", tc.actor, tc.binding, err, tc.want)
		}
	}
}

// Invites (CanGrantTenantRole) and member removal (CanRemoveTenantMember)
// follow the same rule.
func TestTenantAdminGrant_InvitesAndRemovals(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTenantAdminFixture(t)
	for _, tc := range []struct {
		actor, role string
		want        bool
	}{
		{"u-admin", roleOrgMember, true},
		{"u-admin", roleOrgViewer, true},
		{"u-admin", roleOrgAdmin, false},
		{"u-admin", roleOrgOwner, false},
		{"u-owner", roleOrgAdmin, true},
	} {
		got, err := svc.CanGrantTenantRole(ctx, tc.actor, grantTenant, tc.role)
		if err != nil || got != tc.want {
			t.Errorf("invite: %s -> %s = %v, %v; want %v", tc.actor, tc.role, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		actor, target string
		want          bool
	}{
		{"u-admin", "u-member", true},
		{"u-admin", "u-admin2", false},
		{"u-admin", "u-owner", false},
		{"u-owner", "u-admin", true},
	} {
		got, err := svc.CanRemoveTenantMember(ctx, tc.actor, grantTenant, tc.target)
		if err != nil || got != tc.want {
			t.Errorf("remove: %s -> %s = %v, %v; want %v", tc.actor, tc.target, got, err, tc.want)
		}
	}
}

// Another road to the same powers — a custom role with org_admin's keys,
// built, widened or handed out by an org_admin — is closed too. A custom
// role of work keys stays the org_admin's to build and grant.
func TestTenantAdminGrant_CustomRoles(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTenantAdminFixture(t)

	_, err := svc.CreateRole(ctx, grantTenant, "u-admin", models.CreateRoleInput{
		Name: "vice", Permissions: []string{"tenant.read", "authz.binding.create", "tenant.member.invite"}})
	if !errors.Is(err, ErrTenantAdminGrantReserved) {
		t.Fatalf("org_admin builds a role that runs members: %v", err)
	}

	worker, err := svc.CreateRole(ctx, grantTenant, "u-admin", models.CreateRoleInput{
		Name: "worker", Permissions: []string{"tenant.read", "crm.contact.write"}})
	if err != nil {
		t.Fatalf("org_admin builds a work role: %v", err)
	}
	if _, err := svc.CreateBinding(ctx, grantTenant, "u-admin", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: worker.UUID}); err != nil {
		t.Fatalf("org_admin grants a work role: %v", err)
	}
	if _, err := svc.UpdateRole(ctx, grantTenant, worker.UUID, "u-admin", models.UpdateRoleInput{
		Permissions: []string{"tenant.read", "crm.contact.write", "authz.binding.create"}}); !errors.Is(err, ErrTenantAdminGrantReserved) {
		t.Fatalf("org_admin widens a role to run members: %v", err)
	}

	vice, err := svc.CreateRole(ctx, grantTenant, "u-owner", models.CreateRoleInput{
		Name: "vice", Permissions: []string{"tenant.read", "authz.binding.create", "tenant.member.invite"}})
	if err != nil {
		t.Fatalf("org_owner builds a role that runs members: %v", err)
	}
	if _, err := svc.CreateBinding(ctx, grantTenant, "u-admin", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: vice.UUID}); !errors.Is(err, ErrTenantAdminGrantReserved) {
		t.Fatalf("org_admin grants the owner's vice role: %v", err)
	}
	if _, err := svc.UpdateRole(ctx, grantTenant, vice.UUID, "u-admin", models.UpdateRoleInput{IsActive: boolPtr(false)}); !errors.Is(err, ErrRoleNotChangeable) {
		t.Fatalf("org_admin disables the owner's vice role: %v", err)
	}
	if err := svc.DeleteRole(ctx, grantTenant, vice.UUID, "u-admin"); !errors.Is(err, ErrRoleNotChangeable) {
		t.Fatalf("org_admin deletes the owner's vice role: %v", err)
	}
	if _, err := svc.CreateBinding(ctx, grantTenant, "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: vice.UUID}); err != nil {
		t.Fatalf("org_owner grants the vice role: %v", err)
	}
}

func TestTenantAdminGrantAllowed(t *testing.T) {
	for _, tc := range []struct {
		keys, perms []string
		want        bool
	}{
		{[]string{"crm.contact.write"}, nil, true},
		{[]string{"tenant.member.invite"}, []string{"tenant.member.invite"}, false},
		{[]string{"tenant.member.invite"}, []string{tenantAdminGrantKey}, true},
		{[]string{"authz.role.update"}, []string{"*"}, true},
	} {
		if got := tenantAdminGrantAllowed(tc.keys, tc.perms); got != tc.want {
			t.Errorf("tenantAdminGrantAllowed(%v, %v) = %v, want %v", tc.keys, tc.perms, got, tc.want)
		}
	}
}

// The console offers only the roles a binding would accept: an org_admin is
// offered org_member and org_viewer, not org_admin or org_owner.
func TestGrantableRoleIDs(t *testing.T) {
	ctx := context.Background()
	svc, repo, _ := newTenantAdminFixture(t)
	roles, err := svc.ListRoles(ctx, grantTenant)
	if err != nil {
		t.Fatal(err)
	}
	names := func(actor string) map[string]bool {
		ids, err := svc.GrantableRoleIDs(ctx, actor, grantTenant, roles)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, id := range ids {
			out[repo.roles[id].Name] = true
		}
		return out
	}
	admin := names("u-admin")
	for name, want := range map[string]bool{roleOrgMember: true, roleOrgViewer: true, roleOrgAdmin: false, roleOrgOwner: false, "operator": false} {
		if admin[name] != want {
			t.Errorf("org_admin offered %s = %v, want %v (%v)", name, admin[name], want, admin)
		}
	}
	owner := names("u-owner")
	for _, name := range []string{roleOrgMember, roleOrgViewer, roleOrgAdmin, roleOrgOwner} {
		if !owner[name] {
			t.Errorf("org_owner not offered %s (%v)", name, owner)
		}
	}
	if len(names("u-member")) == 0 {
		// org_member covers its own row; the route gate
		// (authz.binding.create) is what keeps it from granting.
		t.Log("org_member is offered nothing")
	}
	if got, _ := svc.GrantableRoleIDs(ctx, "", grantTenant, roles); got == nil || len(got) != 0 {
		t.Errorf("no actor: %v, want []", got)
	}
}

// Revoking ignores whether the role is active (a disabled role's bindings
// can still be taken away), so the revocable list is not the grantable one:
// an org_admin revokes a disabled work role, not an org_admin; the owner
// revokes both.
func TestRoleGrantAbility_RevocableIgnoresActiveState(t *testing.T) {
	ctx := context.Background()
	svc, repo, _ := newTenantAdminFixture(t)
	repo.seedRole("r-off", "dormant-work", false, []string{"tenant.read", "crm.contact.write"}, grantTenant)
	off := repo.roles["r-off"]
	off.IsActive = false
	repo.roles["r-off"] = off
	roles, err := svc.ListRoles(ctx, grantTenant)
	if err != nil {
		t.Fatal(err)
	}
	names := func(ids []string) map[string]bool {
		out := map[string]bool{}
		for _, id := range ids {
			out[repo.roles[id].Name] = true
		}
		return out
	}
	grant, revoke, err := svc.RoleGrantAbility(ctx, "u-admin", grantTenant, roles)
	if err != nil {
		t.Fatal(err)
	}
	g, r := names(grant), names(revoke)
	if g["dormant-work"] || !r["dormant-work"] {
		t.Errorf("inactive work role: grantable=%v revocable=%v, want false/true", g["dormant-work"], r["dormant-work"])
	}
	if r[roleOrgAdmin] || r[roleOrgOwner] || !r[roleOrgMember] {
		t.Errorf("org_admin revocable = %v", r)
	}
	_, revoke, _ = svc.RoleGrantAbility(ctx, "u-owner", grantTenant, roles)
	if r := names(revoke); !r[roleOrgAdmin] || !r[roleOrgOwner] {
		t.Errorf("org_owner revocable = %v", r)
	}
}
