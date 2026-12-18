package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
	"github.com/orkestra/backend/internal/core/tenant/services"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// tenantSvc is the consumer-side view of *services.Service that the
// handler depends on. Defined here (not in services/) so the handler
// owns its narrow surface and tests can fake it without round-tripping
// through Mongo. *services.Service satisfies this via structural
// typing — the constructor still accepts the concrete pointer that
// module.go threads through.
type tenantSvc interface {
	GetTenant(ctx context.Context, tenantUUID string) (*iface.Tenant, error)
	GetTenantModel(ctx context.Context, tenantUUID string) (*models.Tenant, error)
	ListUserMemberships(ctx context.Context, userUUID string) ([]iface.TenantMembership, error)
	CreateTenant(ctx context.Context, ownerUUID string, input models.CreateTenantInput) (*models.Tenant, error)
	UpdateTenant(ctx context.Context, tenantUUID string, input models.UpdateTenantInput) error
	DeleteTenant(ctx context.Context, tenantUUID string) error
	PurgeTenant(ctx context.Context, tenantUUID string) error
	UpdatePlan(ctx context.Context, tenantUUID string, input models.UpdatePlanInput) error
	ListMembers(ctx context.Context, tenantUUID string) ([]models.TenantMembership, error)
	RemoveMember(ctx context.Context, tenantUUID, userUUID string) error
	AttachMember(ctx context.Context, tenantUUID, userUUID, roleName string, isOwner bool) (*models.TenantMembership, error)
	SetMemberRoles(ctx context.Context, tenantUUID, userUUID string, roles []string) error
	CreateInvite(ctx context.Context, tenantUUID, invitedBy string, input models.InviteInput) (*models.TenantInvite, error)
	ListInvites(ctx context.Context, tenantUUID string, onlyPending bool) ([]models.TenantInvite, error)
	RevokeInvite(ctx context.Context, tenantUUID, inviteUUID string) error
	AcceptInvite(ctx context.Context, userUUID, userEmail, token string) (*models.Tenant, error)
	ListAllTenantsFiltered(ctx context.Context, filter repository.TenantListFilter) ([]services.TenantAdminView, error)
	ListDivisions(ctx context.Context, parentUUID string) ([]models.Tenant, error)
	CreateDivision(ctx context.Context, parentUUID, ownerUUID, name, slug string) (*models.Tenant, error)
	SetBillingIdentity(ctx context.Context, tenantUUID string, in services.SetBillingIdentityInput) error
	SetItalianBillable(ctx context.Context, tenantUUID string, on bool) error
	EnsureTenantForUser(ctx context.Context, userUUID string) (*iface.Tenant, error)
	ProvisioningMode(ctx context.Context, kind models.TenantKind) string
	CountProvisioningSlotsByKind(ctx context.Context, kind models.TenantKind) (int64, error)
	// DefaultTenantUUID and TransferDefaultTenant back the platform default
	// tenant surface: derived isDefault stamping on the admin/membership DTOs
	// (DefaultTenantUUID) and the admin transfer route (TransferDefaultTenant).
	// See services/service.go's "Platform default tenant" section.
	DefaultTenantUUID(ctx context.Context) (string, error)
	TransferDefaultTenant(ctx context.Context, tenantUUID, actorUUID string) error
	// PrimaryOwnerUUID backs the primary-owner guard on the member route.
	PrimaryOwnerUUID(ctx context.Context, tenantUUID string) (string, error)
	// CanRemoveMember backs the cascade guard on the member route: whether
	// the actor could grant every tenant role the target holds.
	CanRemoveMember(ctx context.Context, actor, tenantUUID, targetUUID string) (bool, error)
	// AuditLifecycleDenied records an archive or a plan change of an
	// internal tenant refused by the member route.
	AuditLifecycleDenied(ctx context.Context, tenantUUID, action, code string)
	// AuditMemberRemovalDenied records a removal the member route refused
	// (denied row of tenant.membership.removed with the error code).
	AuditMemberRemovalDenied(ctx context.Context, tenantUUID, userUUID, code string)
}

type Handler struct {
	svc tenantSvc
	// registry is used at request time to resolve the optional aggregator
	// providers (subscriptions, payments). Looked up lazily because those
	// addons init after core/tenant; capturing the typed interfaces at
	// boot would freeze them as nil.
	registry *module.ServiceRegistry
}

// tenantInternalError logs an unclassified service failure and returns a
// stable client-facing detail. Service errors often carry driver and
// infrastructure context, so they are diagnostic data rather than a request
// validation contract.
func tenantInternalError(ctx context.Context, operation string, err error) error {
	slog.ErrorContext(ctx, "tenant operation failed", "operation", operation, "error", err)
	return huma.Error500InternalServerError("Unable to " + operation + ". The failure has been logged.")
}

// roleNotGrantableError answers an invite whose role carries permissions the
// inviter does not hold (services.ErrRoleNotGrantable).
func roleNotGrantableError() error {
	return errcode.Forbidden(errcode.TenantRoleNotGrantable,
		"The inviter cannot grant this role: it carries permissions the inviter does not hold in this tenant, or it manages members and roles, which only the tenant owner hands out.")
}

// tenantRoleInvalidError is the shared answer when a membership write names
// something that is not an assignable tenant role (services.ErrTenantRoleInvalid).
func tenantRoleInvalidError() error {
	return errcode.UnprocessableEntity(errcode.TenantRoleInvalid,
		"The role must be one active tenant role (org_owner, org_admin, org_member, org_viewer, org_billing); platform roles and free text are not accepted.")
}

// New wires a handler to the tenant service. The registry is optional;
// when nil the aggregator endpoints degrade to empty results. The svc
// parameter is the concrete *services.Service at boot — declared as an
// interface in tests to swap in a fake without touching Mongo.
func New(svc tenantSvc, registry *module.ServiceRegistry) *Handler {
	return &Handler{svc: svc, registry: registry}
}

// --- Request/response envelopes ---

type listMyTenantsOutput struct {
	Body struct {
		Memberships []memberDTO `json:"memberships"`
	}
}

type memberDTO struct {
	TenantID string   `json:"tenantId"`
	Name     string   `json:"name"`
	Slug     string   `json:"slug"`
	Plan     string   `json:"plan"`
	Kind     string   `json:"kind"`
	Roles    []string `json:"roles"`
	IsOwner  bool     `json:"isOwner"`
	// IsDefault reports whether TenantID is the platform default Tier-1
	// tenant. Derived at request time via tenantSvc.DefaultTenantUUID in
	// listMyTenants — never persisted. The operator console's tenant
	// switcher reads this off GET /v1/tenants so it can render/select the
	// platform default without a second request.
	IsDefault bool `json:"isDefault"`
}

type createTenantInput struct {
	Body models.CreateTenantInput
}

type tenantOutput struct {
	Body *models.Tenant
}

type tenantIDPath struct {
	TenantID string `path:"tenantId"`
}

type updateTenantInput struct {
	TenantID string `path:"tenantId"`
	Body     models.UpdateTenantInput
}

type updatePlanInput struct {
	TenantID string `path:"tenantId"`
	Body     models.UpdatePlanInput
}

type membershipRow struct {
	models.TenantMembership
	Email string `json:"email,omitempty"`
	// IsDefault reports whether this row's TenantUUID is the platform
	// default Tier-1 tenant. Derived at request time via
	// tenantSvc.DefaultTenantUUID — never persisted on the membership row.
	IsDefault bool `json:"isDefault"`
}

type membershipListOutput struct {
	Body struct {
		Members []membershipRow `json:"members"`
	}
}

type inviteInput struct {
	TenantID string `path:"tenantId"`
	Body     models.InviteInput
}

type inviteOutput struct {
	Body *models.TenantInvite
}

type acceptInviteInput struct {
	Body models.AcceptInviteInput
}

// --- Route registration ---

// RegisterGlobalRoutes registers routes that do not require a tenant context
// (listing your tenants, creating a new tenant, accepting an invite).
func (h *Handler) RegisterGlobalRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "list-my-tenants",
		Method:      http.MethodGet,
		Path:        "/v1/tenants",
		Summary:     "List tenants the current user belongs to",
		Tags:        []string{"Tenants"},
	}, h.listMyTenants)

	huma.Register(api, huma.Operation{
		OperationID: "create-tenant",
		Method:      http.MethodPost,
		Path:        "/v1/tenants",
		Summary:     "Create a new tenant (caller becomes the owner)",
		Tags:        []string{"Tenants"},
	}, h.createTenant)

	huma.Register(api, huma.Operation{
		OperationID: "accept-invite",
		Method:      http.MethodPost,
		Path:        "/v1/tenants/accept-invite",
		Summary:     "Accept a pending tenant invitation",
		Tags:        []string{"Tenants"},
	}, h.acceptInvite)
}

