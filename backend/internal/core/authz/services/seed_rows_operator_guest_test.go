package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
)

// fieldRowCatalog mixes every kind of key the operator and guest filters
// meet: System keys with a .read or .self suffix and no PlatformRoleGrant
// (the shapes of system.jobs.read, notification.log.read,
// llm.admin.read, auth.service_accounts.read, retrieval.corpus.read), a
// System .read key its module marks PlatformRoleGrant (rule 2c), the
// platform user directory, and work keys.
func fieldRowCatalog() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "system.jobs.read", Module: "system", System: true},
		{Key: "notification.log.read", Module: "notification", System: true},
		{Key: "llm.admin.read", Module: "llm", System: true},
		{Key: "auth.service_accounts.read", Module: "auth", System: true},
		{Key: "acc.keys.self", Module: "acc", System: true},
		{Key: "rep.definition.read", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "rep.definition.manage", Module: "rep", System: true, PlatformRoleGrant: true},
		{Key: "user.read", Module: "user"},
		{Key: "user.self", Module: "user"},
		{Key: "auth.pin_login", Module: "auth"},
		{Key: "tenant.read", Module: "tenant", TenantAccess: iface.TenantAccessRead},
		{Key: "crm.contact.read", Module: "crm", TenantAccess: iface.TenantAccessRead},
		{Key: "crm.contact.write", Module: "crm", TenantAccess: iface.TenantAccessWork},
		{Key: "crm.contact.delete", Module: "crm", TenantAccess: iface.TenantAccessDelete},
		{Key: "forms.document.view", Module: "forms", TenantAccess: iface.TenantAccessRead},
	}
}

// fieldRowDormant is what the old operator and guest filters put on the
// rows and never reached anyone: System keys without PlatformRoleGrant.
var fieldRowDormant = []string{"system.jobs.read", "notification.log.read", "llm.admin.read", "auth.service_accounts.read", "acc.keys.self"}

// The operator and guest rows carry only what reaches those roles, by the
// rule already applied to the manager. A System key without
// PlatformRoleGrant never does (rule 2b skips it, rule 2c conveys only
// marked keys, and no binding can point at a platform row inside a tenant).
// Left on the rows they were dormant, yet the console's role page, the docs
// and Cedar read them as held. The rule reads the flags, so a System key a
// module adds later stays off the rows too, and a marked one the suffix
// rule admits stays on.
func TestSeedSystemRoles_OperatorAndGuestRowsCarryOnlyWhatReachesThem(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), fieldRowCatalog()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"operator": {"auth.pin_login", "crm.contact.read", "rep.definition.read", "tenant.read", "user.self"},
		"guest":    {"crm.contact.read", "rep.definition.read", "tenant.read"},
	}
	for name, keys := range want {
		got := sortedCopy(repo.roleByName(name).Permissions)
		if !slices.Equal(got, keys) {
			t.Errorf("%s row = %v, want %v", name, got, keys)
		}
	}
	// The other platform rows are not touched by the decision.
	for name, k := range map[string]string{
		"administrator": "system.jobs.read",
		"developer":     "notification.log.read",
	} {
		if !permKeysContain(repo.roleByName(name).Permissions, k) {
			t.Errorf("%s row must keep %s", name, k)
		}
	}
}

