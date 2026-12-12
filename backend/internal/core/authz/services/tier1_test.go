package services

// Phase 12 Tier-1 integration tests for the security-load-bearing
// authz orchestration paths: HasPermission, CreateBinding,
// SeedSystemRoles, and RegisterPermissions. The Cedar/shadow-evaluate
// logic is already covered in service_test.go; these tests focus on
// the repo + cache + privilege-elevation glue around those primitives.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

func testLogger(_ *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newTier1Service stands a Service up over an in-memory repo, no
// Redis (cache disabled), no Cedar engine (so the role-table verdict
// is authoritative). The Cedar shadow-mode tests live in
// service_test.go and stay green there.
func newTier1Service(t *testing.T, lookup UserSystemRoleLookup) (*Service, *fakeRepo) {
	t.Helper()
	repo := newFakeRepo()
	svc := &Service{
		repo:                repo,
		logger:              testLogger(t),
		userRoles:           lookup,
		systemPermissionSet: make(map[string]struct{}),
		platformRoleGrants:  make(map[string]struct{}),
		allPermissionSet:    make(map[string]struct{}),
	}
	return svc, repo
}

func staticRoleLookup(role string) UserSystemRoleLookup {
	return func(_ context.Context, _ string) (string, error) { return role, nil }
}

// ===== HasPermission =====

func TestHasPermission_SuperAdminWildcardAllowsEverything(t *testing.T) {
	svc, _ := newTier1Service(t, staticRoleLookup("super_admin"))

	for _, perm := range []string{"system.users.admin", "tenant.delete", "anything.at.all"} {
		ok, err := svc.HasPermission(context.Background(), "u-1", "tenant-X", perm)
		if err != nil {
			t.Fatalf("HasPermission(%q): %v", perm, err)
		}
		if !ok {
			t.Errorf("super_admin must hold %q via wildcard", perm)
		}
	}
}

func TestHasPermission_AdministratorInheritsSystemPermissions(t *testing.T) {
	svc, _ := newTier1Service(t, staticRoleLookup("administrator"))
	// Seed the in-memory permission catalog so the administrator
	// shortcut has something to hand back.
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.modules.admin", Module: "system", System: true},
		{Key: "tenant.update", Module: "tenant"}, // non-system
	})

	ok, err := svc.HasPermission(context.Background(), "u-2", "", "system.modules.admin")
	if err != nil || !ok {
		t.Errorf("administrator must inherit system.modules.admin, got ok=%v err=%v", ok, err)
	}
	// Non-system permission stays binding-driven — administrator
	// shortcut covers System=true keys only.
	ok2, _ := svc.HasPermission(context.Background(), "u-2", "tenant-X", "tenant.update")
	if ok2 {
		t.Errorf("administrator without binding must NOT hold non-system tenant.update")
	}
}

func TestHasPermission_UnprivilegedUser_RoleBindingMatch(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	// Seed a tenant role + binding granting one permission.
	repo.seedRole("role-A", "billing_reader", false, []string{"billing.invoice.read"}, "tenant-X")
	repo.seedBinding("bind-A", "u-3", "tenant-X", "role-A")

	ok, err := svc.HasPermission(context.Background(), "u-3", "tenant-X", "billing.invoice.read")
	if err != nil {
		t.Fatalf("HasPermission: %v", err)
	}
	if !ok {
		t.Errorf("user with binding granting billing.invoice.read must hold it")
	}
	// A different perm not granted by the role: deny.
	ok2, _ := svc.HasPermission(context.Background(), "u-3", "tenant-X", "billing.invoice.delete")
	if ok2 {
		t.Errorf("permission not in role bag must deny")
	}
}

func TestHasPermission_NoBinding_Denies(t *testing.T) {
	svc, _ := newTier1Service(t, staticRoleLookup("guest"))
	ok, err := svc.HasPermission(context.Background(), "u-4", "tenant-X", "billing.invoice.read")
	if err != nil {
		t.Fatalf("HasPermission: %v", err)
	}
	if ok {
		t.Errorf("user with no binding and unprivileged role must deny")
	}
}

