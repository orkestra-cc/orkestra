package services

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
)

// assignableOrgRoles stands in for the authz validator the module wires: the
// seeded org_* roles are assignable, everything else (platform roles, free
// text) is not.
func assignableOrgRoles(_ context.Context, name string) (bool, error) {
	switch name {
	case "org_owner", "org_admin", "org_member", "org_viewer", "org_billing":
		return true, nil
	}
	return false, nil
}

// The repo on these services is nil: every refusal below must happen before
// any repository call, so a drift past the guard panics loudly.
func newValidatingService() *Service {
	s := New(nil)
	s.SetTenantRoleValidator(assignableOrgRoles)
	return s
}

func TestCreateInvite_RefusesRoleThatIsNotATenantRole(t *testing.T) {
	t.Parallel()
	s := newValidatingService()
	for name, roles := range map[string][]string{
		"platform role":  {"super_admin"},
		"free text":      {"capo supremo"},
		"no role":        nil,
		"blank role":     {"  "},
		"two roles":      {"org_admin", "org_member"},
		"valid then bad": {"org_member", "administrator"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.CreateInvite(context.Background(), "t-1", "u-inviter", models.InviteInput{Email: "a@b.test", Roles: roles})
			if !errors.Is(err, ErrTenantRoleInvalid) {
				t.Fatalf("err = %v, want ErrTenantRoleInvalid", err)
			}
		})
	}
}

func TestCreateInvite_RefusesEmptyEmail(t *testing.T) {
	t.Parallel()
	s := newValidatingService()
	_, err := s.CreateInvite(context.Background(), "t-1", "u-inviter", models.InviteInput{Email: "  ", Roles: []string{"org_member"}})
	if !errors.Is(err, ErrInviteInput) {
		t.Fatalf("err = %v, want ErrInviteInput", err)
	}
}

func TestAttachMember_RefusesRoleThatIsNotATenantRole(t *testing.T) {
	t.Parallel()
	s := newValidatingService()
	_, err := s.AttachMember(context.Background(), "t-1", "u-1", "super_admin", false)
	if !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("err = %v, want ErrTenantRoleInvalid", err)
	}
}

// Before this check SetMemberRoles wrote the denorm first and only then
// failed to bind, leaving "super_admin" on the membership row.
func TestSetMemberRoles_RefusesRoleThatIsNotATenantRole(t *testing.T) {
	t.Parallel()
	s := newValidatingService()
	err := s.SetMemberRoles(context.Background(), "t-1", "u-1", []string{"super_admin"})
	if !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("err = %v, want ErrTenantRoleInvalid", err)
	}
}

func TestTenantRoleValidator_LookupFailureIsNotAValidationVerdict(t *testing.T) {
	t.Parallel()
	s := New(nil)
	boom := errors.New("mongo down")
	s.SetTenantRoleValidator(func(context.Context, string) (bool, error) { return false, boom })
	_, err := s.AttachMember(context.Background(), "t-1", "u-1", "org_member", false)
	if !errors.Is(err, boom) || errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("err = %v, want the lookup failure, not ErrTenantRoleInvalid", err)
	}
}

// The owner flag is only stamped on an org_owner: an "owner" holding
// org_member is the contradiction the flag must never show.
func TestAttachMember_OwnerFlagRequiresOrgOwner(t *testing.T) {
	t.Parallel()
	s := newValidatingService()
	_, err := s.AttachMember(context.Background(), "t-1", "u-1", "org_member", true)
	if !errors.Is(err, ErrOwnerFlagRequiresOwnerRole) {
		t.Fatalf("err = %v, want ErrOwnerFlagRequiresOwnerRole", err)
	}
}
