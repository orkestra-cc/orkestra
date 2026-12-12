package services

// Every refusal of a role or binding write leaves a denied row, not only
// the cascade-rule ones. Before this a grant of another tenant's custom
// role (404 "role not found") or of a platform role inside a tenant (400)
// left nothing in the trail. Each row follows the existing denied-event
// convention (the action of the success, Outcome "denied", the code in
// metadata.code) and carries only what the success row would, minus
// anything that belongs to another tenant.

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/internal/core/authz/repository"
	"github.com/orkestra/backend/internal/shared/errcode"
	"go.mongodb.org/mongo-driver/mongo"
)

// refusalFixture adds to the role-lowering fixture a custom role of another
// tenant, a binding there, and the platform role administrator.
func refusalFixture(t *testing.T) (*Service, *fakeRepo, *recordingSink) {
	t.Helper()
	svc, repo, sink := auditFixture(t)
	repo.seedRole("r-foreign", "segreto-t2", false, []string{"tenant.read"}, "t-2")
	repo.seedBinding("b-foreign", "u-foreign", "t-2", "r-foreign")
	repo.seedRole("r-platform", "administrator", true, []string{"tenant.read"}, "")
	return svc, repo, sink
}

func assertMetadata(t *testing.T, got, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("metadata = %#v, want %#v", got, want)
	}
}

// assertNothingOf fails when any metadata value names the other tenant or
// its role: the row is written in t-1's trail.
func assertNothingOf(t *testing.T, md map[string]any) {
	t.Helper()
	for k, v := range md {
		if s, ok := v.(string); ok && (s == "t-2" || s == "segreto-t2" || s == "u-foreign") {
			t.Fatalf("metadata[%q] = %q names the other tenant", k, s)
		}
	}
}

func TestAuditRefusal_GrantRoleOfAnotherTenant(t *testing.T) {
	svc, _, sink := refusalFixture(t)
	_, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-foreign"})
	if !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("CreateBinding with another tenant's role = %v, want ErrNotFound", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.granted", "denied", "u-owner", "authz_binding", "")
	assertMetadata(t, e.Metadata, map[string]any{"userUUID": "u-new", "roleUUID": "r-foreign", "code": "authz.role_not_in_tenant"})
	assertNothingOf(t, e.Metadata)
}

func TestAuditRefusal_GrantUnknownRole(t *testing.T) {
	svc, _, sink := refusalFixture(t)
	_, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-nowhere"})
	if !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("CreateBinding with an unknown role = %v, want ErrNotFound", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.granted", "denied", "u-owner", "authz_binding", "")
	assertMetadata(t, e.Metadata, map[string]any{"userUUID": "u-new", "roleUUID": "r-nowhere", "code": "authz.role_not_found"})
}

// The role of another tenant answers exactly like a role that does
// not exist. Writing its row must not add work to one of the two: both read
// the role once and write one row.
func TestAuditRefusal_ForeignAndUnknownRoleDoTheSameWork(t *testing.T) {
	reads := func(roleUUID string) int {
		svc, repo, sink := refusalFixture(t)
		repo.roleReads = 0
		_, _ = svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: roleUUID})
		sink.only(t)
		return repo.roleReads
	}
	foreign, unknown := reads("r-foreign"), reads("r-nowhere")
	if foreign != unknown || foreign != 1 {
		t.Fatalf("role reads: foreign %d, unknown %d, want 1 each", foreign, unknown)
	}
}

