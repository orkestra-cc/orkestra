package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// What accepting a tenant invite does. Before these checks, anybody holding
// the token became a member whatever their email, the membership carried the
// invite's role names verbatim (super_admin included) and no authz binding
// was created, so the new member had a role label and no permissions.

type bindCall struct{ user, tenant, role string }

type acceptFixture struct {
	svc    *Service
	repo   *repository.Repository
	binds  []bindCall
	events []iface.AuditEvent
}

func (f *acceptFixture) Emit(_ context.Context, e iface.AuditEvent) { f.events = append(f.events, e) }

func newAcceptFixture(t *testing.T) (*acceptFixture, func()) {
	t.Helper()
	db, cleanup := newDefaultsTestDB(t)
	f := &acceptFixture{repo: repository.New(db)}
	f.svc = New(f.repo)
	f.svc.SetTenantRoleValidator(assignableOrgRoles)
	f.svc.SetOwnerRoleBinder(func(_ context.Context, user, tenant, role string) error {
		f.binds = append(f.binds, bindCall{user, tenant, role})
		return nil
	})
	f.svc.SetTenantRoleGrantCheck(func(context.Context, string, string, string) (bool, error) { return true, nil })
	f.svc.SetAuditSink(f)
	ctx := context.Background()
	if err := f.repo.CreateTenant(ctx, &models.Tenant{UUID: "t-1", Name: "One", Slug: "one", Kind: models.TenantKindInternal, OwnerUserUUID: "u-owner"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	return f, cleanup
}

// seedInvite writes an invite row directly, the way a pending invite created
// before the role check sits in the database.
func (f *acceptFixture) seedInvite(t *testing.T, token, email string, roles []string) {
	t.Helper()
	f.seedInviteAt(t, token, email, roles, time.Now().Add(time.Hour))
}

func (f *acceptFixture) seedInviteAt(t *testing.T, token, email string, roles []string, expires time.Time) {
	t.Helper()
	if err := f.repo.CreateInvite(context.Background(), &models.TenantInvite{
		UUID: "inv-" + token, TenantUUID: "t-1", Email: email, Roles: roles,
		TokenHash: hashInviteToken(token), InvitedBy: "u-owner",
		ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
}

func (f *acceptFixture) isMember(t *testing.T, user string) bool {
	t.Helper()
	_, err := f.repo.GetMembership(context.Background(), user, "t-1")
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("GetMembership: %v", err)
	}
	return err == nil
}

func TestAcceptInvite_BindsTheInvitedRole(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_member"})

	if _, err := f.svc.AcceptInvite(context.Background(), "u-bob", "Bob@X.test", "tok"); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	m, err := f.repo.GetMembership(context.Background(), "u-bob", "t-1")
	if err != nil {
		t.Fatalf("membership: %v", err)
	}
	if len(m.Roles) != 1 || m.Roles[0] != "org_member" || m.TenantKind != models.TenantKindInternal {
		t.Fatalf("membership = %+v, want roles [org_member], kind internal", m)
	}
	if len(f.binds) != 1 || f.binds[0] != (bindCall{"u-bob", "t-1", "org_member"}) {
		t.Fatalf("binds = %+v, want one org_member binding for u-bob", f.binds)
	}
	if len(f.events) != 1 || f.events[0].Action != "tenant.member.invite_accepted" || f.events[0].ActorUserID != "u-bob" {
		t.Fatalf("audit events = %+v, want one tenant.member.invite_accepted by u-bob", f.events)
	}
}

func TestAcceptInvite_RefusesAnotherEmail(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_member"})

	_, err := f.svc.AcceptInvite(context.Background(), "u-eve", "eve@x.test", "tok")
	if !errors.Is(err, ErrInviteEmailMismatch) {
		t.Fatalf("err = %v, want ErrInviteEmailMismatch", err)
	}
	if f.isMember(t, "u-eve") || len(f.binds) != 0 {
		t.Fatal("a caller with another email joined the tenant")
	}
}

// A pending invite written before the check with a platform role is refused
// at acceptance instead of producing a "super_admin" member.
func TestAcceptInvite_RefusesLegacyInviteWithPlatformRole(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	f.seedInvite(t, "tok", "bob@x.test", []string{"super_admin"})

	_, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok")
	if !errors.Is(err, ErrTenantRoleInvalid) {
		t.Fatalf("err = %v, want ErrTenantRoleInvalid", err)
	}
	if f.isMember(t, "u-bob") {
		t.Fatal("membership created from an invalid invite")
	}
}

func TestAcceptInvite_BindFailureLeavesNoMemberAndInvitePending(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	f.svc.SetOwnerRoleBinder(func(context.Context, string, string, string) error { return errors.New("authz down") })
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_member"})

	if _, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok"); err == nil {
		t.Fatal("expected the bind failure to surface")
	}
	if f.isMember(t, "u-bob") {
		t.Fatal("membership left behind without a binding")
	}
	inv, err := f.repo.GetInviteByTokenHash(context.Background(), hashInviteToken("tok"))
	if err != nil || inv.AcceptedAt != nil {
		t.Fatalf("invite = %+v, %v; want it still pending", inv, err)
	}
}

func TestAcceptInvite_ExistingMemberIsAConflict(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	if err := f.repo.CreateMembership(context.Background(), &models.TenantMembership{UUID: "m-bob", UserUUID: "u-bob", TenantUUID: "t-1", Roles: []string{"org_viewer"}}); err != nil {
		t.Fatalf("CreateMembership: %v", err)
	}
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_admin"})

	_, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok")
	if !errors.Is(err, ErrMembershipExists) {
		t.Fatalf("err = %v, want ErrMembershipExists", err)
	}
	if len(f.binds) != 0 {
		t.Fatalf("binds = %+v, want none", f.binds)
	}
}

// The inviter is checked again at acceptance: an invite created before the
// grant check (or by somebody who has since lost the permissions) does not
// become a grant the inviter could not make.
func TestAcceptInvite_RefusesRoleTheInviterCannotGrant(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	var asked string
	f.svc.SetTenantRoleGrantCheck(func(_ context.Context, actor, tenant, role string) (bool, error) {
		asked = actor + "/" + tenant + "/" + role
		return false, nil
	})
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_owner"})

	_, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok")
	if !errors.Is(err, ErrRoleNotGrantable) {
		t.Fatalf("err = %v, want ErrRoleNotGrantable", err)
	}
	if asked != "u-owner/t-1/org_owner" {
		t.Fatalf("grant check asked %q, want the inviter u-owner", asked)
	}
	if f.isMember(t, "u-bob") || len(f.binds) != 0 {
		t.Fatal("membership or binding created for an ungrantable invite")
	}
}

func TestAcceptInvite_ExpiredAndUsedInvitesAreClientErrors(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	f.seedInviteAt(t, "old", "bob@x.test", []string{"org_member"}, time.Now().Add(-time.Minute))
	if _, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "old"); !errors.Is(err, ErrInviteExpired) {
		t.Fatalf("expired: err = %v, want ErrInviteExpired", err)
	}
	f.seedInvite(t, "tok", "bob@x.test", []string{"org_member"})
	if _, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok"); err != nil {
		t.Fatalf("first accept: %v", err)
	}
	if _, err := f.svc.AcceptInvite(context.Background(), "u-bob", "bob@x.test", "tok"); !errors.Is(err, ErrInviteAlreadyAccepted) {
		t.Fatalf("second accept: err = %v, want ErrInviteAlreadyAccepted", err)
	}
}

// Role names are trimmed before they are checked and stored, so " org_admin"
// is stored as org_admin and bound, instead of passing the check and then
// failing to bind.
func TestAttachMember_TrimsTheRole(t *testing.T) {
	f, cleanup := newAcceptFixture(t)
	defer cleanup()
	m, err := f.svc.AttachMember(context.Background(), "t-1", "u-carl", " org_owner ", true)
	if err != nil {
		t.Fatalf("AttachMember: %v", err)
	}
	if len(m.Roles) != 1 || m.Roles[0] != "org_owner" || !m.IsOwner {
		t.Fatalf("membership = %+v", m)
	}
	if len(f.binds) != 1 || f.binds[0].role != "org_owner" {
		t.Fatalf("binds = %+v", f.binds)
	}
}
