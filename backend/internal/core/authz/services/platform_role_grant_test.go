package services

import (
	"context"
	"slices"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// ===== Rule 2c: a System key marked PlatformRoleGrant follows the seeded platform role =====
//
// A module marks keys this way (here rep.definition.inspect and .manage) so
// a platform manager holds them (the seeded manager row already carries
// them: every key but .delete/.admin). Without the mark rule 2b skips every
// System key for anyone but administrator and developer.

// grantSpecs is the catalog the rule-2c tests register: two marked keys the
// manager matrix carries, a marked .delete it does not, and an unmarked
// System key with a neutral suffix (auth.service_accounts.manage shape) that
// the manager row carries but must still not convey.
func grantSpecs() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "rep.definition.inspect", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "rep.definition.manage", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "rep.definition.delete", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "acc.service_accounts.manage", Module: "acc", System: true},
		{Key: "crm.contact.read", Module: "crm"},
		{Key: "crm.contact.write", Module: "crm"},
	}
}

func effective(t *testing.T, svc *Service, user, tenant string) []string {
	t.Helper()
	perms, err := svc.GetEffectivePermissions(context.Background(), user, tenant)
	if err != nil {
		t.Fatalf("GetEffectivePermissions(%q, %q): %v", user, tenant, err)
	}
	return perms
}

func TestRule2c_ManagerHoldsMarkedSystemKeysOfItsSeededRow(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	if err := svc.RegisterPermissions(context.Background(), grantSpecs()); err != nil {
		t.Fatalf("RegisterPermissions: %v", err)
	}
	seedPlatformRole(repo, "manager", []string{
		"rep.definition.inspect", "rep.definition.manage", "acc.service_accounts.manage",
		"crm.contact.read", "crm.contact.write",
	})

	want := map[string]bool{
		"rep.definition.inspect":      true,
		"rep.definition.manage":       true,
		"rep.definition.delete":       false, // marked, but not in the manager row
		"acc.service_accounts.manage": false, // in the row, but not marked
	}
	for _, tenant := range []string{"", "tenant-X"} {
		for perm, w := range want {
			ok, err := svc.HasPermission(context.Background(), "u-m", tenant, perm)
			if err != nil {
				t.Fatalf("HasPermission(%q, %q): %v", tenant, perm, err)
			}
			if ok != w {
				t.Errorf("manager, tenant %q: %q = %v, want %v", tenant, perm, ok, w)
			}
		}
	}
	// A System key is a platform grant: the console reads it from the
	// tenant-scoped /authz/me, so it must be there too, like the
	// administrator's. The non-system keys stay global-only (rule 2b).
	in := effective(t, svc, "u-m", "tenant-X")
	if !slices.Contains(in, "rep.definition.inspect") || !slices.Contains(in, "rep.definition.manage") {
		t.Errorf("tenant-scoped permissions miss the marked keys: %v", in)
	}
	if slices.Contains(in, "crm.contact.write") {
		t.Errorf("rule 2b must stay global-only, got crm.contact.write in tenant-X: %v", in)
	}
}

func TestRule2c_InactiveOrMissingSeededRowConveysNothing(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	_ = svc.RegisterPermissions(context.Background(), grantSpecs())

	for _, tenant := range []string{"", "tenant-X"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", tenant, "rep.definition.inspect"); ok {
			t.Errorf("manager with no seeded row must not hold the marked key (tenant %q)", tenant)
		}
	}
	seedPlatformRole(repo, "manager", []string{"rep.definition.inspect"})
	repo.mu.Lock()
	r := repo.roles["role-sys-manager"]
	r.IsActive = false
	repo.roles["role-sys-manager"] = r
	repo.mu.Unlock()
	for _, tenant := range []string{"", "tenant-X"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", tenant, "rep.definition.inspect"); ok {
			t.Errorf("an inactive seeded manager row must convey nothing (tenant %q)", tenant)
		}
	}
}

// The mark never reaches a tenant binding or a custom role: a tenant role
// that carries a marked key (stale data) conveys nothing.
func TestRule2c_TenantBindingStillCannotConveyAMarkedKey(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	_ = svc.RegisterPermissions(context.Background(), grantSpecs())
	seedPlatformRole(repo, "operator", []string{"crm.contact.read"})
	repo.seedRole("role-stale", "org_owner", true, []string{"rep.definition.inspect", "crm.contact.write"}, "")
	repo.seedBinding("bind-stale", "u-o", "tenant-X", "role-stale")

	if ok, _ := svc.HasPermission(context.Background(), "u-o", "tenant-X", "rep.definition.inspect"); ok {
		t.Errorf("a tenant binding must not convey a System key, marked or not")
	}
	if ok, _ := svc.HasPermission(context.Background(), "u-o", "tenant-X", "crm.contact.write"); !ok {
		t.Errorf("the tenant binding must still convey its non-system keys")
	}
}