// RegisterScopedReadRoutes registers read-only per-tenant routes. Mounted
// behind the tenant.read permission (no MFA). Each handler additionally asserts
// the {tenantId} path matches the caller's resolved tenant (assertTenantScope).
func (h *Handler) RegisterScopedReadRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-tenant",
		Method:      http.MethodGet,
		Path:        "/v1/tenants/{tenantId}",
		Summary:     "Get a tenant by id",
		Tags:        []string{"Tenants"},
	}, h.getTenantScoped)

	huma.Register(api, huma.Operation{
		OperationID: "list-members",
		Method:      http.MethodGet,
		Path:        "/v1/tenants/{tenantId}/members",
		Summary:     "List tenant members",
		Description: "Requires tenant.member.read (org_owner, org_admin) or system.tenants.admin. Each row carries the member's e-mail.",
		Tags:        []string{"Tenants"},
	}, h.listMembersScoped)

	huma.Register(api, huma.Operation{
		OperationID: "list-divisions",
		Method:      http.MethodGet,
		Path:        "/v1/tenants/{tenantId}/divisions",
		Summary:     "List this tenant's divisions",
		Description: "Closure-table lookup of direct children (depth=1). Internal tenants never have divisions and always return an empty list.",
		Tags:        []string{"Tenants"},
	}, h.listDivisionsScoped)
}

// The per-tenant mutation routes are split per permission (each mounted under
// its own permission + MFA group in module.go) so the declared fine-grained
// permissions are actually enforced — previously every mutation only required
// tenant.read, which org_viewer/org_member hold. Every handler is a scoped
// wrapper that asserts the {tenantId} path matches the caller's resolved tenant.

// RegisterScopedUpdateRoutes — mounted under tenant.update + MFA.
func (h *Handler) RegisterScopedUpdateRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "update-tenant",
		Method:      http.MethodPatch,
		Path:        "/v1/tenants/{tenantId}",
		Summary:     "Update tenant name, slug or settings",
		Tags:        []string{"Tenants"},
	}, h.updateTenantScoped)

	huma.Register(api, huma.Operation{
		OperationID: "create-division",
		Method:      http.MethodPost,
		Path:        "/v1/tenants/{tenantId}/divisions",
		Summary:     "Create a division under this external tenant",
		Description: "Creates a sub-tenant (Kind=external, ParentTenantUUID=this). Refuses when the parent is internal.",
		Tags:        []string{"Tenants"},
	}, h.createDivisionScoped)
}

// RegisterScopedPlanRoutes — mounted under tenant.plan.update + MFA.
func (h *Handler) RegisterScopedPlanRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "update-plan",
		Method:      http.MethodPatch,
		Path:        "/v1/tenants/{tenantId}/plan",
		Summary:     "Change plan and features",
		Description: "On an internal tenant only its primary owner or a platform tenant administrator may (403 tenant.primary_owner_required).",
		Tags:        []string{"Tenants"},
	}, h.updatePlanScoped)
}

// RegisterScopedDeleteRoutes — mounted under tenant.delete + MFA.
func (h *Handler) RegisterScopedDeleteRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "delete-tenant",
		Method:      http.MethodDelete,
		Path:        "/v1/tenants/{tenantId}",
		Summary:     "Archive the tenant (owner only)",
		Description: "On an internal tenant only its primary owner or a platform tenant administrator may (403 tenant.primary_owner_required).",
		Tags:        []string{"Tenants"},
	}, h.deleteTenantScoped)
}

// RegisterScopedInviteRoutes — mounted under tenant.member.invite + MFA.
func (h *Handler) RegisterScopedInviteRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "create-invite",
		Method:      http.MethodPost,
		Path:        "/v1/tenants/{tenantId}/invites",
		Summary:     "Invite a user to the tenant",
		Tags:        []string{"Tenants"},
	}, h.createInviteScoped)
}

// RegisterScopedMemberRoutes — mounted under tenant.member.remove + MFA.
func (h *Handler) RegisterScopedMemberRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "remove-member",
		Method:      http.MethodDelete,
		Path:        "/v1/tenants/{tenantId}/members/{userUUID}",
		Summary:     "Remove a member from the tenant",
		Tags:        []string{"Tenants"},
	}, h.removeMemberScoped)
}

// --- Handler implementations ---

func (h *Handler) listMyTenants(ctx context.Context, _ *struct{}) (*listMyTenantsOutput, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	mbrs, err := h.svc.ListUserMemberships(ctx, userUUID)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list memberships", err)
	}
	// Resolved once per request, not once per row — see listMembers for the
	// identical pattern. err swallowed: an unassigned or lookup-failed
	// default just means every row reports isDefault=false.
	defaultUUID, _ := h.svc.DefaultTenantUUID(ctx)
	out := &listMyTenantsOutput{}
	for _, m := range mbrs {
		t, err := h.svc.GetTenantModel(ctx, m.TenantUUID)
		if err != nil {
			continue
		}
		out.Body.Memberships = append(out.Body.Memberships, memberDTO{
			TenantID:  m.TenantUUID,
			Name:      m.TenantName,
			Slug:      m.TenantSlug,
			Plan:      t.Plan,
			Kind:      m.TenantKind,
			Roles:     m.Roles,
			IsOwner:   m.IsOwner,
			IsDefault: defaultUUID != "" && defaultUUID == m.TenantUUID,
		})
	}
	return out, nil
}

func (h *Handler) createTenant(ctx context.Context, in *createTenantInput) (*tenantOutput, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	kind := in.Body.Kind
	if !kind.Valid() {
		kind = models.TenantKindInternal
	}
	if err := h.enforceManualGate(ctx, kind); err != nil {
		return nil, err
	}
	t, err := h.svc.CreateTenant(ctx, userUUID, in.Body)
	if err != nil {
		return nil, mapTenantCreateError(ctx, "create the tenant", err)
	}
	return &tenantOutput{Body: t}, nil
}

func mapTenantCreateError(ctx context.Context, operation string, err error) error {
	switch {
	case errors.Is(err, services.ErrProvisioningLocked):
		return errcode.Conflict(errcode.TenantProvisioningLocked, "Tenant creation is locked: the platform is configured for a single tenant of this tier.")
	case errors.Is(err, services.ErrSlugAlreadyInUse):
		return errcode.Conflict(errcode.TenantSlugAlreadyInUse, "An organization with this slug already exists.")
	default:
		return tenantInternalError(ctx, operation, err)
	}
}

// enforceManualGate applies the request-time provisioning gate. Tier-1
// creation always requires system.tenants.admin regardless of mode; Tier-2
// requires it only in manual mode (open stays self-serve).
func (h *Handler) enforceManualGate(ctx context.Context, kind models.TenantKind) error {
	requiresAdmin := kind == models.TenantKindInternal ||
		h.svc.ProvisioningMode(ctx, kind) == models.ProvisioningModeManual
	if !requiresAdmin {
		return nil
	}
	if h.callerIsTenantAdmin(ctx) {
		return nil
	}
	return huma.Error403Forbidden("tenant creation is restricted to platform administrators")
}

// callerIsTenantAdmin resolves the authz provider lazily (the authz module is
// in the registry by request time) and checks the system.tenants.admin grant.
// Fails closed: any missing provider or lookup error denies.
func (h *Handler) callerIsTenantAdmin(ctx context.Context) bool {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok || userUUID == "" {
		return false
	}
	if h.registry == nil {
		return false
	}
	authz, ok := module.GetTyped[iface.AuthzProvider](h.registry, module.ServiceAuthzProvider)
	if !ok || authz == nil {
		return false
	}
	allowed, err := authz.HasPermission(ctx, userUUID, "", "system.tenants.admin")
	return err == nil && allowed
}

// callerHasTenantPermission checks key for the caller in tenantID through
// the authz provider, resolved lazily like callerIsTenantAdmin. Fails
// closed: a missing provider or a lookup error denies.
func (h *Handler) callerHasTenantPermission(ctx context.Context, tenantID, key string) bool {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok || userUUID == "" || h.registry == nil {
		return false
	}
	authz, ok := module.GetTyped[iface.AuthzProvider](h.registry, module.ServiceAuthzProvider)
	if !ok || authz == nil {
		return false
	}
	allowed, err := authz.HasPermission(ctx, userUUID, tenantID, key)
	return err == nil && allowed
}

