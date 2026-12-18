package services

// Backward cascade side of binding_role_tenant_test.go: a binding that
// conveys nothing weighs nothing when it is revoked or its member removed.

import (
	"context"
	"testing"
)

// ===== Backward cascade: a binding that conveys nothing is revocable =====

func TestDeleteBinding_CrossTenantRoleBindingIsRevocable(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	widenRole(repo, "r-c", "tenant.delete")
	repo.seedBinding("b-cross", "u-other", "t-B", "r-c")
	repo.seedRole("r-revoker", "revoker", false, []string{"crm.contact.read", "authz.binding.delete"}, "t-B")
	repo.seedBinding("b-revoker", "u-revoker", "t-B", "r-revoker")

	if err := svc.DeleteBinding(context.Background(), "t-B", "b-cross", "u-revoker"); err != nil {
		t.Fatalf("a binding that conveys nothing must be revocable, got %v", err)
	}
}

func TestCanRemoveTenantMember_CrossTenantRoleBindingWeighsNothing(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	widenRole(repo, "r-c", "tenant.delete")
	repo.seedBinding("b-cross", "u-other", "t-B", "r-c")

	ok, err := svc.CanRemoveTenantMember(context.Background(), "u-actor", "t-B", "u-other")
	if err != nil {
		t.Fatalf("CanRemoveTenantMember: %v", err)
	}
	if !ok {
		t.Fatalf("a member whose only binding conveys nothing must be removable")
	}
}
