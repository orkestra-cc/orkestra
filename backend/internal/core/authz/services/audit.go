package services

import (
	"context"
	"errors"
	"slices"

	"github.com/orkestra/backend/internal/core/authz/models"
	"github.com/orkestra/backend/internal/core/authz/repository"
	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// Audit actions of the role and binding writes. The vocabulary block in
// compliance/models/audit_event.go declares the same strings; this package
// cannot import it.
const (
	auditActionRoleCreated    = "authz.role.created"
	auditActionRoleUpdated    = "authz.role.updated"
	auditActionRoleDeleted    = "authz.role.deleted"
	auditActionBindingGranted = "authz.binding.granted"
	auditActionBindingRevoked = "authz.binding.revoked"

	auditResourceRole    = "authz_role"
	auditResourceBinding = "authz_binding"

	// auditCodePermissionsNotHeld names, in metadata.code of a denied row,
	// a refusal of the cascade rule read forwards
	// (ErrInsufficientPermissionsToGrant): a role written or a binding
	// granted would confer a permission the actor does not hold. It lives
	// in the audit trail only: the 403 those writes answer carries no code,
	// and this change leaves the answer as it is.
	auditCodePermissionsNotHeld = "authz.permissions_not_held"

	// The codes below name, in metadata.code of a denied row, the other
	// refusals of a role or binding write. Like
	// authz.permissions_not_held they live in the audit trail only: the
	// answers those refusals give are unchanged, and most carry no code.
	//
	// authz.role_not_in_tenant is the one that must never reach a client:
	// the role of another tenant is answered exactly like a role that does
	// not exist (404 "role not found"). The trail tells the two
	// apart because only the platform reads it (GET /v1/admin/audit-events,
	// system.compliance.audit.read), and the platform sees both tenants.
	auditCodeRoleNotFound            = "authz.role_not_found"
	auditCodeRoleNotInTenant         = "authz.role_not_in_tenant"
	auditCodeBindingNotFound         = "authz.binding_not_found"
	auditCodeRoleInactive            = "authz.role_inactive"
	auditCodeRoleExists              = "authz.role_exists"
	auditCodeRoleNameRequired        = "authz.role_name_required"
	auditCodeRolePermissionsRequired = "authz.role_permissions_required"
	auditCodeSystemRoleImmutable     = "authz.system_role_immutable"
	auditCodeGranterRequired         = "authz.granter_required"
	auditCodeBindingUserRequired     = "authz.binding_user_required"
	auditCodeBindingExists           = "authz.binding_exists"
)

// The compliance module finds the service through this interface: a
// signature drift would otherwise drop the sink silently.
var _ iface.AuditSinkSetter = (*Service)(nil)

// SetAuditSink wires the compliance audit sink post-construction
// (iface.AuditSinkSetter). Optional: a nil sink makes every emit a no-op.
func (s *Service) SetAuditSink(sink iface.AuditSink) { s.auditSink = sink }

// emitAudit writes one row for a role or binding write, on the model of
// the tenant module's tenant.member.attached: the tenant, the actor's UUID
// and, when the actor is the request's user, their e-mail (as the tenant
// lifecycle and auth rows of the same trail carry it), the resource, and
// the metadata needed to reconstruct the change. A write made while
// impersonating the tenant (ctxauth.IsImpersonating) says so; the actor is
// always the authenticated user. Best effort like every emit: the sink
// never fails the write.
func (s *Service) emitAudit(ctx context.Context, tenantID, actor, action, outcome, resourceType, resourceID string, metadata map[string]any) {
	if s.auditSink == nil {
		return
	}
	actorType := "user"
	if actor == "" || actor == granterSystem {
		actor, actorType = "", "system"
	}
	actorEmail := ""
	if reqUser, ok := ctxauth.GetUserUUID(ctx); ok && actor != "" && reqUser == actor {
		actorEmail, _ = ctxauth.GetUserEmail(ctx)
	}
	if ctxauth.IsImpersonating(ctx) {
		metadata["impersonated"] = true
		if t, ok := ctxauth.GetTenantID(ctx); ok && t != "" {
			metadata["impersonatedTenantId"] = t
		}
	}
	s.auditSink.Emit(ctx, iface.AuditEvent{
		TenantID:     tenantID,
		ActorUserID:  actor,
		ActorEmail:   actorEmail,
		ActorType:    actorType,
		Action:       action,
		Outcome:      outcome,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Metadata:     metadata,
	})
}

// deniedAuditCode maps a refusal of a role or binding write to the code of
// its denied row, with the existing denied-event convention (the action of
// the success, Outcome "denied", metadata.code — see the tenant module's
// emitDefaultGuardDenied). Every refusal of the request is recorded: the
// cascade rule both ways, the primary-owner guard, the tenant and scope
// rules of a grant, validation, and a role or binding that is not there.
// A failure of the server (the cache gate's 503, a store error) is not a
// refusal and writes no row. action tells which resource a "not found" is
// about: the binding of a revocation, otherwise the role.
func deniedAuditCode(err error, action string) (string, bool) {
	switch {
	case errors.Is(err, ErrTenantAdminGrantReserved):
		return errcode.AuthzTenantAdminGrantReserved, true
	case errors.Is(err, ErrInsufficientPermissionsToGrant):
		return auditCodePermissionsNotHeld, true
	case errors.Is(err, ErrRoleNotChangeable):
		return errcode.AuthzRoleNotChangeable, true
	case errors.Is(err, ErrBindingNotRevocable):
		return errcode.AuthzBindingNotRevocable, true
	case errors.Is(err, ErrPrimaryOwnerProtected):
		return errcode.TenantPrimaryOwnerProtected, true
	case errors.Is(err, ErrPlatformAdminRequired):
		return errcode.AuthzPlatformAdminRequired, true
	case errors.Is(err, ErrUnknownPermission):
		return errcode.AuthzPermissionUnknown, true
	case errors.Is(err, ErrSystemPermissionInCustomRole):
		return errcode.AuthzSystemPermissionForbidden, true
	case errors.Is(err, ErrSystemRoleNotGrantableInTenant):
		return errcode.AuthzPlatformRoleNotGrantableInTenant, true
	case errors.Is(err, ErrTenantRoleNotGrantableGlobally):
		return errcode.AuthzTenantRoleNotGrantableGlobally, true
	case errors.Is(err, ErrRoleInactive):
		return auditCodeRoleInactive, true
	case errors.Is(err, ErrSystemRoleImmutable):
		return auditCodeSystemRoleImmutable, true
	case errors.Is(err, ErrRoleNameRequired):
		return auditCodeRoleNameRequired, true
	case errors.Is(err, ErrRolePermissionsRequired):
		return auditCodeRolePermissionsRequired, true
	// No request reaches this with a real user: the handlers pass an empty
	// actor only for a reserved subject, so its row reads actorType
	// "system" with this code, which says why.
	case errors.Is(err, ErrGranterRequired):
		return auditCodeGranterRequired, true
	case errors.Is(err, ErrBindingUserRequired):
		return auditCodeBindingUserRequired, true
	case errors.Is(err, ErrBindingExists):
		return auditCodeBindingExists, true
	case errors.Is(err, repository.ErrRoleExists):
		return auditCodeRoleExists, true
	// errRoleNotInTenant wraps repository.ErrNotFound: before it.
	case errors.Is(err, errRoleNotInTenant):
		return auditCodeRoleNotInTenant, true
	case errors.Is(err, repository.ErrNotFound):
		if action == auditActionBindingRevoked {
			return auditCodeBindingNotFound, true
		}
		return auditCodeRoleNotFound, true
	}
	return "", false
}

// emitDenied records err as a denied write when it is a refusal of the
// request (deniedAuditCode); a failure of the server is ignored.
func (s *Service) emitDenied(ctx context.Context, tenantID, actor, action, resourceType, resourceID string, err error, metadata map[string]any) {
	code, ok := deniedAuditCode(err, action)
	if !ok {
		return
	}
	metadata["code"] = code
	s.emitAudit(ctx, tenantID, actor, action, "denied", resourceType, resourceID, metadata)
}

// deniedRoleMetadata describes the role a refused write named: its name,
// and isSystem for a platform role, as the success row would. Nothing when
// the role was not found or is another tenant's: the row is written in this
// tenant's trail, and the role's name belongs to the other one.
func deniedRoleMetadata(role *models.Role, err error) map[string]any {
	md := map[string]any{}
	if role == nil || errors.Is(err, repository.ErrNotFound) {
		return md
	}
	md["name"] = role.Name
	if role.IsSystem {
		md["isSystem"] = true
	}
	return md
}

// roleUpdateAuditMetadata describes what a role patch changed: the name
// (and the previous one when it moved), whether a system role was
// touched, whether the description changed
// (never its text), the permissions added and removed, and the active
// state before and after.
func roleUpdateAuditMetadata(existing *models.Role, fields map[string]any, input models.UpdateRoleInput) map[string]any {
	md := map[string]any{"name": existing.Name}
	if existing.IsSystem {
		// Platform configuration reached through a tenant path: the row's
		// tenant is the path's, not the scope of the change.
		md["isSystem"] = true
	}
	if name, ok := fields["name"].(string); ok && name != existing.Name {
		md["name"] = name
		md["previousName"] = existing.Name
	}
	if input.Description != nil && *input.Description != existing.Description {
		md["descriptionChanged"] = true
	}
	if perms, ok := fields["permissions"].([]string); ok {
		var added, removed []string
		for _, p := range perms {
			if !slices.Contains(existing.Permissions, p) {
				added = append(added, p)
			}
		}
		for _, p := range existing.Permissions {
			if !slices.Contains(perms, p) {
				removed = append(removed, p)
			}
		}
		if len(added) > 0 {
			md["permissionsAdded"] = added
		}
		if len(removed) > 0 {
			md["permissionsRemoved"] = removed
		}
	}
	if input.IsActive != nil {
		md["previousIsActive"] = existing.IsActive
		md["isActive"] = *input.IsActive
	}
	return md
}

// bindingAuditMetadata names who held which role through the binding.
// Read before the revocation, best effort: a lookup that fails leaves the
// row with the binding UUID only and never fails the revocation.
func (s *Service) bindingAuditMetadata(ctx context.Context, tenantID, bindingUUID string) map[string]any {
	md := map[string]any{}
	if s.auditSink == nil {
		return md
	}
	bindings, err := s.repo.ListBindingsByTenant(ctx, tenantID)
	if err != nil {
		return md
	}
	for _, b := range bindings {
		if b.UUID == bindingUUID {
			md["userUUID"] = b.UserUUID
			md["roleUUID"] = b.RoleUUID
			md["roleName"] = b.RoleName
			break
		}
	}
	return md
}

// emitGrantDenied records a refused binding grant with what the
// authz.binding.granted row of the success carries (the grantee, the role)
// and the code. role is what validateBindingGrant resolved, so the role is
// never read again here: a role of another tenant comes back nil, and a role
// that does not exist too, so both rows carry the requested role UUID and
// nothing else of the role, and both refusals do the same work.
func (s *Service) emitGrantDenied(ctx context.Context, tenantID, grantedBy string, input models.CreateBindingInput, role *models.Role, err error) {
	if s.auditSink == nil {
		return
	}
	md := map[string]any{"userUUID": input.UserUUID, "roleUUID": input.RoleUUID}
	if role != nil {
		md["roleName"] = role.Name
	}
	s.emitDenied(ctx, tenantID, grantedBy, auditActionBindingGranted, auditResourceBinding, "", err, md)
}