func TestHasPermission_GlobalBindingAppliesAcrossTenants(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	// Global binding (tenantID="") — applies in every tenant context.
	repo.seedRole("role-G", "global_reader", false, []string{"docs.read"}, "")
	repo.seedBinding("bind-G", "u-5", "", "role-G")

	for _, tenant := range []string{"tenant-A", "tenant-B", ""} {
		ok, err := svc.HasPermission(context.Background(), "u-5", tenant, "docs.read")
		if err != nil {
			t.Fatalf("tenant=%q: %v", tenant, err)
		}
		if !ok {
			t.Errorf("global binding must apply for tenant=%q", tenant)
		}
	}
}

func TestHasPermission_InactiveRoleIsIgnored(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	repo.seedRole("role-I", "inactive_reader", false, []string{"billing.invoice.read"}, "tenant-X")
	repo.seedBinding("bind-I", "u-6", "tenant-X", "role-I")
	// Toggle the role inactive — its perms should drop out of the user's
	// effective set.
	role := repo.roleByName("inactive_reader")
	role.IsActive = false
	repo.roles[role.UUID] = *role

	ok, err := svc.HasPermission(context.Background(), "u-6", "tenant-X", "billing.invoice.read")
	if err != nil {
		t.Fatalf("HasPermission: %v", err)
	}
	if ok {
		t.Errorf("inactive role's perms must not apply")
	}
}

// ===== GetEffectivePermissions =====

// Rule 4 (authz/AGENTS.md): a tenant-scoped binding never grants a
// platform permission. It was true incidentally — no seeded tenant role
// carries one — which is not the same as enforced. Existing data can
// carry a stale system key, and until the D21 validator landed anyone
// able to edit a custom role could write one in.
func TestGetEffectivePermissions_TenantBindingCannotGrantASystemKey(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	registerTestPermissions(t, svc,
		registered("tenant.read"),
		systemRegistered("system.users.admin"))

	// A custom tenant role carrying a stale platform key — the shape D21
	// now refuses to write, and that pre-D21 data can already hold.
	grantActorPermissions(t, repo, "u-1", "tenant-1", "tenant.read", "system.users.admin")

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-1")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	if contains(perms, "system.users.admin") {
		t.Errorf("a tenant-scoped binding must never contribute a platform permission, got %v", perms)
	}
	if !contains(perms, "tenant.read") {
		t.Errorf("its ordinary permissions must still come through, got %v", perms)
	}
}

// A GLOBAL binding is where a platform role legitimately grants a
// platform key — that path is untouched. The seeded "administrator" role
// carries every registered key (allKeys) and is reached through a global
// binding, so filtering here would strip the operator console's own
// permissions.
func TestGetEffectivePermissions_GlobalBindingStillGrantsSystemKeys(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	registerTestPermissions(t, svc,
		registered("tenant.read"),
		systemRegistered("system.users.admin"))

	// The production shape: a platform system role, bound globally
	// (tenantID ""), carrying ordinary AND platform keys.
	repo.seedRole("role-admin", "administrator", true,
		[]string{"tenant.read", "system.users.admin"}, "")
	repo.seedBinding("bind-admin", "u-1", "", "role-admin")

	// Asked in a tenant context, so the tenant-scoped branch runs too and
	// cannot be what supplies the key.
	perms, err := svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-1")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	if !contains(perms, "system.users.admin") {
		t.Errorf("a global binding must still grant platform keys, got %v", perms)
	}
	if !contains(perms, "tenant.read") {
		t.Errorf("a global binding must still grant ordinary keys, got %v", perms)
	}
}

