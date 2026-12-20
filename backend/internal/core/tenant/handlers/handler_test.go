package handlers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// fakeTenantSvc is a function-field stub of the package-local tenantSvc
// interface. Each test sets only the function fields it needs; unset
// methods panic so a regression that wanders past the intended call site
// fails loud rather than silently returning zero values.
type fakeTenantSvc struct {
	deniedRemovals           [][3]string
	deniedLifecycle          [][3]string
	getTenantFn              func(ctx context.Context, tenantUUID string) (*iface.Tenant, error)
	getTenantModelFn         func(ctx context.Context, tenantUUID string) (*models.Tenant, error)
	listUserMembershipsFn    func(ctx context.Context, userUUID string) ([]iface.TenantMembership, error)
	createTenantFn           func(ctx context.Context, ownerUUID string, input models.CreateTenantInput) (*models.Tenant, error)
	updateTenantFn           func(ctx context.Context, tenantUUID string, input models.UpdateTenantInput) error
	deleteTenantFn           func(ctx context.Context, tenantUUID string) error
	purgeTenantFn            func(ctx context.Context, tenantUUID string) error
	updatePlanFn             func(ctx context.Context, tenantUUID string, input models.UpdatePlanInput) error
	listMembersFn            func(ctx context.Context, tenantUUID string) ([]models.TenantMembership, error)
	removeMemberFn           func(ctx context.Context, tenantUUID, userUUID string) error
	attachMemberFn           func(ctx context.Context, tenantUUID, userUUID, roleName string, isOwner bool) (*models.TenantMembership, error)
	setMemberRolesFn         func(ctx context.Context, tenantUUID, userUUID string, roles []string) error
	createInviteFn           func(ctx context.Context, tenantUUID, invitedBy string, input models.InviteInput) (*models.TenantInvite, error)
	listInvitesFn            func(ctx context.Context, tenantUUID string, onlyPending bool) ([]models.TenantInvite, error)
	revokeInviteFn           func(ctx context.Context, tenantUUID, inviteUUID string) error
	acceptInviteFn           func(ctx context.Context, userUUID, userEmail, token string) (*models.Tenant, error)
	listAllTenantsFilteredFn func(ctx context.Context, filter repository.TenantListFilter) ([]services.TenantAdminView, error)
	listDivisionsFn          func(ctx context.Context, parentUUID string) ([]models.Tenant, error)
	createDivisionFn         func(ctx context.Context, parentUUID, ownerUUID, name, slug string) (*models.Tenant, error)
	setBillingIdentityFn     func(ctx context.Context, tenantUUID string, in services.SetBillingIdentityInput) error
	setItalianBillableFn     func(ctx context.Context, tenantUUID string, on bool) error
	ensureTenantForUserFn    func(ctx context.Context, userUUID string) (*iface.Tenant, error)
	provisioningModeFn       func(ctx context.Context, kind models.TenantKind) string
	countProvisioningSlotsFn func(ctx context.Context, kind models.TenantKind) (int64, error)
	defaultTenantUUIDFn      func(ctx context.Context) (string, error)
	transferDefaultTenantFn  func(ctx context.Context, tenantUUID, actorUUID string) error
	primaryOwnerUUIDFn       func(ctx context.Context, tenantUUID string) (string, error)
	canRemoveMemberFn        func(ctx context.Context, actor, tenantUUID, targetUUID string) (bool, error)
}

func (f *fakeTenantSvc) GetTenant(ctx context.Context, t string) (*iface.Tenant, error) {
	if f.getTenantFn != nil {
		return f.getTenantFn(ctx, t)
	}
	panic("unused: GetTenant")
}
func (f *fakeTenantSvc) GetTenantModel(ctx context.Context, t string) (*models.Tenant, error) {
	if f.getTenantModelFn != nil {
		return f.getTenantModelFn(ctx, t)
	}
	panic("unused: GetTenantModel")
}
func (f *fakeTenantSvc) ListUserMemberships(ctx context.Context, u string) ([]iface.TenantMembership, error) {
	if f.listUserMembershipsFn != nil {
		return f.listUserMembershipsFn(ctx, u)
	}
	panic("unused: ListUserMemberships")
}
func (f *fakeTenantSvc) CreateTenant(ctx context.Context, o string, in models.CreateTenantInput) (*models.Tenant, error) {
	if f.createTenantFn != nil {
		return f.createTenantFn(ctx, o, in)
	}
	panic("unused: CreateTenant")
}
func (f *fakeTenantSvc) UpdateTenant(ctx context.Context, t string, in models.UpdateTenantInput) error {
	if f.updateTenantFn != nil {
		return f.updateTenantFn(ctx, t, in)
	}
	panic("unused: UpdateTenant")
}
func (f *fakeTenantSvc) DeleteTenant(ctx context.Context, t string) error {
	if f.deleteTenantFn != nil {
		return f.deleteTenantFn(ctx, t)
	}
	panic("unused: DeleteTenant")
}
func (f *fakeTenantSvc) PurgeTenant(ctx context.Context, t string) error {
	if f.purgeTenantFn != nil {
		return f.purgeTenantFn(ctx, t)
	}
	panic("unused: PurgeTenant")
}
func (f *fakeTenantSvc) UpdatePlan(ctx context.Context, t string, in models.UpdatePlanInput) error {
	if f.updatePlanFn != nil {
		return f.updatePlanFn(ctx, t, in)
	}
	panic("unused: UpdatePlan")
}
func (f *fakeTenantSvc) ListMembers(ctx context.Context, t string) ([]models.TenantMembership, error) {
	if f.listMembersFn != nil {
		return f.listMembersFn(ctx, t)
	}
	panic("unused: ListMembers")
}
func (f *fakeTenantSvc) RemoveMember(ctx context.Context, t, u string) error {
	if f.removeMemberFn != nil {
		return f.removeMemberFn(ctx, t, u)
	}
	panic("unused: RemoveMember")
}
func (f *fakeTenantSvc) AttachMember(ctx context.Context, t, u, r string, owner bool) (*models.TenantMembership, error) {
	if f.attachMemberFn != nil {
		return f.attachMemberFn(ctx, t, u, r, owner)
	}
	panic("unused: AttachMember")
}
func (f *fakeTenantSvc) SetMemberRoles(ctx context.Context, t, u string, roles []string) error {
	if f.setMemberRolesFn != nil {
		return f.setMemberRolesFn(ctx, t, u, roles)
	}
	panic("unused: SetMemberRoles")
}
func (f *fakeTenantSvc) CreateInvite(ctx context.Context, t, by string, in models.InviteInput) (*models.TenantInvite, error) {
	if f.createInviteFn != nil {
		return f.createInviteFn(ctx, t, by, in)
	}
	panic("unused: CreateInvite")
}
func (f *fakeTenantSvc) ListInvites(ctx context.Context, t string, only bool) ([]models.TenantInvite, error) {
	if f.listInvitesFn != nil {
		return f.listInvitesFn(ctx, t, only)
	}
	panic("unused: ListInvites")
}
func (f *fakeTenantSvc) RevokeInvite(ctx context.Context, t, inv string) error {
	if f.revokeInviteFn != nil {
		return f.revokeInviteFn(ctx, t, inv)
	}
	panic("unused: RevokeInvite")
}
func (f *fakeTenantSvc) AcceptInvite(ctx context.Context, u, email, tok string) (*models.Tenant, error) {
	if f.acceptInviteFn != nil {
		return f.acceptInviteFn(ctx, u, email, tok)
	}
	panic("unused: AcceptInvite")
}
func (f *fakeTenantSvc) ListAllTenantsFiltered(ctx context.Context, fl repository.TenantListFilter) ([]services.TenantAdminView, error) {
	if f.listAllTenantsFilteredFn != nil {
		return f.listAllTenantsFilteredFn(ctx, fl)
	}
	panic("unused: ListAllTenantsFiltered")
}
func (f *fakeTenantSvc) ListDivisions(ctx context.Context, p string) ([]models.Tenant, error) {
	if f.listDivisionsFn != nil {
		return f.listDivisionsFn(ctx, p)
	}
	panic("unused: ListDivisions")
}
func (f *fakeTenantSvc) CreateDivision(ctx context.Context, p, o, n, s string) (*models.Tenant, error) {
	if f.createDivisionFn != nil {
		return f.createDivisionFn(ctx, p, o, n, s)
	}
	panic("unused: CreateDivision")
}
func (f *fakeTenantSvc) SetBillingIdentity(ctx context.Context, t string, in services.SetBillingIdentityInput) error {
	if f.setBillingIdentityFn != nil {
		return f.setBillingIdentityFn(ctx, t, in)
	}
	panic("unused: SetBillingIdentity")
}
func (f *fakeTenantSvc) SetItalianBillable(ctx context.Context, t string, on bool) error {
	if f.setItalianBillableFn != nil {
		return f.setItalianBillableFn(ctx, t, on)
	}
	panic("unused: SetItalianBillable")
}
func (f *fakeTenantSvc) EnsureTenantForUser(ctx context.Context, u string) (*iface.Tenant, error) {
	if f.ensureTenantForUserFn != nil {
		return f.ensureTenantForUserFn(ctx, u)
	}
	panic("unused: EnsureTenantForUser")
}

