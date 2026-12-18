package services

import (
	"context"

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
// model of tenant.member.attached: the tenant, the actor's UUID from the
// request (never their e-mail), the resource and what changed. An empty
// actor is a system write (ActorType "system", no actor UUID).
func (s *Service) emitMemberAudit(ctx context.Context, tenantUUID, action, outcome, resourceType, resourceID string, metadata map[string]any) {
	if s.auditSink == nil {
		return
	}
	actor, _, actorType := actorFromContext(ctx)
	markImpersonation(ctx, metadata)
	s.emitAudit(ctx, iface.AuditEvent{
		TenantID:     tenantUUID,
		ActorUserID:  actor,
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
// convention as AuditMemberRemovalDenied; the actor is a UUID, never an
// e-mail.
func (s *Service) AuditLifecycleDenied(ctx context.Context, tenantUUID, action, code string) {
	s.emitMemberAudit(ctx, tenantUUID, action, "denied", "tenant", tenantUUID,
		map[string]any{"code": code})
}
