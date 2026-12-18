package services

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// ===== A guest inside a tenant only reads =====
//
// A person whose system role is guest keeps, inside a tenant, only the
// read keys (.read, .view) their tenant role gives and what is about
// themselves (.self, .own); never the member list. Outside a tenant
// nothing changes, and a service account (guest by construction,
// ADR-0014) is not a person: its bindings keep working.

func guestSpecs() []iface.PermissionSpec {
	return []iface.PermissionSpec{
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.member.read", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "tenant.plan.update", Module: "tenant"},
		{Key: "crm.contact.read", Module: "crm"},
		{Key: "crm.contact.write", Module: "crm"},
		{Key: "crm.mail.log", Module: "crm"},
		{Key: "forms.document.view", Module: "forms"},
		{Key: "user.self", Module: "user"},
		{Key: "llm.models.self", Module: "llm"},
		{Key: "notes.note.own", Module: "notes"},
		{Key: "system.tenants.admin", Module: "tenant", System: true},
	}
}

func staticKindLookup(kind string, err error) UserKindLookup {
	return func(context.Context, string) (string, error) { return kind, err }
}

// guestIn stands up a service whose user has systemRole, bound tenantRole in
// tenant-X through the seeded catalog.
func guestIn(t *testing.T, systemRole, tenantRole string, kinds UserKindLookup) *Service {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup(systemRole))
	svc.userKinds = kinds
	if err := svc.RegisterPermissions(context.Background(), guestSpecs()); err != nil {
		t.Fatalf("RegisterPermissions: %v", err)
	}
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	repo.seedBinding("b-1", "u-1", "tenant-X", repo.roleByName(tenantRole).UUID)
	return svc
}

func TestGuestInTenant_OrgOwnerOnlyReads(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup("", nil))
	got := effective(t, svc, "u-1", "tenant-X")
	slices.Sort(got)
	want := []string{"crm.contact.read", "forms.document.view", "llm.models.self", "notes.note.own", "tenant.read", "user.self"}
	if !slices.Equal(got, want) {
		t.Fatalf("guest + org_owner in tenant-X = %v, want %v", got, want)
	}
	for _, perm := range []string{"crm.contact.write", "tenant.delete", "tenant.plan.update", "tenant.member.read", "crm.mail.log"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", perm); ok {
			t.Errorf("guest + org_owner must not hold %q in a tenant", perm)
		}
	}
}

// Whatever the tenant role, the guest ends up with no write key.
func TestGuestInTenant_EveryTenantRoleIsReadOnly(t *testing.T) {
	for _, role := range []string{"org_owner", "org_admin", "org_member", "org_viewer"} {
		svc := guestIn(t, "guest", role, staticKindLookup("", nil))
		for _, p := range effective(t, svc, "u-1", "tenant-X") {
			if !guestTenantKey(p) {
				t.Errorf("guest + %s holds %q in a tenant", role, p)
			}
		}
	}
}

// operator with the same tenant role keeps every key it had.
func TestGuestInTenant_OperatorUnchanged(t *testing.T) {
	svc := guestIn(t, "operator", "org_owner", staticKindLookup("", nil))
	for _, perm := range []string{"crm.contact.write", "tenant.delete", "tenant.member.read"} {
		if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", perm); !ok {
			t.Errorf("operator + org_owner lost %q", perm)
		}
	}
}

// A service account is a guest by construction and writes through its
// bindings: the rule is about people.
func TestGuestInTenant_ServiceAccountUnchanged(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup(iface.UserKindService, nil))
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); !ok {
		t.Errorf("a service account bound org_owner lost crm.contact.write")
	}
}

// A kind that cannot be read is not a proven service account: read-only.
func TestGuestInTenant_KindLookupFailureFailsClosed(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup("", errors.New("mongo down")))
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); ok {
		t.Errorf("a failed kind lookup must leave the guest read-only")
	}
	svc = guestIn(t, "guest", "org_owner", nil)
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); ok {
		t.Errorf("no kind lookup wired must leave the guest read-only")
	}
}

// Outside a tenant the guest keeps what the seeded guest row gives (rule 2b).
func TestGuestInTenant_GlobalScopeUnchanged(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup("", nil))
	got := effective(t, svc, "u-1", "")
	slices.Sort(got)
	// The seeded guest row: every non-system .read key but user.read.
	want := []string{"crm.contact.read", "tenant.member.read", "tenant.read"}
	if !slices.Equal(got, want) {
		t.Fatalf("guest at global scope = %v, want %v", got, want)
	}
}

