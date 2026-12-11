package handlers

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

// keyAuthz grants exactly the (tenant, key) pairs it holds; tenant "" is
// the global scope system.tenants.admin is checked at.
type keyAuthz struct {
	grants map[[2]string]bool
	err    error
	asked  [][2]string
}

func (k *keyAuthz) HasPermission(_ context.Context, _, tenant, key string) (bool, error) {
	k.asked = append(k.asked, [2]string{tenant, key})
	return k.grants[[2]string{tenant, key}], k.err
}
func (k *keyAuthz) GetEffectivePermissions(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (k *keyAuthz) RegisterPermissions(context.Context, []iface.PermissionSpec) error { return nil }

func keyRegistry(k *keyAuthz) *module.ServiceRegistry {
	reg := module.NewServiceRegistry()
	reg.Register(module.ServiceAuthzProvider, iface.AuthzProvider(k))
	return reg
}

func memberListSvc(listed *int) *fakeTenantSvc {
	return &fakeTenantSvc{
		listMembersFn: func(context.Context, string) ([]models.TenantMembership, error) {
			*listed++
			return []models.TenantMembership{{UserUUID: "u-1", TenantUUID: "t-1"}}, nil
		},
		defaultTenantUUIDFn: func(context.Context) (string, error) { return "", nil },
		getTenantFn: func(context.Context, string) (*iface.Tenant, error) {
			return nil, errors.New("no tenant: e-mail enrichment skipped")
		},
	}
}

// ===== The member list =====
//
// The route stays behind tenant.read (a membership in the resolved tenant);
// the handler then requires tenant.member.read there (org_owner, org_admin)
// or system.tenants.admin (a platform tenant administrator who is a member
// with any role). org_member and org_viewer get 403.

func TestListMembersScoped_RefusedWithoutMemberRead(t *testing.T) {
	t.Parallel()
	var listed int
	h := New(memberListSvc(&listed), keyRegistry(&keyAuthz{grants: map[[2]string]bool{}}))
	_, err := h.listMembersScoped(scopedCtx("u-member", "t-1"), &tenantIDPath{TenantID: "t-1"})
	assertStatus(t, err, 403)
	if listed != 0 {
		t.Fatalf("members were listed for a caller without tenant.member.read")
	}
}

func TestListMembersScoped_AllowedWithMemberRead(t *testing.T) {
	t.Parallel()
	var listed int
	k := &keyAuthz{grants: map[[2]string]bool{{"t-1", "tenant.member.read"}: true}}
	h := New(memberListSvc(&listed), keyRegistry(k))
	out, err := h.listMembersScoped(scopedCtx("u-admin", "t-1"), &tenantIDPath{TenantID: "t-1"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if listed != 1 || len(out.Body.Members) != 1 {
		t.Fatalf("listed=%d members=%v", listed, out.Body.Members)
	}
}

func TestListMembersScoped_AllowedForPlatformTenantAdmin(t *testing.T) {
	t.Parallel()
	var listed int
	k := &keyAuthz{grants: map[[2]string]bool{{"", "system.tenants.admin"}: true}}
	h := New(memberListSvc(&listed), keyRegistry(k))
	if _, err := h.listMembersScoped(scopedCtx("u-platform", "t-1"), &tenantIDPath{TenantID: "t-1"}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if listed != 1 {
		t.Fatalf("listed=%d, want 1", listed)
	}
}

// A failing check is not a yes.
func TestListMembersScoped_CheckFailureFailsClosed(t *testing.T) {
	t.Parallel()
	var listed int
	k := &keyAuthz{grants: map[[2]string]bool{{"t-1", "tenant.member.read"}: true}, err: errors.New("redis down")}
	h := New(memberListSvc(&listed), keyRegistry(k))
	if _, err := h.listMembersScoped(scopedCtx("u-1", "t-1"), &tenantIDPath{TenantID: "t-1"}); err == nil {
		t.Fatal("a failed permission check listed the members")
	}
	if listed != 0 {
		t.Fatalf("listed=%d", listed)
	}
}