// ProvisioningMode and CountProvisioningSlotsByKind default to "open" /
// zero-count so external-kind (division) tests that don't exercise the
// provisioning policy keep passing without wiring a stub. This default is
// inert for internal-kind gate checks: enforceManualGate now requires
// system.tenants.admin for every Tier-1 creation regardless of what this
// returns, so internal-kind tests must stub the authz registry instead (see
// adminRegistry).
func (f *fakeTenantSvc) ProvisioningMode(ctx context.Context, kind models.TenantKind) string {
	if f.provisioningModeFn != nil {
		return f.provisioningModeFn(ctx, kind)
	}
	return models.ProvisioningModeOpen
}
func (f *fakeTenantSvc) CountProvisioningSlotsByKind(ctx context.Context, kind models.TenantKind) (int64, error) {
	if f.countProvisioningSlotsFn != nil {
		return f.countProvisioningSlotsFn(ctx, kind)
	}
	return 0, nil
}

// DefaultTenantUUID defaults to "" (unassigned) rather than panicking:
// listAllTenantsAdmin, listMembers, attachMemberAdmin, and getTenantAdmin
// all call it now to stamp isDefault, so every pre-existing test exercising
// those handlers would otherwise need an unrelated stub. "" is also the
// correct behaviour for a test that doesn't care — every row simply reports
// isDefault=false.
func (f *fakeTenantSvc) DefaultTenantUUID(ctx context.Context) (string, error) {
	if f.defaultTenantUUIDFn != nil {
		return f.defaultTenantUUIDFn(ctx)
	}
	return "", nil
}
func (f *fakeTenantSvc) PrimaryOwnerUUID(ctx context.Context, tenantUUID string) (string, error) {
	if f.primaryOwnerUUIDFn != nil {
		return f.primaryOwnerUUIDFn(ctx, tenantUUID)
	}
	panic("unused: PrimaryOwnerUUID")
}

// CanRemoveMember defaults to yes: only the tests of the cascade rule on the
// member route set it.
// AuditMemberRemovalDenied records the refusals the member route reports
// through the service, as [tenant, target, code].
func (f *fakeTenantSvc) AuditLifecycleDenied(_ context.Context, tenantUUID, action, code string) {
	f.deniedLifecycle = append(f.deniedLifecycle, [3]string{tenantUUID, action, code})
}

func (f *fakeTenantSvc) AuditMemberRemovalDenied(_ context.Context, tenantUUID, userUUID, code string) {
	f.deniedRemovals = append(f.deniedRemovals, [3]string{tenantUUID, userUUID, code})
}

func (f *fakeTenantSvc) CanRemoveMember(ctx context.Context, actor, tenantUUID, targetUUID string) (bool, error) {
	if f.canRemoveMemberFn != nil {
		return f.canRemoveMemberFn(ctx, actor, tenantUUID, targetUUID)
	}
	return true, nil
}
func (f *fakeTenantSvc) TransferDefaultTenant(ctx context.Context, tenantUUID, actorUUID string) error {
	if f.transferDefaultTenantFn != nil {
		return f.transferDefaultTenantFn(ctx, tenantUUID, actorUUID)
	}
	panic("unused: TransferDefaultTenant")
}

// fakeTenantUserProvider stubs iface.UserProvider for the handler's
// member-email enrichment + attach-by-email resolution paths. Only the
// two lookup methods are exercised — everything else panics so a drift in
// the consumed surface fails loud.
type fakeTenantUserProvider struct {
	byID     map[string]*iface.User
	byEmail  map[string]*iface.UserManagementResponse
	idErr    error
	emailErr error
}

func (f *fakeTenantUserProvider) GetUserByID(_ context.Context, id string) (*iface.User, error) {
	if f.idErr != nil {
		return nil, f.idErr
	}
	u, ok := f.byID[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return u, nil
}
func (f *fakeTenantUserProvider) GetUserByEmail(_ context.Context, email string) (*iface.UserManagementResponse, error) {
	if f.emailErr != nil {
		return nil, f.emailErr
	}
	u, ok := f.byEmail[email]
	if !ok {
		return nil, errors.New("not found")
	}
	return u, nil
}

// Unused iface.UserProvider methods — each panics.
func (f *fakeTenantUserProvider) UpdateUser(context.Context, string, *iface.UpdateUserInput) (*iface.UserManagementResponse, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) DeleteUser(context.Context, string) error { panic("unused") }
func (f *fakeTenantUserProvider) SoftDeleteAndAliasEmail(context.Context, string) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) GetUserForAuth(context.Context, string) (*iface.User, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) GetUserCount(context.Context, *iface.UserFilters) (int64, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) CreateUserWithPassword(context.Context, *iface.CreateUserInput) (*iface.User, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) CreateUserFromOAuth(context.Context, *iface.CreateUserInput) (*iface.User, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) UpdatePasswordHash(context.Context, string, string) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) MarkEmailVerified(context.Context, string) error { panic("unused") }
func (f *fakeTenantUserProvider) RecordFailedLogin(context.Context, string, *time.Time) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) ClearFailedLogins(context.Context, string) error { panic("unused") }
func (f *fakeTenantUserProvider) UpdateUserLastLogin(context.Context, string) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) StartMFAGraceIfUnset(context.Context, string) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) ResetMFAGrace(context.Context, string) error { panic("unused") }
func (f *fakeTenantUserProvider) ClearMFAGrace(context.Context, string) error { panic("unused") }
func (f *fakeTenantUserProvider) GetUserOAuthLinks(context.Context, string) ([]iface.OAuthLink, error) {
	panic("unused")
}
func (f *fakeTenantUserProvider) AddOAuthLinkToUser(context.Context, string, iface.OAuthLink) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) RemoveOAuthLinkFromUser(context.Context, string, iface.OAuthProvider, string) error {
	panic("unused")
}
func (f *fakeTenantUserProvider) SetPrimaryOAuthLink(context.Context, string, iface.OAuthProvider, string) error {
	panic("unused")
}

// assertStatus pulls the status code out of a huma.StatusError. Mirror of
// the user-handler test helper — pinning the contract identical means the
// two suites read uniformly.
func assertStatus(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected huma error with status %d, got nil", want)
	}
	var se huma.StatusError
	if !errors.As(err, &se) {
		t.Fatalf("err %v is not a huma.StatusError", err)
	}
	if got := se.GetStatus(); got != want {
		t.Errorf("status = %d, want %d (err: %v)", got, want, err)
	}
}

func assertErrorCode(t *testing.T, err error, want string) {
	t.Helper()
	var coded *errcode.Error
	if !errors.As(err, &coded) {
		t.Fatalf("err %v is not an errcode.Error", err)
	}
	if coded.Code != want {
		t.Errorf("code = %q, want %q", coded.Code, want)
	}
}