// The real matrix: SeedSystemRoles over the marked catalog. Only manager
// gains (inspect and manage); administrator and developer already held every
// System key; operator, guest, a production developer and the org roles hold
// none of them, as before.
func TestRule2c_SeededMatrix_OnlyManagerGains(t *testing.T) {
	for _, tc := range []struct {
		role       string
		production bool
		want       map[string]bool
	}{
		{"manager", false, map[string]bool{"rep.definition.inspect": true, "rep.definition.manage": true, "rep.definition.delete": false, "acc.service_accounts.manage": false}},
		{"operator", false, map[string]bool{"rep.definition.inspect": false, "rep.definition.manage": false, "rep.definition.delete": false, "acc.service_accounts.manage": false}},
		{"guest", false, map[string]bool{"rep.definition.inspect": false, "rep.definition.manage": false, "rep.definition.delete": false, "acc.service_accounts.manage": false}},
		{"developer", true, map[string]bool{"rep.definition.inspect": false, "rep.definition.manage": false, "rep.definition.delete": false, "acc.service_accounts.manage": false}},
		{"developer", false, map[string]bool{"rep.definition.inspect": true, "rep.definition.manage": true, "rep.definition.delete": true, "acc.service_accounts.manage": true}},
		{"administrator", false, map[string]bool{"rep.definition.inspect": true, "rep.definition.manage": true, "rep.definition.delete": true, "acc.service_accounts.manage": true}},
	} {
		svc, _ := newTier1Service(t, staticRoleLookup(tc.role))
		svc.production = tc.production
		if err := svc.RegisterPermissions(context.Background(), grantSpecs()); err != nil {
			t.Fatalf("RegisterPermissions: %v", err)
		}
		if err := svc.SeedSystemRoles(context.Background()); err != nil {
			t.Fatalf("SeedSystemRoles: %v", err)
		}
		for _, tenant := range []string{"", "tenant-X"} {
			for perm, w := range tc.want {
				ok, err := svc.HasPermission(context.Background(), "u-1", tenant, perm)
				if err != nil {
					t.Fatalf("HasPermission: %v", err)
				}
				if ok != w {
					t.Errorf("%s (production=%v), tenant %q: %q = %v, want %v", tc.role, tc.production, tenant, perm, ok, w)
				}
			}
		}
	}

	// Org roles: an operator bound org_owner / org_admin / org_member in a
	// tenant gains none of the marked keys.
	for _, org := range []string{"org_owner", "org_admin", "org_member"} {
		svc, repo := newTier1Service(t, staticRoleLookup("operator"))
		_ = svc.RegisterPermissions(context.Background(), grantSpecs())
		if err := svc.SeedSystemRoles(context.Background()); err != nil {
			t.Fatalf("SeedSystemRoles: %v", err)
		}
		role := repo.roleByName(org)
		if role == nil {
			t.Fatalf("%s not seeded", org)
		}
		repo.seedBinding("b-"+org, "u-1", "tenant-X", role.UUID)
		for _, perm := range []string{"rep.definition.inspect", "rep.definition.manage", "rep.definition.delete"} {
			if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", perm); ok {
				t.Errorf("operator bound %s in tenant-X must not hold %q", org, perm)
			}
		}
	}
}

// Rule 2c is for the roles rule 2 does not cover. administrator and
// developer take System keys from the shortcut alone, so a production
// developer whose seeded row is stale (a failed boot seed leaves the old
// rows in force) still holds only the read-suffixed System keys.
func TestRule2c_ProductionDeveloperIgnoresAStaleRow(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("developer"))
	svc.production = true
	_ = svc.RegisterPermissions(context.Background(), grantSpecs())
	seedPlatformRole(repo, "developer", []string{"rep.definition.inspect", "rep.definition.manage"})
	for _, tenant := range []string{"", "tenant-X"} {
		for _, perm := range []string{"rep.definition.inspect", "rep.definition.manage"} {
			if ok, _ := svc.HasPermission(context.Background(), "u-d", tenant, perm); ok {
				t.Errorf("production developer with a stale row must not hold %q (tenant %q)", perm, tenant)
			}
		}
	}
}

// PlatformRoleGrant means nothing without System: a non-system key follows
// rule 2b (global scope only) whatever the mark says.
func TestRule2c_MarkWithoutSystemIsIgnored(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "crm.contact.update", Module: "crm", PlatformRoleGrant: true},
	})
	seedPlatformRole(repo, "manager", []string{"crm.contact.update"})
	if ok, _ := svc.HasPermission(context.Background(), "u-m", "", "crm.contact.update"); !ok {
		t.Errorf("rule 2b must still convey the non-system key at global scope")
	}
	if ok, _ := svc.HasPermission(context.Background(), "u-m", "tenant-X", "crm.contact.update"); ok {
		t.Errorf("a non-system key must not reach a tenant through the mark")
	}
}
