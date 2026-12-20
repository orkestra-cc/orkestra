package module

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// workerModule starts one background worker in Start that runs until the
// context Start received is cancelled — the shape of a module that derives
// its worker's context from Start's. Its Stop does nothing on purpose: the
// tests below pin what the registry itself guarantees about that context,
// whatever the module's Stop does.
type workerModule struct {
	name   string
	starts atomic.Int32 // Start calls
	alive  atomic.Int32 // workers currently running
	exited chan struct{}
	gate   chan struct{} // when set, Start blocks on it (concurrency test)
}

func newWorkerModule(name string) *workerModule {
	return &workerModule{name: name, exited: make(chan struct{}, 16)}
}

func (m *workerModule) Name() string               { return m.name }
func (m *workerModule) Category() ModuleCategory   { return CategoryToggleable }
func (m *workerModule) Init(_ *Dependencies) error { return nil }
func (m *workerModule) Start(ctx context.Context) error {
	m.starts.Add(1)
	if m.gate != nil {
		<-m.gate
	}
	m.alive.Add(1)
	go func() {
		<-ctx.Done()
		m.alive.Add(-1)
		m.exited <- struct{}{}
	}()
	return nil
}
func (m *workerModule) Stop(_ context.Context) error { return nil }

var (
	_ Startable = (*workerModule)(nil)
	_ Stoppable = (*workerModule)(nil)
)

func (m *workerModule) waitExit(t *testing.T) {
	t.Helper()
	select {
	case <-m.exited:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: the worker did not stop", m.name)
	}
}

func (m *workerModule) assertAlive(t *testing.T, want int32) {
	t.Helper()
	// Give a wrongly cancelled worker the chance to exit before counting.
	time.Sleep(50 * time.Millisecond)
	if got := m.alive.Load(); got != want {
		t.Fatalf("%s: %d workers running, want %d", m.name, got, want)
	}
}

// registryWith builds a registry over mods and stops it when the test ends,
// failed assertions included, so no worker outlives its test. A second
// StopAll after one the test ran itself is a no-op; the wait is bounded so
// that a registry left stuck by a failing test fails it instead of hanging
// the test binary.
func registryWith(t *testing.T, mods ...Module) *ModuleRegistry {
	t.Helper()
	r := newTestRegistry(t)
	for _, m := range mods {
		r.Register(m)
		r.initialized = append(r.initialized, m)
	}
	t.Cleanup(func() {
		done := make(chan struct{})
		go func() {
			r.StopAll(context.Background())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("cleanup: StopAll did not return")
		}
	})
	return r
}

// A module enabled at runtime receives the context of the admin request
// that enabled it. Its worker must outlive that request and stop only when
// the module is disabled.
func TestStartModule_WorkerOutlivesTheRequest(t *testing.T) {
	m := newWorkerModule("w")
	r := registryWith(t, m)

	reqCtx, endRequest := context.WithCancel(context.Background())
	if err := r.StartModule(reqCtx, "w"); err != nil {
		t.Fatal(err)
	}
	endRequest() // the HTTP response has been written

	m.assertAlive(t, 1)

	if err := r.StopModule(context.Background(), "w"); err != nil {
		t.Fatal(err)
	}
	m.waitExit(t)
	m.assertAlive(t, 0)
}

// The request's values must not reach a long-lived worker either.
func TestStartModule_ContextCarriesNoRequestValues(t *testing.T) {
	type key struct{}
	var got any
	m := &ctxProbeModule{name: "p", seen: func(ctx context.Context) { got = ctx.Value(key{}) }}
	r := registryWith(t, m)

	reqCtx := context.WithValue(context.Background(), key{}, "principal")
	if err := r.StartModule(reqCtx, "p"); err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("Start's context carries the request value %v", got)
	}
}

// Backend shutdown stops a worker whose module was enabled at runtime.
func TestStopAll_StopsAWorkerStartedAtRuntime(t *testing.T) {
	m := newWorkerModule("w")
	r := registryWith(t, m)

	reqCtx, endRequest := context.WithCancel(context.Background())
	if err := r.StartModule(reqCtx, "w"); err != nil {
		t.Fatal(err)
	}
	endRequest()
	m.assertAlive(t, 1)

	r.StopAll(context.Background())
	m.waitExit(t)
	m.assertAlive(t, 0)
}

// Boot-started modules get the same lifetime: StopAll ends their workers.
func TestStartAll_WorkerStopsWithStopAll(t *testing.T) {
	m := newWorkerModule("w")
	r := registryWith(t, m)

	if err := r.StartAll(context.Background(), map[string]bool{"w": true}); err != nil {
		t.Fatal(err)
	}
	m.assertAlive(t, 1)
	r.StopAll(context.Background())
	m.waitExit(t)
}

