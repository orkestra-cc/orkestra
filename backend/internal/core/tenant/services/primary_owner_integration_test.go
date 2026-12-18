package services

import (
	"context"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
)

// PrimaryOwnerUUID answers who the tenant's owner of record is, and "" with
// no error for a tenant that does not exist: the authz binding guard and the
// tenant member route both treat "no tenant" as "nobody to protect".
func TestPrimaryOwnerUUID(t *testing.T) {
	db, cleanup := newDefaultsTestDB(t)
	defer cleanup()
	ctx := context.Background()
	repo := repository.New(db)
	svc := New(repo)

	if err := repo.CreateTenant(ctx, &models.Tenant{UUID: "t-1", Name: "One", Slug: "one", OwnerUserUUID: "u-owner"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}

	got, err := svc.PrimaryOwnerUUID(ctx, "t-1")
	if err != nil || got != "u-owner" {
		t.Fatalf("PrimaryOwnerUUID(t-1) = %q, %v; want u-owner, nil", got, err)
	}
	got, err = svc.PrimaryOwnerUUID(ctx, "t-missing")
	if err != nil || got != "" {
		t.Fatalf("PrimaryOwnerUUID(t-missing) = %q, %v; want \"\", nil", got, err)
	}
}
