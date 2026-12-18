package services

// On the membership side: a member write
// that names a role a tenant membership may not carry (a platform role such
// as administrator, free text) or the owner flag without org_owner is
// refused before anything is written. That refusal now leaves a denied row
// with the action of the success and what its row carries, like the authz
// grant of a platform role in a tenant (authz.binding.granted denied,
// authz.platform_role_not_grantable_in_tenant).

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/shared/errcode"
)

func roleRefusalFixture(t *testing.T) (*Service, *recordingAuditSink, *models.Tenant, context.Context) {
	t.Helper()
	svc, sink, tn, ctx := memberAuditFixture(t)
	svc.SetTenantRoleValidator(func(_ context.Context, name string) (bool, error) {
		return name == "org_owner" || name == "org_admin" || name == "org_member", nil
	})
	return svc, sink, tn, ctx
}

func TestMemberRoleRefusal_SetMemberRoles(t *testing.T) {
	svc, sink, tn, ctx := roleRefusalFixture(t)
	if _, err := svc.AttachMember(ctx, tn.UUID, "u-target", "org_member", false); err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	if err := svc.SetMemberRoles(ctx, tn.UUID, "u-target", []string{"administrator"}); !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("SetMemberRoles to administrator = %v, want ErrTenantRoleInvalid", err)
	}
	e := onlyEvent(t, sink, "tenant.member.role_changed")
	assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_membership", "")
	want := map[string]any{"userUUID": "u-target", "roles": []string{"administrator"}, "code": errcode.TenantRoleInvalid}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

func TestMemberRoleRefusal_AttachMember(t *testing.T) {
	for _, tc := range []struct {
		name    string
		role    string
		isOwner bool
		want    error
		code    string
	}{
		{"platform role", "administrator", false, ErrTenantRoleInvalid, errcode.TenantRoleInvalid},
		{"owner flag without org_owner", "org_admin", true, ErrOwnerFlagRequiresOwnerRole, errcode.TenantOwnerFlagRequiresOwnerRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, sink, tn, ctx := roleRefusalFixture(t)
			if _, err := svc.AttachMember(ctx, tn.UUID, "u-target", tc.role, tc.isOwner); !errors.Is(err, tc.want) {
				t.Fatalf("AttachMember = %v, want %v", err, tc.want)
			}
			e := onlyEvent(t, sink, "tenant.member.attached")
			assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_membership", "")
			want := map[string]any{"userUUID": "u-target", "role": tc.role, "isOwner": tc.isOwner, "code": tc.code}
			if !reflect.DeepEqual(e.Metadata, want) {
				t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
			}
		})
	}
}

func TestMemberRoleRefusal_CreateInvite(t *testing.T) {
	svc, sink, tn, ctx := roleRefusalFixture(t)
	if _, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: []string{"administrator"}}); !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("CreateInvite with administrator = %v, want ErrTenantRoleInvalid", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.invited")
	assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_invite", "")
	// Never the invitee's e-mail, as in the success row.
	want := map[string]any{"role": "administrator", "invitedBy": "u-actor", "code": errcode.TenantRoleInvalid}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// A refusal that names no role (an empty request) is input validation of
// the route's own shape, not a role refused: no row, as before.
func TestMemberRoleRefusal_EmptyAttachWritesNothing(t *testing.T) {
	svc, sink, tn, ctx := roleRefusalFixture(t)
	if _, err := svc.AttachMember(ctx, tn.UUID, "u-target", " ", false); !errors.Is(err, ErrAttachInput) {
		t.Fatalf("AttachMember with no role = %v, want ErrAttachInput", err)
	}
	if n := len(sink.all()); n != 0 {
		t.Fatalf("audit events = %+v, want none", sink.all())
	}
}

// An invite written while its role was assignable, accepted after the role
// stopped being one, is refused at acceptance (tenant.role_invalid). That
// refusal leaves a denied tenant.member.invite_accepted row on the invite,
// with what the success row carries.
func TestMemberRoleRefusal_AcceptInvite(t *testing.T) {
	svc, sink, tn, ctx := memberAuditFixture(t)
	inv, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: []string{"org_billing"}})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	svc.SetTenantRoleValidator(func(_ context.Context, name string) (bool, error) { return name != "org_billing", nil })
	if _, err := svc.AcceptInvite(ctx, "u-actor", "invitee@example.test", inv.Token); !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("AcceptInvite of a role no longer assignable = %v, want ErrTenantRoleInvalid", err)
	}
	e := onlyEvent(t, sink, "tenant.member.invite_accepted")
	assertMemberAuditHead(t, e, tn.UUID, "denied", "tenant_invite", inv.UUID)
	want := map[string]any{"role": "org_billing", "invitedBy": "u-actor", "code": errcode.TenantRoleInvalid}
	if !reflect.DeepEqual(e.Metadata, want) {
		t.Fatalf("metadata = %#v, want %#v", e.Metadata, want)
	}
}

// A denied row records at most auditRoleListMax of the roles a request
// named: the list is the client's, and the trail is not its store.
func TestMemberRoleRefusal_LongRoleListIsCapped(t *testing.T) {
	svc, sink, tn, ctx := roleRefusalFixture(t)
	roles := make([]string, 50)
	for i := range roles {
		roles[i] = "org_member"
	}
	if _, err := svc.CreateInvite(ctx, tn.UUID, "u-actor", models.InviteInput{Email: "invitee@example.test", Roles: roles}); !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("CreateInvite with 50 roles = %v, want ErrTenantRoleInvalid", err)
	}
	e := onlyEvent(t, sink, "tenant.membership.invited")
	got, _ := e.Metadata["roles"].([]string)
	if len(got) != auditRoleListMax || e.Metadata["rolesCount"] != 50 {
		t.Fatalf("metadata = %#v, want %d roles and rolesCount 50", e.Metadata, auditRoleListMax)
	}
}
