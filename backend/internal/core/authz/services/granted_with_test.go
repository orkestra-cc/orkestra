package services

// A key split out of an older one (iface.PermissionSpec.GrantedWith) is
// copied onto the custom roles holding the older key, once: nobody silently
// loses an action that used to ride the older key, and an administrator who
// later takes the new key off a role is not overruled at the next boot.

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

func splitSpecs(withSplit bool) []iface.PermissionSpec {
	specs := []iface.PermissionSpec{
		{Key: "forms.form.read", Module: "forms", TenantAccess: iface.TenantAccessRead},
		{Key: "forms.form.write", Module: "forms", TenantAccess: iface.TenantAccessWork},
	}
	if withSplit {
		specs = append(specs, iface.PermissionSpec{Key: "forms.form.delete", Module: "forms", TenantAccess: iface.TenantAccessDelete, GrantedWith: "forms.form.write"})
	}
	return specs
}

func TestRegisterPermissions_SplitKeyIsCopiedOntoCustomRolesOnce(t *testing.T) {
	ctx := context.Background()
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	sink := &recordingSink{}
	svc.SetAuditSink(sink)
	if err := svc.RegisterPermissions(ctx, splitSpecs(false)); err != nil {
		t.Fatal(err)
	}
	repo.seedRole("r-editor", "editor", false, []string{"forms.form.read", "forms.form.write"}, "t-1")
	repo.seedRole("r-reader", "reader", false, []string{"forms.form.read"}, "t-1")
	repo.seedRole("r-sys", "org_admin", true, []string{"forms.form.write"}, "")

	// The boot that brings the split key.
	if err := svc.RegisterPermissions(ctx, splitSpecs(true)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(repo.roles["r-editor"].Permissions, "forms.form.delete") {
		t.Fatalf("editor lost the delete it had under forms.form.write: %v", repo.roles["r-editor"].Permissions)
	}
	if slices.Contains(repo.roles["r-reader"].Permissions, "forms.form.delete") {
		t.Fatal("a role without the older key must not receive the split one")
	}
	if slices.Contains(repo.roles["r-sys"].Permissions, "forms.form.delete") {
		t.Fatal("seeded rows are rebuilt by SeedSystemRoles, not by the copy")
	}
	e := sink.only(t)
	if e.Action != "authz.role.updated" || e.TenantID != "t-1" || e.ResourceID != "r-editor" || e.ActorType != "system" {
		t.Fatalf("audit row = %+v", e)
	}
	if got, _ := e.Metadata["permissionsAdded"].([]string); !slices.Equal(got, []string{"forms.form.delete"}) || e.Metadata["grantedWith"] != "forms.form.write" {
		t.Fatalf("audit metadata = %#v", e.Metadata)
	}

	// An administrator then takes the new key off: the next boot leaves it off.
	role := repo.roles["r-editor"]
	role.Permissions = []string{"forms.form.read", "forms.form.write"}
	repo.roles["r-editor"] = role
	sink.events = nil
	if err := svc.RegisterPermissions(ctx, splitSpecs(true)); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(repo.roles["r-editor"].Permissions, "forms.form.delete") {
		t.Fatal("the copy ran again and overruled the administrator")
	}
	sink.none(t)
}

// A copy that fails leaves the split key unregistered, so the next boot
// tries again instead of marking it done.
func TestRegisterPermissions_FailedCopyIsRetried(t *testing.T) {
	ctx := context.Background()
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(ctx, splitSpecs(false)); err != nil {
		t.Fatal(err)
	}
	repo.seedRole("r-editor", "editor", false, []string{"forms.form.write"}, "t-1")
	repo.addPermErr = errors.New("mongo down")
	if err := svc.RegisterPermissions(ctx, splitSpecs(true)); err == nil {
		t.Fatal("a failed copy must be reported")
	}
	if _, ok := repo.permissions["forms.form.delete"]; ok {
		t.Fatal("the split key was marked registered although its copy failed")
	}
	if _, ok := repo.permissions["forms.form.write"]; !ok {
		t.Fatal("the other keys must still be registered")
	}
	repo.addPermErr = nil
	if err := svc.RegisterPermissions(ctx, splitSpecs(true)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(repo.roles["r-editor"].Permissions, "forms.form.delete") {
		t.Fatal("the retry did not copy the split key")
	}
}
