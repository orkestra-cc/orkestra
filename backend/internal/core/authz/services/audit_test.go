package services

// Every role and binding write that succeeds leaves one row in the
// compliance audit trail, emitted here in the service so every caller (the
// tenant routes, an impersonating administrator, any in-process caller)
// leaves it. Before this the authz service had no audit sink at all:
// creating, changing, disabling or deleting a role and granting or revoking a
// binding left nothing in compliance_audit_events. The refusals of the
// cascade rule read backwards (authz.role_not_changeable,
// authz.binding_not_revocable) and of the primary-owner guard
// (tenant.primary_owner_protected) follow the existing denied-event
// convention: the action of the success, Outcome "denied", the error code in
// metadata.code.

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

type recordingSink struct {
	mu     sync.Mutex
	events []iface.AuditEvent
}

func (s *recordingSink) Emit(_ context.Context, e iface.AuditEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *recordingSink) only(t *testing.T) iface.AuditEvent {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) != 1 {
		t.Fatalf("audit events = %d (%+v), want exactly 1", len(s.events), s.events)
	}
	return s.events[0]
}

func (s *recordingSink) none(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) != 0 {
		t.Fatalf("audit events = %+v, want none", s.events)
	}
}

func auditFixture(t *testing.T) (*Service, *fakeRepo, *recordingSink) {
	t.Helper()
	svc, repo := newRoleLoweringFixture(t, "operator")
	sink := &recordingSink{}
	svc.SetAuditSink(sink)
	return svc, repo, sink
}

func assertAuditHead(t *testing.T, e iface.AuditEvent, action, outcome, actor, resourceType, resourceID string) {
	t.Helper()
	if e.Action != action || e.Outcome != outcome || e.TenantID != "t-1" ||
		e.ActorUserID != actor || e.ResourceType != resourceType || e.ResourceID != resourceID {
		t.Fatalf("event = %+v\nwant action=%s outcome=%q tenant=t-1 actor=%s resource=%s/%s",
			e, action, outcome, actor, resourceType, resourceID)
	}
	if e.ActorEmail != "" {
		t.Fatalf("ActorEmail = %q: the rows of tenant.member.attached carry no e-mail", e.ActorEmail)
	}
}