// assertTenantScope fails the request unless the {tenantId} path segment names
// the same tenant the auth middleware resolved for this request (from a
// membership-validated X-Tenant-ID / ActingTenantID / TenantFallbackID, or the
// audited operator impersonation bypass). The per-tenant member routes gate on
// a permission evaluated against the *resolved* tenant, but the handler bodies
// below are shared with the platform-admin surface and act on the *path*
// tenant — without this check any member of one tenant could read or mutate
// another (cross-tenant IDOR). Returns 404, not 403, so a guessed/stale id is
// not a cross-tenant existence oracle. The platform-admin routes deliberately
// skip this: they are gated by system.tenants.admin and legitimately act on any
// tenant.
func assertTenantScope(ctx context.Context, pathTenantID string) error {
	scoped, ok := ctxauth.GetTenantID(ctx)
	if !ok || scoped == "" || pathTenantID != scoped {
		return huma.Error404NotFound("tenant not found")
	}
	return nil
}

// --- Scoped (member-surface) wrappers ---
//
// Each enforces assertTenantScope, then delegates to the shared handler body the
// platform-admin routes call directly. Keeping the guard in the wrapper (not the
// shared body) is what lets the admin surface stay cross-tenant while the member
// surface stays strictly self-tenant.

func (h *Handler) getTenantScoped(ctx context.Context, in *tenantIDPath) (*tenantOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	return h.getTenant(ctx, in)
}

// listMembersScoped serves the member list, which carries every member's
// e-mail, only to who manages the tenant: tenant.member.read in the
// resolved tenant (org_owner and org_admin among the seeded roles;
// org_member, org_viewer and a guest do not hold it) or
// system.tenants.admin (a platform tenant administrator who is a member
// with any role). The route is gated by tenant.read, a membership, as
// before: a gate on tenant.member.read alone would refuse the platform
// administrator. A member still reads their own memberships through GET
// /v1/tenants. A failed check refuses.
func (h *Handler) listMembersScoped(ctx context.Context, in *tenantIDPath) (*membershipListOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	// The platform check first: for an administrator bound org_member the
	// tenant key is a role-table deny Cedar's administrator permit allows,
	// and asking it would log a divergence on every request.
	if !h.callerIsTenantAdmin(ctx) && !h.callerHasTenantPermission(ctx, in.TenantID, "tenant.member.read") {
		return nil, huma.Error403Forbidden("listing the tenant members requires tenant.member.read")
	}
	return h.listMembers(ctx, in)
}

func (h *Handler) listDivisionsScoped(ctx context.Context, in *tenantIDPath) (*divisionListOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	return h.listDivisions(ctx, in)
}

func (h *Handler) updateTenantScoped(ctx context.Context, in *updateTenantInput) (*tenantOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	return h.updateTenant(ctx, in)
}

func (h *Handler) deleteTenantScoped(ctx context.Context, in *tenantIDPath) (*struct{}, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	if err := h.assertPrimaryOwnerLifecycle(ctx, in.TenantID, services.AuditActionTenantDeleted); err != nil {
		return nil, err
	}
	return h.deleteTenant(ctx, in)
}

func (h *Handler) updatePlanScoped(ctx context.Context, in *updatePlanInput) (*tenantOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	if err := h.assertPrimaryOwnerLifecycle(ctx, in.TenantID, services.AuditActionTenantPlanChanged); err != nil {
		return nil, err
	}
	return h.updatePlan(ctx, in)
}

// assertPrimaryOwnerLifecycle reserves archiving an INTERNAL tenant and
// changing its plan to its primary owner (ownerUserUUID) and to a platform
// tenant administrator (system.tenants.admin). The routes are gated by
// tenant.delete and tenant.plan.update, which every org_owner holds
// (org_admin the second): without this an org_owner given the role to work
// archived the tenant of record, a stronger move than removing its owner,
// which removeMemberScoped already refuses. Anyone else gets 403
// tenant.primary_owner_required, and the refusal is audited. External
// tenants keep the key alone: their org_owner is the client. An internal
// tenant with no recorded owner is acted on only by a platform tenant
// administrator. The /v1/admin/tenants routes are not concerned.
func (h *Handler) assertPrimaryOwnerLifecycle(ctx context.Context, tenantID, action string) error {
	t, err := h.svc.GetTenantModel(ctx, tenantID)
	if err != nil {
		return huma.Error404NotFound("tenant not found")
	}
	if t.Kind != models.TenantKindInternal {
		return nil
	}
	actor, _ := ctxauth.GetUserUUID(ctx)
	if actor != "" && actor == t.OwnerUserUUID {
		return nil
	}
	if h.callerIsTenantAdmin(ctx) {
		return nil
	}
	h.svc.AuditLifecycleDenied(ctx, tenantID, action, errcode.TenantPrimaryOwnerRequired)
	return errcode.Forbidden(errcode.TenantPrimaryOwnerRequired,
		"Only the tenant's primary owner or a platform administrator can archive this tenant or change its plan.")
}

// removeMemberScoped refuses removing the tenant's primary owner: the route
// is gated by tenant.member.remove, which every org_owner and org_admin
// holds, so without this check a co-owner could evict the owner of record.
// It then refuses removing a member whose tenant role the caller could not
// grant (the cascade rule read backwards): without it an org_admin, who
// cannot grant org_owner, could evict an org_owner. A member may always
// remove themselves. A platform tenant administrator (system.tenants.admin)
// keeps the power the /v1/admin/tenants surface already gives them.
func (h *Handler) removeMemberScoped(ctx context.Context, in *removeMemberInput) (*struct{}, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	owner, err := h.svc.PrimaryOwnerUUID(ctx, in.TenantID)
	if err != nil {
		return nil, tenantInternalError(ctx, "remove the tenant member", err)
	}
	if owner != "" && owner == in.UserUUID && !h.callerIsTenantAdmin(ctx) {
		h.svc.AuditMemberRemovalDenied(ctx, in.TenantID, in.UserUUID, errcode.TenantPrimaryOwnerProtected)
		return nil, errcode.Forbidden(errcode.TenantPrimaryOwnerProtected,
			"The tenant's primary owner can only be removed by a platform administrator.")
	}
	actor, _ := ctxauth.GetUserUUID(ctx)
	allowed, err := h.svc.CanRemoveMember(ctx, actor, in.TenantID, in.UserUUID)
	if err != nil {
		return nil, tenantInternalError(ctx, "remove the tenant member", err)
	}
	if !allowed {
		h.svc.AuditMemberRemovalDenied(ctx, in.TenantID, in.UserUUID, errcode.TenantMemberNotRemovable)
		return nil, errcode.Forbidden(errcode.TenantMemberNotRemovable,
			"You cannot remove a member whose tenant role carries permissions you do not hold, or manages members and roles: only the tenant owner removes an org_admin.")
	}
	return h.removeMember(ctx, in)
}

func (h *Handler) createInviteScoped(ctx context.Context, in *inviteInput) (*inviteOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	return h.createInvite(ctx, in)
}

func (h *Handler) createDivisionScoped(ctx context.Context, in *createDivisionInput) (*tenantOutput, error) {
	if err := assertTenantScope(ctx, in.TenantID); err != nil {
		return nil, err
	}
	return h.createDivision(ctx, in)
}

func (h *Handler) getTenant(ctx context.Context, in *tenantIDPath) (*tenantOutput, error) {
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &tenantOutput{Body: t}, nil
}

// tenantAdminOutput is the platform-admin single-tenant read shape. Unlike
// tenantOutput (shared by the tenant-scoped self-view), it additionally
// stamps the derived isDefault flag so the admin console can render/select
// the platform default without a second request.
type tenantAdminOutput struct {
	Body struct {
		models.Tenant
		IsDefault bool `json:"isDefault"`
	}
}

func (h *Handler) getTenantAdmin(ctx context.Context, in *tenantIDPath) (*tenantAdminOutput, error) {
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	defaultUUID, _ := h.svc.DefaultTenantUUID(ctx)
	out := &tenantAdminOutput{}
	out.Body.Tenant = *t
	out.Body.IsDefault = defaultUUID != "" && defaultUUID == t.UUID
	return out, nil
}