// The Cedar mirror needs to know a service account from a person: the
// shadow evaluation stamps the kind of a guest, so a service account bound
// org_owner is allowed a write by Cedar as by the role table (no
// divergence), while a person who is a guest is denied by both.
func TestGuestInTenant_ShadowEvaluationStampsTheKind(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{iface.UserKindService, true},
		{"", false},
	} {
		svc, _ := newTestService(t, nil)
		svc.withUserRole("guest")
		svc.userKinds = staticKindLookup(tc.kind, nil)
		ctx := context.WithValue(context.Background(), ctxauth.KeyTenantRoles, []string{"org_owner"})
		ctx = ctxauth.WithTenantKind(ctx, "internal")
		decision, ok := svc.shadowEvaluate(ctx, "user-1", "tenant-X", "crm.contact.write", tc.want)
		if !ok {
			t.Fatalf("kind %q: Cedar evaluation failed: %+v", tc.kind, decision.Errors)
		}
		if decision.Allowed != tc.want {
			t.Errorf("kind %q: Cedar allowed = %v, want %v (matched %q)", tc.kind, decision.Allowed, tc.want, decision.MatchedPolicy)
		}
	}
}

// A kind that could not be read leaves the guest read-only for that one
// request, but the verdict is not cached: a service account caught by a
// brief outage gets its writes back at the next request, not 60s later.
func TestGuestInTenant_KindLookupFailureIsNotCached(t *testing.T) {
	svc, repo, _ := newCacheTestService(t, staticRoleLookup("guest"))
	svc.platformRoleGrants = make(map[string]struct{})
	_ = svc.RegisterPermissions(context.Background(), guestSpecs())
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	repo.seedBinding("b-1", "u-1", "tenant-X", repo.roleByName("org_owner").UUID)

	failing := true
	svc.userKinds = func(context.Context, string) (string, error) {
		if failing {
			return "", errors.New("mongo blip")
		}
		return iface.UserKindService, nil
	}
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); ok {
		t.Fatal("an unreadable kind must leave the guest read-only")
	}
	failing = false
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); !ok {
		t.Fatal("the read-only verdict of a failed kind lookup was cached")
	}
}

// The system role could not be read (a store error, not a user without a
// row): the guest filter cannot be decided, so there is no answer. Read as
// "no system role", it left a guest bound to org_owner every write key for
// that answer, and the answer was cached for the TTL.
func TestGuestInTenant_RoleLookupFailureFailsClosed(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup("", nil))
	svc.userRoles = func(context.Context, string) (string, error) { return "", errors.New("mongo blip") }
	if perms, err := svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-X"); err == nil {
		t.Fatalf("GetEffectivePermissions = %v, nil; want an error", perms)
	}
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); ok {
		t.Fatal("a guest whose role could not be read must not write")
	}
}

func TestGuestInTenant_RoleLookupFailureIsNotCached(t *testing.T) {
	svc, repo, _ := newCacheTestService(t, staticRoleLookup("guest"))
	svc.platformRoleGrants = make(map[string]struct{})
	_ = svc.RegisterPermissions(context.Background(), guestSpecs())
	if err := svc.SeedSystemRoles(context.Background()); err != nil {
		t.Fatalf("SeedSystemRoles: %v", err)
	}
	repo.seedBinding("b-1", "u-1", "tenant-X", repo.roleByName("org_owner").UUID)
	svc.userKinds = staticKindLookup("", nil)

	failing := true
	svc.userRoles = func(context.Context, string) (string, error) {
		if failing {
			return "", errors.New("mongo blip")
		}
		return "guest", nil
	}
	_, _ = svc.GetEffectivePermissions(context.Background(), "u-1", "tenant-X")
	failing = false
	if ok, _ := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); ok {
		t.Fatal("the answer computed without the system role was cached")
	}
}

// A user with no row in the operator directory (a Tier-2 client user)
// has no system role: that is an answer, and their bindings count.
func TestGuestInTenant_UserWithoutRowHasNoSystemRole(t *testing.T) {
	svc := guestIn(t, "guest", "org_owner", staticKindLookup("", nil))
	svc.userRoles = func(context.Context, string) (string, error) { return "", iface.ErrUserNotFound }
	if ok, err := svc.HasPermission(context.Background(), "u-1", "tenant-X", "crm.contact.write"); err != nil || !ok {
		t.Fatalf("HasPermission = %v, %v; want true: no row is no system role", ok, err)
	}
}

// Cedar reads the system role again: a failed read there is a deny (fail
// closed, in enforce mode it overrides the role table), and a user without
// a row is still evaluated, with no system role.
func TestShadowEvaluate_RoleLookupFailureDenies(t *testing.T) {
	svc, _ := newTestService(t, nil)
	svc.userRoles = func(context.Context, string) (string, error) { return "", errors.New("mongo blip") }
	if decision, ok := svc.shadowEvaluate(context.Background(), "u-1", "tenant-X", "system.tenants.admin", true); !ok || decision.Allowed {
		t.Fatalf("shadowEvaluate = %+v, %v; want a deny", decision, ok)
	}
	svc.userRoles = func(context.Context, string) (string, error) { return "", iface.ErrUserNotFound }
	if decision, ok := svc.shadowEvaluate(context.Background(), "u-1", "tenant-X", "crm.contact.write", false); !ok {
		t.Fatalf("a user without a row must still be evaluated: %+v", decision.Errors)
	}
}
