package user

import "testing"

// The platform manager does not run platform users, so the "User
// Management" entry is not in its menu. The navigation filter ranks roles
// (super_admin > administrator > developer > manager > operator > guest);
// MinRole "developer" keeps the entry for the three roles that hold
// user.read at global scope and hides it from manager, operator and guest.
func TestNavItems_UserManagementIsNotForTheManager(t *testing.T) {
	var found bool
	for _, item := range (&UserModule{}).NavItems() {
		if item.Path != "/admin/users" {
			continue
		}
		found = true
		if item.MinRole != "developer" {
			t.Errorf("User Management MinRole = %q, want %q (manager must not see it)", item.MinRole, "developer")
		}
	}
	if !found {
		t.Fatal("User Management nav item not found")
	}
}