func (h *Handler) updateTenant(ctx context.Context, in *updateTenantInput) (*tenantOutput, error) {
	if err := h.svc.UpdateTenant(ctx, in.TenantID, in.Body); err != nil {
		if errors.Is(err, services.ErrSlugAlreadyInUse) {
			return nil, errcode.Conflict(errcode.TenantSlugAlreadyInUse, "An organization with this slug already exists.")
		}
		return nil, tenantInternalError(ctx, "update the tenant", err)
	}
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &tenantOutput{Body: t}, nil
}

func (h *Handler) deleteTenant(ctx context.Context, in *tenantIDPath) (*struct{}, error) {
	if err := h.svc.DeleteTenant(ctx, in.TenantID); err != nil {
		if errors.Is(err, services.ErrDefaultReassignmentRequired) {
			return nil, errcode.Conflict(errcode.TenantDefaultReassignmentRequired, "Reassign the platform default before this lifecycle change.")
		}
		return nil, tenantInternalError(ctx, "delete the tenant", err)
	}
	return &struct{}{}, nil
}

// purgeTenant is the irreversible GDPR erasure path — flips status to
// purged AND crypto-shreds the tenant's KMS key. After this call every
// ciphertext wrapped with that key is unrecoverable. Gated (at the route
// level) by system.tenants.admin plus step-up MFA
// (RegisterAdminDestructiveRoutes); future work adds a 7-day delay between
// archive and purge to match SOC2 expectations.
func (h *Handler) purgeTenant(ctx context.Context, in *tenantIDPath) (*struct{}, error) {
	if err := h.svc.PurgeTenant(ctx, in.TenantID); err != nil {
		if errors.Is(err, services.ErrDefaultReassignmentRequired) {
			return nil, errcode.Conflict(errcode.TenantDefaultReassignmentRequired, "Reassign the platform default before this lifecycle change.")
		}
		if errors.Is(err, services.ErrPurgeIncomplete) {
			return nil, errcode.Conflict(errcode.TenantPurgeIncomplete, "The tenant is purged, but some modules kept its data. Repeat the purge.")
		}
		return nil, tenantInternalError(ctx, "purge the tenant", err)
	}
	return &struct{}{}, nil
}

func (h *Handler) updatePlan(ctx context.Context, in *updatePlanInput) (*tenantOutput, error) {
	if err := h.svc.UpdatePlan(ctx, in.TenantID, in.Body); err != nil {
		return nil, tenantInternalError(ctx, "update the tenant plan", err)
	}
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &tenantOutput{Body: t}, nil
}

func (h *Handler) listMembers(ctx context.Context, in *tenantIDPath) (*membershipListOutput, error) {
	members, err := h.svc.ListMembers(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error500InternalServerError("list failed", err)
	}
	// Resolved once per request, not once per row. err is deliberately
	// swallowed (mirrors services.Service's own DefaultTenantUUID call
	// sites): an unassigned or lookup-failed default just means every row
	// reports isDefault=false, which is correct — "no default" IS "false"
	// for every row.
	defaultUUID, _ := h.svc.DefaultTenantUUID(ctx)
	out := &membershipListOutput{}
	out.Body.Members = make([]membershipRow, len(members))
	for i, m := range members {
		out.Body.Members[i] = membershipRow{TenantMembership: m, IsDefault: defaultUUID != "" && defaultUUID == m.TenantUUID}
	}
	h.enrichMemberEmails(ctx, in.TenantID, out.Body.Members)
	return out, nil
}

// enrichMemberEmails fills in the Email field of each row by looking up the
// user via the tier-appropriate UserProvider. Best-effort: any failure leaves
// Email empty so the table still renders.
func (h *Handler) enrichMemberEmails(ctx context.Context, tenantUUID string, rows []membershipRow) {
	if h.registry == nil || len(rows) == 0 {
		return
	}
	kind := iface.TenantKindInternal
	if t, err := h.svc.GetTenant(ctx, tenantUUID); err == nil && t != nil && t.Kind != "" {
		kind = t.Kind
	}
	providerKey := module.ServiceOperatorUserProvider
	if kind == iface.TenantKindExternal {
		providerKey = module.ServiceClientUserProvider
	}
	provider, ok := module.GetTyped[iface.UserProvider](h.registry, providerKey)
	if !ok || provider == nil {
		return
	}
	for i := range rows {
		u, err := provider.GetUserByID(ctx, rows[i].UserUUID)
		if err != nil || u == nil {
			continue
		}
		rows[i].Email = u.Email
	}
}

type removeMemberInput struct {
	TenantID string `path:"tenantId"`
	UserUUID string `path:"userUUID"`
}

func (h *Handler) removeMember(ctx context.Context, in *removeMemberInput) (*struct{}, error) {
	if err := h.svc.RemoveMember(ctx, in.TenantID, in.UserUUID); err != nil {
		return nil, tenantInternalError(ctx, "remove the tenant member", err)
	}
	return &struct{}{}, nil
}

type setMemberRoleAdminInput struct {
	TenantID string `path:"tenantId"`
	UserUUID string `path:"userUUID"`
	Body     struct {
		Role string `json:"role" doc:"authz role name to set as the member's tenant role (e.g. org_owner, org_admin, org_member, org_viewer)"`
	}
}

// setMemberRoleAdmin changes a member's tenant role and re-points their authz
// binding to match (see services.SetMemberRoles). This is the clean
// alternative to remove+re-attach, which left dangling bindings the evaluator
// would union. 404 when the user is not a member of the tenant.
func (h *Handler) setMemberRoleAdmin(ctx context.Context, in *setMemberRoleAdminInput) (*struct{}, error) {
	role := strings.TrimSpace(in.Body.Role)
	if role == "" {
		return nil, huma.Error400BadRequest("role is required")
	}
	if err := h.svc.SetMemberRoles(ctx, in.TenantID, in.UserUUID, []string{role}); err != nil {
		switch {
		case errors.Is(err, services.ErrTenantRoleInvalid):
			return nil, tenantRoleInvalidError()
		case errors.Is(err, repository.ErrNotFound):
			return nil, huma.Error404NotFound("member not found")
		default:
			return nil, tenantInternalError(ctx, "set the member role", err)
		}
	}
	return &struct{}{}, nil
}

// attachMemberAdminInput is the wire shape for the admin direct-grant flow.
// Either UserUUID or UserEmail must be supplied; UserUUID wins when both are
// provided. Role is the authz role name to grant (typically org_owner /
// org_admin / org_member); IsOwner stamps the denormalized owner flag on the
// membership row but does not change the tenant's primary owner. IsOwner is
// only accepted with role org_owner (422 tenant.owner_flag_requires_owner_role).
type attachMemberAdminInput struct {
	TenantID string `path:"tenantId"`
	Body     struct {
		UserUUID  string `json:"userUuid,omitempty" doc:"UUID of the existing user to attach (preferred over userEmail when both are supplied)"`
		UserEmail string `json:"userEmail,omitempty" doc:"Email of the existing user; resolved against the tier-aware UserProvider"`
		Role      string `json:"role" doc:"authz role name to grant (e.g. org_owner, org_admin, org_member)"`
		IsOwner   bool   `json:"isOwner,omitempty" doc:"Stamp the denormalized owner flag on the membership row"`
	}
}

type attachMemberAdminOutput struct {
	Body struct {
		Member membershipRow `json:"member"`
	}
}

