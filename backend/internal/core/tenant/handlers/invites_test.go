package handlers

import (
	"context"
	"fmt"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

func invalidRole() error {
	return fmt.Errorf("%w: %q", services.ErrTenantRoleInvalid, "super_admin")
}

// A role that is not a tenant role is the caller's mistake, said with a
// catalog code — not the opaque 500 every invite failure used to be.
func TestCreateInvite_InvalidRoleIs422(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{createInviteFn: func(context.Context, string, string, models.InviteInput) (*models.TenantInvite, error) {
		return nil, invalidRole()
	}}
	h := New(svc, nil)
	_, err := h.createInvite(authedCtx("u1"), &inviteInput{TenantID: "t-1"})
	assertStatus(t, err, 422)
	assertErrorCode(t, err, errcode.TenantRoleInvalid)
}

func TestCreateInvite_MissingEmailIs400(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{createInviteFn: func(context.Context, string, string, models.InviteInput) (*models.TenantInvite, error) {
		return nil, services.ErrInviteInput
	}}
	h := New(svc, nil)
	_, err := h.createInvite(authedCtx("u1"), &inviteInput{TenantID: "t-1"})
	assertStatus(t, err, 400)
}

func TestAttachMemberAdmin_InvalidRoleIs422(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) { return &iface.Tenant{UUID: "t-1"}, nil },
		attachMemberFn: func(context.Context, string, string, string, bool) (*models.TenantMembership, error) {
			return nil, invalidRole()
		},
	}
	h := New(svc, nil)
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserUUID = "u-1"
	in.Body.Role = "super_admin"
	_, err := h.attachMemberAdmin(context.Background(), in)
	assertStatus(t, err, 422)
	assertErrorCode(t, err, errcode.TenantRoleInvalid)
}

func TestSetMemberRoleAdmin_InvalidRoleIs422(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{setMemberRolesFn: func(context.Context, string, string, []string) error { return invalidRole() }}
	h := New(svc, nil)
	in := &setMemberRoleAdminInput{TenantID: "t-1", UserUUID: "u-1"}
	in.Body.Role = "super_admin"
	_, err := h.setMemberRoleAdmin(context.Background(), in)
	assertStatus(t, err, 422)
	assertErrorCode(t, err, errcode.TenantRoleInvalid)
}

func operatorRegistry(users map[string]*iface.User) *module.ServiceRegistry {
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceOperatorUserProvider, &fakeTenantUserProvider{byID: users})
	return reg
}

// The handler reads the caller's email from the user record and hands it to
// the service, which compares it with the invite's.
func TestAcceptInvite_PassesTheCallersEmail(t *testing.T) {
	t.Parallel()
	var gotEmail string
	svc := &fakeTenantSvc{acceptInviteFn: func(_ context.Context, _, email, _ string) (*models.Tenant, error) {
		gotEmail = email
		return &models.Tenant{UUID: "t-1"}, nil
	}}
	h := New(svc, operatorRegistry(map[string]*iface.User{"u1": {UUID: "u1", Email: "bob@x.test"}}))
	if _, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "tok"}}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if gotEmail != "bob@x.test" {
		t.Fatalf("email = %q, want bob@x.test", gotEmail)
	}
}

func TestAcceptInvite_ErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want int
		code string
	}{
		{"email mismatch", services.ErrInviteEmailMismatch, 403, errcode.TenantInviteEmailMismatch},
		{"invalid role", invalidRole(), 422, errcode.TenantRoleInvalid},
		{"already member", services.ErrMembershipExists, 409, ""},
		{"unknown token", repository.ErrNotFound, 404, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeTenantSvc{acceptInviteFn: func(context.Context, string, string, string) (*models.Tenant, error) {
				return nil, tc.err
			}}
			h := New(svc, operatorRegistry(map[string]*iface.User{"u1": {UUID: "u1", Email: "bob@x.test"}}))
			_, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "tok"}})
			assertStatus(t, err, tc.want)
			if tc.code != "" {
				assertErrorCode(t, err, tc.code)
			}
		})
	}
}

// Without a way to read the caller's email the invite cannot be checked, so
// it is not redeemed.
func TestAcceptInvite_NoUserProviderIs503(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{acceptInviteFn: func(context.Context, string, string, string) (*models.Tenant, error) {
		t.Fatal("AcceptInvite must not run without the caller's email")
		return nil, nil
	}}
	h := New(svc, nil)
	_, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "tok"}})
	assertStatus(t, err, 503)
}

func TestAttachMemberAdmin_OwnerFlagWithoutOrgOwnerIs422(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) { return &iface.Tenant{UUID: "t-1"}, nil },
		attachMemberFn: func(context.Context, string, string, string, bool) (*models.TenantMembership, error) {
			return nil, services.ErrOwnerFlagRequiresOwnerRole
		},
	}
	h := New(svc, nil)
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserUUID = "u-1"
	in.Body.Role = "org_member"
	in.Body.IsOwner = true
	_, err := h.attachMemberAdmin(context.Background(), in)
	assertStatus(t, err, 422)
	assertErrorCode(t, err, errcode.TenantOwnerFlagRequiresOwnerRole)
}

func TestCreateInvite_UngrantableRoleIs403(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{createInviteFn: func(context.Context, string, string, models.InviteInput) (*models.TenantInvite, error) {
		return nil, fmt.Errorf("%w: %q", services.ErrRoleNotGrantable, "org_owner")
	}}
	h := New(svc, nil)
	_, err := h.createInvite(authedCtx("u1"), &inviteInput{TenantID: "t-1"})
	assertStatus(t, err, 403)
	assertErrorCode(t, err, errcode.TenantRoleNotGrantable)
}

func TestAcceptInvite_InviteStateMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want int
		code string
	}{
		{"not grantable", services.ErrRoleNotGrantable, 403, errcode.TenantRoleNotGrantable},
		{"expired", services.ErrInviteExpired, 410, errcode.TenantInviteExpired},
		{"already accepted", services.ErrInviteAlreadyAccepted, 409, errcode.TenantInviteAlreadyAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeTenantSvc{acceptInviteFn: func(context.Context, string, string, string) (*models.Tenant, error) {
				return nil, tc.err
			}}
			h := New(svc, operatorRegistry(map[string]*iface.User{"u1": {UUID: "u1", Email: "bob@x.test"}}))
			_, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "tok"}})
			assertStatus(t, err, tc.want)
			assertErrorCode(t, err, tc.code)
		})
	}
}
