package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// managerRowCatalog mixes every kind of key the manager filter meets: a
// System key its module marks PlatformRoleGrant (rule 2c), System keys
// without the mark (one per suffix that used to slip through the
// ".delete/.admin" rule), the tenant-administration keys, and work keys.
func managerRowCatalog() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "rep.definition.inspect", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "rep.definition.manage", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "rep.definition.delete", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "system.jobs.read", Module: "system", System: true},
		{Key: "system.compliance.dsr.manage", Module: "system", System: true},
		{Key: "notification.log.read", Module: "notification", System: true},
		{Key: "notification.test", Module: "notification", System: true},
		{Key: "auth.service_accounts.manage", Module: "auth", System: true},
		{Key: "authz.role.read", Module: "authz"},
		{Key: "authz.role.create", Module: "authz"},
		{Key: "authz.binding.create", Module: "authz"},
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.update", Module: "tenant"},
		{Key: "tenant.member.read", Module: "tenant"},
		{Key: "tenant.member.invite", Module: "tenant"},
		{Key: "crm.contact.read", Module: "crm"},
		{Key: "crm.contact.write", Module: "crm"},
		{Key: "crm.campaign.send", Module: "crm"},
		{Key: "sample.run.create", Module: "sample"},
		{Key: "user.self", Module: "user"},
		{Key: "user.read", Module: "user"},
	}
}

// The manager row carries only what reaches the manager. A System key
// without PlatformRoleGrant never does (rule 2b skips it, rule 2c conveys
// only marked keys), and the tenant administration keys (authz.*,
// tenant.*) come from the tenant role inside a tenant and gate no route at
// global scope. Left on the row they were dormant: the console's role
// page, the docs and Cedar read them as held.
func TestSeedSystemRoles_ManagerRowCarriesOnlyWhatReachesIt(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), managerRowCatalog()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	manager := repo.roleByName("manager").Permissions
	for _, k := range []string{
		"system.jobs.read", "system.compliance.dsr.manage", "notification.log.read",
		"notification.test", "auth.service_accounts.manage",
		"authz.role.read", "authz.role.create", "authz.binding.create",
		"tenant.read", "tenant.update", "tenant.member.read", "tenant.member.invite",
		"rep.definition.delete", "user.read",
	} {
		if permKeysContain(manager, k) {
			t.Errorf("manager row must not carry %s, got %v", k, manager)
		}
	}
	for _, k := range []string{
		"rep.definition.inspect", "rep.definition.manage",
		"crm.contact.read", "crm.contact.write", "crm.campaign.send",
		"sample.run.create", "user.self",
	} {
		if !permKeysContain(manager, k) {
			t.Errorf("manager row must keep %s, got %v", k, manager)
		}
	}
	// The other rows are not touched by the decision (operator and guest
	// lose their dormant System keys too:
	// seed_rows_operator_guest_test.go).
	for name, k := range map[string]string{
		"administrator": "system.compliance.dsr.manage",
		"org_owner":     "tenant.update",
		"org_admin":     "authz.binding.create",
		"operator":      "user.self",
	} {
		if !permKeysContain(repo.roleByName(name).Permissions, k) {
			t.Errorf("%s row must keep %s", name, k)
		}
	}
}

// What the manager can do does not change. A database seeded before the
// decision carries the old row; after the boot reseed the effective
// permissions inside a tenant (manager + org_member, manager + org_owner)
// are identical, and at global scope they lose only the tenant
// administration keys, which no global route checks. Every System key
// answers as before at both scopes.
func TestGetEffectivePermissions_ManagerUnchangedByTheRowCleanup(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	if err := svc.RegisterPermissions(context.Background(), managerRowCatalog()); err != nil {
		t.Fatal(err)
	}
	// The row as the old filter wrote it: everything but .delete/.admin
	// and the user-management keys.
	var old []string
	for _, spec := range managerRowCatalog() {
		if strings.HasSuffix(spec.Key, ".delete") || strings.HasSuffix(spec.Key, ".admin") || spec.Key == "user.read" {
			continue
		}
		old = append(old, spec.Key)
	}
	seedPlatformRole(repo, "manager", old)
	repo.seedRole("role-org-owner", "org_owner", true, []string{"tenant.update", "authz.binding.create", "crm.contact.write", "crm.campaign.send", "tenant.member.read"}, "")
	repo.seedRole("role-org-member", "org_member", true, []string{"crm.contact.read", "user.self"}, "")
	repo.seedBinding("b-owner", "u-m", "t-A", "role-org-owner")
	repo.seedBinding("b-member", "u-m", "t-B", "role-org-member")

	before := map[string][]string{}
	for _, tenant := range []string{"", "t-A", "t-B"} {
		before[tenant] = effective(t, svc, "u-m", tenant)
	}
	systemBefore := map[string]bool{}
	for _, spec := range managerRowCatalog() {
		if spec.System {
			ok, _ := svc.HasPermission(context.Background(), "u-m", "", spec.Key)
			systemBefore[spec.Key] = ok
		}
	}

	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	// SeedSystemRoles rewrote the org rows from the catalog too: put the
	// test's tenant rows back, the bindings point at them.
	repo.seedRole("role-org-owner", "org_owner", true, []string{"tenant.update", "authz.binding.create", "crm.contact.write", "crm.campaign.send", "tenant.member.read"}, "")
	repo.seedRole("role-org-member", "org_member", true, []string{"crm.contact.read", "user.self"}, "")
	_ = svc.InvalidateUserPermissions(context.Background(), "u-m")

	for _, tenant := range []string{"t-A", "t-B"} {
		after := effective(t, svc, "u-m", tenant)
		if !slices.Equal(sortedCopy(before[tenant]), sortedCopy(after)) {
			t.Errorf("tenant %s: effective permissions changed\nbefore %v\nafter  %v", tenant, before[tenant], after)
		}
	}
	afterGlobal := effective(t, svc, "u-m", "")
	for _, k := range before[""] {
		if !slices.Contains(afterGlobal, k) && !strings.HasPrefix(k, "authz.") && !strings.HasPrefix(k, "tenant.") {
			t.Errorf("global scope lost %s, which is not a tenant administration key", k)
		}
	}
	for _, k := range afterGlobal {
		if !slices.Contains(before[""], k) {
			t.Errorf("global scope gained %s", k)
		}
	}
	for k, was := range systemBefore {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", "", k); ok != was {
			t.Errorf("System key %s at global scope: was %v, now %v", k, was, ok)
		}
	}
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