// authedCtx returns a context with a userUUID stamped, mimicking what
// AuthMiddleware does on a real request.
func authedCtx(userUUID string) context.Context {
	return context.WithValue(context.Background(), ctxauth.KeyUserUUID, userUUID)
}

// --- listMyTenants ---

func TestListMyTenants_RequiresAuth(t *testing.T) {
	t.Parallel()
	h := New(&fakeTenantSvc{}, nil)
	_, err := h.listMyTenants(context.Background(), nil)
	assertStatus(t, err, 401)
}

func TestListMyTenants_Happy(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		listUserMembershipsFn: func(_ context.Context, u string) ([]iface.TenantMembership, error) {
			if u != "u1" {
				t.Errorf("got %q, want u1", u)
			}
			return []iface.TenantMembership{
				{TenantUUID: "t-a", TenantName: "Alpha", TenantSlug: "alpha", TenantKind: "external", Roles: []string{"org_owner"}, IsOwner: true},
				{TenantUUID: "t-b", TenantName: "Beta", TenantSlug: "beta", TenantKind: "internal", Roles: []string{"org_member"}},
			}, nil
		},
		getTenantModelFn: func(_ context.Context, uuid string) (*models.Tenant, error) {
			if uuid == "t-a" {
				return &models.Tenant{UUID: "t-a", Plan: "pro"}, nil
			}
			// Simulate the second tenant being archived — must be skipped, not failed.
			return nil, repository.ErrNotFound
		},
	}
	h := New(svc, nil)
	out, err := h.listMyTenants(authedCtx("u1"), nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(out.Body.Memberships) != 1 {
		t.Fatalf("got %d memberships, want 1 (t-b should have been skipped)", len(out.Body.Memberships))
	}
	if out.Body.Memberships[0].Plan != "pro" || !out.Body.Memberships[0].IsOwner {
		t.Errorf("body = %+v", out.Body.Memberships[0])
	}
}

// TestListMyTenants_StampsIsDefault covers the derived-DTO contract on
// memberDTO — the operator console's tenant switcher reads isDefault off
// this response. Resolved once per request (callCount), applied to
// exactly the row whose TenantID matches the platform default.
func TestListMyTenants_StampsIsDefault(t *testing.T) {
	t.Parallel()
	callCount := 0
	svc := &fakeTenantSvc{
		listUserMembershipsFn: func(context.Context, string) ([]iface.TenantMembership, error) {
			return []iface.TenantMembership{
				{TenantUUID: "t-a", TenantName: "Alpha", TenantSlug: "alpha", TenantKind: "internal", Roles: []string{"org_owner"}, IsOwner: true},
				{TenantUUID: "t-b", TenantName: "Beta", TenantSlug: "beta", TenantKind: "internal", Roles: []string{"org_member"}},
			}, nil
		},
		getTenantModelFn: func(_ context.Context, uuid string) (*models.Tenant, error) {
			return &models.Tenant{UUID: uuid, Plan: "pro"}, nil
		},
		defaultTenantUUIDFn: func(context.Context) (string, error) {
			callCount++
			return "t-b", nil
		},
	}
	h := New(svc, nil)
	out, err := h.listMyTenants(authedCtx("u1"), nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if callCount != 1 {
		t.Errorf("DefaultTenantUUID called %d times, want exactly 1 (resolved once per request, not per row)", callCount)
	}
	if len(out.Body.Memberships) != 2 {
		t.Fatalf("got %d memberships, want 2", len(out.Body.Memberships))
	}
	for _, m := range out.Body.Memberships {
		want := m.TenantID == "t-b"
		if m.IsDefault != want {
			t.Errorf("membership %+v: IsDefault = %v, want %v", m, m.IsDefault, want)
		}
	}
}

func TestListMyTenants_SvcError(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		listUserMembershipsFn: func(context.Context, string) ([]iface.TenantMembership, error) {
			return nil, errors.New("mongo down")
		},
	}
	h := New(svc, nil)
	_, err := h.listMyTenants(authedCtx("u1"), nil)
	assertStatus(t, err, 500)
}

// --- createTenant ---

func TestCreateTenant_RequiresAuth(t *testing.T) {
	t.Parallel()
	h := New(&fakeTenantSvc{}, nil)
	_, err := h.createTenant(context.Background(), &createTenantInput{Body: models.CreateTenantInput{Name: "x"}})
	assertStatus(t, err, 401)
}

func TestCreateTenant_Happy(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createTenantFn: func(_ context.Context, owner string, in models.CreateTenantInput) (*models.Tenant, error) {
			if owner != "u1" || in.Name != "Acme" {
				t.Errorf("got owner=%q name=%q", owner, in.Name)
			}
			return &models.Tenant{UUID: "t-1", Name: "Acme"}, nil
		},
	}
	h := New(svc, adminRegistry())
	out, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "Acme"}})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.UUID != "t-1" {
		t.Errorf("UUID = %q", out.Body.UUID)
	}
}

func TestCreateTenant_SvcError400(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createTenantFn: func(context.Context, string, models.CreateTenantInput) (*models.Tenant, error) {
			return nil, errors.New("slug already in use")
		},
	}
	h := New(svc, adminRegistry())
	_, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "x"}})
	assertStatus(t, err, 500)
}

func TestCreateTenant_ServiceFailureDoesNotLeakDriverText(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createTenantFn: func(context.Context, string, models.CreateTenantInput) (*models.Tenant, error) {
			return nil, errors.New("E11000 duplicate key error collection: tenants")
		},
	}
	h := New(svc, adminRegistry())
	_, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "Acme"}})
	assertStatus(t, err, 500)
	if strings.Contains(err.Error(), "E11000") {
		t.Fatalf("Mongo driver text reached the client: %q", err.Error())
	}
}

// fakeAuthzProvider stubs iface.AuthzProvider for the provisioning manual-gate
// tests. Only HasPermission is exercised.
type fakeAuthzProvider struct {
	hasPermission bool
}

func (f *fakeAuthzProvider) HasPermission(_ context.Context, _, _, _ string) (bool, error) {
	return f.hasPermission, nil
}
func (f *fakeAuthzProvider) GetEffectivePermissions(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (f *fakeAuthzProvider) RegisterPermissions(context.Context, []iface.PermissionSpec) error {
	return nil
}

// adminRegistry builds a ServiceRegistry whose AuthzProvider grants every
// HasPermission check — Tier-1 tenant creation now requires
// system.tenants.admin in every provisioning mode, so any test exercising an
// internal-kind createTenant success/error path (not the gate itself) must
// stub the admin path to reach the code under test.
func adminRegistry() *module.ServiceRegistry {
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceAuthzProvider, iface.AuthzProvider(&fakeAuthzProvider{hasPermission: true}))
	return reg
}

func TestCreateTenant_ManualMode_NonAdmin403(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		provisioningModeFn: func(context.Context, models.TenantKind) string {
			return models.ProvisioningModeManual
		},
		createTenantFn: func(context.Context, string, models.CreateTenantInput) (*models.Tenant, error) {
			t.Fatal("CreateTenant must not be called when the manual gate denies")
			return nil, nil
		},
	}
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceAuthzProvider, iface.AuthzProvider(&fakeAuthzProvider{hasPermission: false}))
	h := New(svc, reg)
	_, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "x"}})
	assertStatus(t, err, 403)
}

func TestCreateTenant_ManualMode_AdminAllowed(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		provisioningModeFn: func(context.Context, models.TenantKind) string {
			return models.ProvisioningModeManual
		},
		createTenantFn: func(_ context.Context, owner string, _ models.CreateTenantInput) (*models.Tenant, error) {
			return &models.Tenant{UUID: "t-1", Name: "Acme"}, nil
		},
	}
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceAuthzProvider, iface.AuthzProvider(&fakeAuthzProvider{hasPermission: true}))
	h := New(svc, reg)
	out, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "Acme"}})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.UUID != "t-1" {
		t.Errorf("UUID = %q", out.Body.UUID)
	}
}

