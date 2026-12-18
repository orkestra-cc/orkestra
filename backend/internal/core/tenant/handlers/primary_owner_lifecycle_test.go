package handlers

import (
	"context"
	"reflect"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/shared/errcode"
)

// ===== Archiving an internal tenant and changing its plan =====
//
// tenant.delete and tenant.plan.update are tenant keys: every org_owner holds
// both, org_admin the second. Before the decision any of them archived an
// internal tenant (DELETE /v1/tenants/{id}, 204) or changed its plan
// (PATCH .../plan, 200). Now only the primary owner (ownerUserUUID) and a
// platform tenant administrator (system.tenants.admin) may; anyone else gets
// 403 tenant.primary_owner_required. External tenants are unchanged.

func lifecycleSvc(kind models.TenantKind, deleted, planned *[]string) *fakeTenantSvc {
	return &fakeTenantSvc{
		getTenantModelFn: func(_ context.Context, id string) (*models.Tenant, error) {
			return &models.Tenant{UUID: id, Kind: kind, OwnerUserUUID: "u-owner", Plan: "pro"}, nil
		},
		deleteTenantFn: func(_ context.Context, id string) error {
			*deleted = append(*deleted, id)
			return nil
		},
		updatePlanFn: func(_ context.Context, id string, _ models.UpdatePlanInput) error {
			*planned = append(*planned, id)
			return nil
		},
		defaultTenantUUIDFn: func(context.Context) (string, error) { return "", nil },
	}
}

func planInput(tenant string) *updatePlanInput {
	in := &updatePlanInput{TenantID: tenant}
	in.Body.Plan = "enterprise"
	return in
}

func TestLifecycle_InternalTenant_CoOwnerRefused(t *testing.T) {
	t.Parallel()
	var deleted, planned []string
	svc := lifecycleSvc(models.TenantKindInternal, &deleted, &planned)
	h := New(svc, authzRegistry(false))

	_, err := h.deleteTenantScoped(scopedCtx("u-co", "t-1"), &tenantIDPath{TenantID: "t-1"})
	assertStatus(t, err, 403)
	assertErrorCode(t, err, errcode.TenantPrimaryOwnerRequired)

	_, err = h.updatePlanScoped(scopedCtx("u-co", "t-1"), planInput("t-1"))
	assertStatus(t, err, 403)
	assertErrorCode(t, err, errcode.TenantPrimaryOwnerRequired)

	if len(deleted) != 0 || len(planned) != 0 {
		t.Fatalf("a refused caller changed the tenant: deleted=%v planned=%v", deleted, planned)
	}
	want := [][3]string{
		{"t-1", "tenant.deleted", errcode.TenantPrimaryOwnerRequired},
		{"t-1", "tenant.plan.changed", errcode.TenantPrimaryOwnerRequired},
	}
	if !reflect.DeepEqual(svc.deniedLifecycle, want) {
		t.Fatalf("denied lifecycle audited = %v, want %v", svc.deniedLifecycle, want)
	}
}

func TestLifecycle_InternalTenant_PrimaryOwnerAllowed(t *testing.T) {
	t.Parallel()
	var deleted, planned []string
	h := New(lifecycleSvc(models.TenantKindInternal, &deleted, &planned), authzRegistry(false))
	if _, err := h.updatePlanScoped(scopedCtx("u-owner", "t-1"), planInput("t-1")); err != nil {
		t.Fatalf("plan by the primary owner: %v", err)
	}
	if _, err := h.deleteTenantScoped(scopedCtx("u-owner", "t-1"), &tenantIDPath{TenantID: "t-1"}); err != nil {
		t.Fatalf("archive by the primary owner: %v", err)
	}
	if len(deleted) != 1 || len(planned) != 1 {
		t.Fatalf("deleted=%v planned=%v, want one each", deleted, planned)
	}
}

func TestLifecycle_InternalTenant_PlatformAdminAllowed(t *testing.T) {
	t.Parallel()
	var deleted, planned []string
	h := New(lifecycleSvc(models.TenantKindInternal, &deleted, &planned), authzRegistry(true))
	if _, err := h.updatePlanScoped(scopedCtx("u-admin", "t-1"), planInput("t-1")); err != nil {
		t.Fatalf("plan by a platform tenant administrator: %v", err)
	}
	if _, err := h.deleteTenantScoped(scopedCtx("u-admin", "t-1"), &tenantIDPath{TenantID: "t-1"}); err != nil {
		t.Fatalf("archive by a platform tenant administrator: %v", err)
	}
	if len(deleted) != 1 || len(planned) != 1 {
		t.Fatalf("deleted=%v planned=%v, want one each", deleted, planned)
	}
}

// External tenants keep today's behaviour: whoever holds the key acts.
func TestLifecycle_ExternalTenant_Unchanged(t *testing.T) {
	t.Parallel()
	var deleted, planned []string
	h := New(lifecycleSvc(models.TenantKindExternal, &deleted, &planned), authzRegistry(false))
	if _, err := h.updatePlanScoped(scopedCtx("u-co", "t-1"), planInput("t-1")); err != nil {
		t.Fatalf("plan on an external tenant: %v", err)
	}
	if _, err := h.deleteTenantScoped(scopedCtx("u-co", "t-1"), &tenantIDPath{TenantID: "t-1"}); err != nil {
		t.Fatalf("archive on an external tenant: %v", err)
	}
	if len(deleted) != 1 || len(planned) != 1 {
		t.Fatalf("deleted=%v planned=%v, want one each", deleted, planned)
	}
}

// An internal tenant with no recorded owner is acted on only by a platform
// tenant administrator: an empty owner matches nobody.
func TestLifecycle_InternalTenant_NoRecordedOwnerRefusesMembers(t *testing.T) {
	t.Parallel()
	var deleted, planned []string
	svc := lifecycleSvc(models.TenantKindInternal, &deleted, &planned)
	svc.getTenantModelFn = func(_ context.Context, id string) (*models.Tenant, error) {
		return &models.Tenant{UUID: id, Kind: models.TenantKindInternal}, nil
	}
	h := New(svc, authzRegistry(false))
	_, err := h.deleteTenantScoped(scopedCtx("", "t-1"), &tenantIDPath{TenantID: "t-1"})
	assertStatus(t, err, 403)
	if len(deleted) != 0 {
		t.Fatalf("deleted=%v", deleted)
	}
}
