package services

// The tenant's primary owner (tenant.OwnerUserUUID) keeps their org_owner
// binding against anyone acting with tenant permissions alone. Before this
// guard an org_owner — who holds authz.binding.delete inside the tenant —
// could revoke the primary owner's org_owner binding (DELETE
// /v1/tenants/{id}/authz/bindings/{bid} → 204): the console only hid the
// button. A platform tenant administrator (system.tenants.admin, the same
// gate as the /v1/admin/tenants surface) may still do it.

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

const (
	poTenant  = "tenant-P"
	poOwner   = "u-owner"
	poCoOwner = "u-co"
)

func newPrimaryOwnerFixture(t *testing.T, actorRole string) (*Service, *fakeRepo) {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup(actorRole))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "authz.binding.delete", Module: "authz"},
		{Key: "authz.binding.admin", Module: "authz"},
	})
	repo.seedRole("role-owner", "org_owner", true, []string{"authz.binding.delete", "authz.binding.admin"}, "")
	repo.seedRole("role-admin", "org_admin", true, []string{"authz.binding.delete"}, "")
	repo.seedBinding("b-owner", poOwner, poTenant, "role-owner")
	repo.seedBinding("b-owner-admin", poOwner, poTenant, "role-admin")
	repo.seedBinding("b-co", poCoOwner, poTenant, "role-owner")
	svc.SetTenantOwnerLookup(func(_ context.Context, tenantUUID string) (string, error) {
		if tenantUUID == poTenant {
			return poOwner, nil
		}
		return "", nil
	})
	return svc, repo
}

func TestDeleteBinding_PrimaryOwnerOrgOwnerRefusedForTenantActor(t *testing.T) {
	svc, repo := newPrimaryOwnerFixture(t, "operator")
	err := svc.DeleteBinding(context.Background(), poTenant, "b-owner", poCoOwner)
	if !errors.Is(err, ErrPrimaryOwnerProtected) {
		t.Fatalf("err = %v, want ErrPrimaryOwnerProtected", err)
	}
	if _, ok := repo.bindings["b-owner"]; !ok {
		t.Fatal("the primary owner's org_owner binding was deleted")
	}
}

// The primary owner cannot strip themselves either: the tenant would be left
// with an owner of record who holds no owner role.
func TestDeleteBinding_PrimaryOwnerCannotRevokeOwnOrgOwner(t *testing.T) {
	svc, _ := newPrimaryOwnerFixture(t, "operator")
	err := svc.DeleteBinding(context.Background(), poTenant, "b-owner", poOwner)
	if !errors.Is(err, ErrPrimaryOwnerProtected) {
		t.Fatalf("err = %v, want ErrPrimaryOwnerProtected", err)
	}
}

func TestDeleteBinding_PrimaryOwnerOrgOwnerAllowedForPlatformAdmin(t *testing.T) {
	svc, repo := newPrimaryOwnerFixture(t, "administrator")
	if err := svc.DeleteBinding(context.Background(), poTenant, "b-owner", "u-platform"); err != nil {
		t.Fatalf("platform admin revoke: %v", err)
	}
	if _, ok := repo.bindings["b-owner"]; ok {
		t.Fatal("binding still present after an administrator revoked it")
	}
}

// Only the org_owner binding of the primary owner is protected: their other
// roles, and other members' org_owner bindings, stay revocable.
func TestDeleteBinding_OtherBindingsStayRevocable(t *testing.T) {
	svc, repo := newPrimaryOwnerFixture(t, "operator")
	for _, id := range []string{"b-owner-admin", "b-co"} {
		if err := svc.DeleteBinding(context.Background(), poTenant, id, poOwner); err != nil {
			t.Fatalf("DeleteBinding(%s): %v", id, err)
		}
		if _, ok := repo.bindings[id]; ok {
			t.Fatalf("binding %s still present", id)
		}
	}
}

// A lookup that cannot say who the owner is refuses an org_owner revocation
// rather than letting it through.
func TestDeleteBinding_OwnerLookupErrorFailsClosedForOrgOwner(t *testing.T) {
	svc, repo := newPrimaryOwnerFixture(t, "operator")
	svc.SetTenantOwnerLookup(func(context.Context, string) (string, error) {
		return "", errors.New("mongo down")
	})
	if err := svc.DeleteBinding(context.Background(), poTenant, "b-co", poOwner); err == nil {
		t.Fatal("expected an error when the owner lookup fails")
	}
	if _, ok := repo.bindings["b-co"]; !ok {
		t.Fatal("binding deleted although the owner could not be resolved")
	}
	// A non-owner role never needs the lookup.
	if err := svc.DeleteBinding(context.Background(), poTenant, "b-owner-admin", poOwner); err != nil {
		t.Fatalf("org_admin revoke must not depend on the owner lookup: %v", err)
	}
}