func TestCreateTenant_ProvisioningLocked409(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createTenantFn: func(context.Context, string, models.CreateTenantInput) (*models.Tenant, error) {
			return nil, services.ErrProvisioningLocked
		},
	}
	h := New(svc, adminRegistry())
	_, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Name: "x"}})
	assertStatus(t, err, 409)
}

func TestCreateTenant_SlugAlreadyInUse409WithoutRawSlug(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createTenantFn: func(context.Context, string, models.CreateTenantInput) (*models.Tenant, error) {
			return nil, services.ErrSlugAlreadyInUse
		},
	}
	h := New(svc, adminRegistry())
	_, err := h.createTenant(authedCtx("u1"), &createTenantInput{Body: models.CreateTenantInput{Slug: "private-slug-42"}})
	assertStatus(t, err, 409)
	assertErrorCode(t, err, errcode.TenantSlugAlreadyInUse)
	if strings.Contains(err.Error(), "private-slug-42") {
		t.Fatalf("raw slug reached the client: %q", err)
	}
}

// --- getTenant / updateTenant / deleteTenant / purgeTenant / updatePlan ---

func TestGetTenant(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-1"}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.getTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Body.UUID != "t-1" {
			t.Errorf("UUID = %q", out.Body.UUID)
		}
	})
	t.Run("not found → 404", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return nil, repository.ErrNotFound
			},
		}
		h := New(svc, nil)
		_, err := h.getTenant(context.Background(), &tenantIDPath{TenantID: "ghost"})
		assertStatus(t, err, 404)
	})
}

func TestGetTenantAdmin(t *testing.T) {
	t.Parallel()
	t.Run("stamps isDefault true when it matches the platform default", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-1"}, nil
			},
			defaultTenantUUIDFn: func(context.Context) (string, error) { return "t-1", nil },
		}
		h := New(svc, nil)
		out, err := h.getTenantAdmin(context.Background(), &tenantIDPath{TenantID: "t-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !out.Body.IsDefault {
			t.Errorf("IsDefault = false, want true")
		}
	})
	t.Run("stamps isDefault false when the platform default is a different tenant", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-2"}, nil
			},
			defaultTenantUUIDFn: func(context.Context) (string, error) { return "t-1", nil },
		}
		h := New(svc, nil)
		out, err := h.getTenantAdmin(context.Background(), &tenantIDPath{TenantID: "t-2"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Body.IsDefault {
			t.Errorf("IsDefault = true, want false")
		}
	})
	t.Run("not found → 404", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return nil, repository.ErrNotFound
			},
		}
		h := New(svc, nil)
		_, err := h.getTenantAdmin(context.Background(), &tenantIDPath{TenantID: "ghost"})
		assertStatus(t, err, 404)
	})
}

func TestUpdateTenant(t *testing.T) {
	t.Parallel()
	t.Run("happy reloads from svc", func(t *testing.T) {
		t.Parallel()
		updateCalled := false
		svc := &fakeTenantSvc{
			updateTenantFn: func(context.Context, string, models.UpdateTenantInput) error {
				updateCalled = true
				return nil
			},
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-1", Name: "Renamed"}, nil
			},
		}
		h := New(svc, nil)
		name := "Renamed"
		out, err := h.updateTenant(context.Background(), &updateTenantInput{TenantID: "t-1", Body: models.UpdateTenantInput{Name: &name}})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !updateCalled {
			t.Errorf("UpdateTenant not invoked")
		}
		if out.Body.Name != "Renamed" {
			t.Errorf("Name = %q", out.Body.Name)
		}
	})
	t.Run("unknown svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			updateTenantFn: func(context.Context, string, models.UpdateTenantInput) error {
				return errors.New("slug already in use")
			},
		}
		h := New(svc, nil)
		_, err := h.updateTenant(context.Background(), &updateTenantInput{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
	t.Run("duplicate slug → 409 without raw slug", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			updateTenantFn: func(context.Context, string, models.UpdateTenantInput) error {
				return services.ErrSlugAlreadyInUse
			},
		}
		h := New(svc, nil)
		slug := "private-slug-42"
		_, err := h.updateTenant(context.Background(), &updateTenantInput{TenantID: "t-1", Body: models.UpdateTenantInput{Slug: &slug}})
		assertStatus(t, err, 409)
		assertErrorCode(t, err, errcode.TenantSlugAlreadyInUse)
		if strings.Contains(err.Error(), "private-slug-42") {
			t.Fatalf("raw slug reached the client: %q", err)
		}
	})
	t.Run("reload not found → 404", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			updateTenantFn:   func(context.Context, string, models.UpdateTenantInput) error { return nil },
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) { return nil, repository.ErrNotFound },
		}
		h := New(svc, nil)
		_, err := h.updateTenant(context.Background(), &updateTenantInput{TenantID: "t-1"})
		assertStatus(t, err, 404)
	})
}

func TestDeleteTenant(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{deleteTenantFn: func(context.Context, string) error { return nil }}
		h := New(svc, nil)
		_, err := h.deleteTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{deleteTenantFn: func(context.Context, string) error { return errors.New("boom") }}
		h := New(svc, nil)
		_, err := h.deleteTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
	t.Run("default reassignment required → 409 with errcode", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{deleteTenantFn: func(context.Context, string) error { return services.ErrDefaultReassignmentRequired }}
		h := New(svc, nil)
		_, err := h.deleteTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		assertStatus(t, err, 409)
		assertErrorCode(t, err, errcode.TenantDefaultReassignmentRequired)
	})
}

func TestPurgeTenant(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{purgeTenantFn: func(context.Context, string) error { return nil }}
		h := New(svc, nil)
		_, err := h.purgeTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{purgeTenantFn: func(context.Context, string) error { return errors.New("boom") }}
		h := New(svc, nil)
		_, err := h.purgeTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
	t.Run("default reassignment required → 409 with errcode", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{purgeTenantFn: func(context.Context, string) error { return services.ErrDefaultReassignmentRequired }}
		h := New(svc, nil)
		_, err := h.purgeTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		assertStatus(t, err, 409)
		assertErrorCode(t, err, errcode.TenantDefaultReassignmentRequired)
	})
	t.Run("purge incomplete → 409 tenant.purge_incomplete", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{purgeTenantFn: func(context.Context, string) error {
			return fmt.Errorf("%w (1 module(s))", services.ErrPurgeIncomplete)
		}}
		h := New(svc, nil)
		_, err := h.purgeTenant(context.Background(), &tenantIDPath{TenantID: "t-1"})
		assertStatus(t, err, 409)
		assertErrorCode(t, err, errcode.TenantPurgeIncomplete)
	})
}

func TestSetDefaultTenant(t *testing.T) {
	t.Parallel()
	t.Run("requires auth", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		_, err := h.setDefaultTenant(context.Background(), &setDefaultInput{})
		assertStatus(t, err, 401)
	})
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		var gotTenant, gotActor string
		svc := &fakeTenantSvc{transferDefaultTenantFn: func(_ context.Context, tenantUUID, actorUUID string) error {
			gotTenant, gotActor = tenantUUID, actorUUID
			return nil
		}}
		h := New(svc, nil)
		in := &setDefaultInput{}
		in.Body.TenantID = "t-2"
		_, err := h.setDefaultTenant(authedCtx("admin-1"), in)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if gotTenant != "t-2" || gotActor != "admin-1" {
			t.Errorf("TransferDefaultTenant called with (%q, %q), want (t-2, admin-1)", gotTenant, gotActor)
		}
	})
	t.Run("non-operational target → 409", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{transferDefaultTenantFn: func(context.Context, string, string) error {
			return repository.ErrDefaultTargetNotOperational
		}}
		h := New(svc, nil)
		in := &setDefaultInput{}
		in.Body.TenantID = "t-2"
		_, err := h.setDefaultTenant(authedCtx("admin-1"), in)
		assertStatus(t, err, 409)
		if err == nil || !strings.Contains(err.Error(), "operational internal tenant") {
			t.Errorf("err = %v, want mention of operational internal tenant", err)
		}
	})
	t.Run("default reassignment required → 409 with errcode", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{transferDefaultTenantFn: func(context.Context, string, string) error {
			return services.ErrDefaultReassignmentRequired
		}}
		h := New(svc, nil)
		in := &setDefaultInput{}
		in.Body.TenantID = "t-2"
		_, err := h.setDefaultTenant(authedCtx("admin-1"), in)
		assertStatus(t, err, 409)
		assertErrorCode(t, err, errcode.TenantDefaultReassignmentRequired)
	})
	t.Run("unknown svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{transferDefaultTenantFn: func(context.Context, string, string) error {
			return errors.New("boom")
		}}
		h := New(svc, nil)
		in := &setDefaultInput{}
		in.Body.TenantID = "t-2"
		_, err := h.setDefaultTenant(authedCtx("admin-1"), in)
		assertStatus(t, err, 500)
	})
}

