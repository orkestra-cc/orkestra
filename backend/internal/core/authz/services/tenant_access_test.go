package services

import (
	"context"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/cedar"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// org_viewer reads; org_member also acts on its own things and works on
// the tenant's data; org_admin also deletes and administers; org_owner
// holds everything, the owner-only keys included.
var tenantAccessMatrix = map[iface.TenantAccess]map[string]bool{
	iface.TenantAccessRead:   {roleOrgViewer: true, roleOrgMember: true, roleOrgAdmin: true, roleOrgOwner: true},
	iface.TenantAccessSelf:   {roleOrgViewer: false, roleOrgMember: true, roleOrgAdmin: true, roleOrgOwner: true},
	iface.TenantAccessWork:   {roleOrgViewer: false, roleOrgMember: true, roleOrgAdmin: true, roleOrgOwner: true},
	iface.TenantAccessDelete: {roleOrgViewer: false, roleOrgMember: false, roleOrgAdmin: true, roleOrgOwner: true},
	iface.TenantAccessManage: {roleOrgViewer: false, roleOrgMember: false, roleOrgAdmin: true, roleOrgOwner: true},
	iface.TenantAccessOwner:  {roleOrgViewer: false, roleOrgMember: false, roleOrgAdmin: false, roleOrgOwner: true},
}

// tenantAccessSpecs covers every class, plus keys that declare none: those
// keep the suffix rule the roles had before the classes, so an
// unclassified write never reaches org_member.
func tenantAccessSpecs() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "crm.contact.read", Module: "crm", TenantAccess: iface.TenantAccessRead},
		{Key: "user.self", Module: "user", TenantAccess: iface.TenantAccessSelf},
		{Key: "crm.contact.write", Module: "crm", TenantAccess: iface.TenantAccessWork},
		{Key: "crm.contact.delete", Module: "crm", TenantAccess: iface.TenantAccessDelete},
		{Key: "crm.import.run", Module: "crm", TenantAccess: iface.TenantAccessManage},
		{Key: "tenant.delete", Module: "tenant", TenantAccess: iface.TenantAccessOwner},
		{Key: "tenant.member.read", Module: "tenant", TenantAccess: iface.TenantAccessManage},
		{Key: "legacy.thing.read", Module: "legacy"},
		{Key: "legacy.thing.write", Module: "legacy"},
		{Key: "legacy.thing.delete", Module: "legacy"},
		{Key: "system.jobs.read", Module: "jobs", System: true, TenantAccess: iface.TenantAccessRead},
	}
}

func TestTenantRoleCarries_FollowsTheDeclaredClass(t *testing.T) {
	for class, roles := range tenantAccessMatrix {
		for role, want := range roles {
			if got := tenantRoleCarries(role, "mod.thing.anything", class); got != want {
				t.Errorf("%s, class %s: carries = %v, want %v", role, class, got, want)
			}
		}
	}
	if tenantRoleCarries("org_billing", "mod.thing.read", iface.TenantAccessRead) {
		t.Error("org_billing is not one of the four ordered roles: its own filter decides")
	}
}

func TestSeedSystemRoles_TenantRowsFollowTheDeclaredClass(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), tenantAccessSpecs()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		roleOrgViewer: {"crm.contact.read", "legacy.thing.read"},
		roleOrgMember: {"crm.contact.read", "user.self", "crm.contact.write", "legacy.thing.read"},
		roleOrgAdmin: {"crm.contact.read", "user.self", "crm.contact.write", "crm.contact.delete",
			"crm.import.run", "tenant.member.read", "legacy.thing.read", "legacy.thing.write"},
		roleOrgOwner: {"crm.contact.read", "user.self", "crm.contact.write", "crm.contact.delete",
			"crm.import.run", "tenant.delete", "tenant.member.read", "legacy.thing.read",
			"legacy.thing.write", "legacy.thing.delete"},
	}
	for role, keys := range want {
		got := repo.roleByName(role).Permissions
		if len(got) != len(keys) {
			t.Errorf("%s row = %v, want exactly %v", role, got, keys)
			continue
		}
		for _, k := range keys {
			if !permKeysContain(got, k) {
				t.Errorf("%s row lacks %s: %v", role, k, got)
			}
		}
	}
}