// The wildcard is the maximal case of the same hazard: HasPermission
// short-circuits on "*", so a stale tenant role carrying it would grant
// everything, everywhere, through a tenant-scoped binding. D21 already
// classifies "*" and platform keys as ONE class — both are refused with
// ErrSystemPermissionInCustomRole — so the evaluator treats them as one
// class too. Nothing legitimate is lost, and the reason needs stating
// precisely because a looser version of it has been written wrong three
// times: super_admin's wildcard reaches a principal TWO ways — the
// systemRole shortcut, and a GLOBAL binding to the seeded "super_admin"
// role, which SeedSystemRoles gives Permissions ["*"]. This filter is on
// neither. The only accurate claim is that it never arrives through a
// TENANT-SCOPED binding — and that is not an accident of the data:
// validateBindingScope REQUIRES a platform role to be granted globally,
// refusing it inside a tenant with ErrSystemRoleNotGrantableInTenant. So
// the only thing this filter can drop is stale data, which is the point.
func TestGetEffectivePermissions_TenantBindingCannotGrantTheWildcard(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	registerTestPermissions(t, svc,
		registered("tenant.read"),
		systemRegistered("system.modules.admin"))

	grantActorPermissions(t, repo, "u-1", "tenant-1", "tenant.read", "*")

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-1")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	if contains(perms, "*") {
		t.Errorf("a tenant-scoped binding must never contribute the wildcard, got %v", perms)
	}
	if !contains(perms, "tenant.read") {
		t.Errorf("its ordinary permissions must still come through, got %v", perms)
	}

	// The point of filtering it: nothing may ride in on the wildcard's
	// short-circuit in HasPermission.
	for _, p := range []string{"system.modules.admin", "tenant.delete", "anything.at.all"} {
		ok, err := svc.HasPermission(context.Background(), "u-1", "tenant-1", p)
		if err != nil {
			t.Fatalf("HasPermission(%q): %v", p, err)
		}
		if ok {
			t.Errorf("a stale tenant-scoped wildcard must not grant %q", p)
		}
	}
}

// The mirror of the above, pinning the two paths in OPPOSITE directions
// so nobody later "simplifies" the global and tenant unions together: a
// GLOBAL binding to a wildcard-carrying role still grants it.
//
// This is the sanctioned production shape, not a hypothetical. The
// seeded "super_admin" role carries Permissions ["*"] and IsSystem
// (SeedSystemRoles), and validateBindingScope REQUIRES a platform role
// to be granted through a global binding — a tenant-scoped one is
// refused with ErrSystemRoleNotGrantableInTenant. So this guard protects
// the real super_admin-via-binding path: filter the global loop and an
// actual super_admin loses the wildcard. (The systemRole shortcut is a
// second, independent route to the same "*", which is why the loss would
// not be universal — and so all the easier to miss.)
func TestGetEffectivePermissions_GlobalBindingStillGrantsTheWildcard(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))

	repo.seedRole("role-wild", "super_admin", true, []string{"*"}, "")
	repo.seedBinding("bind-wild", "u-1", "", "role-wild")

	// Asked in a tenant context, so the tenant-scoped branch runs too and
	// cannot be what supplies the wildcard.
	perms, err := svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-1")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	if !contains(perms, "*") {
		t.Errorf("a global binding must still grant the wildcard, got %v", perms)
	}
}

// ===== CreateBinding =====

func TestCreateBinding_HappyPath_TenantRoleInTenantScope(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("super_admin"))
	repo.seedRole("role-X", "billing_reader", false, []string{"billing.invoice.read"}, "tenant-A")

	b, err := svc.CreateBinding(context.Background(), "tenant-A", "granter-uuid", models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-X",
	})
	if err != nil {
		t.Fatalf("CreateBinding: %v", err)
	}
	if b == nil || b.UUID == "" {
		t.Fatalf("expected populated binding, got %+v", b)
	}
	// Persisted in fake repo.
	if _, ok := repo.bindings[b.UUID]; !ok {
		t.Errorf("binding not persisted in fake repo")
	}
}

func TestCreateBinding_SystemRoleInTenantScope_Rejected(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("super_admin"))
	// Seed administrator system role (one of the 6 platform names).
	repo.seedRole("role-admin", "administrator", true, []string{"*"}, "")

	_, err := svc.CreateBinding(context.Background(), "tenant-A", "granter", models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-admin",
	})
	if !errors.Is(err, ErrSystemRoleNotGrantableInTenant) {
		t.Fatalf("expected ErrSystemRoleNotGrantableInTenant, got %v", err)
	}
}

func TestCreateBinding_TenantRoleGlobally_Rejected(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("super_admin"))
	repo.seedRole("role-org", "org_owner", true, []string{"tenant.update"}, "")

	_, err := svc.CreateBinding(context.Background(), "" /* global */, "granter", models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-org",
	})
	if !errors.Is(err, ErrTenantRoleNotGrantableGlobally) {
		t.Fatalf("expected ErrTenantRoleNotGrantableGlobally, got %v", err)
	}
}