// attachMemberAdmin resolves the target user (by UUID or by email through
// the tier-appropriate UserProvider), validates the tenant exists, and
// delegates the membership write + authz binding to services.AttachMember.
// The handler maps service errors to HTTP status codes verbatim — the
// service layer is the single place that owns the validation taxonomy.
func (h *Handler) attachMemberAdmin(ctx context.Context, in *attachMemberAdminInput) (*attachMemberAdminOutput, error) {
	if in.Body.Role == "" {
		return nil, huma.Error400BadRequest("role is required")
	}
	if in.Body.UserUUID == "" && in.Body.UserEmail == "" {
		return nil, huma.Error400BadRequest("userUuid or userEmail is required")
	}

	t, err := h.svc.GetTenant(ctx, in.TenantID)
	if err != nil || t == nil {
		return nil, huma.Error404NotFound("tenant not found")
	}

	userUUID := strings.TrimSpace(in.Body.UserUUID)
	resolvedEmail := ""
	if userUUID == "" {
		// Resolve by email via the tier-matched UserProvider. Internal
		// tenants get operator users; external tenants get client users —
		// admin-attach must not silently mix audiences.
		providerKey := module.ServiceOperatorUserProvider
		if t.Kind == iface.TenantKindExternal {
			providerKey = module.ServiceClientUserProvider
		}
		provider, ok := module.GetTyped[iface.UserProvider](h.registry, providerKey)
		if !ok || provider == nil {
			return nil, huma.Error503ServiceUnavailable("user provider not configured for tenant tier")
		}
		u, err := provider.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(in.Body.UserEmail)))
		if err != nil || u == nil {
			return nil, huma.Error404NotFound("user not found")
		}
		userUUID = u.ID
		resolvedEmail = u.Email
	}

	mbr, err := h.svc.AttachMember(ctx, in.TenantID, userUUID, in.Body.Role, in.Body.IsOwner)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrTenantRoleInvalid):
			return nil, tenantRoleInvalidError()
		case errors.Is(err, services.ErrOwnerFlagRequiresOwnerRole):
			return nil, errcode.UnprocessableEntity(errcode.TenantOwnerFlagRequiresOwnerRole,
				"Only a member with the org_owner role can be flagged as an owner.")
		case errors.Is(err, services.ErrAttachInput):
			return nil, huma.Error400BadRequest("tenant, user, and role are required")
		case errors.Is(err, services.ErrMembershipExists):
			return nil, huma.Error409Conflict("user is already a member of this tenant")
		case errors.Is(err, repository.ErrNotFound):
			return nil, huma.Error404NotFound("tenant not found")
		default:
			return nil, huma.Error500InternalServerError("attach failed", err)
		}
	}

	defaultUUID, _ := h.svc.DefaultTenantUUID(ctx)
	out := &attachMemberAdminOutput{}
	out.Body.Member = membershipRow{TenantMembership: *mbr, Email: resolvedEmail, IsDefault: defaultUUID != "" && defaultUUID == mbr.TenantUUID}
	if out.Body.Member.Email == "" {
		// Email was not resolved upfront (UUID-only request) — best-effort
		// enrich for the response so the operator UI can render the row
		// without an extra round trip.
		h.enrichMemberEmails(ctx, in.TenantID, []membershipRow{out.Body.Member})
	}
	return out, nil
}

func (h *Handler) createInvite(ctx context.Context, in *inviteInput) (*inviteOutput, error) {
	userUUID, _ := ctxauth.GetUserUUID(ctx)
	inv, err := h.svc.CreateInvite(ctx, in.TenantID, userUUID, in.Body)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrTenantRoleInvalid):
			return nil, tenantRoleInvalidError()
		case errors.Is(err, services.ErrRoleNotGrantable):
			return nil, roleNotGrantableError()
		case errors.Is(err, services.ErrInviteInput):
			return nil, huma.Error400BadRequest("email is required")
		default:
			return nil, tenantInternalError(ctx, "create the invite", err)
		}
	}
	return &inviteOutput{Body: inv}, nil
}

func (h *Handler) acceptInvite(ctx context.Context, in *acceptInviteInput) (*tenantOutput, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	// The invite names the person it was issued to; the caller's email comes
	// from their user record (accept-invite is an operator-surface route).
	if h.registry == nil {
		return nil, huma.Error503ServiceUnavailable("user provider not configured")
	}
	provider, ok := module.GetTyped[iface.UserProvider](h.registry, module.ServiceOperatorUserProvider)
	if !ok || provider == nil {
		return nil, huma.Error503ServiceUnavailable("user provider not configured")
	}
	u, err := provider.GetUserByID(ctx, userUUID)
	if err != nil || u == nil {
		return nil, tenantInternalError(ctx, "accept the invite", fmt.Errorf("resolve caller email: %w", err))
	}
	t, err := h.svc.AcceptInvite(ctx, userUUID, u.Email, in.Body.Token)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrInviteEmailMismatch):
			return nil, errcode.Forbidden(errcode.TenantInviteEmailMismatch,
				"This invite was issued to another email address.")
		case errors.Is(err, services.ErrTenantRoleInvalid):
			return nil, tenantRoleInvalidError()
		case errors.Is(err, services.ErrRoleNotGrantable):
			return nil, roleNotGrantableError()
		case errors.Is(err, services.ErrInviteExpired):
			return nil, errcode.New(http.StatusGone, errcode.TenantInviteExpired, "This invite has expired.")
		case errors.Is(err, services.ErrInviteAlreadyAccepted):
			return nil, errcode.Conflict(errcode.TenantInviteAlreadyAccepted, "This invite has already been used.")
		case errors.Is(err, services.ErrMembershipExists):
			return nil, huma.Error409Conflict("you are already a member of this tenant")
		case errors.Is(err, repository.ErrNotFound):
			return nil, huma.Error404NotFound("invite not found")
		default:
			return nil, tenantInternalError(ctx, "accept the invite", err)
		}
	}
	return &tenantOutput{Body: t}, nil
}

// --- Platform admin routes ---

type adminMatchedMember struct {
	UserUUID string `json:"userUUID"`
	Email    string `json:"email"`
	FullName string `json:"fullName,omitempty"`
	Username string `json:"username,omitempty"`
}

type adminTenantListItem struct {
	models.Tenant
	MemberCount int `json:"memberCount"`
	// MatchedMembers carries the member-side hits when the request used the
	// `q` query param. Empty otherwise. Bounded by
	// repository.MaxMatchedMembersPerTenant.
	MatchedMembers []adminMatchedMember `json:"matchedMembers,omitempty"`
	// IsDefault reports whether this row is the platform default Tier-1
	// tenant. Derived once per request from the tenant_defaults pointer
	// (see listAllTenantsAdmin) — never persisted on the tenant document.
	IsDefault bool `json:"isDefault"`
}

type adminTenantListInput struct {
	IncludeDeleted bool `query:"includeDeleted"`
	// Kind narrows the list to one tier. Empty returns both.
	Kind string `query:"kind" enum:",internal,external"`
	// ParentTenantUUID narrows to direct children of the given parent. Mutually
	// exclusive with RootsOnly. Ignored when RootsOnly is true.
	ParentTenantUUID string `query:"parentTenantUUID"`
	// RootsOnly restricts to tenants that have no parent (used by the Clients
	// root list to exclude divisions).
	RootsOnly bool `query:"rootsOnly"`
	// Q narrows results to tenants whose name/slug match (case-insensitive
	// substring) OR who have at least one member whose email / fullName /
	// username matches. Used by the search box on /admin/clients and
	// /admin/internal/tenants. Empty disables the search path.
	Q string `query:"q"`
	// IncludeDeletedUsers controls whether soft-deleted users count as
	// matches in Q's member-side join. Only meaningful when Q is set.
	IncludeDeletedUsers bool `query:"includeDeletedUsers"`
}

type adminTenantListOutput struct {
	Body struct {
		Tenants []adminTenantListItem `json:"tenants"`
	}
}

type adminInviteListInput struct {
	TenantID        string `path:"tenantId"`
	IncludeAccepted bool   `query:"includeAccepted"`
}

type adminInviteListOutput struct {
	Body struct {
		Invites []models.TenantInvite `json:"invites"`
	}
}

type adminRevokeInviteInput struct {
	TenantID string `path:"tenantId"`
	InviteID string `path:"inviteId"`
}

