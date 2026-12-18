package services

import (
	"context"
	"errors"
	"testing"

	"github.com/orkestra/backend/internal/core/tenant/models"
	"github.com/orkestra/backend/internal/core/tenant/repository"
)

func auditByAction(sink *recordingAuditSink, action string) []string {
	var outcomes []string
	for _, ev := range sink.all() {
		if ev.Action == action {
			outcomes = append(outcomes, ev.Outcome)
		}
	}
	return outcomes
}

// A purge hook that fails leaves the tenant committed as purged and says so:
// PurgeTenant reports ErrPurgeIncomplete instead of a plain success.
func TestPurgeTenant_FailedPurgeHookReportsIncomplete(t *testing.T) {
	db, cleanup := newDefaultsTestDB(t)
	defer cleanup()
	repo := repository.New(db)
	svc := New(repo)
	sink := &recordingAuditSink{}
	svc.SetAuditSink(sink)
	ctx := context.Background()
	tn := seedDefaultsTenant(t, repo, nil)

	svc.RegisterTenantPurgeHook(func(context.Context, string) error { return errors.New("held") })
	err := svc.PurgeTenant(ctx, tn.UUID)
	if !errors.Is(err, ErrPurgeIncomplete) {
		t.Fatalf("PurgeTenant err = %v, want ErrPurgeIncomplete", err)
	}
	got, gerr := repo.GetTenantByUUIDIncludingDeleted(ctx, tn.UUID)
	if gerr != nil || got.Status != models.TenantStatusPurged || got.PurgedAt == nil {
		t.Fatalf("tenant not committed as purged: %+v, %v", got, gerr)
	}
	ev, ok := sink.lastByAction("tenant.lifecycle.purged")
	if !ok || ev.Metadata["incomplete"] != true || ev.Outcome != "failure" {
		t.Fatalf("purged audit event = %+v (found %v), want outcome failure and metadata incomplete=true", ev, ok)
	}
}

// Repeating the purge of a purged tenant runs the purge hooks again and
// nothing else: no cascade, no post-delete hook, no second crypto-shred, no
// new purgedAt. Every run leaves its own audit row.
func TestPurgeTenant_RepeatRunsOnlyThePurgeHooks(t *testing.T) {
	db, cleanup := newDefaultsTestDB(t)
	defer cleanup()
	repo := repository.New(db)
	svc := New(repo)
	sink := &recordingAuditSink{}
	svc.SetAuditSink(sink)
	kms := newRecordingPurgeKMS()
	svc.SetKMSProvider(kms)
	ctx := context.Background()
	tn := seedDefaultsTenant(t, repo, nil)

	postDelete := 0
	svc.RegisterPostDeleteHook(func(context.Context, TenantPostDeleteContext) error { postDelete++; return nil })
	fail := true
	var hookRuns []string
	svc.RegisterTenantPurgeHook(func(_ context.Context, id string) error {
		hookRuns = append(hookRuns, id)
		if fail {
			return errors.New("held")
		}
		return nil
	})

	if err := svc.PurgeTenant(ctx, tn.UUID); !errors.Is(err, ErrPurgeIncomplete) {
		t.Fatalf("first purge err = %v, want ErrPurgeIncomplete", err)
	}
	first, _ := repo.GetTenantByUUIDIncludingDeleted(ctx, tn.UUID)
	_, deletedAfterFirst := kms.snapshot()

	// A member attached after the purge would be erased by a cascade; the
	// repeat must not run one.
	if err := repo.CreateMembership(ctx, &models.TenantMembership{UUID: "late-membership", TenantUUID: tn.UUID, UserUUID: "late-user", Roles: []string{"member"}}); err != nil {
		t.Fatalf("seed membership: %v", err)
	}

	if err := svc.PurgeTenant(ctx, tn.UUID); !errors.Is(err, ErrPurgeIncomplete) {
		t.Fatalf("second purge err = %v, want ErrPurgeIncomplete while the hook still fails", err)
	}
	fail = false
	if err := svc.PurgeTenant(ctx, tn.UUID); err != nil {
		t.Fatalf("third purge err = %v, want nil once the hook succeeds", err)
	}

	if len(hookRuns) != 3 {
		t.Fatalf("purge hook runs = %d, want 3", len(hookRuns))
	}
	if postDelete != 1 {
		t.Fatalf("post-delete hooks ran %d times, want once (first purge only)", postDelete)
	}
	if _, deleted := kms.snapshot(); len(deleted) != len(deletedAfterFirst) {
		t.Fatalf("crypto-shred repeated: %v after the first purge, %v now", deletedAfterFirst, deleted)
	}
	last, _ := repo.GetTenantByUUIDIncludingDeleted(ctx, tn.UUID)
	if last.PurgedAt == nil || first.PurgedAt == nil || !last.PurgedAt.Equal(*first.PurgedAt) {
		t.Fatalf("purgedAt moved: first %v, now %v", first.PurgedAt, last.PurgedAt)
	}
	if ms, err := repo.ListMembershipsByTenant(ctx, tn.UUID); err != nil || len(ms) != 1 {
		t.Fatalf("the repeat ran the membership cascade: %v members, err %v", len(ms), err)
	}
	if got := auditByAction(sink, "tenant.lifecycle.purged"); len(got) != 1 {
		t.Fatalf("purged audit rows = %v, want one", got)
	}
	if got := auditByAction(sink, "tenant.lifecycle.purge_repeated"); len(got) != 2 || got[0] != "failure" || got[1] != "success" {
		t.Fatalf("purge_repeated audit outcomes = %v, want [failure success]", got)
	}
}

// A tenant that is not purged takes the full first-purge path, and an unknown
// tenant is still refused before any hook runs.
func TestPurgeTenant_UnknownTenantRunsNoHook(t *testing.T) {
	db, cleanup := newDefaultsTestDB(t)
	defer cleanup()
	svc := New(repository.New(db))
	ran := false
	svc.RegisterTenantPurgeHook(func(context.Context, string) error { ran = true; return nil })
	if err := svc.PurgeTenant(context.Background(), "no-such-tenant"); err == nil {
		t.Fatal("purge of an unknown tenant succeeded")
	}
	if ran {
		t.Fatal("a purge hook ran for an unknown tenant")
	}
}
