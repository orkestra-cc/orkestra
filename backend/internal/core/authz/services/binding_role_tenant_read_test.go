package services

// Read side of binding_role_tenant_test.go: a binding to a custom role of
// another tenant already in the data conveys nothing.

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// ===== Read path (defense for data already written) =====

func TestEffectivePermissions_BindingToCustomRoleOfAnotherTenantConveysNothing(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	widenRole(repo, "r-c", "tenant.delete", "authz.binding.delete")
	repo.seedBinding("b-cross", "u-actor", "t-B", "r-c") // written before the fix

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-actor", "t-B")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	for _, k := range []string{"tenant.delete", "authz.binding.delete"} {
		if contains(perms, k) {
			t.Errorf("a binding to a role of another tenant must convey nothing: got %q", k)
		}
	}
	if !contains(perms, "crm.contact.read") {
		t.Errorf("the lawful org_admin binding must still convey its keys, got %v", perms)
	}
}

func TestEffectivePermissions_GlobalBindingToCustomRoleConveysNothing(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	repo.seedBinding("b-global-cross", "u-actor", "", "r-c")

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-actor", "")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	if contains(perms, "crm.contact.read") {
		t.Errorf("a global binding to a tenant's custom role must convey nothing, got %v", perms)
	}
}

func TestEffectivePermissions_LawfulBindingsUnchanged(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	repo.seedRole("r-b-wide", "vf-b-wide", false, []string{"crm.contact.delete"}, "t-B")
	repo.seedBinding("b-same", "u-actor", "t-B", "r-b-wide")
	repo.seedRole("r-super", "super_admin", true, []string{"*"}, "")
	repo.seedBinding("b-global-platform", "u-plat", "", "r-super")

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-actor", "t-B")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	for _, k := range []string{"crm.contact.read", "authz.binding.create", "crm.contact.delete"} {
		if !contains(perms, k) {
			t.Errorf("lawful bindings must convey %q, got %v", k, perms)
		}
	}
	global, err := svc.GetEffectivePermissions(context.Background(), "u-plat", "")
	if err != nil {
		t.Fatalf("GetEffectivePermissions global: %v", err)
	}
	if !contains(global, "*") {
		t.Errorf("a global binding to a platform role must still convey it, got %v", global)
	}
}

// Logged once per binding, and without the holder's identifier.
func TestEffectivePermissions_CrossTenantBindingLoggedOncePerBinding(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	var buf bytes.Buffer
	svc.logger = slog.New(slog.NewTextHandler(&buf, nil))
	repo.seedBinding("b-cross", "u-actor", "t-B", "r-c")

	for i := 0; i < 3; i++ {
		if _, err := svc.GetEffectivePermissions(context.Background(), "u-actor", "t-B"); err != nil {
			t.Fatalf("GetEffectivePermissions: %v", err)
		}
	}
	out := buf.String()
	if n := strings.Count(out, "b-cross"); n != 1 {
		t.Fatalf("want the binding logged exactly once, got %d times:\n%s", n, out)
	}
	if strings.Contains(out, "u-actor") {
		t.Errorf("the log must not carry the holder's identifier:\n%s", out)
	}
}
