package retrieval

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/module"
)

type fakeUserRefs struct {
	ids []string
	err error
}

func (f fakeUserRefs) UserRefsByTenant(context.Context, string) ([]string, error) {
	return f.ids, f.err
}

type holdByID map[string]bool

func (h holdByID) IsHeld(_ context.Context, id string) (bool, error) { return h[id], nil }

// TestTenantHoldCheck pins the wiring of the tenant erasure's legal-hold
// check: the users the search log names go to the checker the registry holds,
// and a missing checker or an unreadable log refuses.
func TestTenantHoldCheck(t *testing.T) {
	withChecker := func(c any) *module.ServiceRegistry {
		r := module.NewServiceRegistry()
		if c != nil {
			r.Register(module.ServiceLegalHoldChecker, c)
		}
		return r
	}
	ctx := context.Background()

	if err := tenantHoldCheck(fakeUserRefs{}, withChecker(nil))(ctx, "t1"); err != nil {
		t.Fatalf("a log naming nobody needs no checker: %v", err)
	}
	if err := tenantHoldCheck(fakeUserRefs{ids: []string{"u1"}}, withChecker(nil))(ctx, "t1"); err == nil || errors.Is(err, module.ErrLegalHoldActive) {
		t.Fatalf("no checker = %v, want a refusal that is not a hold", err)
	}
	err := tenantHoldCheck(fakeUserRefs{ids: []string{"u1", "u2"}}, withChecker(holdByID{"u2": true}))(ctx, "t1")
	if !errors.Is(err, module.ErrLegalHoldActive) || strings.Contains(err.Error(), "u2") {
		t.Fatalf("held user = %v, want ErrLegalHoldActive naming nobody", err)
	}
	if err := tenantHoldCheck(fakeUserRefs{ids: []string{"u1"}}, withChecker(holdByID{}))(ctx, "t1"); err != nil {
		t.Fatalf("nobody held = %v", err)
	}
	if err := tenantHoldCheck(fakeUserRefs{err: errors.New("mongo down")}, withChecker(holdByID{}))(ctx, "t1"); err == nil || errors.Is(err, module.ErrLegalHoldActive) {
		t.Fatalf("unreadable log = %v, want a refusal that is not a hold", err)
	}
}
