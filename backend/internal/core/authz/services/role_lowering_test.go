package services

// Changing what a custom tenant role confers — dropping a permission,
// disabling it, re-enabling it, deleting it — reaches every member who holds
// it, so it follows the cascade rule like a grant or a revocation: the actor
// must cover the role as it stands. Before this, UpdateRole checked the actor
// against the NEW permission list only (so an org_admin could strip
// tenant.delete from a role it could never have granted, or disable it) and
// DeleteRole did not know who was acting at all.

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

func newRoleLoweringFixture(t *testing.T, actorRole string) (*Service, *fakeRepo) {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup(actorRole))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "tenant.member.read", Module: "tenant"},
		{Key: "authz.role.update", Module: "authz"},
		{Key: "authz.role.delete", Module: "authz"},
		{Key: "authz.binding.admin", Module: "authz"},
	})
	repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "tenant.member.read", "authz.role.update", "authz.role.delete", "authz.binding.admin"}, "")
	repo.seedRole("r-admin", "org_admin", true, []string{"tenant.read", "tenant.member.read", "authz.role.update"}, "")
	repo.seedRole("r-editor", "editor", false, []string{"tenant.read", "authz.role.update", "authz.role.delete"}, "t-1")
	repo.seedRole("r-closer", "closer", false, []string{"tenant.read", "tenant.delete"}, "t-1")
	repo.seedRole("r-reader", "reader", false, []string{"tenant.read", "tenant.member.read"}, "t-1")
	repo.seedRole("r-stale", "legacy", false, []string{"tenant.read", "system.tenants.admin", "*"}, "t-1")
	repo.seedRole("r-dormant", "dormant", false, []string{"tenant.read", "tenant.delete"}, "t-1")
	dormant := repo.roles["r-dormant"]
	dormant.IsActive = false
	repo.roles["r-dormant"] = dormant

	repo.seedBinding("b-owner", "u-owner", "t-1", "r-owner")
	repo.seedBinding("b-admin", "u-admin", "t-1", "r-admin")
	repo.seedBinding("b-editor", "u-editor", "t-1", "r-editor")
	repo.seedBinding("b-closer", "u-closer", "t-1", "r-closer")
	repo.seedBinding("b-reader", "u-reader", "t-1", "r-reader")
	repo.seedBinding("b-stale", "u-stale", "t-1", "r-stale")
	repo.seedBinding("b-dormant", "u-dormant", "t-1", "r-dormant")
	return svc, repo
}

func boolPtr(b bool) *bool { return &b }

func TestUpdateRole_CascadeOnTheRoleAsItStands(t *testing.T) {
	rename := "closer-renamed"
	for _, tc := range []struct {
		name, actor, role string
		patch             models.UpdateRoleInput
		want              error
	}{
		// A2: org_admin holds authz.role.update but not tenant.delete.
		{"org_admin cannot drop a key it does not hold", "u-admin", "r-closer", models.UpdateRoleInput{Permissions: []string{"tenant.read"}}, ErrRoleNotChangeable},
		{"org_admin cannot disable a role it does not cover", "u-admin", "r-closer", models.UpdateRoleInput{IsActive: boolPtr(false)}, ErrRoleNotChangeable},
		{"org_admin cannot re-enable a role it does not cover", "u-admin", "r-dormant", models.UpdateRoleInput{IsActive: boolPtr(true)}, ErrRoleNotChangeable},
		{"a custom role editor cannot disable a role it does not cover", "u-editor", "r-closer", models.UpdateRoleInput{IsActive: boolPtr(false)}, ErrRoleNotChangeable},
		{"a rename changes no permission", "u-admin", "r-closer", models.UpdateRoleInput{Name: &rename}, nil},
		{"org_admin drops a key from a role it covers", "u-admin", "r-reader", models.UpdateRoleInput{Permissions: []string{"tenant.read"}}, nil},
		{"org_admin disables a role it covers", "u-admin", "r-reader", models.UpdateRoleInput{IsActive: boolPtr(false)}, nil},
		// A role that runs members and roles is the owner's to shape,
		// even with keys org_admin holds.
		{"org_admin cannot add a key that runs roles", "u-admin", "r-reader", models.UpdateRoleInput{Permissions: []string{"tenant.read", "tenant.member.read", "authz.role.update"}}, ErrTenantAdminGrantReserved},
		{"org_owner adds a key that runs roles", "u-owner", "r-reader", models.UpdateRoleInput{Permissions: []string{"tenant.read", "tenant.member.read", "authz.role.update"}}, nil},
		{"platform keys and * confer nothing in a tenant", "u-admin", "r-stale", models.UpdateRoleInput{IsActive: boolPtr(false)}, nil},
		{"an editor cannot disable a role that runs roles, though it holds it", "u-editor", "r-editor", models.UpdateRoleInput{IsActive: boolPtr(false)}, ErrRoleNotChangeable},
		{"org_owner disables a role that runs roles", "u-owner", "r-editor", models.UpdateRoleInput{IsActive: boolPtr(false)}, nil},
		{"org_owner drops a key from any custom role", "u-owner", "r-closer", models.UpdateRoleInput{Permissions: []string{"tenant.read"}}, nil},
		{"org_owner disables any custom role", "u-owner", "r-closer", models.UpdateRoleInput{IsActive: boolPtr(false)}, nil},
		{"an empty actor is refused", "", "r-reader", models.UpdateRoleInput{IsActive: boolPtr(false)}, ErrGranterRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newRoleLoweringFixture(t, "operator")
			before := repo.roles[tc.role]
			_, err := svc.UpdateRole(context.Background(), "t-1", tc.role, tc.actor, tc.patch)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("UpdateRole(%s by %q) = %v, want %v", tc.role, tc.actor, err, tc.want)
			}
			if tc.want != nil && !reflect.DeepEqual(repo.roles[tc.role], before) {
				t.Fatalf("role %s changed although the patch was refused", tc.role)
			}
		})
	}
}