func TestCreateBinding_Cascade_GranterMissingPerm_Rejected(t *testing.T) {
	// Granter is an "operator" with no useful perms. Target role asks
	// for billing.invoice.delete which the granter doesn't hold —
	// the cascade rule must refuse the grant.
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	repo.seedRole("role-elevated", "billing_admin", false, []string{"billing.invoice.delete"}, "tenant-A")

	_, err := svc.CreateBinding(context.Background(), "tenant-A", "weak-granter", models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-elevated",
	})
	if !errors.Is(err, ErrInsufficientPermissionsToGrant) {
		t.Fatalf("expected ErrInsufficientPermissionsToGrant, got %v", err)
	}
}

func TestCreateBinding_GranterRequired(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("super_admin"))
	repo.seedRole("role-X", "billing_reader", false, []string{"billing.invoice.read"}, "tenant-A")

	_, err := svc.CreateBinding(context.Background(), "tenant-A", "" /* missing granter */, models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-X",
	})
	if !errors.Is(err, ErrGranterRequired) {
		t.Fatalf("expected ErrGranterRequired, got %v", err)
	}
}

func TestCreateBinding_SystemSentinelGranterBypassesCascade(t *testing.T) {
	// "system" is the platform-issued auto-grant sentinel — used by
	// the OwnerRoleBinder hook in tenant.CreateTenant. It must still
	// respect the separation rule (tier-discipline) but skip cascade.
	svc, repo := newTier1Service(t, staticRoleLookup("guest"))
	repo.seedRole("role-org-owner", "org_owner_v2", false, []string{"tenant.update"}, "tenant-A")

	_, err := svc.CreateBinding(context.Background(), "tenant-A", granterSystem, models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-org-owner",
	})
	if err != nil {
		t.Fatalf("system sentinel must bypass cascade, got %v", err)
	}
}

func TestCreateBinding_PrivilegedRole_StartsMFAGrace(t *testing.T) {
	graceCalls := 0
	svc, repo := newTier1Service(t, staticRoleLookup("super_admin"))
	repo.seedRole("role-admin-tenant", "org_admin", true, []string{"tenant.update"}, "")
	svc.startMFAGrace = func(_ context.Context, userUUID string) error {
		if userUUID != "user-target" {
			t.Errorf("grace called for wrong user: %q", userUUID)
		}
		graceCalls++
		return nil
	}

	_, err := svc.CreateBinding(context.Background(), "tenant-A", "granter", models.CreateBindingInput{
		UserUUID: "user-target",
		RoleUUID: "role-admin-tenant",
	})
	if err != nil {
		t.Fatalf("CreateBinding: %v", err)
	}
	if graceCalls != 1 {
		t.Fatalf("expected exactly one MFA-grace call for org_admin grant, got %d", graceCalls)
	}
}

// ===== RegisterPermissions =====

func TestRegisterPermissions_Idempotent_PopulatesCatalog(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	specs := []iface.PermissionSpec{
		{Key: "billing.invoice.read", Module: "billing", System: false},
		{Key: "system.modules.admin", Module: "system", System: true},
	}
	if err := svc.RegisterPermissions(context.Background(), specs); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := svc.RegisterPermissions(context.Background(), specs); err != nil {
		t.Fatalf("second register (re-seed must be idempotent): %v", err)
	}
	// allPermissionSet contains both keys; systemPermissionSet only the System=true one.
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	if _, ok := svc.allPermissionSet["billing.invoice.read"]; !ok {
		t.Errorf("allPermissionSet missing billing.invoice.read")
	}
	if _, ok := svc.systemPermissionSet["system.modules.admin"]; !ok {
		t.Errorf("systemPermissionSet missing system.modules.admin")
	}
	if _, ok := svc.systemPermissionSet["billing.invoice.read"]; ok {
		t.Errorf("non-system perm leaked into systemPermissionSet")
	}
	// Persisted in repo too — the upsert is what /admin/permissions reads.
	persisted, _ := repo.ListPermissions(context.Background())
	if len(persisted) != 2 {
		t.Errorf("expected 2 persisted permissions, got %d", len(persisted))
	}
	// cachedPermSpecs should mirror the input for lazy reseed.
	if len(svc.cachedPermSpecs) != len(specs) {
		t.Errorf("cachedPermSpecs length = %d, want %d", len(svc.cachedPermSpecs), len(specs))
	}
}

