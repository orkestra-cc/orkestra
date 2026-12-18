package services

import (
	"context"
	"testing"

	"github.com/orkestra/backend/internal/core/authz/cedar"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
)

// An invite is checked again when it is accepted (CanGrantTenantRole), with
// the INVITER as actor but in the request of the person accepting it. With
// system.tenants.admin in CEDAR_ENFORCE_ACTIONS the inviter's platform
// exemption was asked of Cedar about another user than the caller: the
// engine leaves the session attributes unset then (no MFA), so
// abac.require_mfa_for_admin_suffix denied it, and an org_owner invite sent
// by a platform administrator was refused at acceptance with
// tenant.role_not_grantable. The inviter's own session met Cedar when the
// invite was sent; at acceptance their exemption is read from the role
// table. A check about the caller keeps Cedar's verdict.
func TestCanGrantTenantRole_PlatformInviterUnderCedarEnforce(t *testing.T) {
	svc, repo := newTier1Service(t, staticRoleLookup("administrator"))
	eng, err := cedar.New("development")
	if err != nil {
		t.Fatalf("cedar engine: %v", err)
	}
	svc.cedarEngine = eng
	svc.enforcedActions = map[string]struct{}{permTenantsAdmin: {}}
	_ = svc.RegisterPermissions(context.Background(), []iface.PermissionSpec{
		{Key: "system.tenants.admin", Module: "tenant", System: true},
		{Key: "tenant.read", Module: "tenant"},
		{Key: "tenant.delete", Module: "tenant"},
		{Key: "authz.binding.admin", Module: "authz"},
	})
	repo.seedRole("r-owner", "org_owner", true, []string{"tenant.read", "tenant.delete", "authz.binding.admin"}, "")

	accepting := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-invitee")
	if ok, err := svc.CanGrantTenantRole(accepting, "u-platform", "t-1", "org_owner"); err != nil || !ok {
		t.Fatalf("accepting a platform administrator's invite = %v, %v; want true", ok, err)
	}

	// The administrator asking for themselves, in a session without a
	// second factor: Cedar's MFA forbid still applies.
	self := context.WithValue(context.Background(), ctxauth.KeyUserUUID, "u-platform")
	if ok, err := svc.CanGrantTenantRole(self, "u-platform", "t-1", "org_owner"); err != nil || ok {
		t.Fatalf("an administrator without MFA asking for themselves = %v, %v; want false", ok, err)
	}
}