// RegisterAdminRoutes registers platform-admin reads and non-destructive
// mutations under /v1/admin/tenants. Gated by system.tenants.admin alone in
// module.go — no MFA step-up. Default transfer and the default-threatening
// lifecycle mutations (archive/delete, purge) live in
// RegisterAdminDestructiveRoutes instead, which additionally requires MFA.
func (h *Handler) RegisterAdminRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "list-all-tenants-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants",
		Summary:     "List every tenant (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.listAllTenantsAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "get-tenant-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants/{tenantId}",
		Summary:     "Get a tenant (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.getTenantAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "update-tenant-admin",
		Method:      http.MethodPatch,
		Path:        "/v1/admin/tenants/{tenantId}",
		Summary:     "Update a tenant (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.updateTenant)

	huma.Register(api, huma.Operation{
		OperationID: "update-tenant-plan-admin",
		Method:      http.MethodPatch,
		Path:        "/v1/admin/tenants/{tenantId}/plan",
		Summary:     "Change a tenant's plan (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.updatePlan)

	huma.Register(api, huma.Operation{
		OperationID: "list-tenant-members-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants/{tenantId}/members",
		Summary:     "List tenant members (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.listMembers)

	huma.Register(api, huma.Operation{
		OperationID: "attach-tenant-member-admin",
		Method:      http.MethodPost,
		Path:        "/v1/admin/tenants/{tenantId}/members",
		Summary:     "Attach an existing user to a tenant (platform admin direct grant)",
		Description: "Direct-grant alternative to the email invite flow. Looks up the target user by UUID or email (tier-aware), then inserts a membership row and creates the matching authz binding so the user can act in the tenant immediately. 404 when the tenant or user is missing, 409 when the user is already a member.",
		Tags:        []string{"Tenants Admin"},
	}, h.attachMemberAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "remove-tenant-member-admin",
		Method:      http.MethodDelete,
		Path:        "/v1/admin/tenants/{tenantId}/members/{userUUID}",
		Summary:     "Remove a member from a tenant (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.removeMember)

	huma.Register(api, huma.Operation{
		OperationID: "set-tenant-member-role-admin",
		Method:      http.MethodPatch,
		Path:        "/v1/admin/tenants/{tenantId}/members/{userUUID}/role",
		Summary:     "Change a member's tenant role (platform admin)",
		Description: "Sets the member's tenant role and re-points their authz binding to match, so the change takes effect immediately. Replaces the remove+re-attach workaround, which left dangling bindings. 404 when the user is not a member.",
		Tags:        []string{"Tenants Admin"},
	}, h.setMemberRoleAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "list-tenant-invites-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants/{tenantId}/invites",
		Summary:     "List pending tenant invites (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.listInvitesAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "create-tenant-invite-admin",
		Method:      http.MethodPost,
		Path:        "/v1/admin/tenants/{tenantId}/invites",
		Summary:     "Create a tenant invite (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.createInvite)

	huma.Register(api, huma.Operation{
		OperationID: "revoke-tenant-invite-admin",
		Method:      http.MethodDelete,
		Path:        "/v1/admin/tenants/{tenantId}/invites/{inviteId}",
		Summary:     "Revoke a pending tenant invite (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.revokeInviteAdmin)

	// --- Divisions + cross-module aggregators (Phase 2) ---

	huma.Register(api, huma.Operation{
		OperationID: "list-tenant-divisions-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants/{tenantId}/divisions",
		Summary:     "List direct sub-tenants (divisions) of an external tenant",
		Description: "Returns tenants whose ParentTenantUUID equals the given tenant. Internal tenants never have divisions and always return an empty list.",
		Tags:        []string{"Tenants Admin"},
	}, h.listDivisionsAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "create-tenant-division-admin",
		Method:      http.MethodPost,
		Path:        "/v1/admin/tenants/{tenantId}/divisions",
		Summary:     "Create a division under an external tenant (platform admin)",
		Description: "Creates a Tier-2 tenant with Kind=external and ParentTenantUUID set. Refuses if the parent is internal.",
		Tags:        []string{"Tenants Admin"},
	}, h.createDivisionAdmin)

	// --- Unified Client Aggregate (Phase 1) — billing-identity sub-document ---

	huma.Register(api, huma.Operation{
		OperationID: "set-tenant-billing-identity-admin",
		Method:      http.MethodPatch,
		Path:        "/v1/admin/clients/{tenantId}/billing-identity",
		Summary:     "Update a tenant's billing-identity sub-document (platform admin)",
		Description: "Sets IsCompany, LegalName, VAT/fiscal codes, billing address, and the FatturaPA routing sub-document on a Tier-2 tenant. Phase 1 of the Unified Client Aggregate refactor — the data this endpoint writes is what Phase 5 will resolve via BillingTenantProvider in place of the soon-to-be-deleted billing.Customer row. All body fields are optional; nil leaves the existing value.",
		Tags:        []string{"Tenants Admin"},
	}, h.setTenantBillingIdentityAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "set-tenant-italian-billable-admin",
		Method:      http.MethodPost,
		Path:        "/v1/admin/clients/{tenantId}/italian-billable",
		Summary:     "Toggle a tenant's Italian-billable flag (platform admin)",
		Description: "Flips Tenant.IsItalianBillable. Enabling requires a FatturaPA profile with at least one routing handle (CodiceDestinatario or PECDestinatario) — 422 otherwise. Disabling is unconditional.",
		Tags:        []string{"Tenants Admin"},
	}, h.setTenantItalianBillableAdmin)

	huma.Register(api, huma.Operation{
		OperationID: "get-tenant-provisioning-policy-admin",
		Method:      http.MethodGet,
		Path:        "/v1/admin/tenants/provisioning-policy",
		Summary:     "Read the per-tier tenant-creation policy (platform admin)",
		Description: "Returns the active provisioning mode for each tier (internal: manual | single, fail-closed; external: open | manual) plus the current provisioning-slot count per tier. The mode itself is edited at /admin/modules/tenant; this endpoint backs the read-only policy card on the tenant management pages.",
		Tags:        []string{"Tenants Admin"},
	}, h.getProvisioningPolicy)
}

// RegisterAdminDestructiveRoutes registers the platform-admin operations
// that can either destroy a tenant or move which tenant is the platform
// default. Gated by system.tenants.admin PLUS RequireMFA() in module.go —
// a session-long MFA proof, not only the permission grant that
// RegisterAdminRoutes settles for. Split out from RegisterAdminRoutes so
// the irreversible purge is never protected more weakly than default
// reassignment (the long-standing purge-handler TODO this closes).
func (h *Handler) RegisterAdminDestructiveRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "delete-tenant-admin",
		Method:      http.MethodDelete,
		Path:        "/v1/admin/tenants/{tenantId}",
		Summary:     "Archive a tenant (platform admin)",
		Tags:        []string{"Tenants Admin"},
	}, h.deleteTenant)

	huma.Register(api, huma.Operation{
		OperationID: "purge-tenant-admin",
		Method:      http.MethodPost,
		Path:        "/v1/admin/tenants/{tenantId}/purge",
		Summary:     "Purge a tenant (irreversible — crypto-shreds the KMS key)",
		Description: "GDPR right-to-erasure at the tenant level. Flips the tenant status to purged AND deletes the wrapped DEK; every ciphertext sealed with that key becomes cryptographically unrecoverable. There is no undo.",
		Tags:        []string{"Tenants Admin"},
	}, h.purgeTenant)

	huma.Register(api, huma.Operation{
		OperationID: "set-default-tenant-admin",
		Method:      http.MethodPut,
		Path:        "/v1/admin/tenants/default",
		Summary:     "Transfer the platform default Tier-1 tenant",
		Description: "Atomically points the platform default at another operational internal tenant. Requires system.tenants.admin plus step-up MFA.",
		Tags:        []string{"Tenants Admin"},
	}, h.setDefaultTenant)
}

type setDefaultInput struct {
	Body struct {
		TenantID string `json:"tenantId" doc:"UUID of the operational internal tenant to make the platform default" minLength:"1"`
	}
}

func (h *Handler) setDefaultTenant(ctx context.Context, in *setDefaultInput) (*struct{}, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	if err := h.svc.TransferDefaultTenant(ctx, in.Body.TenantID, userUUID); err != nil {
		return nil, mapDefaultTenantError(ctx, err)
	}
	return &struct{}{}, nil
}

// mapDefaultTenantError maps the tenant service's platform-default sentinel
// errors to their HTTP shape: a transfer target that isn't an operational
// internal tenant, or (defensively — the lifecycle mutations that raise it
// map it inline instead, see deleteTenant/purgeTenant) a lifecycle mutation
// blocked because it would orphan the platform default. Anything else falls
// back to the generic transfer-failure 500.
func mapDefaultTenantError(ctx context.Context, err error) error {
	if errors.Is(err, repository.ErrDefaultTargetNotOperational) {
		return huma.Error409Conflict("the target tenant must be an operational internal tenant")
	}
	if errors.Is(err, services.ErrDefaultReassignmentRequired) {
		return errcode.Conflict(errcode.TenantDefaultReassignmentRequired, "Reassign the platform default before this lifecycle change.")
	}
	return tenantInternalError(ctx, "transfer the platform default tenant", err)
}

type provisioningPolicyOutput struct {
	Body struct {
		Internal      string `json:"internal" doc:"Provisioning mode for internal tenants: manual | single (fail-closed; a stored legacy open normalises to manual)"`
		External      string `json:"external" doc:"Provisioning mode for external tenants: open | manual"`
		InternalCount int64  `json:"internalCount" doc:"Number of internal tenants occupying a provisioning slot (deletedAt nil and status provisioning/active/suspended)"`
		ExternalCount int64  `json:"externalCount" doc:"Number of external tenants occupying a provisioning slot (deletedAt nil and status provisioning/active/suspended)"`
	}
}

// getProvisioningPolicy reports the active per-tier provisioning policy and the
// current tenant counts. Read-only; the modes are managed at /admin/modules/tenant.
func (h *Handler) getProvisioningPolicy(ctx context.Context, _ *struct{}) (*provisioningPolicyOutput, error) {
	out := &provisioningPolicyOutput{}
	out.Body.Internal = h.svc.ProvisioningMode(ctx, models.TenantKindInternal)
	out.Body.External = h.svc.ProvisioningMode(ctx, models.TenantKindExternal)
	if n, err := h.svc.CountProvisioningSlotsByKind(ctx, models.TenantKindInternal); err == nil {
		out.Body.InternalCount = n
	}
	if n, err := h.svc.CountProvisioningSlotsByKind(ctx, models.TenantKindExternal); err == nil {
		out.Body.ExternalCount = n
	}
	return out, nil
}

// --- Unified Client Aggregate (Phase 1) handlers ---

// setBillingIdentityInput is the wire shape for PATCH
// /v1/admin/clients/{tenantId}/billing-identity. All fields optional;
// missing fields leave the existing value untouched. FatturaPA is
// wholesale-replaced when present so the operator UI can post a complete
// sub-document without merge logic.
type setBillingIdentityInput struct {
	TenantID string `path:"tenantId"`
	Body     struct {
		IsCompany      *bool                    `json:"isCompany,omitempty" doc:"Legal-entity discriminator: false=natural person/sole-proprietor, true=corporation"`
		LegalName      *string                  `json:"legalName,omitempty"`
		VATNumber      *string                  `json:"vatNumber,omitempty"`
		FiscalCode     *string                  `json:"fiscalCode,omitempty"`
		BillingAddress *models.TenantAddress    `json:"billingAddress,omitempty"`
		FatturaPA      *models.FatturaPAProfile `json:"fatturaPA,omitempty" doc:"FatturaPA routing sub-document — required when IsItalianBillable is true"`
	}
}

type setItalianBillableInput struct {
	TenantID string `path:"tenantId"`
	Body     struct {
		Enabled bool `json:"enabled" doc:"true to enable Italian billable mode (requires FatturaPA routing); false to disable"`
	}
}

func (h *Handler) setTenantBillingIdentityAdmin(ctx context.Context, in *setBillingIdentityInput) (*tenantOutput, error) {
	svcInput := services.SetBillingIdentityInput{
		IsCompany:      in.Body.IsCompany,
		LegalName:      in.Body.LegalName,
		VATNumber:      in.Body.VATNumber,
		FiscalCode:     in.Body.FiscalCode,
		BillingAddress: in.Body.BillingAddress,
		FatturaPA:      in.Body.FatturaPA,
	}
	if err := h.svc.SetBillingIdentity(ctx, in.TenantID, svcInput); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, huma.Error404NotFound("tenant not found")
		}
		return nil, tenantInternalError(ctx, "update the billing identity", err)
	}
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &tenantOutput{Body: t}, nil
}