func TestRegisterPermissions_EmptyInput_NoOp(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), nil); err != nil {
		t.Fatalf("nil input must be a no-op, got %v", err)
	}
	if got, _ := repo.ListPermissions(context.Background()); len(got) != 0 {
		t.Errorf("no permissions should be persisted, got %d", len(got))
	}
}

// ===== SeedSystemRoles =====

func TestSeedSystemRoles_CreatesPlatformAndOrgRoles(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	// Catalog must exist before seeding so the role permission sets
	// can be derived from it.
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.update", Module: "tenant"},
		{Key: "system.modules.admin", Module: "system", System: true},
	})
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	// Spot-check the 6 platform roles + a couple of tenant roles.
	mustHave := []string{
		"super_admin", "administrator", "developer", "manager", "operator", "guest",
		"org_owner", "org_admin", "org_member",
	}
	for _, name := range mustHave {
		if !repo.hasRoleNamed(name) {
			t.Errorf("seed missing role %q", name)
		}
	}
	// super_admin gets the wildcard.
	if r := repo.roleByName("super_admin"); r == nil || !permKeysContain(r.Permissions, "*") {
		t.Errorf("super_admin must hold wildcard, got %+v", r)
	}
}

func TestSeedSystemRoles_PreservesUUIDsAcrossReseed(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "tenant.read", Module: "tenant"},
	})
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("first seed: %v", err)
	}
	first := repo.roleByName("super_admin")
	if first == nil {
		t.Fatalf("super_admin not seeded")
	}
	firstUUID := first.UUID

	// Re-seed: the UUID must survive so existing bindings keep working.
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	second := repo.roleByName("super_admin")
	if second == nil {
		t.Fatalf("super_admin missing after re-seed")
	}
	if second.UUID != firstUUID {
		t.Errorf("super_admin UUID changed across re-seed: %q → %q", firstUUID, second.UUID)
	}
}

func TestSeedSystemRoles_DeveloperEnvGated_ProductionReadOnly(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	svc.production = true
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "billing.invoice.read", Module: "billing"},
		{Key: "billing.invoice.create", Module: "billing"},
		{Key: "system.modules.admin", Module: "system", System: true},
	})
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	dev := repo.roleByName("developer")
	if dev == nil {
		t.Fatalf("developer role not seeded")
	}
	// In production developer should NOT carry the create perm.
	for _, p := range dev.Permissions {
		if p == "billing.invoice.create" {
			t.Errorf("production developer must not hold billing.invoice.create, got perms=%v", dev.Permissions)
		}
	}
}

// ===== Rule 2b: platform role conveys its seeded permission set at global scope =====

// seedPlatformRole mirrors what SeedSystemRoles writes for one system role.
func seedPlatformRole(repo *fakeRepo, name string, perms []string) {
	repo.seedRole("role-sys-"+name, name, true, perms, "")
}

func TestGetEffectivePermissions_Rule2b_ManagerHoldsSeededKeysGloballyOnly(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "user.read", Module: "user"},
		{Key: "user.update", Module: "user"},
		{Key: "user.delete", Module: "user"},
		{Key: "system.users.admin", Module: "system", System: true},
	})
	// The seeded row carries a System:true key too (the matrix filters by
	// suffix only): rule 2b must leave platform keys to rule 2.
	seedPlatformRole(repo, "manager", []string{"user.read", "user.update", "system.users.admin"})

	for perm, want := range map[string]bool{"user.read": true, "user.update": true, "user.delete": false, "system.users.admin": false} {
		ok, err := svc.HasPermission(context.Background(), "u-m", "", perm)
		if err != nil {
			t.Fatalf("HasPermission(%q): %v", perm, err)
		}
		if ok != want {
			t.Errorf("manager at global scope: %q = %v, want %v", perm, ok, want)
		}
	}
	// Inside a tenant the system role is not a membership: nothing from it.
	ok, err := svc.HasPermission(context.Background(), "u-m", "tenant-X", "user.update")
	if err != nil {
		t.Fatalf("HasPermission tenant: %v", err)
	}
	if ok {
		t.Errorf("manager must NOT hold user.update inside tenant-X from the system role alone")
	}
}

