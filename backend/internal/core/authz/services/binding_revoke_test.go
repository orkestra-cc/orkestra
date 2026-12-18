package services

// Revoking another member's role binding is the cascade rule read backwards,
// like removing the member (CanRemoveTenantMember): whoever could not grant
// the role cannot take it away. Before this guard DeleteBinding checked only
// the primary owner, so anyone holding authz.binding.delete through a custom
// tenant role could strip an org_owner of their role (DELETE
// /v1/tenants/{id}/authz/bindings/{bid} → 204). A member may still give up a
// role of their own, and a platform tenant administrator
// (system.tenants.admin) may still revoke anything.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

func newBindingRevokeFixture(t *testing.T, actorRole string) (*Service, *fakeRepo) {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup(actorRole))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "authz.binding.delete", Module: "authz"},
		{Key: "authz.binding.admin", Module: "authz"},
	})
	repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "authz.binding.delete", "authz.binding.admin"}, "")
	repo.seedRole("r-revoker", "revoker", false, []string{"tenant.read", "authz.binding.delete"}, "t-1")
	repo.seedRole("r-reader", "reader", false, []string{"tenant.read"}, "t-1")
	repo.seedRole("r-closer", "closer", false, []string{"tenant.read", "tenant.delete"}, "t-1")
	repo.seedRole("r-off", "dormant", false, []string{"tenant.read", "tenant.delete"}, "t-1")
	off := repo.roles["r-off"]
	off.IsActive = false
	repo.roles["r-off"] = off
	repo.seedRole("r-stale", "legacy", false, []string{"tenant.read", "system.tenants.admin", "*"}, "t-1")

	repo.seedBinding("b-revoker", "u-revoker", "t-1", "r-revoker")
	repo.seedBinding("b-owner", "u-owner", "t-1", "r-owner")
	repo.seedBinding("b-owner2", "u-owner2", "t-1", "r-owner")
	repo.seedBinding("b-reader", "u-reader", "t-1", "r-reader")
	repo.seedBinding("b-closer", "u-closer", "t-1", "r-closer")
	repo.seedBinding("b-off", "u-off", "t-1", "r-off")
	repo.seedBinding("b-stale", "u-stale", "t-1", "r-stale")
	repo.seedBinding("b-gone", "u-gone", "t-1", "r-deleted")
	repo.seedBinding("b-expired", "u-expired", "t-1", "r-owner")
	past := time.Now().Add(-time.Hour)
	expired := repo.bindings["b-expired"]
	expired.ExpiresAt = &past
	repo.bindings["b-expired"] = expired
	return svc, repo
}

func TestDeleteBinding_CascadeReadBackwards(t *testing.T) {
	for _, tc := range []struct {
		name, actor, binding string
		want                 error
	}{
		// A1: a custom role holding authz.binding.delete, but not tenant.delete.
		{"custom revoker cannot strip an org_owner", "u-revoker", "b-owner", ErrBindingNotRevocable},
		{"custom revoker cannot strip a custom role it does not cover", "u-revoker", "b-closer", ErrBindingNotRevocable},
		{"an inactive role still counts", "u-revoker", "b-off", ErrBindingNotRevocable},
		{"custom revoker revokes a role it covers", "u-revoker", "b-reader", nil},
		{"a member gives up their own role", "u-revoker", "b-revoker", nil},
		{"platform keys and * confer nothing in a tenant", "u-revoker", "b-stale", nil},
		{"a binding to a deleted role confers nothing", "u-revoker", "b-gone", nil},
		{"an expired binding confers nothing", "u-revoker", "b-expired", nil},
		{"an org_owner revokes another org_owner", "u-owner", "b-owner2", nil},
		{"an org_owner revokes a custom role", "u-owner", "b-closer", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newBindingRevokeFixture(t, "operator")
			err := svc.DeleteBinding(context.Background(), "t-1", tc.binding, tc.actor)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("DeleteBinding(%s by %s) = %v, want %v", tc.binding, tc.actor, err, tc.want)
			}
			_, kept := repo.bindings[tc.binding]
			if tc.want != nil && !kept {
				t.Fatalf("binding %s was deleted although the revocation was refused", tc.binding)
			}
			if tc.want == nil && kept {
				t.Fatalf("binding %s still present after an allowed revocation", tc.binding)
			}
		})
	}
}

func TestDeleteBinding_PlatformTenantAdminRevokesAnything(t *testing.T) {
	svc, repo := newBindingRevokeFixture(t, "administrator")
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-owner", "u-platform"); err != nil {
		t.Fatalf("platform administrator revoke: %v", err)
	}
	if _, ok := repo.bindings["b-owner"]; ok {
		t.Fatal("binding still present after a platform administrator revoked it")
	}
}

// An empty actor is refused rather than treated as a waiver; the in-process
// "system" sentinel keeps the waiver it already has on the primary-owner
// guard (no HTTP request can spell it: roleActor maps it to "").
func TestDeleteBinding_ActorRequired(t *testing.T) {
	svc, repo := newBindingRevokeFixture(t, "operator")
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-reader", ""); !errors.Is(err, ErrGranterRequired) {
		t.Fatalf("empty actor: err = %v, want ErrGranterRequired", err)
	}
	if _, ok := repo.bindings["b-reader"]; !ok {
		t.Fatal("binding deleted by an empty actor")
	}
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-owner", granterSystem); err != nil {
		t.Fatalf("system sentinel: %v", err)
	}
}

// An empty tenant is not a waiver: the repository deletes by (uuid,
// tenantId), so it would reach a global binding — weighed like any other.
func TestDeleteBinding_GlobalBindingIsWeighedToo(t *testing.T) {
	svc, repo := newBindingRevokeFixture(t, "operator")
	repo.seedBinding("b-global", "u-someone", "", "r-owner")
	if err := svc.DeleteBinding(context.Background(), "", "b-global", "u-revoker"); !errors.Is(err, ErrBindingNotRevocable) {
		t.Fatalf("err = %v, want ErrBindingNotRevocable", err)
	}
	if _, ok := repo.bindings["b-global"]; !ok {
		t.Fatal("global binding deleted without the check")
	}
}
