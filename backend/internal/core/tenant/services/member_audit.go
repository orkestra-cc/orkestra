package services

import (
	"context"
	"errors"

	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// Audit actions of the membership writes added next to the existing
// tenant.member.attached and tenant.member.invite_accepted. The
// vocabulary block in compliance/models/audit_event.go declares the same
// strings (tenant.membership.removed and .invited were declared there
// before anything emitted them); this package cannot import it.
const (
	auditActionMembershipRemoved = "tenant.membership.removed"
	auditActionMemberRoleChanged = "tenant.member.role_changed"
	auditActionMembershipInvited = "tenant.membership.invited"
	auditActionInviteRevoked     = "tenant.membership.invite_revoked"
	auditActionInviteAccepted    = "tenant.member.invite_accepted"
	auditActionMemberAttached    = "tenant.member.attached"

	// Lifecycle actions a member route may refuse: the same strings as
	// compliance's ActionTenantDeleted / ActionTenantPlanChanged.
	AuditActionTenantDeleted     = "tenant.deleted"
	AuditActionTenantPlanChanged = "tenant.plan.changed"

	auditResourceMembership = "tenant_membership"
	auditResourceInvite     = "tenant_invite"
)

// markImpersonation adds to metadata the fact that the write was made
// while impersonating the tenant (ctxauth.IsImpersonating), and which
// tenant was impersonated. The actor of the row stays the authenticated
// user. A no-op for a member acting in their own tenant.
func markImpersonation(ctx context.Context, metadata map[string]any) {
	if !ctxauth.IsImpersonating(ctx) {
		return
	}
	metadata["impersonated"] = true
	if t, ok := ctxauth.GetTenantID(ctx); ok && t != "" {
		metadata["impersonatedTenantId"] = t
	}
}

// emitMemberAudit writes one row for a membership or invite write, on the
// model of tenant.member.attached: the tenant, the actor's UUID and e-mail
// from the request (as the tenant lifecycle rows carry them), the resource
// and what changed. The subject of the write stays a UUID in the metadata.
// An empty actor is a system write (ActorType "system", no actor UUID).
func (s *Service) emitMemberAudit(ctx context.Context, tenantUUID, action, outcome, resourceType, resourceID string, metadata map[string]any) {
	if s.auditSink == nil {
		return
	}
	actor, email, actorType := actorFromContext(ctx)
	markImpersonation(ctx, metadata)
	s.emitAudit(ctx, iface.AuditEvent{
		TenantID:     tenantUUID,
		ActorUserID:  actor,
		ActorEmail:   email,
		ActorType:    actorType,
		Action:       action,
		Outcome:      outcome,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Metadata:     metadata,
	})
}

// AuditMemberRemovalDenied records a member removal refused by the member
// route (tenant.primary_owner_protected, tenant.member_not_removable) with
// the existing denied-event convention: the action of the success, Outcome
// "denied", the error code in metadata.code (see emitDefaultGuardDenied).
func (s *Service) AuditMemberRemovalDenied(ctx context.Context, tenantUUID, userUUID, code string) {
	s.emitMemberAudit(ctx, tenantUUID, auditActionMembershipRemoved, "denied", auditResourceMembership, "",
		map[string]any{"userUUID": userUUID, "code": code})
}

// AuditLifecycleDenied records an archive (tenant.deleted) or a plan
// change (tenant.plan.changed) of an internal tenant that the member route
// refused because the caller is neither its primary owner nor a platform
// tenant administrator (tenant.primary_owner_required). Same denied-event
// convention as AuditMemberRemovalDenied.
func (s *Service) AuditLifecycleDenied(ctx context.Context, tenantUUID, action, code string) {
	s.emitMemberAudit(ctx, tenantUUID, action, "denied", "tenant", tenantUUID,
		map[string]any{"code": code})
}

// auditInviteNotGrantable records an invite refused because its role carries
// permissions the inviter does not hold in the tenant (ErrRoleNotGrantable:
// the authz cascade rule, checked against the inviter because the
// acceptance binds as the platform granter), at creation
// (tenant.membership.invited) or at acceptance
// (tenant.member.invite_accepted). Same denied-event convention as
// AuditMemberRemovalDenied, with what the success row carries — the role
// and the inviter, never the invitee's e-mail — and the code. Any other
// error writes no row.
func (s *Service) auditInviteNotGrantable(ctx context.Context, tenantUUID, action, inviteUUID, role, invitedBy string, err error) {
	if !errors.Is(err, ErrRoleNotGrantable) {
		return
	}
	s.emitMemberAudit(ctx, tenantUUID, action, "denied", auditResourceInvite, inviteUUID,
		map[string]any{"role": role, "invitedBy": invitedBy, "code": errcode.TenantRoleNotGrantable})
}

// auditRoleRefused records a member write refused because of the role it
// names: not a role a tenant membership may carry (ErrTenantRoleInvalid —
// a platform role such as administrator, free text, more than one role on
// an invite) or the owner flag without org_owner
// (ErrOwnerFlagRequiresOwnerRole). Same denied-event convention as
// AuditMemberRemovalDenied, with what the success row of action carries
// and the code; the twin of the authz grant of a platform role in a
// tenant. Any other error writes no row.
//
// resourceID is the invite at acceptance and empty otherwise (nothing was
// written yet).
func (s *Service) auditRoleRefused(ctx context.Context, tenantUUID, action, resourceType, resourceID string, metadata map[string]any, err error) {
	var code string
	switch {
	case errors.Is(err, ErrTenantRoleInvalid):
		code = errcode.TenantRoleInvalid
	case errors.Is(err, ErrOwnerFlagRequiresOwnerRole):
		code = errcode.TenantOwnerFlagRequiresOwnerRole
	default:
		return
	}
	metadata["code"] = code
	s.emitMemberAudit(ctx, tenantUUID, action, "denied", resourceType, resourceID, metadata)
}

// auditRoleListMax bounds the roles a denied row copies from a request:
// the list is the client's, and the trail is not its store.
const auditRoleListMax = 10

// auditRoles puts the roles a refused request named in metadata, at most
// auditRoleListMax of them, with rolesCount when the request named more.
func auditRoles(metadata map[string]any, roles []string) map[string]any {
	if len(roles) > auditRoleListMax {
		metadata["rolesCount"] = len(roles)
		roles = roles[:auditRoleListMax]
	}
	metadata["roles"] = append([]string(nil), roles...)
	return metadata
}