func TestGetEffectivePermissions_Rule2b_AdministratorHoldsNonSystemKeyGlobally(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("administrator"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "user.update", Module: "user"},
		{Key: "system.users.admin", Module: "system", System: true},
	})
	seedPlatformRole(repo, "administrator", []string{"user.update", "system.users.admin"})

	ok, err := svc.HasPermission(context.Background(), "u-a", "", "user.update")
	if err != nil || !ok {
		t.Errorf("administrator must hold user.update at global scope via rule 2b, got ok=%v err=%v", ok, err)
	}
	// Unchanged: inside a tenant a non-system key still needs a binding
	// (TestHasPermission_AdministratorInheritsSystemPermissions pins the same).
	ok2, _ := svc.HasPermission(context.Background(), "u-a", "tenant-X", "user.update")
	if ok2 {
		t.Errorf("administrator without binding must NOT hold user.update inside tenant-X")
	}
}

func TestGetEffectivePermissions_Rule2b_InactiveOrMissingSeededRoleConveysNothing(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{{Key: "user.read", Module: "user"}})

	// Missing row: nothing.
	if ok, _ := svc.HasPermission(context.Background(), "u-o", "", "user.read"); ok {
		t.Errorf("operator with no seeded row must hold nothing")
	}
	// Inactive row: nothing.
	repo.mu.Lock()
	repo.roles["role-sys-operator"] = models.Role{UUID: "role-sys-operator", Name: "operator", IsSystem: true, IsActive: false, Permissions: []string{"user.read"}}
	repo.mu.Unlock()
	if ok, _ := svc.HasPermission(context.Background(), "u-o", "", "user.read"); ok {
		t.Errorf("operator with an inactive seeded row must hold nothing")
	}
	// Active row: user.read, and a wildcard in the row is never copied.
	repo.mu.Lock()
	repo.roles["role-sys-operator"] = models.Role{UUID: "role-sys-operator", Name: "operator", IsSystem: true, IsActive: true, Permissions: []string{"user.read", "*"}}
	repo.mu.Unlock()
	if ok, _ := svc.HasPermission(context.Background(), "u-o", "", "user.read"); !ok {
		t.Errorf("operator with an active seeded row must hold user.read")
	}
	if ok, _ := svc.HasPermission(context.Background(), "u-o", "", "anything.else"); ok {
		t.Errorf("a wildcard in a seeded row must not be conveyed by rule 2b")
	}
}

// ===== Platform user directory: operator and guest do not read it =====

// userDirectoryCatalog is the slice of the catalog the user-directory
// decision touches: the user module's keys (user.read gates every GET of
// /v1/users and /v1/admin/client-users), a self-service key and another
// module's read key that operator and guest must keep.
func userDirectoryCatalog() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "user.read", Module: "user"},
		{Key: "user.create", Module: "user"},
		{Key: "user.update", Module: "user"},
		{Key: "user.self", Module: "user"},
		{Key: "crm.contact.read", Module: "crm"},
	}
}

func TestSeedSystemRoles_OperatorAndGuestDoNotReadTheUserDirectory(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), userDirectoryCatalog()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"operator", "guest"} {
		perms := repo.roleByName(name).Permissions
		if permKeysContain(perms, "user.read") {
			t.Errorf("%s must not hold user.read (the platform user directory), got %v", name, perms)
		}
		if !permKeysContain(perms, "crm.contact.read") {
			t.Errorf("%s must keep the other read keys, got %v", name, perms)
		}
	}
	if !permKeysContain(repo.roleByName("operator").Permissions, "user.self") {
		t.Errorf("operator must keep user.self")
	}
	// Unchanged: the platform roles that run users and the tenant read
	// roles (manager lost it, pinned below).
	for _, name := range []string{"administrator", "developer", "org_owner", "org_admin", "org_member", "org_viewer"} {
		if !permKeysContain(repo.roleByName(name).Permissions, "user.read") {
			t.Errorf("%s must keep user.read", name)
		}
	}
}

