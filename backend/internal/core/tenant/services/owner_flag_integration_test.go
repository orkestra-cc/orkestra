package services

import (
	"context"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
)

// The membership's isOwner flag means "an owner of this tenant": it drives the
// owner badge in the console, the preferred tenant at login
// (auth's JWT fallback, the console's tenant switcher) and the LLM budget
// notices. It used to survive a role change, so a member moved to
// org_viewer still showed as owner and still got owner-only notices.
func TestSetMemberRoles_LeavingOrgOwnerClearsTheOwnerFlag(t *testing.T) {
	db, cleanup := newDefaultsTestDB(t)
	defer cleanup()
	ctx := context.Background()
	repo := repository.New(db)
	svc := New(repo)
	svc.SetTenantRoleValidator(assignableOrgRoles)
	for _, m := range []models.TenantMembership{
		{UUID: "m-a", UserUUID: "u-a", TenantUUID: "t-1", Roles: []string{"org_owner"}, IsOwner: true},
		{UUID: "m-b", UserUUID: "u-b", TenantUUID: "t-1", Roles: []string{"org_owner"}, IsOwner: true},
	} {
		if err := repo.CreateMembership(ctx, &m); err != nil {
			t.Fatalf("CreateMembership: %v", err)
		}
	}

	if err := svc.SetMemberRoles(ctx, "t-1", "u-a", []string{"org_viewer"}); err != nil {
		t.Fatalf("SetMemberRoles(org_viewer): %v", err)
	}
	if err := svc.SetMemberRoles(ctx, "t-1", "u-b", []string{"org_owner"}); err != nil {
		t.Fatalf("SetMemberRoles(org_owner): %v", err)
	}

	a, _ := repo.GetMembership(ctx, "u-a", "t-1")
	if a.IsOwner {
		t.Errorf("u-a: isOwner still set after moving to org_viewer")
	}
	b, _ := repo.GetMembership(ctx, "u-b", "t-1")
	if !b.IsOwner {
		t.Errorf("u-b: isOwner cleared although the role is still org_owner")
	}
}