// The seeded rows are rewritten at every boot: a database seeded before the
// classes (org_member reading only, org_admin without deletes) converges on
// the next SeedSystemRoles, bindings kept (same UUID).
func TestSeedSystemRoles_RowsSeededBeforeTheClassesAreRewritten(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	var unclassified []iface.PermissionSpec
	for _, p := range tenantAccessSpecs() {
		p.TenantAccess = ""
		unclassified = append(unclassified, p)
	}
	if err := svc.RegisterPermissions(context.Background(), unclassified); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	memberUUID := repo.roleByName(roleOrgMember).UUID
	if permKeysContain(repo.roleByName(roleOrgMember).Permissions, "crm.contact.write") {
		t.Fatal("before the classes org_member must not write")
	}
	if permKeysContain(repo.roleByName(roleOrgAdmin).Permissions, "crm.contact.delete") {
		t.Fatal("before the classes org_admin must not delete")
	}

	svc2, _ := newTier1Service(t, staticRoleLookup(""))
	svc2.repo = repo
	if err := svc2.RegisterPermissions(context.Background(), tenantAccessSpecs()); err != nil {
		t.Fatal(err)
	}
	if err := svc2.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	member := repo.roleByName(roleOrgMember)
	if member.UUID != memberUUID {
		t.Errorf("org_member UUID changed: %s -> %s", memberUUID, member.UUID)
	}
	if !permKeysContain(member.Permissions, "crm.contact.write") {
		t.Errorf("org_member must write after the reseed: %v", member.Permissions)
	}
	if !permKeysContain(repo.roleByName(roleOrgAdmin).Permissions, "crm.contact.delete") {
		t.Errorf("org_admin must delete after the reseed")
	}
	if permKeysContain(repo.roleByName(roleOrgAdmin).Permissions, "tenant.delete") {
		t.Errorf("org_admin must not carry an owner-only key")
	}
}

// Through a binding: an operator bound org_member writes and does not
// delete; a guest bound org_member still only reads.
func TestHasPermission_TenantRoleClasses(t *testing.T) {
	for _, tc := range []struct {
		system, role, key string
		want              bool
	}{
		{"operator", roleOrgMember, "crm.contact.write", true},
		{"operator", roleOrgMember, "crm.contact.delete", false},
		{"operator", roleOrgMember, "crm.import.run", false},
		{"operator", roleOrgMember, "tenant.member.read", false},
		{"operator", roleOrgAdmin, "crm.contact.delete", true},
		{"operator", roleOrgAdmin, "tenant.delete", false},
		{"operator", roleOrgOwner, "tenant.delete", true},
		{"operator", roleOrgViewer, "crm.contact.write", false},
		{"manager", roleOrgViewer, "crm.contact.write", false},
		{"manager", roleOrgMember, "crm.contact.write", true},
		{"guest", roleOrgMember, "crm.contact.write", false},
		{"guest", roleOrgOwner, "crm.contact.delete", false},
		{"guest", roleOrgMember, "crm.contact.read", true},
	} {
		svc, repo := newTier1Service(t, staticRoleLookup(tc.system))
		if err := svc.RegisterPermissions(context.Background(), tenantAccessSpecs()); err != nil {
			t.Fatal(err)
		}
		if err := svc.SeedSystemRoles(context.Background()); err != nil {
			t.Fatal(err)
		}
		repo.seedBinding("b-1", "u-1", "tenant-X", repo.roleByName(tc.role).UUID)
		got, err := svc.HasPermission(context.Background(), "u-1", "tenant-X", tc.key)
		if err != nil {
			t.Fatalf("%s + %s: %v", tc.system, tc.role, err)
		}
		if got != tc.want {
			t.Errorf("%s + %s: %s = %v, want %v", tc.system, tc.role, tc.key, got, tc.want)
		}
	}
}

// Cedar mirrors the role table: for every class, and for an unclassified
// key of each suffix, the org_* permits of tenant_roles.cedar allow exactly
// what tenantRoleCarries gives the seeded row. Without the mirror a member
// who now writes would log a shadow-mode divergence on every request (an
// Error in production).
func TestTenantRolesCedarMirrorsTheSeededRows(t *testing.T) {
	eng, err := cedar.New("production")
	if err != nil {
		t.Fatal(err)
	}
	tenant := cedar.Resource{TenantUUID: "t1", TenantKind: "internal", TenantStatus: "active"}
	type probe struct {
		key   string
		class iface.TenantAccess
	}
	probes := []probe{
		{"mod.thing.write", iface.TenantAccessRead},
		{"mod.thing.write", iface.TenantAccessSelf},
		{"mod.thing.write", iface.TenantAccessWork},
		{"mod.thing.write", iface.TenantAccessDelete},
		{"mod.thing.write", iface.TenantAccessManage},
		{"mod.thing.write", iface.TenantAccessOwner},
		{"mod.thing.read", ""},
		{"mod.thing.view", ""},
		{"mod.thing.self", ""},
		{"mod.thing.own", ""},
		{"mod.thing.write", ""},
		{"mod.thing.delete", ""},
		{"tenant.member.read", iface.TenantAccessManage},
	}
	for _, role := range []string{roleOrgViewer, roleOrgMember, roleOrgAdmin, roleOrgOwner} {
		for _, p := range probes {
			want := tenantRoleCarries(role, p.key, p.class)
			d := eng.Evaluate(cedar.Request{
				Principal:    cedar.Principal{UserUUID: "u1", SystemRole: "operator", TenantRoles: []string{role}, MFAEnrolled: true},
				Action:       p.key,
				Resource:     tenant,
				TenantAccess: string(p.class),
			})
			if d.Allowed != want {
				t.Errorf("%s, %s class %q: cedar = %v, role table = %v (%s)", role, p.key, p.class, d.Allowed, want, d.MatchedPolicy)
			}
		}
	}
}