// A database seeded before the decision carries user.read on the
// operator and guest rows. The seed runs at every boot and rewrites the
// rows, so after a restart rule 2b no longer conveys the key.
func TestGetEffectivePermissions_OperatorAndGuestLoseUserReadAfterReseed(t *testing.T) {
	for _, role := range []string{"operator", "guest"} {
		t.Run(role, func(t *testing.T) {
			svc, repo := newTier1Service(t, staticRoleLookup(role))
			if err := svc.RegisterPermissions(context.Background(), userDirectoryCatalog()); err != nil {
				t.Fatal(err)
			}
			seedPlatformRole(repo, role, []string{"user.read", "crm.contact.read"})
			if ok, _ := svc.HasPermission(context.Background(), "u-"+role, "", "user.read"); !ok {
				t.Fatalf("precondition: the old seeded row conveys user.read")
			}
			if err := svc.SeedSystemRoles(context.Background()); err != nil {
				t.Fatal(err)
			}
			if ok, _ := svc.HasPermission(context.Background(), "u-"+role, "", "user.read"); ok {
				t.Errorf("%s must not hold user.read at global scope after the reseed", role)
			}
			if ok, _ := svc.HasPermission(context.Background(), "u-"+role, "", "crm.contact.read"); !ok {
				t.Errorf("%s must keep crm.contact.read at global scope", role)
			}
		})
	}
}

// ===== Platform user management: the manager does not run users =====

// managerUserCatalog adds to userDirectoryCatalog the keys the manager
// keeps: its own avatar, and create/update on another module.
func managerUserCatalog() []iface.PermissionSpec {
	return append(userDirectoryCatalog(),
		iface.PermissionSpec{Key: "user.delete", Module: "user"},
		iface.PermissionSpec{Key: "user.avatar.self", Module: "user"},
		iface.PermissionSpec{Key: "crm.contact.create", Module: "crm"},
		iface.PermissionSpec{Key: "crm.contact.update", Module: "crm"},
	)
}

// The platform manager neither reads, creates nor updates platform
// users, as operator and guest; user management stays with
// administrator and super_admin (and developer, which mirrors
// administrator outside production).
func TestSeedSystemRoles_ManagerDoesNotManagePlatformUsers(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup(""))
	if err := svc.RegisterPermissions(context.Background(), managerUserCatalog()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	manager := repo.roleByName("manager").Permissions
	for _, k := range []string{"user.read", "user.create", "user.update", "user.delete"} {
		if permKeysContain(manager, k) {
			t.Errorf("manager must not hold %s, got %v", k, manager)
		}
	}
	for _, k := range []string{"user.self", "user.avatar.self", "crm.contact.read", "crm.contact.create", "crm.contact.update"} {
		if !permKeysContain(manager, k) {
			t.Errorf("manager must keep %s, got %v", k, manager)
		}
	}
	// The roles that run users keep the three keys.
	for _, name := range []string{"administrator", "developer"} {
		for _, k := range []string{"user.read", "user.create", "user.update"} {
			if !permKeysContain(repo.roleByName(name).Permissions, k) {
				t.Errorf("%s must keep %s", name, k)
			}
		}
	}
	// The tenant roles are not touched (the keys are inert at tenant scope).
	if !permKeysContain(repo.roleByName("org_owner").Permissions, "user.update") {
		t.Errorf("org_owner row must be unchanged")
	}
}

// A database seeded before this change carries user.read/create/update on
// the manager row. The seed runs at every boot and rewrites it, so after a
// restart the manager loses them at global scope, the scope the user
// routes check (RequireSystemPermission) — and a tenant binding, whatever
// org role it names, does not give them back there.
func TestGetEffectivePermissions_ManagerLosesUserKeysAfterReseed(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("manager"))
	if err := svc.RegisterPermissions(context.Background(), managerUserCatalog()); err != nil {
		t.Fatal(err)
	}
	seedPlatformRole(repo, "manager", []string{"user.read", "user.create", "user.update", "user.self", "crm.contact.update"})
	for _, k := range []string{"user.read", "user.create", "user.update"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", "", k); !ok {
			t.Fatalf("precondition: the old seeded row conveys %s", k)
		}
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Manager + org_owner and manager + org_member of a tenant.
	repo.seedBinding("b-owner", "u-m", "t-A", repo.roleByName("org_owner").UUID)
	repo.seedBinding("b-member", "u-m", "t-B", repo.roleByName("org_member").UUID)
	for _, k := range []string{"user.read", "user.create", "user.update", "user.delete"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", "", k); ok {
			t.Errorf("manager must not hold %s at global scope after the reseed", k)
		}
	}
	for _, k := range []string{"user.self", "user.avatar.self", "crm.contact.update"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-m", "", k); !ok {
			t.Errorf("manager must keep %s at global scope", k)
		}
	}
}