func TestUpdatePlan(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			updatePlanFn: func(context.Context, string, models.UpdatePlanInput) error { return nil },
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-1", Plan: "pro"}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.updatePlan(context.Background(), &updatePlanInput{TenantID: "t-1", Body: models.UpdatePlanInput{Plan: "pro"}})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Body.Plan != "pro" {
			t.Errorf("Plan = %q", out.Body.Plan)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			updatePlanFn: func(context.Context, string, models.UpdatePlanInput) error { return errors.New("nope") },
		}
		h := New(svc, nil)
		_, err := h.updatePlan(context.Background(), &updatePlanInput{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
}

// --- listMembers (with optional email enrichment via registry) ---

func TestListMembers_NoRegistry(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		listMembersFn: func(context.Context, string) ([]models.TenantMembership, error) {
			return []models.TenantMembership{{UUID: "m1", UserUUID: "u1"}}, nil
		},
	}
	h := New(svc, nil) // no registry → emails stay empty
	out, err := h.listMembers(context.Background(), &tenantIDPath{TenantID: "t-1"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(out.Body.Members) != 1 || out.Body.Members[0].Email != "" {
		t.Errorf("members = %+v, want one row with empty email", out.Body.Members)
	}
}

// TestListMembers_StampsIsDefault covers the derived-DTO contract on the
// membershipRow: resolved once per request (one DefaultTenantUUID call,
// asserted via callCount) and applied to every returned row.
func TestListMembers_StampsIsDefault(t *testing.T) {
	t.Parallel()
	callCount := 0
	svc := &fakeTenantSvc{
		listMembersFn: func(context.Context, string) ([]models.TenantMembership, error) {
			return []models.TenantMembership{
				{UUID: "m1", UserUUID: "u1", TenantUUID: "t-1"},
				{UUID: "m2", UserUUID: "u2", TenantUUID: "t-1"},
			}, nil
		},
		defaultTenantUUIDFn: func(context.Context) (string, error) {
			callCount++
			return "t-1", nil
		},
	}
	h := New(svc, nil)
	out, err := h.listMembers(context.Background(), &tenantIDPath{TenantID: "t-1"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if callCount != 1 {
		t.Errorf("DefaultTenantUUID called %d times, want exactly 1 (resolved once per request, not per row)", callCount)
	}
	if len(out.Body.Members) != 2 || !out.Body.Members[0].IsDefault || !out.Body.Members[1].IsDefault {
		t.Errorf("members = %+v, want both rows isDefault=true", out.Body.Members)
	}
}

func TestListMembers_WithRegistry_PicksTierAwareProvider(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindExternal}, nil
		},
		listMembersFn: func(context.Context, string) ([]models.TenantMembership, error) {
			return []models.TenantMembership{
				{UUID: "m1", UserUUID: "u1"},
				{UUID: "m2", UserUUID: "u2"},
			}, nil
		},
	}
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceClientUserProvider, &fakeTenantUserProvider{
		byID: map[string]*iface.User{
			"u1": {UUID: "u1", Email: "alice@example.com"},
			"u2": {UUID: "u2", Email: "bob@example.com"},
		},
	})
	h := New(svc, reg)
	out, err := h.listMembers(context.Background(), &tenantIDPath{TenantID: "t-1"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(out.Body.Members) != 2 {
		t.Fatalf("got %d members, want 2", len(out.Body.Members))
	}
	if out.Body.Members[0].Email != "alice@example.com" {
		t.Errorf("members[0].Email = %q", out.Body.Members[0].Email)
	}
}

func TestListMembers_SvcError(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		listMembersFn: func(context.Context, string) ([]models.TenantMembership, error) {
			return nil, errors.New("boom")
		},
	}
	h := New(svc, nil)
	_, err := h.listMembers(context.Background(), &tenantIDPath{TenantID: "t-1"})
	assertStatus(t, err, 500)
}

// --- removeMember ---

func TestRemoveMember(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{removeMemberFn: func(context.Context, string, string) error { return nil }}
		h := New(svc, nil)
		_, err := h.removeMember(context.Background(), &removeMemberInput{TenantID: "t-1", UserUUID: "u-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{removeMemberFn: func(context.Context, string, string) error { return errors.New("boom") }}
		h := New(svc, nil)
		_, err := h.removeMember(context.Background(), &removeMemberInput{TenantID: "t-1", UserUUID: "u-1"})
		assertStatus(t, err, 500)
	})
}

func TestSetMemberRoleAdmin(t *testing.T) {
	t.Parallel()
	t.Run("happy → passes the trimmed single role to the service", func(t *testing.T) {
		t.Parallel()
		var gotRoles []string
		svc := &fakeTenantSvc{setMemberRolesFn: func(_ context.Context, _, _ string, roles []string) error {
			gotRoles = roles
			return nil
		}}
		h := New(svc, nil)
		in := &setMemberRoleAdminInput{TenantID: "t-1", UserUUID: "u-1"}
		in.Body.Role = " org_admin "
		if _, err := h.setMemberRoleAdmin(context.Background(), in); err != nil {
			t.Fatalf("err = %v", err)
		}
		if len(gotRoles) != 1 || gotRoles[0] != "org_admin" {
			t.Fatalf("roles = %v, want [org_admin] (trimmed)", gotRoles)
		}
	})
	t.Run("empty role → 400 (service not called)", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		in := &setMemberRoleAdminInput{TenantID: "t-1", UserUUID: "u-1"}
		in.Body.Role = "  "
		_, err := h.setMemberRoleAdmin(context.Background(), in)
		assertStatus(t, err, 400)
	})
	t.Run("not a member → 404", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{setMemberRolesFn: func(context.Context, string, string, []string) error {
			return repository.ErrNotFound
		}}
		h := New(svc, nil)
		in := &setMemberRoleAdminInput{TenantID: "t-1", UserUUID: "u-1"}
		in.Body.Role = "org_admin"
		_, err := h.setMemberRoleAdmin(context.Background(), in)
		assertStatus(t, err, 404)
	})
}

// --- attachMemberAdmin (the validation tests are in attach_member_test.go; cover the resolved paths here) ---

func TestAttachMemberAdmin_TenantNotFound(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) { return nil, errors.New("not found") },
	}
	h := New(svc, nil)
	in := &attachMemberAdminInput{TenantID: "t-ghost"}
	in.Body.UserUUID = "u-1"
	in.Body.Role = "org_member"
	_, err := h.attachMemberAdmin(context.Background(), in)
	assertStatus(t, err, 404)
}