func TestAuditRefusal_GrantPlatformRoleInTenant(t *testing.T) {
	svc, _, sink := refusalFixture(t)
	_, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-platform"})
	if !errors.Is(err, ErrSystemRoleNotGrantableInTenant) {
		t.Fatalf("CreateBinding of administrator in a tenant = %v, want ErrSystemRoleNotGrantableInTenant", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.granted", "denied", "u-owner", "authz_binding", "")
	assertMetadata(t, e.Metadata, map[string]any{
		"userUUID": "u-new", "roleUUID": "r-platform", "roleName": "administrator",
		"code": "authz.platform_role_not_grantable_in_tenant",
	})
}

func TestAuditRefusal_GrantOtherRefusals(t *testing.T) {
	dup := mongo.WriteException{WriteErrors: []mongo.WriteError{{Code: 11000, Message: "E11000 duplicate key"}}}
	for _, tc := range []struct {
		name    string
		input   models.CreateBindingInput
		granter string
		repoErr error
		want    error
		md      map[string]any
	}{
		{"inactive role", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-dormant"}, "u-owner", nil, ErrRoleInactive,
			map[string]any{"userUUID": "u-new", "roleUUID": "r-dormant", "roleName": "dormant", "code": "authz.role_inactive"}},
		{"no target user", models.CreateBindingInput{UserUUID: "  ", RoleUUID: "r-reader"}, "u-owner", nil, ErrBindingUserRequired,
			map[string]any{"userUUID": "  ", "roleUUID": "r-reader", "code": "authz.binding_user_required"}},
		{"binding already there", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-reader"}, "u-owner", dup, ErrBindingExists,
			map[string]any{"userUUID": "u-new", "roleUUID": "r-reader", "roleName": "reader", "code": "authz.binding_exists"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, sink := refusalFixture(t)
			repo.createBindingErr = tc.repoErr
			if _, err := svc.CreateBinding(context.Background(), "t-1", tc.granter, tc.input); !errors.Is(err, tc.want) {
				t.Fatalf("CreateBinding = %v, want %v", err, tc.want)
			}
			e := sink.only(t)
			assertAuditHead(t, e, "authz.binding.granted", "denied", tc.granter, "authz_binding", "")
			assertMetadata(t, e.Metadata, tc.md)
		})
	}
}

func TestAuditRefusal_CreateRole(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input models.CreateRoleInput
		want  error
		md    map[string]any
	}{
		{"unknown key", models.CreateRoleInput{Name: "odd", Permissions: []string{"no.such.key"}}, ErrUnknownPermission,
			map[string]any{"name": "odd", "code": errcode.AuthzPermissionUnknown}},
		{"platform key", models.CreateRoleInput{Name: "boss", Permissions: []string{"system.tenants.admin"}}, ErrSystemPermissionInCustomRole,
			map[string]any{"name": "boss", "code": errcode.AuthzSystemPermissionForbidden}},
		{"no permissions", models.CreateRoleInput{Name: "empty"}, ErrRolePermissionsRequired,
			map[string]any{"name": "empty", "code": "authz.role_permissions_required"}},
		{"no name", models.CreateRoleInput{Name: "  ", Permissions: []string{"tenant.read"}}, ErrRoleNameRequired,
			map[string]any{"code": "authz.role_name_required"}},
		{"name taken", models.CreateRoleInput{Name: "reader", Permissions: []string{"tenant.read"}}, repository.ErrRoleExists,
			map[string]any{"name": "reader", "code": "authz.role_exists"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, sink := refusalFixture(t)
			if _, err := svc.CreateRole(context.Background(), "t-1", "u-owner", tc.input); !errors.Is(err, tc.want) {
				t.Fatalf("CreateRole = %v, want %v", err, tc.want)
			}
			e := sink.only(t)
			assertAuditHead(t, e, "authz.role.created", "denied", "u-owner", "authz_role", "")
			assertMetadata(t, e.Metadata, tc.md)
		})
	}
}

func TestAuditRefusal_UpdateRole(t *testing.T) {
	disable := models.UpdateRoleInput{IsActive: boolPtr(false)}
	rename := "x"
	for _, tc := range []struct {
		name, actor, role string
		patch             models.UpdateRoleInput
		want              error
		md                map[string]any
	}{
		{"unknown role", "u-owner", "r-nowhere", disable, repository.ErrNotFound,
			map[string]any{"code": "authz.role_not_found"}},
		{"role of another tenant", "u-owner", "r-foreign", disable, repository.ErrNotFound,
			map[string]any{"code": "authz.role_not_in_tenant"}},
		{"system role is immutable", "u-owner", "r-platform", models.UpdateRoleInput{Name: &rename}, ErrSystemRoleImmutable,
			map[string]any{"name": "administrator", "isSystem": true, "code": "authz.system_role_immutable"}},
		{"system role toggled by a tenant owner", "u-owner", "r-platform", disable, ErrPlatformAdminRequired,
			map[string]any{"name": "administrator", "isSystem": true, "code": errcode.AuthzPlatformAdminRequired}},
		{"unknown key", "u-owner", "r-reader", models.UpdateRoleInput{Permissions: []string{"no.such.key"}}, ErrUnknownPermission,
			map[string]any{"name": "reader", "code": errcode.AuthzPermissionUnknown}},
		{"empty name", "u-owner", "r-reader", models.UpdateRoleInput{Name: new(string)}, ErrRoleNameRequired,
			map[string]any{"name": "reader", "code": "authz.role_name_required"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, sink := refusalFixture(t)
			if _, err := svc.UpdateRole(context.Background(), "t-1", tc.role, tc.actor, tc.patch); !errors.Is(err, tc.want) {
				t.Fatalf("UpdateRole = %v, want %v", err, tc.want)
			}
			e := sink.only(t)
			assertAuditHead(t, e, "authz.role.updated", "denied", tc.actor, "authz_role", tc.role)
			assertMetadata(t, e.Metadata, tc.md)
			assertNothingOf(t, e.Metadata)
		})
	}
}

func TestAuditRefusal_DeleteRole(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		want       error
		md         map[string]any
	}{
		{"unknown role", "r-nowhere", repository.ErrNotFound, map[string]any{"code": "authz.role_not_found"}},
		{"role of another tenant", "r-foreign", repository.ErrNotFound, map[string]any{"code": "authz.role_not_in_tenant"}},
		{"system role", "r-platform", ErrSystemRoleImmutable,
			map[string]any{"name": "administrator", "isSystem": true, "code": "authz.system_role_immutable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, sink := refusalFixture(t)
			if err := svc.DeleteRole(context.Background(), "t-1", tc.role, "u-owner"); !errors.Is(err, tc.want) {
				t.Fatalf("DeleteRole = %v, want %v", err, tc.want)
			}
			e := sink.only(t)
			assertAuditHead(t, e, "authz.role.deleted", "denied", "u-owner", "authz_role", tc.role)
			assertMetadata(t, e.Metadata, tc.md)
			assertNothingOf(t, e.Metadata)
		})
	}
}