func (h *Handler) setTenantItalianBillableAdmin(ctx context.Context, in *setItalianBillableInput) (*tenantOutput, error) {
	if err := h.svc.SetItalianBillable(ctx, in.TenantID, in.Body.Enabled); err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, huma.Error404NotFound("tenant not found")
		case errors.Is(err, services.ErrItalianBillableMissingProfile):
			return nil, huma.Error422UnprocessableEntity("A FatturaPA routing profile is required before enabling Italian billable mode")
		default:
			return nil, tenantInternalError(ctx, "update Italian billable mode", err)
		}
	}
	t, err := h.svc.GetTenantModel(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &tenantOutput{Body: t}, nil
}

func (h *Handler) listAllTenantsAdmin(ctx context.Context, in *adminTenantListInput) (*adminTenantListOutput, error) {
	filter := repository.TenantListFilter{
		IncludeDeleted:      in.IncludeDeleted,
		RootsOnly:           in.RootsOnly,
		Q:                   strings.TrimSpace(in.Q),
		IncludeDeletedUsers: in.IncludeDeletedUsers,
	}
	if in.Kind != "" {
		kind := models.TenantKind(in.Kind)
		if !kind.Valid() {
			return nil, huma.Error400BadRequest("invalid kind: must be internal or external")
		}
		filter.Kind = kind
	}
	if !in.RootsOnly && in.ParentTenantUUID != "" {
		p := in.ParentTenantUUID
		filter.ParentTenantUUID = &p
	}
	views, err := h.svc.ListAllTenantsFiltered(ctx, filter)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list tenants", err)
	}
	// Resolved once per request — not once per row — so an N-row response
	// costs one extra Mongo read, not N. err swallowed: see listMembers.
	defaultUUID, _ := h.svc.DefaultTenantUUID(ctx)
	out := &adminTenantListOutput{}
	out.Body.Tenants = make([]adminTenantListItem, 0, len(views))
	for _, v := range views {
		item := adminTenantListItem{Tenant: *v.Tenant, MemberCount: v.MemberCount, IsDefault: defaultUUID != "" && defaultUUID == v.Tenant.UUID}
		if len(v.MatchedMembers) > 0 {
			item.MatchedMembers = make([]adminMatchedMember, len(v.MatchedMembers))
			for i, m := range v.MatchedMembers {
				item.MatchedMembers[i] = adminMatchedMember{
					UserUUID: m.UserUUID,
					Email:    m.Email,
					FullName: m.FullName,
					Username: m.Username,
				}
			}
		}
		out.Body.Tenants = append(out.Body.Tenants, item)
	}
	return out, nil
}

func (h *Handler) listInvitesAdmin(ctx context.Context, in *adminInviteListInput) (*adminInviteListOutput, error) {
	onlyPending := !in.IncludeAccepted
	invs, err := h.svc.ListInvites(ctx, in.TenantID, onlyPending)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list invites", err)
	}
	out := &adminInviteListOutput{}
	out.Body.Invites = invs
	return out, nil
}

func (h *Handler) revokeInviteAdmin(ctx context.Context, in *adminRevokeInviteInput) (*struct{}, error) {
	if err := h.svc.RevokeInvite(ctx, in.TenantID, in.InviteID); err != nil {
		return nil, tenantInternalError(ctx, "revoke the invite", err)
	}
	return &struct{}{}, nil
}

// --- Divisions (Phase 2) ---

type divisionListOutput struct {
	Body struct {
		Divisions []models.Tenant `json:"divisions"`
	}
}

type createDivisionInput struct {
	TenantID string `path:"tenantId"`
	Body     struct {
		Name string `json:"name" validate:"required,min=1,max=120"`
		Slug string `json:"slug,omitempty"`
	}
}

// listDivisions serves the tenant-scoped list-divisions route. Auth gate is
// tenant.read on the parent — same as list-members.
func (h *Handler) listDivisions(ctx context.Context, in *tenantIDPath) (*divisionListOutput, error) {
	rows, err := h.svc.ListDivisions(ctx, in.TenantID)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list divisions", err)
	}
	out := &divisionListOutput{}
	out.Body.Divisions = rows
	return out, nil
}

// listDivisionsAdmin is the platform-admin variant — same handler body,
// different auth group (system.tenants.admin). A tenant not found is
// represented as an empty list rather than 404 so admin dashboards can
// render cleanly when the parent id is a mis-type.
func (h *Handler) listDivisionsAdmin(ctx context.Context, in *tenantIDPath) (*divisionListOutput, error) {
	return h.listDivisions(ctx, in)
}