// Disable then re-enable leaves exactly one worker running.
func TestStartModule_ReenableRunsOneWorker(t *testing.T) {
	m := newWorkerModule("w")
	r := registryWith(t, m)

	for i := 0; i < 3; i++ {
		if err := r.StartModule(context.Background(), "w"); err != nil {
			t.Fatal(err)
		}
		m.assertAlive(t, 1)
		if err := r.StopModule(context.Background(), "w"); err != nil {
			t.Fatal(err)
		}
		m.waitExit(t)
	}
	if err := r.StartModule(context.Background(), "w"); err != nil {
		t.Fatal(err)
	}
	m.assertAlive(t, 1)
	if got := m.starts.Load(); got != 4 {
		t.Fatalf("Start called %d times, want 4", got)
	}
}

// Two enable requests arriving together start the module once.
func TestStartModule_ConcurrentEnablesStartOnce(t *testing.T) {
	m := newWorkerModule("w")
	m.gate = make(chan struct{})
	r := registryWith(t, m)

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.StartModule(context.Background(), "w"); err != nil {
				t.Error(err)
			}
		}()
	}
	// Let both requests reach the registry before the first Start returns.
	time.Sleep(50 * time.Millisecond)
	close(m.gate)
	wg.Wait()

	if got := m.starts.Load(); got != 1 {
		t.Fatalf("Start called %d times, want 1", got)
	}
	m.assertAlive(t, 1)
}

// A Start that fails leaves nothing running: the registry cancels the
// context it handed over, so a worker spawned before the failure exits.
func TestStartModule_FailedStartCancelsItsContext(t *testing.T) {
	m := &ctxProbeModule{name: "f", fail: true}
	r := registryWith(t, m)

	if err := r.StartModule(context.Background(), "f"); err == nil {
		t.Fatal("StartModule = nil, want the Start error")
	}
	select {
	case <-m.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the context of a failed Start was not cancelled")
	}
	if r.IsStarted("f") {
		t.Fatal("a module whose Start failed is marked started")
	}
}

// A runtime Stop that fails leaves the module running (the admin handler
// restores enabled=true), so its lifetime context must stay alive; StopAll,
// on the other hand, ends it even after a failed Stop.
func TestStopModule_FailedStopKeepsTheLifetime(t *testing.T) {
	m := &ctxProbeModule{name: "s", stopErr: context.Canceled}
	r := registryWith(t, m)

	if err := r.StartModule(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
	if err := r.StopModule(context.Background(), "s"); err == nil {
		t.Fatal("StopModule = nil, want the Stop error")
	}
	if m.ctx.Err() != nil {
		t.Fatal("a failed runtime Stop cancelled the module's lifetime")
	}
	if !r.IsStarted("s") {
		t.Fatal("a module whose Stop failed is no longer marked started")
	}

	r.StopAll(context.Background())
	if m.ctx.Err() == nil {
		t.Fatal("StopAll left the lifetime of a module whose Stop failed running")
	}
}

// Once StopAll has begun, an enable request starts nothing: a module started
// then would get a lifetime nothing cancels.
func TestStartModule_RefusesOnceStopAllBegan(t *testing.T) {
	m := newWorkerModule("w")
	r := registryWith(t, m)

	r.StopAll(context.Background())
	if err := r.StartModule(context.Background(), "w"); err == nil {
		t.Fatal("StartModule after StopAll = nil, want a refusal")
	}
	if m.starts.Load() != 0 || r.IsStarted("w") {
		t.Fatal("a module was started after StopAll")
	}
}

// A Start still running when StopAll begins is waited for, and the module is
// then stopped: nothing it launched survives the shutdown.
func TestStopAll_StopsAStartInFlight(t *testing.T) {
	m := newWorkerModule("w")
	m.gate = make(chan struct{})
	r := registryWith(t, m)

	startErr := make(chan error, 1)
	go func() { startErr <- r.StartModule(context.Background(), "w") }()
	for m.starts.Load() == 0 { // Start has been entered
		time.Sleep(time.Millisecond)
	}

	stopped := make(chan struct{})
	go func() {
		r.StopAll(context.Background())
		close(stopped)
	}()
	time.Sleep(50 * time.Millisecond) // StopAll is now waiting for the start
	close(m.gate)

	if err := <-startErr; err != nil {
		t.Fatalf("the in-flight start: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("StopAll did not return")
	}
	m.waitExit(t)
	if r.IsStarted("w") {
		t.Fatal("the module is still marked started after StopAll")
	}
}

// ctxProbeModule keeps the context its Start received.
type ctxProbeModule struct {
	name    string
	fail    bool
	stopErr error
	seen    func(context.Context)
	ctx     context.Context
}

func (m *ctxProbeModule) Stop(_ context.Context) error { return m.stopErr }

func (m *ctxProbeModule) Name() string               { return m.name }
func (m *ctxProbeModule) Category() ModuleCategory   { return CategoryToggleable }
func (m *ctxProbeModule) Init(_ *Dependencies) error { return nil }
func (m *ctxProbeModule) Start(ctx context.Context) error {
	m.ctx = ctx
	if m.seen != nil {
		m.seen(ctx)
	}
	if m.fail {
		return context.DeadlineExceeded
	}
	return nil
}
