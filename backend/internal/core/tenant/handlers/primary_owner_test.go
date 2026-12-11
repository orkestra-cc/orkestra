package handlers

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/shared/errcode"
	"github.com/orkestra/backend/pkg/sdk/ctxauth"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// scopedCtx mimics a member-surface request: an authenticated user whose
// resolved tenant is tenantID.
func scopedCtx(userUUID, tenantID string) context.Context {
	return context.WithValue(authedCtx(userUUID), ctxauth.KeyTenantID, tenantID)
}

func ownerSvc(removed *[]string) *fakeTenantSvc {
	return &fakeTenantSvc{
		primaryOwnerUUIDFn: func(context.Context, string) (string, error) { return "u-owner", nil },
		removeMemberFn: func(_ context.Context, _, u string) error {
			*removed = append(*removed, u)
			return nil
		},
	}
}

func authzRegistry(allow bool) *module.ServiceRegistry {
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceAuthzProvider, iface.AuthzProvider(&fakeAuthzProvider{hasPermission: allow}))
	return reg
}

// An org_owner holds tenant.member.remove, which used to be enough to remove
// the tenant's primary owner (204). The member route now refuses it.
func TestRemoveMemberScoped_PrimaryOwnerRefusedForTenantActor(t *testing.T) {
	t.Parallel()
	var removed []string
	svc := ownerSvc(&removed)
	h := New(svc, authzRegistry(false))
	_, err := h.removeMemberScoped(scopedCtx("u-co", "t-1"), &removeMemberInput{TenantID: "t-1", UserUUID: "u-owner"})
	assertStatus(t, err, 403)
	assertErrorCode(t, err, errcode.TenantPrimaryOwnerProtected)
	if len(removed) != 0 {
		t.Fatalf("RemoveMember was called for %v", removed)
	}
	if want := [][3]string{{"t-1", "u-owner", errcode.TenantPrimaryOwnerProtected}}; !reflect.DeepEqual(svc.deniedRemovals, want) {
		t.Fatalf("denied removals audited = %v, want %v", svc.deniedRemovals, want)
	}
}

func TestRemoveMemberScoped_OtherMemberStillRemovable(t *testing.T) {
	t.Parallel()
	var removed []string
	h := New(ownerSvc(&removed), authzRegistry(false))
	if _, err := h.removeMemberScoped(scopedCtx("u-owner", "t-1"), &removeMemberInput{TenantID: "t-1", UserUUID: "u-other"}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(removed) != 1 || removed[0] != "u-other" {
		t.Fatalf("removed = %v, want [u-other]", removed)
	}
}

// A platform tenant administrator keeps the power the /v1/admin/tenants
// surface already gives them, on this route too.
func TestRemoveMemberScoped_PrimaryOwnerAllowedForPlatformAdmin(t *testing.T) {
	t.Parallel()
	var removed []string
	h := New(ownerSvc(&removed), authzRegistry(true))
	if _, err := h.removeMemberScoped(scopedCtx("u-admin", "t-1"), &removeMemberInput{TenantID: "t-1", UserUUID: "u-owner"}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(removed) != 1 {
		t.Fatalf("removed = %v, want the owner removed", removed)
	}
}

// An org_admin holds tenant.member.remove but cannot grant org_owner, and
// used to remove an org_owner who is not the primary owner (204). The member
// route now asks whether the actor could grant the target's role, and refuses
// with its own code when not.
func TestRemoveMemberScoped_RefusedWhenActorCannotGrantTargetRole(t *testing.T) {
	t.Parallel()
	var removed []string
	svc := ownerSvc(&removed)
	var asked [3]string
	svc.canRemoveMemberFn = func(_ context.Context, actor, tenant, target string) (bool, error) {
		asked = [3]string{actor, tenant, target}
		return false, nil
	}
	h := New(svc, authzRegistry(false))
	_, err := h.removeMemberScoped(scopedCtx("u-admin", "t-1"), &removeMemberInput{TenantID: "t-1", UserUUID: "u-co-owner"})
	assertStatus(t, err, 403)
	assertErrorCode(t, err, errcode.TenantMemberNotRemovable)
	if len(removed) != 0 {
		t.Fatalf("RemoveMember was called for %v", removed)
	}
	if asked != [3]string{"u-admin", "t-1", "u-co-owner"} {
		t.Fatalf("CanRemoveMember asked %v", asked)
	}
	if want := [][3]string{{"t-1", "u-co-owner", errcode.TenantMemberNotRemovable}}; !reflect.DeepEqual(svc.deniedRemovals, want) {
		t.Fatalf("denied removals audited = %v, want %v", svc.deniedRemovals, want)
	}
}

// A failing check is not a yes: the removal does not happen.
func TestRemoveMemberScoped_CheckFailureFailsClosed(t *testing.T) {
	t.Parallel()
	var removed []string
	svc := ownerSvc(&removed)
	svc.canRemoveMemberFn = func(context.Context, string, string, string) (bool, error) {
		return false, errors.New("mongo down")
	}
	h := New(svc, authzRegistry(false))
	_, err := h.removeMemberScoped(scopedCtx("u-admin", "t-1"), &removeMemberInput{TenantID: "t-1", UserUUID: "u-co-owner"})
	assertStatus(t, err, 500)
	if len(removed) != 0 {
		t.Fatalf("RemoveMember was called for %v", removed)
	}
	if len(svc.deniedRemovals) != 0 {
		t.Fatalf("a failed check was audited as a refusal: %v", svc.deniedRemovals)
	}
}
