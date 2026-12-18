package module

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

type purgeRecorder struct {
	hooks []func(ctx context.Context, tenantUUID string) error
}

func (r *purgeRecorder) RegisterTenantPurgeHook(fn func(ctx context.Context, tenantUUID string) error) {
	r.hooks = append(r.hooks, fn)
}

type purgeDeclModule struct {
	BaseModule
	name    string
	initErr error
}

func (m *purgeDeclModule) Name() string             { return m.name }
func (m *purgeDeclModule) Init(*Dependencies) error { return m.initErr }
func (m *purgeDeclModule) Category() ModuleCategory { return CategoryToggleable }
func (m *purgeDeclModule) TenantPurge() TenantPurgeSpec {
	return TenantPurgeSpec{Delete: []PurgeTarget{{Collection: m.name + "_rows", Field: "tenantId"}}}
}

// A module whose Init failed still has rows in the database: its purge
// declaration is registered all the same.
func TestInitAllRegistersTenantPurgeHooksForEveryModule(t *testing.T) {
	reg := NewModuleRegistry(slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.Register(&purgeDeclModule{name: "good"})
	reg.Register(&purgeDeclModule{name: "broken", initErr: errors.New("boom")})
	services := NewServiceRegistry()
	rec := &purgeRecorder{}
	services.Register(ServiceTenantService, rec)
	if err := reg.InitAll(&Dependencies{Services: services, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}); err != nil {
		t.Fatalf("InitAll: %v", err)
	}
	if len(rec.hooks) != 2 {
		t.Fatalf("registered %d purge hooks, want 2", len(rec.hooks))
	}
}

func TestInitAllWithoutTenantServiceRegistersNoPurgeHook(t *testing.T) {
	reg := NewModuleRegistry(slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg.Register(&purgeDeclModule{name: "good"})
	if err := reg.InitAll(&Dependencies{Services: NewServiceRegistry(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}); err != nil {
		t.Fatalf("InitAll: %v", err)
	}
}
