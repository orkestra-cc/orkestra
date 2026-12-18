package services

// A tenant binding may point only at a role of the global catalog or at a
// custom role of the binding's own tenant. A custom role belongs to one
// tenant (AGENTS.md, "Custom roles are scoped to one org"), and whoever
// manages that tenant may widen it at any time: a binding elsewhere that
// points at it would hand those keys to its holder in a tenant the role's
// owner does not manage, past the cascade rule checked at grant time.
//
// The write path refuses such a grant with the same answer as a role that
// does not exist, so it does not reveal that the role exists elsewhere. The
// read path ignores a binding of that shape already in the data, so it
// conveys nothing, and the backward cascade checks weigh it as conferring
// nothing, so it can be revoked.

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/internal/core/authz/repository"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// newRoleTenantFixture: tenants t-B and t-C; u-actor is org_admin of t-B
// (through the catalog role) and owns the custom role r-c of t-C.
func newRoleTenantFixture(t *testing.T) (*Service, *fakeRepo) {
	t.Helper()
	svc, repo := newTier1Service(t, staticRoleLookup("operator"))
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "crm.contact.read", Module: "crm"},
		{Key: "crm.contact.delete", Module: "crm"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "authz.binding.create", Module: "authz"},
		{Key: "authz.binding.delete", Module: "authz"},
	})
	repo.seedRole("r-org-admin", "org_admin", true, []string{"crm.contact.read", "authz.binding.create"}, "")
	repo.seedRole("r-org-owner", "org_owner", true,
		[]string{"crm.contact.read", "crm.contact.delete", "tenant.delete", "authz.binding.create", "authz.binding.delete"}, "")
	repo.seedRole("r-c", "vf-x", false, []string{"crm.contact.read"}, "t-C")
	repo.seedRole("r-b", "vf-b", false, []string{"crm.contact.read"}, "t-B")
	repo.seedBinding("b-actor-admin", "u-actor", "t-B", "r-org-admin")
	return svc, repo
}

func widenRole(repo *fakeRepo, roleUUID string, perms ...string) {
	repo.mu.Lock()
	defer repo.mu.Unlock()
	r := repo.roles[roleUUID]
	r.Permissions = append(r.Permissions, perms...)
	repo.roles[roleUUID] = r
}

// ===== Write path =====

func TestCreateBinding_CustomRoleOfAnotherTenant_AnswersAsUnknownRole(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	before := len(repo.bindings)

	_, unknownErr := svc.CreateBinding(context.Background(), "t-B", "u-actor", models.CreateBindingInput{
		UserUUID: "u-actor", RoleUUID: "r-does-not-exist",
	})
	_, err := svc.CreateBinding(context.Background(), "t-B", "u-actor", models.CreateBindingInput{
		UserUUID: "u-actor", RoleUUID: "r-c",
	})
	if !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a custom role of another tenant must answer as an unknown role (ErrNotFound), got %v", err)
	}
	if !errors.Is(unknownErr, repository.ErrNotFound) {
		t.Fatalf("fixture: an unknown role must answer ErrNotFound, got %v", unknownErr)
	}
	if len(repo.bindings) != before {
		t.Fatalf("no binding may be written, have %d want %d", len(repo.bindings), before)
	}
}

// The same answer for an inactive role of another tenant: the role-active
// check must not run first and reveal, with its 409, that the role exists.
func TestCreateBinding_InactiveCustomRoleOfAnotherTenant_AnswersAsUnknownRole(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	r := repo.roles["r-c"]
	r.IsActive = false
	repo.roles["r-c"] = r

	_, err := svc.CreateBinding(context.Background(), "t-B", "u-actor", models.CreateBindingInput{
		UserUUID: "u-actor", RoleUUID: "r-c",
	})
	if !errors.Is(err, repository.ErrNotFound) || errors.Is(err, ErrRoleInactive) {
		t.Fatalf("an inactive role of another tenant must answer ErrNotFound only, got %v", err)
	}
}

// The platform-issued granter takes the same pipeline and gets the same
// refusal: the rule is about the role, not about who grants it.
func TestEnsureBinding_CustomRoleOfAnotherTenant_Refused(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)
	before := len(repo.bindings)

	_, err := svc.EnsureBinding(context.Background(), "t-B", granterSystem, models.CreateBindingInput{
		UserUUID: "u-other", RoleUUID: "r-c",
	})
	if !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("EnsureBinding with a custom role of another tenant: want ErrNotFound, got %v", err)
	}
	if len(repo.bindings) != before {
		t.Fatalf("no binding may be written")
	}
}

// End to end at the service level: the grant is refused, so widening the
// role in its own tenant afterwards changes nothing in the first one.
func TestCrossTenantRole_WideningElsewhereGivesNothingHere(t *testing.T) {
	svc, repo := newRoleTenantFixture(t)

	_, _ = svc.CreateBinding(context.Background(), "t-B", "u-actor", models.CreateBindingInput{
		UserUUID: "u-actor", RoleUUID: "r-c",
	})
	widenRole(repo, "r-c", "tenant.delete", "authz.binding.delete", "crm.contact.delete")

	perms, err := svc.GetEffectivePermissions(context.Background(), "u-actor", "t-B")
	if err != nil {
		t.Fatalf("GetEffectivePermissions: %v", err)
	}
	for _, k := range []string{"tenant.delete", "authz.binding.delete", "crm.contact.delete"} {
		if contains(perms, k) {
			t.Errorf("a role widened in t-C must not reach t-B: got %q in %v", k, perms)
		}
	}
}

// Lawful shapes keep working, with the same answers as before.
func TestCreateBinding_LawfulRoles_Unchanged(t *testing.T) {
	for _, tc := range []struct {
		name, tenant, role string
		want               error
	}{
		{"custom role of the same tenant", "t-B", "r-b", nil},
		{"catalog org role in a tenant", "t-B", "r-org-admin", nil},
		{"platform role in a tenant", "t-B", "r-platform", ErrSystemRoleNotGrantableInTenant},
		{"catalog org role at global scope", "", "r-org-admin", ErrTenantRoleNotGrantableGlobally},
		{"unknown role", "t-B", "r-missing", repository.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newRoleTenantFixture(t)
			repo.seedRole("r-platform", "manager", true, []string{"crm.contact.read"}, "")
			_, err := svc.CreateBinding(context.Background(), tc.tenant, granterSystem, models.CreateBindingInput{
				UserUUID: "u-target", RoleUUID: tc.role,
			})
			if tc.want == nil && err != nil {
				t.Fatalf("want success, got %v", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

// At global scope too: a custom role is never a global grant, whatever it
// is called. The separation rule tells platform roles apart by name, so a
// tenant's custom role named like one would otherwise pass it.
func TestCreateBinding_CustomRoleAtGlobalScope_AnswersAsUnknownRole(t *testing.T) {
	for _, name := range []string{"vf-x", "manager"} {
		t.Run(name, func(t *testing.T) {
			svc, repo := newRoleTenantFixture(t)
			repo.seedRole("r-named", name, false, []string{"crm.contact.read"}, "t-C")
			before := len(repo.bindings)

			_, err := svc.CreateBinding(context.Background(), "", granterSystem, models.CreateBindingInput{
				UserUUID: "u-target", RoleUUID: "r-named",
			})
			if !errors.Is(err, repository.ErrNotFound) {
				t.Fatalf("a custom role at global scope must answer as an unknown role, got %v", err)
			}
			if len(repo.bindings) != before {
				t.Fatalf("no binding may be written")
			}
		})
	}
}