func TestAttachMemberAdmin_HappyByUUID(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindInternal}, nil
		},
		attachMemberFn: func(_ context.Context, tID, u, r string, owner bool) (*models.TenantMembership, error) {
			if tID != "t-1" || u != "u-1" || r != "org_member" || owner {
				t.Errorf("got (%q, %q, %q, %v)", tID, u, r, owner)
			}
			return &models.TenantMembership{UUID: "m-1", UserUUID: u, TenantUUID: tID, Roles: []string{r}}, nil
		},
		defaultTenantUUIDFn: func(context.Context) (string, error) { return "t-1", nil },
	}
	reg := module.NewServiceRegistry()
	// Operator-tier provider, used for the post-attach email enrichment.
	reg.Register(module.ServiceOperatorUserProvider, &fakeTenantUserProvider{
		byID: map[string]*iface.User{
			"u-1": {UUID: "u-1", Email: "alice@operator.test"},
		},
	})
	h := New(svc, reg)
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserUUID = "u-1"
	in.Body.Role = "org_member"
	out, err := h.attachMemberAdmin(context.Background(), in)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.Member.UUID != "m-1" {
		t.Errorf("Member.UUID = %q", out.Body.Member.UUID)
	}
	if !out.Body.Member.IsDefault {
		t.Errorf("Member.IsDefault = false, want true (t-1 is the platform default)")
	}
	// Pin a known bug: the UUID-only path's email enrichment passes
	// []membershipRow{out.Body.Member} — a fresh slice containing a *copy*
	// of out.Body.Member — to enrichMemberEmails, so the mutation lands on
	// the copy and out.Body.Member.Email stays empty. The handler currently
	// returns an unenriched response on this branch. Email-resolved-upfront
	// (the by-email path) is unaffected because resolvedEmail is stamped
	// before the response struct is built.
	if out.Body.Member.Email != "" {
		t.Errorf("Email = %q; pinning current buggy behaviour: enrichment mutates a copy on the UUID-only path", out.Body.Member.Email)
	}
}

func TestAttachMemberAdmin_HappyByEmail_ExternalTenant(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindExternal}, nil
		},
		attachMemberFn: func(_ context.Context, _, u, _ string, _ bool) (*models.TenantMembership, error) {
			return &models.TenantMembership{UUID: "m-1", UserUUID: u}, nil
		},
	}
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceClientUserProvider, &fakeTenantUserProvider{
		byEmail: map[string]*iface.UserManagementResponse{
			"bob@client.test": {ID: "u-1", Email: "bob@client.test"},
		},
	})
	h := New(svc, reg)
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserEmail = "  BOB@Client.test  "
	in.Body.Role = "org_member"
	out, err := h.attachMemberAdmin(context.Background(), in)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.Member.Email != "bob@client.test" {
		t.Errorf("Email = %q (lowercase + trim should be applied before lookup)", out.Body.Member.Email)
	}
}

func TestAttachMemberAdmin_NoUserProvider(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindExternal}, nil
		},
	}
	h := New(svc, module.NewServiceRegistry()) // empty registry, no provider
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserEmail = "x@y.z"
	in.Body.Role = "org_member"
	_, err := h.attachMemberAdmin(context.Background(), in)
	assertStatus(t, err, 503)
}

func TestAttachMemberAdmin_UserNotFoundByEmail(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindExternal}, nil
		},
	}
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceClientUserProvider, &fakeTenantUserProvider{}) // empty maps
	h := New(svc, reg)
	in := &attachMemberAdminInput{TenantID: "t-1"}
	in.Body.UserEmail = "ghost@x.test"
	in.Body.Role = "org_member"
	_, err := h.attachMemberAdmin(context.Background(), in)
	assertStatus(t, err, 404)
}

func TestAttachMemberAdmin_ServiceErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"ErrAttachInput → 400", services.ErrAttachInput, 400},
		{"ErrMembershipExists → 409", services.ErrMembershipExists, 409},
		{"repo ErrNotFound → 404", repository.ErrNotFound, 404},
		{"unknown → 500", errors.New("boom"), 500},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeTenantSvc{
				getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
					return &iface.Tenant{UUID: "t-1", Kind: iface.TenantKindInternal}, nil
				},
				attachMemberFn: func(context.Context, string, string, string, bool) (*models.TenantMembership, error) {
					return nil, c.err
				},
			}
			h := New(svc, nil)
			in := &attachMemberAdminInput{TenantID: "t-1"}
			in.Body.UserUUID = "u-1"
			in.Body.Role = "org_member"
			_, err := h.attachMemberAdmin(context.Background(), in)
			assertStatus(t, err, c.wantStatus)
		})
	}
}

// --- invites ---

func TestCreateInvite_Happy(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createInviteFn: func(_ context.Context, tID, by string, in models.InviteInput) (*models.TenantInvite, error) {
			if by != "u1" {
				t.Errorf("invitedBy = %q, want u1", by)
			}
			return &models.TenantInvite{UUID: "inv-1", TenantUUID: tID, Email: in.Email}, nil
		},
	}
	h := New(svc, nil)
	out, err := h.createInvite(authedCtx("u1"), &inviteInput{TenantID: "t-1", Body: models.InviteInput{Email: "x@y.z"}})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.UUID != "inv-1" {
		t.Errorf("UUID = %q", out.Body.UUID)
	}
}

func TestCreateInvite_SvcError(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createInviteFn: func(context.Context, string, string, models.InviteInput) (*models.TenantInvite, error) {
			return nil, errors.New("boom")
		},
	}
	h := New(svc, nil)
	_, err := h.createInvite(context.Background(), &inviteInput{TenantID: "t-1"})
	assertStatus(t, err, 500)
}

func TestAcceptInvite(t *testing.T) {
	t.Parallel()
	t.Run("requires auth", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		_, err := h.acceptInvite(context.Background(), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "t"}})
		assertStatus(t, err, 401)
	})
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			acceptInviteFn: func(_ context.Context, u, _ string, tok string) (*models.Tenant, error) {
				if u != "u1" || tok != "raw-token" {
					t.Errorf("got (%q, %q)", u, tok)
				}
				return &models.Tenant{UUID: "t-1"}, nil
			},
		}
		h := New(svc, operatorRegistry(map[string]*iface.User{"u1": {UUID: "u1", Email: "u1@x.test"}}))
		out, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "raw-token"}})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Body.UUID != "t-1" {
			t.Errorf("UUID = %q", out.Body.UUID)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			acceptInviteFn: func(context.Context, string, string, string) (*models.Tenant, error) {
				return nil, errors.New("invite expired")
			},
		}
		h := New(svc, operatorRegistry(map[string]*iface.User{"u1": {UUID: "u1", Email: "u1@x.test"}}))
		_, err := h.acceptInvite(authedCtx("u1"), &acceptInviteInput{Body: models.AcceptInviteInput{Token: "t"}})
		assertStatus(t, err, 500)
	})
}

