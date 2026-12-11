package services

import (
	"context"
	"errors"
	"slices"

	"github.com/orkestra/backend/internal/core/authz/models"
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
)

// The compliance module finds the service through this interface: a
// signature drift would otherwise drop the sink silently.
var _ iface.AuditSinkSetter = (*Service)(nil)

// SetAuditSink wires the compliance audit sink post-construction
// (iface.AuditSinkSetter). Optional: a nil sink makes every emit a no-op.
func (s *Service) SetAuditSink(sink iface.AuditSink) { s.auditSink = sink }

// emitAudit writes one row for a role or binding write, on the model of
// the tenant module's tenant.member.attached: the tenant, the actor's UUID
// (never their e-mail), the resource, and the metadata needed to
// reconstruct the change. A write made while impersonating the tenant
// (ctxauth.IsImpersonating) says so; the actor is always the authenticated
// user. Best effort like every emit: the sink never fails the write.
func (s *Service) emitAudit(ctx context.Context, tenantID, actor, action, outcome, resourceType, resourceID string, metadata map[string]any) {
	if s.auditSink == nil {
		return
	}
	actorType := "user"
	if actor == "" || actor == granterSystem {
		actor, actorType = "", "system"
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
		ActorType:    actorType,
		Action:       action,
		Outcome:      outcome,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Metadata:     metadata,
	})
}

// deniedAuditCode maps the refusals this module records to their error
// code. Only the cascade rule read backwards and the primary-owner guard
// are recorded, with the existing denied-event convention (the action of
// the success, Outcome "denied", metadata.code — see the tenant module's
// emitDefaultGuardDenied); every other error writes no row.
func deniedAuditCode(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrRoleNotChangeable):
		return errcode.AuthzRoleNotChangeable, true
	case errors.Is(err, ErrBindingNotRevocable):
		return errcode.AuthzBindingNotRevocable, true
	case errors.Is(err, ErrPrimaryOwnerProtected):
		return errcode.TenantPrimaryOwnerProtected, true
	}
	return "", false
}

// emitDenied records err as a denied write when it is one of the recorded
// refusals; any other error is ignored.
func (s *Service) emitDenied(ctx context.Context, tenantID, actor, action, resourceType, resourceID string, err error, metadata map[string]any) {
	code, ok := deniedAuditCode(err)
	if !ok {
		return
	}
	metadata["code"] = code
	s.emitAudit(ctx, tenantID, actor, action, "denied", resourceType, resourceID, metadata)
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
