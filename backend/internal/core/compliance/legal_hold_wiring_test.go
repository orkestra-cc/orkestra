package compliance

import (
	"context"
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

type fakeLegalHoldChecker struct{ held bool }

func (f fakeLegalHoldChecker) IsHeld(context.Context, string) (bool, error) { return f.held, nil }

func TestPublishLegalHoldChecker(t *testing.T) {
	reg := module.NewServiceRegistry()
	publishLegalHoldChecker(reg, fakeLegalHoldChecker{held: true})

	checker, ok := module.GetTyped[iface.LegalHoldChecker](reg, module.ServiceLegalHoldChecker)
	if !ok {
		t.Fatal("legal-hold checker not published")
	}
	held, err := checker.IsHeld(context.Background(), "u")
	if err != nil || !held {
		t.Fatalf("IsHeld = (%v, %v); want (true, nil)", held, err)
	}
}

func TestProvidedServices_IncludesLegalHoldChecker(t *testing.T) {
	for _, k := range (&Module{}).ProvidedServices() {
		if k == module.ServiceLegalHoldChecker {
			return
		}
	}
	t.Fatal("ProvidedServices does not list ServiceLegalHoldChecker")
}
