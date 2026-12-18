package compliance

import (
	"testing"

	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/module"
)

type fakeAuthzService struct{ audit iface.AuditSink }

func (f *fakeAuthzService) SetAuditSink(s iface.AuditSink) { f.audit = s }

// The authz service records role and binding writes in the audit trail,
// so it receives the sink like the tenant service does.
func TestAuthzService_ReceivesAuditSink(t *testing.T) {
	reg := module.NewServiceRegistry()
	as := &fakeAuthzService{}
	reg.Register(module.ServiceAuthzService, as)
	publishAuditSink(reg, nopSink{})
	if as.audit == nil {
		t.Fatal("authz service not wired with the audit sink")
	}
}