// What operator and guest can do does not change. A database seeded
// before the decision carries the old rows; after the boot reseed the
// effective permissions are identical at global scope, inside a tenant
// with org_member and with org_owner, for a person and for a service
// account, and every System key answers as before at both scopes.
func TestGetEffectivePermissions_OperatorAndGuestUnchangedByTheRowCleanup(t *testing.T) {
	type subject struct {
		systemRole string
		kind       string
	}
	for _, sub := range []subject{{"operator", ""}, {"guest", ""}, {"guest", iface.UserKindService}} {
		t.Run(sub.systemRole+"/"+sub.kind, func(t *testing.T) {
			svc, repo := newTier1Service(t, staticRoleLookup(sub.systemRole))
			svc.userKinds = staticKindLookup(sub.kind, nil)
			if err := svc.RegisterPermissions(context.Background(), fieldRowCatalog()); err != nil {
				t.Fatal(err)
			}
			// The rows as the old filters wrote them.
			var oldOperator, oldGuest []string
			for _, spec := range fieldRowCatalog() {
				k := spec.Key
				if k == "user.read" {
					continue
				}
				if k == "auth.pin_login" || strings.HasSuffix(k, ".read") || strings.HasSuffix(k, ".self") {
					oldOperator = append(oldOperator, k)
				}
				if strings.HasSuffix(k, ".read") {
					oldGuest = append(oldGuest, k)
				}
			}
			seedPlatformRole(repo, "operator", oldOperator)
			seedPlatformRole(repo, "guest", oldGuest)
			ownerKeys := []string{"tenant.read", "crm.contact.read", "crm.contact.write", "crm.contact.delete", "forms.document.view"}
			memberKeys := []string{"tenant.read", "crm.contact.read", "crm.contact.write", "forms.document.view"}
			seedTenantRows := func() {
				repo.seedRole("role-org-owner", "org_owner", true, ownerKeys, "")
				repo.seedRole("role-org-member", "org_member", true, memberKeys, "")
			}
			seedTenantRows()
			repo.seedBinding("b-owner", "u-f", "t-A", "role-org-owner")
			repo.seedBinding("b-member", "u-f", "t-B", "role-org-member")

			scopes := []string{"", "t-A", "t-B"}
			before := map[string][]string{}
			for _, tenant := range scopes {
				before[tenant] = sortedCopy(effective(t, svc, "u-f", tenant))
			}
			systemBefore := map[string]bool{}
			for _, spec := range fieldRowCatalog() {
				if !spec.System {
					continue
				}
				for _, tenant := range scopes {
					ok, _ := svc.HasPermission(context.Background(), "u-f", tenant, spec.Key)
					systemBefore[tenant+"|"+spec.Key] = ok
				}
			}

			if err := svc.SeedSystemRoles(context.Background()); err != nil {
				t.Fatal(err)
			}
			// SeedSystemRoles rewrote the org rows from the catalog too: put
			// the test's tenant rows back, the bindings point at them.
			seedTenantRows()
			_ = svc.InvalidateUserPermissions(context.Background(), "u-f")

			for _, tenant := range scopes {
				after := sortedCopy(effective(t, svc, "u-f", tenant))
				if !slices.Equal(before[tenant], after) {
					t.Errorf("scope %q: effective permissions changed\nbefore %v\nafter  %v", tenant, before[tenant], after)
				}
			}
			for key, was := range systemBefore {
				tenant, k, _ := strings.Cut(key, "|")
				if ok, _ := svc.HasPermission(context.Background(), "u-f", tenant, k); ok != was {
					t.Errorf("System key %s at scope %q: was %v, now %v", k, tenant, was, ok)
				}
			}
			// The cleanup really happened.
			for _, k := range fieldRowDormant {
				if permKeysContain(repo.roleByName(sub.systemRole).Permissions, k) {
					t.Errorf("%s row still carries %s", sub.systemRole, k)
				}
			}
		})
	}
}

// The one path the cleanup does change (see dormantSystemKey): a GLOBAL
// binding to the operator row conveys every key the row lists, System keys
// included. Nothing creates such a binding — the binding route always
// names a tenant — so only old data could hold one; after the reseed it
// conveys what the row now lists. Pinned so the change is a known one:
// deployments check authz_bindings for tenantId "" on these rows first.
func TestGlobalBindingToTheOperatorRowFollowsTheCleanedRow(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("administrator"))
	if err := svc.RegisterPermissions(context.Background(), fieldRowCatalog()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Another user, system role manager, bound globally to the operator row.
	svc.userRoles = staticRoleLookup("manager")
	repo.seedBinding("b-global", "u-legacy", "", repo.roleByName("operator").UUID)
	got := effective(t, svc, "u-legacy", "")
	for _, k := range fieldRowDormant {
		if slices.Contains(got, k) {
			t.Errorf("a global binding to the cleaned operator row still conveys %s", k)
		}
	}
	if !slices.Contains(got, "crm.contact.read") {
		t.Errorf("a global binding to the operator row conveys its keys: %v", got)
	}
}
