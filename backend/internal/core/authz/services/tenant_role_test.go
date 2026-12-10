package services

import (
	"context"
	"testing"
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
