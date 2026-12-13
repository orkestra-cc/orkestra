package services

import (
	"context"
	"strings"
	"testing"
)

// A guest inside a tenant holds no write whatever tenant role it is bound,
// over the classed catalog the tenant roles are built from: org_owner,
// org_admin, org_member and org_viewer give it read keys and its own
// things only. The behaviour is unchanged; the test pins it with the
// tenant access classes, as TestGuestInTenant_EveryTenantRoleIsReadOnly
// pins it over the unclassed catalog.
func TestGuestInTenant_ClassedCatalogGivesNoWrite(t *testing.T) {
	for _, role := range []string{"org_owner", "org_admin", "org_member", "org_viewer"} {
		t.Run(role, func(t *testing.T) {
			svc, repo := newTier1Service(t, staticRoleLookup("guest"))
			svc.userKinds = staticKindLookup("", nil)
			if err := svc.RegisterPermissions(context.Background(), fieldRowCatalog()); err != nil {
				t.Fatal(err)
			}
			if err := svc.SeedSystemRoles(context.Background()); err != nil {
				t.Fatal(err)
			}
			repo.seedBinding("b-1", "u-g", "t-X", repo.roleByName(role).UUID)
			for _, k := range effective(t, svc, "u-g", "t-X") {
				if !strings.HasSuffix(k, ".read") && !strings.HasSuffix(k, ".view") && !strings.HasSuffix(k, ".self") && !strings.HasSuffix(k, ".own") {
					t.Errorf("guest + %s holds the write %q in a tenant", role, k)
				}
			}
			for _, k := range []string{"crm.contact.write", "crm.contact.delete"} {
				if ok, _ := svc.HasPermission(context.Background(), "u-g", "t-X", k); ok {
					t.Errorf("guest + %s must not hold %s", role, k)
				}
			}
		})
	}
}