func TestAudit_CreateRole(t *testing.T) {
	svc, _, sink := auditFixture(t)
	role, err := svc.CreateRole(context.Background(), "t-1", "u-owner", models.CreateRoleInput{
		Name: "auditor", Permissions: []string{"tenant.read"},
	})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.created", "", "u-owner", "authz_role", role.UUID)
	want := map[string]any{"name": "auditor", "permissions": []string{"tenant.read"}}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_UpdateRolePermissionsAndState(t *testing.T) {
	svc, _, sink := auditFixture(t)
	rename := "closer-2"
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-closer", "u-owner", models.UpdateRoleInput{
		Name:        &rename,
		Permissions: []string{"tenant.read", "tenant.member.read"},
		IsActive:    boolPtr(false),
	}); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.updated", "", "u-owner", "authz_role", "r-closer")
	want := map[string]any{
		"name":               "closer-2",
		"previousName":       "closer",
		"permissionsAdded":   []string{"tenant.member.read"},
		"permissionsRemoved": []string{"tenant.delete"},
		"previousIsActive":   true,
		"isActive":           false,
	}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_UpdateRoleDescriptionOnly(t *testing.T) {
	svc, _, sink := auditFixture(t)
	desc := "new words"
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-reader", "u-admin", models.UpdateRoleInput{Description: &desc}); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	e := sink.only(t)
	want := map[string]any{"name": "reader", "descriptionChanged": true}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_UpdateRoleEmptyPatchWritesNothing(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-reader", "u-admin", models.UpdateRoleInput{}); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	sink.none(t)
}

func TestAudit_UpdateRoleRefusedIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-closer", "u-admin", models.UpdateRoleInput{IsActive: boolPtr(false)}); err == nil {
		t.Fatal("UpdateRole by org_admin on a role it does not cover succeeded")
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.updated", "denied", "u-admin", "authz_role", "r-closer")
	want := map[string]any{"name": "closer", "code": errcode.AuthzRoleNotChangeable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// Other refusals (not found, immutable system role, validation) are not
// among the decisions this change records.
func TestAudit_UpdateRoleOtherRefusalsWriteNothing(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-missing", "u-owner", models.UpdateRoleInput{IsActive: boolPtr(false)}); err == nil {
		t.Fatal("UpdateRole on a missing role succeeded")
	}
	sink.none(t)
}

func TestAudit_DeleteRole(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if err := svc.DeleteRole(context.Background(), "t-1", "r-closer", "u-owner"); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.deleted", "", "u-owner", "authz_role", "r-closer")
	want := map[string]any{
		"name":            "closer",
		"permissions":     []string{"tenant.read", "tenant.delete"},
		"bindingsRemoved": int64(1),
	}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_DeleteRoleRefusedIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if err := svc.DeleteRole(context.Background(), "t-1", "r-closer", "u-editor"); err == nil {
		t.Fatal("DeleteRole by an editor that does not cover the role succeeded")
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.deleted", "denied", "u-editor", "authz_role", "r-closer")
	want := map[string]any{"name": "closer", "code": errcode.AuthzRoleNotChangeable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_CreateBinding(t *testing.T) {
	svc, _, sink := auditFixture(t)
	b, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-reader"})
	if err != nil {
		t.Fatalf("CreateBinding: %v", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.granted", "", "u-owner", "authz_binding", b.UUID)
	want := map[string]any{"userUUID": "u-new", "roleUUID": "r-reader", "roleName": "reader"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// EnsureBinding is the hook the tenant module binds a member's role through
// (attach, role change, invite acceptance). The tenant row of that write is
// the one row; the binding it implies adds none.
func TestAudit_EnsureBindingWritesNothing(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.EnsureBinding(context.Background(), "t-1", "system", models.CreateBindingInput{UserUUID: "u-new", RoleUUID: "r-reader"}); err != nil {
		t.Fatalf("EnsureBinding: %v", err)
	}
	sink.none(t)
}

func TestAudit_DeleteBinding(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-closer", "u-owner"); err != nil {
		t.Fatalf("DeleteBinding: %v", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.revoked", "", "u-owner", "authz_binding", "b-closer")
	want := map[string]any{"userUUID": "u-closer", "roleUUID": "r-closer", "roleName": "closer"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_DeleteBindingMissWritesNothing(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-missing", "u-owner"); err == nil {
		t.Fatal("DeleteBinding of a missing binding succeeded")
	}
	sink.none(t)
}

func TestAudit_DeleteBindingNotRevocableIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-closer", "u-admin"); err == nil {
		t.Fatal("org_admin revoked a role it does not cover")
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.revoked", "denied", "u-admin", "authz_binding", "b-closer")
	want := map[string]any{"userUUID": "u-closer", "roleUUID": "r-closer", "roleName": "closer", "code": errcode.AuthzBindingNotRevocable}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_DeleteBindingPrimaryOwnerIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	svc.SetTenantOwnerLookup(func(context.Context, string) (string, error) { return "u-owner", nil })
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-owner", "u-admin"); err == nil {
		t.Fatal("org_admin revoked the primary owner's org_owner binding")
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.revoked", "denied", "u-admin", "authz_binding", "b-owner")
	want := map[string]any{"userUUID": "u-owner", "roleUUID": "r-owner", "roleName": "org_owner", "code": errcode.TenantPrimaryOwnerProtected}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// A write made while impersonating the tenant says so in its own row; the
// actor stays the real, authenticated user.
func TestAudit_ImpersonatedWriteIsMarked(t *testing.T) {
	svc, _, sink := auditFixture(t)
	ctx := context.WithValue(context.Background(), ctxauth.KeyTenantID, "t-1")
	ctx = context.WithValue(ctx, ctxauth.KeyTenantImpersonated, true)
	if err := svc.DeleteBinding(ctx, "t-1", "b-closer", "u-owner"); err != nil {
		t.Fatalf("DeleteBinding: %v", err)
	}
	e := sink.only(t)
	if e.ActorUserID != "u-owner" || e.Metadata["impersonated"] != true || e.Metadata["impersonatedTenantId"] != "t-1" {
		t.Fatalf("event = %+v, want actor u-owner with impersonated=true, impersonatedTenantId=t-1", e)
	}
}

func TestAudit_NotImpersonatedCarriesNoFlag(t *testing.T) {
	svc, _, sink := auditFixture(t)
	ctx := context.WithValue(context.Background(), ctxauth.KeyTenantID, "t-1")
	if err := svc.DeleteBinding(ctx, "t-1", "b-closer", "u-owner"); err != nil {
		t.Fatalf("DeleteBinding: %v", err)
	}
	if _, ok := sink.only(t).Metadata["impersonated"]; ok {
		t.Fatal("a member's own write is marked impersonated")
	}
}

// Without a sink (compliance not wired) every write still works.
func TestAudit_NilSinkIsSafe(t *testing.T) {
	svc, _ := newRoleLoweringFixture(t, "operator")
	if err := svc.DeleteBinding(context.Background(), "t-1", "b-closer", "u-owner"); err != nil {
		t.Fatalf("DeleteBinding without a sink: %v", err)
	}
}

// A system role is platform configuration reached through a tenant path:
// the row says so, so the path tenant is not mistaken for its scope.
func TestAudit_SystemRoleToggleIsMarkedSystem(t *testing.T) {
	svc, _ := newRoleLoweringFixture(t, "administrator")
	sink := &recordingSink{}
	svc.SetAuditSink(sink)
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-admin", "u-platform", models.UpdateRoleInput{IsActive: boolPtr(false)}); err != nil {
		t.Fatalf("UpdateRole on a system role: %v", err)
	}
	e := sink.only(t)
	want := map[string]any{"name": "org_admin", "isSystem": true, "previousIsActive": true, "isActive": false}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// The cascade rule read forwards: a role or a binding may not confer a
// permission the actor does not hold. Its refusals (403 "you cannot give a
// role permissions you do not hold yourself" / "you cannot grant a role with
// permissions you do not hold") leave a denied row like the refusals above:
// the action of the success, Outcome "denied", the code in metadata.code,
// and only what the success row would carry. The HTTP answer is unchanged
// and carries no code; metadata.code names the refusal for the trail.
func TestAudit_CreateRoleBeyondActorIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.CreateRole(context.Background(), "t-1", "u-admin", models.CreateRoleInput{
		Name: "deleter", Permissions: []string{"tenant.read", "tenant.delete"},
	}); !errors.Is(err, ErrInsufficientPermissionsToGrant) {
		t.Fatalf("CreateRole by org_admin with tenant.delete = %v, want ErrInsufficientPermissionsToGrant", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.created", "denied", "u-admin", "authz_role", "")
	want := map[string]any{"name": "deleter", "code": "authz.permissions_not_held"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_UpdateRoleBeyondActorIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.UpdateRole(context.Background(), "t-1", "r-reader", "u-admin", models.UpdateRoleInput{
		Permissions: []string{"tenant.read", "tenant.member.read", "tenant.delete"},
	}); !errors.Is(err, ErrInsufficientPermissionsToGrant) {
		t.Fatalf("UpdateRole by org_admin adding tenant.delete = %v, want ErrInsufficientPermissionsToGrant", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.role.updated", "denied", "u-admin", "authz_role", "r-reader")
	want := map[string]any{"name": "reader", "code": "authz.permissions_not_held"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestAudit_CreateBindingBeyondActorIsDenied(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.CreateBinding(context.Background(), "t-1", "u-admin", models.CreateBindingInput{
		UserUUID: "u-new", RoleUUID: "r-closer",
	}); !errors.Is(err, ErrInsufficientPermissionsToGrant) {
		t.Fatalf("CreateBinding by org_admin of closer = %v, want ErrInsufficientPermissionsToGrant", err)
	}
	e := sink.only(t)
	assertAuditHead(t, e, "authz.binding.granted", "denied", "u-admin", "authz_binding", "")
	want := map[string]any{"userUUID": "u-new", "roleUUID": "r-closer", "roleName": "closer", "code": "authz.permissions_not_held"}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// The other refusals of a grant or a role write (unknown key, inactive or
// missing role, …) are validation, not the cascade rule: no row.
func TestAudit_GrantValidationRefusalsWriteNothing(t *testing.T) {
	svc, _, sink := auditFixture(t)
	if _, err := svc.CreateBinding(context.Background(), "t-1", "u-owner", models.CreateBindingInput{
		UserUUID: "u-new", RoleUUID: "r-dormant",
	}); !errors.Is(err, ErrRoleInactive) {
		t.Fatalf("CreateBinding of an inactive role = %v, want ErrRoleInactive", err)
	}
	if _, err := svc.CreateRole(context.Background(), "t-1", "u-owner", models.CreateRoleInput{
		Name: "odd", Permissions: []string{"no.such.key"},
	}); !errors.Is(err, ErrUnknownPermission) {
		t.Fatalf("CreateRole with an unknown key = %v, want ErrUnknownPermission", err)
	}
	sink.none(t)
}