// A key no module registers any more (the residue of a removed module)
// gates no route, so it cannot make a role untouchable: an org_admin still
// disables a role that carries one. With an empty catalog — never the case
// once the modules have booted — nothing is dropped, so the check fails
// closed.
func TestUpdateRole_UnregisteredKeyConfersNothing(t *testing.T) {
	svc, repo := newRoleLoweringFixture(t, "operator")
	repo.seedRole("r-residue", "residue", false, []string{"tenant.read", "removed.module.delete"}, "t-1")
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-residue", "u-admin", models.UpdateRoleInput{IsActive: boolPtr(false)}); err != nil {
		t.Fatalf("disable a role carrying an unregistered key: %v", err)
	}

	empty, repo2 := newTier1Service(t, staticRoleLookup("operator"))
	repo2.seedRole("r-admin", "org_admin", true, []string{"tenant.read"}, "")
	repo2.seedRole("r-residue", "residue", false, []string{"tenant.read", "removed.module.delete"}, "t-1")
	repo2.seedBinding("b-admin", "u-admin", "t-1", "r-admin")
	if _, err := empty.UpdateRole(context.Background(), "t-1", "r-residue", "u-admin", models.UpdateRoleInput{IsActive: boolPtr(false)}); !errors.Is(err, ErrRoleNotChangeable) {
		t.Fatalf("empty catalog: err = %v, want ErrRoleNotChangeable", err)
	}
}

func TestUpdateRole_PlatformTenantAdminChangesAnyCustomRole(t *testing.T) {
	svc, repo := newRoleLoweringFixture(t, "administrator")
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-closer", "u-platform", models.UpdateRoleInput{IsActive: boolPtr(false)}); err != nil {
		t.Fatalf("platform administrator disable: %v", err)
	}
	if repo.roles["r-closer"].IsActive {
		t.Fatal("role still active after a platform administrator disabled it")
	}
}

func TestDeleteRole_CascadeOnTheRoleAsItStands(t *testing.T) {
	for _, tc := range []struct {
		name, actor, role string
		want              error
	}{
		{"a custom role editor cannot delete a role it does not cover", "u-editor", "r-closer", ErrRoleNotChangeable},
		{"an inactive role still counts", "u-editor", "r-dormant", ErrRoleNotChangeable},
		{"a custom role editor deletes a role it covers", "u-editor", "r-stale", nil},
		{"org_owner deletes any custom role", "u-owner", "r-closer", nil},
		{"an empty actor is refused", "", "r-stale", ErrGranterRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newRoleLoweringFixture(t, "operator")
			err := svc.DeleteRole(context.Background(), "t-1", tc.role, tc.actor)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("DeleteRole(%s by %q) = %v, want %v", tc.role, tc.actor, err, tc.want)
			}
			_, kept := repo.roles[tc.role]
			bindingKept := false
			for _, b := range repo.bindings {
				if b.RoleUUID == tc.role {
					bindingKept = true
				}
			}
			if tc.want != nil && (!kept || !bindingKept) {
				t.Fatalf("role %s or its bindings deleted although the delete was refused", tc.role)
			}
			if tc.want == nil && (kept || bindingKept) {
				t.Fatalf("role %s or its bindings still present after an allowed delete", tc.role)
			}
		})
	}
}

func TestDeleteRole_PlatformTenantAdminDeletesAnyCustomRole(t *testing.T) {
	svc, repo := newRoleLoweringFixture(t, "administrator")
	if err := svc.DeleteRole(context.Background(), "t-1", "r-closer", "u-platform"); err != nil {
		t.Fatalf("platform administrator delete: %v", err)
	}
	if _, ok := repo.roles["r-closer"]; ok {
		t.Fatal("role still present after a platform administrator deleted it")
	}
}