// createDivision is the tenant-scoped create path (tenant.read + MFA). The
// caller must be an authenticated user; the new division is owned by them
// and carries ParentTenantUUID=the current tenant.
func (h *Handler) createDivision(ctx context.Context, in *createDivisionInput) (*tenantOutput, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok || userUUID == "" {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	// Divisions are external sub-tenants — honour the external provisioning
	// policy. The admin variant shares this body but always passes the gate
	// since the admin route group already requires system.tenants.admin.
	if err := h.enforceManualGate(ctx, models.TenantKindExternal); err != nil {
		return nil, err
	}
	t, err := h.svc.CreateDivision(ctx, in.TenantID, userUUID, in.Body.Name, in.Body.Slug)
	if err != nil {
		if errors.Is(err, services.ErrProvisioningLocked) {
			return nil, huma.Error409Conflict("tenant creation is locked by the provisioning policy")
		}
		if errors.Is(err, services.ErrSlugAlreadyInUse) {
			return nil, errcode.Conflict(errcode.TenantSlugAlreadyInUse, "An organization with this slug already exists.")
		}
		return nil, tenantInternalError(ctx, "create the division", err)
	}
	return &tenantOutput{Body: t}, nil
}

// createDivisionAdmin is the platform-admin variant. Same mechanics; the
// admin acts as the initial owner of the new division until the client
// transfers ownership.
func (h *Handler) createDivisionAdmin(ctx context.Context, in *createDivisionInput) (*tenantOutput, error) {
	return h.createDivision(ctx, in)
}

// --- Unified Client Aggregate (Phase 6) — Tier-2 self-service ---

// BillingIdentityDTO is the focused projection returned by the self-service
// /v1/me/billing-identity endpoints. Trimmed from the full Tenant model so
// the client surface doesn't leak operator-only fields (KMSKeyID, Plan,
// IdPConfigUUID, etc.) and stays stable independently of the tenant aggregate.
type BillingIdentityDTO struct {
	TenantID          string                   `json:"tenantId"`
	IsCompany         bool                     `json:"isCompany"`
	IsItalianBillable bool                     `json:"isItalianBillable"`
	LegalName         string                   `json:"legalName,omitempty"`
	VATNumber         string                   `json:"vatNumber,omitempty"`
	FiscalCode        string                   `json:"fiscalCode,omitempty"`
	BillingAddress    models.TenantAddress     `json:"billingAddress,omitempty"`
	FatturaPA         *models.FatturaPAProfile `json:"fatturaPA,omitempty"`
}

type billingIdentityOutput struct {
	Body BillingIdentityDTO
}

type setMyBillingIdentityInput struct {
	Body struct {
		IsCompany      *bool                    `json:"isCompany,omitempty" doc:"Legal-entity discriminator: false=natural person/sole-proprietor, true=corporation"`
		LegalName      *string                  `json:"legalName,omitempty"`
		VATNumber      *string                  `json:"vatNumber,omitempty"`
		FiscalCode     *string                  `json:"fiscalCode,omitempty"`
		BillingAddress *models.TenantAddress    `json:"billingAddress,omitempty"`
		FatturaPA      *models.FatturaPAProfile `json:"fatturaPA,omitempty" doc:"FatturaPA routing sub-document — required when IsItalianBillable is true"`
	}
}

type setMyItalianBillableInput struct {
	Body struct {
		Enabled bool `json:"enabled"`
	}
}

// RegisterClientRoutes mounts the Tier-2 self-service billing-identity surface
// on the client audience. Each handler resolves the caller's personal tenant
// via EnsureTenantForUser (lazy provisioning), then delegates to the same
// service methods the admin endpoints call. Tier-2 users never see another
// tenant's data — the personal tenant is keyed by the authenticated userUUID.
func (h *Handler) RegisterClientRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-my-billing-identity",
		Method:      http.MethodGet,
		Path:        "/v1/me/billing-identity",
		Summary:     "Read the caller's billing identity",
		Description: "Returns the billing-identity sub-document of the caller's personal tenant. Lazy-provisions the personal tenant on first call.",
		Tags:        []string{"Tenants"},
	}, h.getMyBillingIdentity)

	huma.Register(api, huma.Operation{
		OperationID: "set-my-billing-identity",
		Method:      http.MethodPatch,
		Path:        "/v1/me/billing-identity",
		Summary:     "Update the caller's billing identity",
		Description: "Patches IsCompany, LegalName, VAT/fiscal codes, billing address, and the FatturaPA routing sub-document on the caller's personal tenant. All fields optional; nil leaves the existing value. FatturaPA is wholesale-replaced when present.",
		Tags:        []string{"Tenants"},
	}, h.setMyBillingIdentity)

	huma.Register(api, huma.Operation{
		OperationID: "set-my-italian-billable",
		Method:      http.MethodPost,
		Path:        "/v1/me/italian-billable",
		Summary:     "Toggle the caller's Italian-billable flag",
		Description: "Flips Tenant.IsItalianBillable on the caller's personal tenant. Enabling requires a FatturaPA profile with CodiceDestinatario or PECDestinatario (422 otherwise); disabling is unconditional.",
		Tags:        []string{"Tenants"},
	}, h.setMyItalianBillable)
}

func (h *Handler) resolveCallerTenant(ctx context.Context) (*models.Tenant, error) {
	userUUID, ok := ctxauth.GetUserUUID(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not authenticated")
	}
	personal, err := h.svc.EnsureTenantForUser(ctx, userUUID)
	if err != nil {
		// With external provisioning set to manual, a Tier-2 caller with no
		// admin-assigned tenant is not auto-provisioned — surface a clean 409
		// instead of a 500 so the client UI can prompt "contact your operator".
		// Same stable code as the Tier-1 single-mode lock, but its own fixed
		// detail: `single` is not even a valid external.mode value, so the
		// Tier-1 wording ("configured for a single tenant of this tier")
		// would be false for this caller.
		if errors.Is(err, services.ErrProvisioningLocked) {
			return nil, errcode.Conflict(errcode.TenantProvisioningLocked, "No tenant is provisioned for this account: client-tenant provisioning is administrator-assigned on this platform. An administrator must assign you a tenant.")
		}
		return nil, huma.Error500InternalServerError("failed to resolve personal tenant", err)
	}
	t, err := h.svc.GetTenantModel(ctx, personal.UUID)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load personal tenant", err)
	}
	return t, nil
}

func tenantToBillingIdentityDTO(t *models.Tenant) BillingIdentityDTO {
	return BillingIdentityDTO{
		TenantID:          t.UUID,
		IsCompany:         t.IsCompany,
		IsItalianBillable: t.IsItalianBillable,
		LegalName:         t.LegalName,
		VATNumber:         t.VATNumber,
		FiscalCode:        t.FiscalCode,
		BillingAddress:    t.BillingAddress,
		FatturaPA:         t.FatturaPA,
	}
}

func (h *Handler) getMyBillingIdentity(ctx context.Context, _ *struct{}) (*billingIdentityOutput, error) {
	t, err := h.resolveCallerTenant(ctx)
	if err != nil {
		return nil, err
	}
	return &billingIdentityOutput{Body: tenantToBillingIdentityDTO(t)}, nil
}

func (h *Handler) setMyBillingIdentity(ctx context.Context, in *setMyBillingIdentityInput) (*billingIdentityOutput, error) {
	t, err := h.resolveCallerTenant(ctx)
	if err != nil {
		return nil, err
	}
	svcInput := services.SetBillingIdentityInput{
		IsCompany:      in.Body.IsCompany,
		LegalName:      in.Body.LegalName,
		VATNumber:      in.Body.VATNumber,
		FiscalCode:     in.Body.FiscalCode,
		BillingAddress: in.Body.BillingAddress,
		FatturaPA:      in.Body.FatturaPA,
	}
	if err := h.svc.SetBillingIdentity(ctx, t.UUID, svcInput); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, huma.Error404NotFound("tenant not found")
		}
		return nil, tenantInternalError(ctx, "update the billing identity", err)
	}
	updated, err := h.svc.GetTenantModel(ctx, t.UUID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &billingIdentityOutput{Body: tenantToBillingIdentityDTO(updated)}, nil
}

func (h *Handler) setMyItalianBillable(ctx context.Context, in *setMyItalianBillableInput) (*billingIdentityOutput, error) {
	t, err := h.resolveCallerTenant(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.svc.SetItalianBillable(ctx, t.UUID, in.Body.Enabled); err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, huma.Error404NotFound("tenant not found")
		case errors.Is(err, services.ErrItalianBillableMissingProfile):
			return nil, huma.Error422UnprocessableEntity("A FatturaPA routing profile is required before enabling Italian billable mode")
		default:
			return nil, tenantInternalError(ctx, "update Italian billable mode", err)
		}
	}
	updated, err := h.svc.GetTenantModel(ctx, t.UUID)
	if err != nil {
		return nil, huma.Error404NotFound("tenant not found")
	}
	return &billingIdentityOutput{Body: tenantToBillingIdentityDTO(updated)}, nil
}
