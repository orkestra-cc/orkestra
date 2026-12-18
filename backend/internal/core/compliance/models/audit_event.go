// Package models defines the audit-event record that powers SOC2 evidence
// collection, GDPR data-subject audit trails, and the platform admin's
// audit view. Phase 4.1 lands the append-only write path and the admin read
// surface; later Phase-4 commits build DSR exports and retention policy on
// top of this same collection.
package models

import "time"

// AuditEventsCollection is the MongoDB collection backing the append-only
// audit trail. One document per emitted event.
const AuditEventsCollection = "compliance_audit_events"

// ActorType classifies who caused the event. Platform-scoped events without
// an authenticated principal (cron jobs, webhooks) are stamped "system".
// Anonymous public endpoints (signup, OIDC start) are stamped "anonymous".
const (
	ActorTypeUser      = "user"
	ActorTypeSystem    = "system"
	ActorTypeAnonymous = "anonymous"
)

// Outcome is the coarse-grained result of the audited action. Distinct from
// HTTP status — a request that reached the handler and was denied by an
// authz gate is "denied", not "failure". "failure" is reserved for errors
// that happened after authorization passed.
const (
	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	OutcomeDenied  = "denied"
)

// AuditEvent is the persistent shape of a single audit trail row. Fields
// are denormalized on purpose so the SOC2 evidence queries don't require
// joins — retention is enforced via a TTL index on Timestamp.
type AuditEvent struct {
	UUID         string         `bson:"uuid" json:"uuid"`
	TenantID     string         `bson:"tenantId,omitempty" json:"tenantId,omitempty"`
	TenantKind   string         `bson:"tenantKind,omitempty" json:"tenantKind,omitempty"`
	ActorUserID  string         `bson:"actorUserId,omitempty" json:"actorUserId,omitempty"`
	ActorEmail   string         `bson:"actorEmail,omitempty" json:"actorEmail,omitempty"`
	ActorType    string         `bson:"actorType" json:"actorType"`
	Action       string         `bson:"action" json:"action"`
	ResourceType string         `bson:"resourceType,omitempty" json:"resourceType,omitempty"`
	ResourceID   string         `bson:"resourceId,omitempty" json:"resourceId,omitempty"`
	Outcome      string         `bson:"outcome" json:"outcome"`
	IPAddress    string         `bson:"ipAddress,omitempty" json:"ipAddress,omitempty"`
	UserAgent    string         `bson:"userAgent,omitempty" json:"userAgent,omitempty"`
	Metadata     map[string]any `bson:"metadata,omitempty" json:"metadata,omitempty"`
	Timestamp    time.Time      `bson:"timestamp" json:"timestamp"`
}

// Action constants — the vocabulary the emitter and reader agree on. Kept
// dotted hierarchy-style so filtering by prefix picks up an action family.
const (
	// auth.*
	ActionAuthLoginSucceeded     = "auth.login.succeeded"
	ActionAuthLoginFailed        = "auth.login.failed"
	ActionAuthLogout             = "auth.logout"
	ActionAuthPasswordAdded      = "auth.password.added"
	ActionAuthPasswordChanged    = "auth.password.changed"
	ActionAuthPasswordResetStart = "auth.password.reset_requested"
	ActionAuthPasswordResetDone  = "auth.password.reset_completed"
	ActionAuthEmailVerified      = "auth.email.verified"
	ActionAuthMFAEnrolled        = "auth.mfa.enrolled"
	ActionAuthMFAVerified        = "auth.mfa.verified"
	ActionAuthMFARemoved         = "auth.mfa.removed"
	ActionAuthMFAReset           = "auth.mfa.reset"
	ActionAuthMFAResetFailed     = "auth.mfa.reset_failed"
	// The three credential changes the auth module started emitting with
	// spec §4.2 D13. Declared here for the same reason as their four
	// siblings above: this block is the vocabulary the emitter and the
	// reader agree on. The emitter (authEventComplianceAction, auth
	// module) writes the literals — it cannot import this package.
	ActionAuthMFAReplaced          = "auth.mfa.replaced"
	ActionAuthMFAPasskeyRegistered = "auth.mfa.passkey_registered"
	ActionAuthMFAPasskeyRemoved    = "auth.mfa.passkey_removed"

	// tenant.* — tenant.deleted and tenant.plan.changed also have a denied
	// row, written by the tenant service when the member route refuses an
	// internal tenant's archive or plan change to a caller who is neither
	// its primary owner nor a platform tenant administrator (metadata.code
	// tenant.primary_owner_required). A plan change that succeeds, by any
	// route, writes tenant.plan.changed with previousPlan and plan.
	ActionTenantProvisioned = "tenant.lifecycle.provisioned"
	ActionTenantActivated   = "tenant.lifecycle.activated"
	ActionTenantSuspended   = "tenant.lifecycle.suspended"
	ActionTenantArchived    = "tenant.lifecycle.archived"
	ActionTenantPurged      = "tenant.lifecycle.purged"
	ActionTenantUpdated     = "tenant.updated"
	ActionTenantDeleted     = "tenant.deleted"
	ActionTenantPlanChanged = "tenant.plan.changed"

	// membership.* — emitted by the tenant service (member_audit.go), which
	// writes the literals: it cannot import this package. Every write on a
	// membership or an invite leaves one row; the removal also has a denied
	// row (metadata.code tenant.primary_owner_protected or
	// tenant.member_not_removable), an invite whose role the inviter could
	// not grant has one (tenant.role_not_grantable), and so do an attach,
	// a role change or an invite naming a role a membership may not carry
	// (tenant.role_invalid, tenant.owner_flag_requires_owner_role). A
	// write made while impersonating the
	// tenant carries metadata.impersonated = true and
	// metadata.impersonatedTenantId.
	ActionMembershipInvited       = "tenant.membership.invited"
	ActionMembershipJoined        = "tenant.membership.joined"
	ActionMembershipRemoved       = "tenant.membership.removed"
	ActionMembershipInviteRevoked = "tenant.membership.invite_revoked"
	ActionMemberAttached          = "tenant.member.attached"
	ActionMemberRoleChanged       = "tenant.member.role_changed"
	ActionMemberInviteAccepted    = "tenant.member.invite_accepted"

	// authz.* — emitted by the authz service (services/audit.go), same
	// literals rule. Every refusal of a role or binding write has a denied
	// row with the code of the refusal in metadata.code (the table in the
	// authz AGENTS.md, «Audit trail»), e.g. authz.role_not_changeable,
	// authz.binding_not_revocable, authz.permissions_not_held,
	// authz.platform_role_not_grantable_in_tenant, authz.role_not_found
	// and authz.role_not_in_tenant (a custom role of another tenant,
	// answered to the client as a role that does not exist).
	// Bindings the tenant module creates or drops for a membership write
	// (attach, role change, removal) add no row of their own.
	ActionAuthzRoleCreated    = "authz.role.created"
	ActionAuthzRoleUpdated    = "authz.role.updated"
	ActionAuthzRoleDeleted    = "authz.role.deleted"
	ActionAuthzBindingGranted = "authz.binding.granted"
	ActionAuthzBindingRevoked = "authz.binding.revoked"

	// identity.*
	ActionIdentityIdPCreated  = "identity.idp.created"
	ActionIdentityIdPUpdated  = "identity.idp.updated"
	ActionIdentityIdPDeleted  = "identity.idp.deleted"
	ActionIdentityOIDCLogin   = "identity.oidc.login"
	ActionIdentitySCIMRotated = "identity.scim.token_rotated"

	// onboarding.*
	ActionOnboardingRegistered = "onboarding.register.completed"
)
