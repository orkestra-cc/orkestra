package repository

// Mongo-gated test for AddPermissionToCustomRoles, the copy of a split key
// (iface.PermissionSpec.GrantedWith) onto the custom roles holding the key
// it comes from. The array filters are the contract under test, which the
// in-memory fake cannot prove.

import (
	"context"
	"slices"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
)

func TestAddPermissionToCustomRoles(t *testing.T) {
	repo, cleanup := liveRoleRepository(t)
	defer cleanup()
	ctx := context.Background()
	for _, r := range []models.Role{
		{UUID: "r-editor", TenantID: "t-1", Name: "editor", Permissions: []string{"forms.form.read", "forms.form.write"}, IsActive: true},
		{UUID: "r-reader", TenantID: "t-1", Name: "reader", Permissions: []string{"forms.form.read"}, IsActive: true},
		{UUID: "r-done", TenantID: "t-2", Name: "done", Permissions: []string{"forms.form.write", "forms.form.delete"}, IsActive: true},
		{UUID: "r-sys", Name: "org_admin", Permissions: []string{"forms.form.write"}, IsSystem: true, IsActive: true},
	} {
		role := r
		if err := repo.InsertRole(ctx, &role); err != nil {
			t.Fatalf("InsertRole(%s): %v", r.UUID, err)
		}
	}
	before, err := repo.AddPermissionToCustomRoles(ctx, "forms.form.write", "forms.form.delete")
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].UUID != "r-editor" || slices.Contains(before[0].Permissions, "forms.form.delete") {
		t.Fatalf("changed roles = %+v, want r-editor as it was", before)
	}
	want := map[string]bool{"r-editor": true, "r-reader": false, "r-done": true, "r-sys": false}
	for id, has := range want {
		role, err := repo.GetRoleByUUID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(role.Permissions, "forms.form.delete") != has {
			t.Errorf("%s permissions = %v, want delete=%v", id, role.Permissions, has)
		}
		n := 0
		for _, p := range role.Permissions {
			if p == "forms.form.delete" {
				n++
			}
		}
		if n > 1 {
			t.Errorf("%s carries the key twice: %v", id, role.Permissions)
		}
	}
	again, err := repo.AddPermissionToCustomRoles(ctx, "forms.form.write", "forms.form.delete")
	if err != nil || len(again) != 0 {
		t.Fatalf("second run = %+v, %v; want nothing changed", again, err)
	}
}
