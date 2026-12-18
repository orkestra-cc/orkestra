package services

import (
	"context"
	"strings"
	"testing"
)

// The operator reads only at platform level; inside a tenant the tenant
// role decides. The seeded description, shown on the console's role page,
// says so, and the boot reseed rewrites a row that carries the old text.
func TestSeedSystemRoles_PlatformRoleDescriptionsSayTheTenantRoleDecides(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), managerRowCatalog()); err != nil {
		t.Fatal(err)
	}
	repo.seedRole("role-sys-operator", "operator", true, []string{"crm.contact.read"}, "")
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"operator", "manager"} {
		d := repo.roleByName(name).Description
		if !strings.Contains(d, "platform level") || !strings.Contains(d, "inside a tenant the tenant role decides") {
			t.Errorf("%s description must say it applies at platform level and that the tenant role decides inside a tenant, got %q", name, d)
		}
	}
	if d := repo.roleByName("operator").Description; d == "Read-only + self-service, without the platform user directory." {
		t.Errorf("operator description still reads as read-only everywhere: %q", d)
	}
	if got := repo.roleByName("operator").UUID; got != "role-sys-operator" {
		t.Errorf("the reseed must keep the row's UUID (bindings point at it), got %q", got)
	}
}