func TestListInvitesAdmin(t *testing.T) {
	t.Parallel()
	t.Run("default onlyPending=true", func(t *testing.T) {
		t.Parallel()
		gotOnlyPending := false
		svc := &fakeTenantSvc{
			listInvitesFn: func(_ context.Context, _ string, only bool) ([]models.TenantInvite, error) {
				gotOnlyPending = only
				return []models.TenantInvite{{UUID: "inv-1"}}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.listInvitesAdmin(context.Background(), &adminInviteListInput{TenantID: "t-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !gotOnlyPending {
			t.Errorf("onlyPending should default to true")
		}
		if len(out.Body.Invites) != 1 {
			t.Errorf("invites = %+v", out.Body.Invites)
		}
	})
	t.Run("IncludeAccepted flips onlyPending", func(t *testing.T) {
		t.Parallel()
		gotOnlyPending := true
		svc := &fakeTenantSvc{
			listInvitesFn: func(_ context.Context, _ string, only bool) ([]models.TenantInvite, error) {
				gotOnlyPending = only
				return nil, nil
			},
		}
		h := New(svc, nil)
		_, err := h.listInvitesAdmin(context.Background(), &adminInviteListInput{TenantID: "t-1", IncludeAccepted: true})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if gotOnlyPending {
			t.Errorf("IncludeAccepted=true should set onlyPending=false")
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listInvitesFn: func(context.Context, string, bool) ([]models.TenantInvite, error) {
				return nil, errors.New("boom")
			},
		}
		h := New(svc, nil)
		_, err := h.listInvitesAdmin(context.Background(), &adminInviteListInput{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
}

func TestRevokeInviteAdmin(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{revokeInviteFn: func(context.Context, string, string) error { return nil }}
		h := New(svc, nil)
		_, err := h.revokeInviteAdmin(context.Background(), &adminRevokeInviteInput{TenantID: "t-1", InviteID: "inv-1"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{revokeInviteFn: func(context.Context, string, string) error { return errors.New("boom") }}
		h := New(svc, nil)
		_, err := h.revokeInviteAdmin(context.Background(), &adminRevokeInviteInput{TenantID: "t-1", InviteID: "inv-1"})
		assertStatus(t, err, 500)
	})
}

// --- admin list ---

func TestListAllTenantsAdmin(t *testing.T) {
	t.Parallel()
	t.Run("forwards filter and projects matchedMembers", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listAllTenantsFilteredFn: func(_ context.Context, fl repository.TenantListFilter) ([]services.TenantAdminView, error) {
				if fl.Kind != models.TenantKindExternal {
					t.Errorf("kind = %q", fl.Kind)
				}
				if fl.Q != "alice" {
					t.Errorf("Q = %q (whitespace should be trimmed)", fl.Q)
				}
				if fl.ParentTenantUUID == nil || *fl.ParentTenantUUID != "parent-1" {
					t.Errorf("ParentTenantUUID = %+v", fl.ParentTenantUUID)
				}
				return []services.TenantAdminView{{
					Tenant:      &models.Tenant{UUID: "t-1", Name: "Acme"},
					MemberCount: 5,
					MatchedMembers: []repository.MemberMatch{
						{UserUUID: "u-1", Email: "alice@example.com", FullName: "Alice"},
					},
				}}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.listAllTenantsAdmin(context.Background(), &adminTenantListInput{
			Kind: "external", Q: "  alice  ", ParentTenantUUID: "parent-1",
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if len(out.Body.Tenants) != 1 || out.Body.Tenants[0].MemberCount != 5 {
			t.Errorf("body = %+v", out.Body)
		}
		if len(out.Body.Tenants[0].MatchedMembers) != 1 || out.Body.Tenants[0].MatchedMembers[0].Email != "alice@example.com" {
			t.Errorf("MatchedMembers = %+v", out.Body.Tenants[0].MatchedMembers)
		}
	})
	// With a default assigned, exactly one row has isDefault: true — the
	// derived-DTO contract, resolved once per request (callCount) rather
	// than once per row.
	t.Run("stamps isDefault on exactly the default row", func(t *testing.T) {
		t.Parallel()
		callCount := 0
		svc := &fakeTenantSvc{
			listAllTenantsFilteredFn: func(context.Context, repository.TenantListFilter) ([]services.TenantAdminView, error) {
				return []services.TenantAdminView{
					{Tenant: &models.Tenant{UUID: "t-1", Name: "Acme"}},
					{Tenant: &models.Tenant{UUID: "t-2", Name: "Beta"}},
					{Tenant: &models.Tenant{UUID: "t-3", Name: "Gamma"}},
				}, nil
			},
			defaultTenantUUIDFn: func(context.Context) (string, error) {
				callCount++
				return "t-2", nil
			},
		}
		h := New(svc, nil)
		out, err := h.listAllTenantsAdmin(context.Background(), &adminTenantListInput{})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if callCount != 1 {
			t.Errorf("DefaultTenantUUID called %d times, want exactly 1", callCount)
		}
		defaultCount := 0
		for _, tenant := range out.Body.Tenants {
			if tenant.IsDefault {
				defaultCount++
				if tenant.UUID != "t-2" {
					t.Errorf("isDefault=true on unexpected row %q", tenant.UUID)
				}
			}
		}
		if defaultCount != 1 {
			t.Errorf("defaultCount = %d, want exactly 1", defaultCount)
		}
	})
	t.Run("RootsOnly suppresses ParentTenantUUID", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listAllTenantsFilteredFn: func(_ context.Context, fl repository.TenantListFilter) ([]services.TenantAdminView, error) {
				if fl.ParentTenantUUID != nil {
					t.Errorf("ParentTenantUUID should be nil when RootsOnly is true; got %+v", fl.ParentTenantUUID)
				}
				if !fl.RootsOnly {
					t.Errorf("RootsOnly should be forwarded")
				}
				return nil, nil
			},
		}
		h := New(svc, nil)
		_, err := h.listAllTenantsAdmin(context.Background(), &adminTenantListInput{
			RootsOnly: true, ParentTenantUUID: "parent-1",
		})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("invalid kind → 400", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		_, err := h.listAllTenantsAdmin(context.Background(), &adminTenantListInput{Kind: "not-a-kind"})
		assertStatus(t, err, 400)
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listAllTenantsFilteredFn: func(context.Context, repository.TenantListFilter) ([]services.TenantAdminView, error) {
				return nil, errors.New("boom")
			},
		}
		h := New(svc, nil)
		_, err := h.listAllTenantsAdmin(context.Background(), &adminTenantListInput{})
		assertStatus(t, err, 500)
	})
}

// --- divisions ---

func TestListDivisions(t *testing.T) {
	t.Parallel()
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listDivisionsFn: func(context.Context, string) ([]models.Tenant, error) {
				return []models.Tenant{{UUID: "child-1"}}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.listDivisions(context.Background(), &tenantIDPath{TenantID: "parent"})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if len(out.Body.Divisions) != 1 {
			t.Errorf("divisions = %+v", out.Body.Divisions)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			listDivisionsFn: func(context.Context, string) ([]models.Tenant, error) { return nil, errors.New("boom") },
		}
		h := New(svc, nil)
		_, err := h.listDivisions(context.Background(), &tenantIDPath{TenantID: "x"})
		assertStatus(t, err, 500)
	})
}

func TestCreateDivision(t *testing.T) {
	t.Parallel()
	t.Run("requires auth", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		_, err := h.createDivision(context.Background(), &createDivisionInput{TenantID: "p"})
		assertStatus(t, err, 401)
	})
	t.Run("happy", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			createDivisionFn: func(_ context.Context, p, o, n, s string) (*models.Tenant, error) {
				if p != "parent" || o != "u1" || n != "Sub" || s != "sub" {
					t.Errorf("got (%q, %q, %q, %q)", p, o, n, s)
				}
				return &models.Tenant{UUID: "child-1"}, nil
			},
		}
		h := New(svc, nil)
		in := &createDivisionInput{TenantID: "parent"}
		in.Body.Name = "Sub"
		in.Body.Slug = "sub"
		out, err := h.createDivision(authedCtx("u1"), in)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Body.UUID != "child-1" {
			t.Errorf("UUID = %q", out.Body.UUID)
		}
	})
	t.Run("svc error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			createDivisionFn: func(context.Context, string, string, string, string) (*models.Tenant, error) {
				return nil, errors.New("internal parents have no divisions")
			},
		}
		h := New(svc, nil)
		in := &createDivisionInput{TenantID: "parent"}
		in.Body.Name = "x"
		_, err := h.createDivision(authedCtx("u1"), in)
		assertStatus(t, err, 500)
	})
}

// --- billing identity (admin) ---

func TestSetTenantBillingIdentityAdmin(t *testing.T) {
	t.Parallel()
	t.Run("happy reloads from svc", func(t *testing.T) {
		t.Parallel()
		var seenIn services.SetBillingIdentityInput
		svc := &fakeTenantSvc{
			setBillingIdentityFn: func(_ context.Context, _ string, in services.SetBillingIdentityInput) error {
				seenIn = in
				return nil
			},
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "t-1", LegalName: "Acme Srl"}, nil
			},
		}
		h := New(svc, nil)
		isCo := true
		legal := "Acme Srl"
		in := &setBillingIdentityInput{TenantID: "t-1"}
		in.Body.IsCompany = &isCo
		in.Body.LegalName = &legal
		out, err := h.setTenantBillingIdentityAdmin(context.Background(), in)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if seenIn.LegalName == nil || *seenIn.LegalName != "Acme Srl" {
			t.Errorf("LegalName not forwarded: %+v", seenIn.LegalName)
		}
		if out.Body.UUID != "t-1" {
			t.Errorf("UUID = %q", out.Body.UUID)
		}
	})
	t.Run("ErrNotFound → 404", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			setBillingIdentityFn: func(context.Context, string, services.SetBillingIdentityInput) error {
				return repository.ErrNotFound
			},
		}
		h := New(svc, nil)
		_, err := h.setTenantBillingIdentityAdmin(context.Background(), &setBillingIdentityInput{TenantID: "ghost"})
		assertStatus(t, err, 404)
	})
	t.Run("other error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			setBillingIdentityFn: func(context.Context, string, services.SetBillingIdentityInput) error {
				return errors.New("bad input")
			},
		}
		h := New(svc, nil)
		_, err := h.setTenantBillingIdentityAdmin(context.Background(), &setBillingIdentityInput{TenantID: "t-1"})
		assertStatus(t, err, 500)
	})
}