func TestAuditRefusal_RevokeMissingBinding(t *testing.T) {
	for _, binding := range []string{"b-nowhere", "b-foreign"} {
		t.Run(binding, func(t *testing.T) {
			svc, _, sink := refusalFixture(t)
			if err := svc.DeleteBinding(context.Background(), "t-1", binding, "u-owner"); !errors.Is(err, repository.ErrNotFound) {
				t.Fatalf("DeleteBinding = %v, want ErrNotFound", err)
			}
			e := sink.only(t)
			assertAuditHead(t, e, "authz.binding.revoked", "denied", "u-owner", "authz_binding", binding)
			assertMetadata(t, e.Metadata, map[string]any{"code": "authz.binding_not_found"})
		})
	}
}

// A server-side failure is not a refusal of the request: no denied row.
func TestAuditRefusal_ServerFailuresWriteNothing(t *testing.T) {
	for _, err := range []error{ErrAuthzCacheUnavailable, errors.New("mongo: connection reset")} {
		if code, ok := deniedAuditCode(err, auditActionBindingGranted); ok {
			t.Fatalf("deniedAuditCode(%v) = %q, want no row", err, code)
		}
	}
	svc, repo, sink := refusalFixture(t)
	repo.createBindingErr = errors.New("mongo: connection reset")
	if _, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-reader"}); err == nil {
		t.Fatal("CreateBinding with a failing store succeeded")
	}
	sink.none(t)
}

// A role update that was written leaves its success row and nothing else,
// even when reading the role back afterwards fails (a store error, or a
// concurrent delete answering not found): the write is not a refusal.
func TestAuditRefusal_UpdateRoleReadBackFailureIsNotDenied(t *testing.T) {
	svc, repo, sink := refusalFixture(t)
	repo.roleReads = 0
	repo.roleReadErrAfter = 1
	desc := "new description"
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-reader", "u-owner", models.UpdateRoleInput{Description: &desc}); err == nil {
		t.Fatal("UpdateRole with a failing read-back returned no error")
	}
	if e := sink.only(t); e.Outcome != "" {
		t.Fatalf("row = %+v, want only the success row", e)
	}
}

// Same work for a role of another tenant and a role that does not exist,
// on the update and delete paths too: one role read, one row.
func TestAuditRefusal_ForeignAndUnknownRoleSameWorkOnUpdateAndDelete(t *testing.T) {
	for _, op := range []string{"update", "delete"} {
		reads := func(roleUUID string) int {
			svc, repo, sink := refusalFixture(t)
			repo.roleReads = 0
			if op == "update" {
				_, _ = svc.UpdateRole(context.Background(), "t-1", roleUUID, "u-owner", models.UpdateRoleInput{IsActive: boolPtr(false)})
			} else {
				_ = svc.DeleteRole(context.Background(), "t-1", roleUUID, "u-owner")
			}
			sink.only(t)
			return repo.roleReads
		}
		if foreign, unknown := reads("r-foreign"), reads("r-nowhere"); foreign != unknown || foreign != 1 {
			t.Fatalf("%s: role reads foreign %d, unknown %d, want 1 each", op, foreign, unknown)
		}
	}
}