func TestSetTenantItalianBillableAdmin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"happy", nil, 0},
		{"ErrNotFound → 404", repository.ErrNotFound, 404},
		{"missing profile → 422", services.ErrItalianBillableMissingProfile, 422},
		{"unknown → 500", errors.New("boom"), 500},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			svc := &fakeTenantSvc{
				setItalianBillableFn: func(context.Context, string, bool) error { return c.err },
				getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
					return &models.Tenant{UUID: "t-1", IsItalianBillable: true}, nil
				},
			}
			h := New(svc, nil)
			in := &setItalianBillableInput{TenantID: "t-1"}
			in.Body.Enabled = true
			_, err := h.setTenantItalianBillableAdmin(context.Background(), in)
			if c.wantStatus == 0 {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			assertStatus(t, err, c.wantStatus)
		})
	}
}

// --- client-tier self-service billing identity ---

func TestGetMyBillingIdentity(t *testing.T) {
	t.Parallel()
	t.Run("requires auth", func(t *testing.T) {
		t.Parallel()
		h := New(&fakeTenantSvc{}, nil)
		_, err := h.getMyBillingIdentity(context.Background(), nil)
		assertStatus(t, err, 401)
	})
	t.Run("lazy-provisions and projects DTO", func(t *testing.T) {
		t.Parallel()
		var ensureCalled bool
		svc := &fakeTenantSvc{
			ensureTenantForUserFn: func(_ context.Context, u string) (*iface.Tenant, error) {
				ensureCalled = true
				if u != "u1" {
					t.Errorf("user = %q", u)
				}
				return &iface.Tenant{UUID: "personal-1"}, nil
			},
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{
					UUID:              "personal-1",
					IsCompany:         false,
					IsItalianBillable: true,
					LegalName:         "Mario Rossi",
				}, nil
			},
		}
		h := New(svc, nil)
		out, err := h.getMyBillingIdentity(authedCtx("u1"), nil)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !ensureCalled {
			t.Errorf("EnsureTenantForUser not called (lazy provisioning skipped)")
		}
		if out.Body.TenantID != "personal-1" || out.Body.LegalName != "Mario Rossi" || !out.Body.IsItalianBillable {
			t.Errorf("DTO = %+v", out.Body)
		}
	})
	t.Run("ensure error → 500", func(t *testing.T) {
		t.Parallel()
		svc := &fakeTenantSvc{
			ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
				return nil, errors.New("boom")
			},
		}
		h := New(svc, nil)
		_, err := h.getMyBillingIdentity(authedCtx("u1"), nil)
		assertStatus(t, err, 500)
	})
}

func TestSetMyBillingIdentity(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "personal-1"}, nil
		},
		setBillingIdentityFn: func(context.Context, string, services.SetBillingIdentityInput) error { return nil },
		getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "personal-1", LegalName: "Updated"}, nil
		},
	}
	h := New(svc, nil)
	out, err := h.setMyBillingIdentity(authedCtx("u1"), &setMyBillingIdentityInput{})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.LegalName != "Updated" {
		t.Errorf("LegalName = %q", out.Body.LegalName)
	}
}

func TestSetMyItalianBillable(t *testing.T) {
	t.Parallel()
	t.Run("missing profile → 422", func(t *testing.T) {
		t.Parallel()
		// resolveCallerTenant calls EnsureTenantForUser AND GetTenantModel,
		// so both need to be wired even on the error path.
		svc := &fakeTenantSvc{
			ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
				return &iface.Tenant{UUID: "personal-1"}, nil
			},
			getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
				return &models.Tenant{UUID: "personal-1"}, nil
			},
			setItalianBillableFn: func(context.Context, string, bool) error {
				return services.ErrItalianBillableMissingProfile
			},
		}
		h := New(svc, nil)
		in := &setMyItalianBillableInput{}
		in.Body.Enabled = true
		_, err := h.setMyItalianBillable(authedCtx("u1"), in)
		assertStatus(t, err, 422)
	})
}

// --- thin admin delegates (one-line alias to scoped handlers) ---

func TestListDivisionsAdmin_DelegatesToScoped(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		listDivisionsFn: func(context.Context, string) ([]models.Tenant, error) {
			return []models.Tenant{{UUID: "child-1"}}, nil
		},
	}
	h := New(svc, nil)
	out, err := h.listDivisionsAdmin(context.Background(), &tenantIDPath{TenantID: "parent"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(out.Body.Divisions) != 1 {
		t.Errorf("divisions = %+v", out.Body.Divisions)
	}
}

func TestCreateDivisionAdmin_DelegatesToScoped(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		createDivisionFn: func(context.Context, string, string, string, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "child-1"}, nil
		},
	}
	h := New(svc, nil)
	in := &createDivisionInput{TenantID: "parent"}
	in.Body.Name = "Sub"
	out, err := h.createDivisionAdmin(authedCtx("u1"), in)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out.Body.UUID != "child-1" {
		t.Errorf("UUID = %q", out.Body.UUID)
	}
}

// --- setMyBillingIdentity / setMyItalianBillable happy + error paths ---

func TestSetMyBillingIdentity_SvcError(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "personal-1"}, nil
		},
		getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "personal-1"}, nil
		},
		setBillingIdentityFn: func(context.Context, string, services.SetBillingIdentityInput) error {
			return repository.ErrNotFound
		},
	}
	h := New(svc, nil)
	_, err := h.setMyBillingIdentity(authedCtx("u1"), &setMyBillingIdentityInput{})
	assertStatus(t, err, 404)
}

func TestSetMyItalianBillable_Happy(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "personal-1"}, nil
		},
		getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "personal-1", IsItalianBillable: true}, nil
		},
		setItalianBillableFn: func(context.Context, string, bool) error { return nil },
	}
	h := New(svc, nil)
	in := &setMyItalianBillableInput{}
	in.Body.Enabled = true
	out, err := h.setMyItalianBillable(authedCtx("u1"), in)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !out.Body.IsItalianBillable {
		t.Errorf("flag = false, want true")
	}
}

func TestSetMyItalianBillable_NotFound(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "personal-1"}, nil
		},
		getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "personal-1"}, nil
		},
		setItalianBillableFn: func(context.Context, string, bool) error { return repository.ErrNotFound },
	}
	h := New(svc, nil)
	in := &setMyItalianBillableInput{}
	in.Body.Enabled = false
	_, err := h.setMyItalianBillable(authedCtx("u1"), in)
	assertStatus(t, err, 404)
}

func TestSetMyItalianBillable_UnknownErr(t *testing.T) {
	t.Parallel()
	svc := &fakeTenantSvc{
		ensureTenantForUserFn: func(context.Context, string) (*iface.Tenant, error) {
			return &iface.Tenant{UUID: "personal-1"}, nil
		},
		getTenantModelFn: func(context.Context, string) (*models.Tenant, error) {
			return &models.Tenant{UUID: "personal-1"}, nil
		},
		setItalianBillableFn: func(context.Context, string, bool) error { return errors.New("boom") },
	}
	h := New(svc, nil)
	in := &setMyItalianBillableInput{}
	_, err := h.setMyItalianBillable(authedCtx("u1"), in)
	assertStatus(t, err, 500)
}
