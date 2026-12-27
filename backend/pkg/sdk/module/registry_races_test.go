package module

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// flakyInitModule fails its first Init (the boot) and succeeds afterwards.
// When gate is set, every Init after the first blocks on it, so two retries
// can be made to overlap.
type flakyInitModule struct {
	name  string
	inits atomic.Int32
	gate  chan struct{}
}

func (m *flakyInitModule) Name() string             { return m.name }
func (m *flakyInitModule) Category() ModuleCategory { return CategoryToggleable }
func (m *flakyInitModule) Init(_ *Dependencies) error {
	if m.inits.Add(1) == 1 {
		return errors.New("boot init failed")
	}
	if m.gate != nil {
		<-m.gate
	}
	return nil
}

// Two enable requests for a module whose Init failed at boot both find it
// failed and both ask for a retry: Init must run once, and the second retry,
// which finds the module recovered, says so with ErrModuleNotFailed.
func TestRetryInit_ConcurrentRetriesInitOnce(t *testing.T) {
	m := &flakyInitModule{name: "flaky", gate: make(chan struct{})}
	r := newTestRegistry(t)
	r.Register(m)
	if err := r.InitAll(r.deps); err != nil {
		t.Fatal(err)
	}
	if _, failed := r.FailedModules()["flaky"]; !failed {
		t.Fatal("precondition: the module must have failed Init at boot")
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = r.RetryInit("flaky")
		}()
	}
	// Let both retries reach the registry before the first Init returns.
	time.Sleep(50 * time.Millisecond)
	close(m.gate)
	wg.Wait()

	recovered, notFailed := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			recovered++
		case errors.Is(err, ErrModuleNotFailed):
			notFailed++
		default:
			t.Errorf("retry: %v", err)
		}
	}
	if recovered != 1 || notFailed != 1 {
		t.Errorf("%d retries recovered the module and %d found it recovered, want 1 and 1", recovered, notFailed)
	}
	if got := m.inits.Load() - 1; got != 1 {
		t.Errorf("Init retried %d times, want 1", got)
	}
	count := 0
	for _, im := range r.initialized {
		if im.Name() == "flaky" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("module listed %d times among the initialized, want 1", count)
	}
}

// A retry for a module that never failed is still refused.
func TestRetryInit_RefusesAModuleThatNeverFailed(t *testing.T) {
	r := registryWith(t, newWorkerModule("w"))
	if err := r.RetryInit("w"); !errors.Is(err, ErrModuleNotFailed) {
		t.Fatalf("RetryInit = %v, want ErrModuleNotFailed", err)
	}
}

// dependentModule is a worker module that declares dependencies. When
// entered is set, Start signals on it before blocking on the gate.
type dependentModule struct {
	*workerModule
	deps    []string
	entered chan struct{}
}

func (m *dependentModule) Dependencies() []string { return m.deps }

func (m *dependentModule) Start(ctx context.Context) error {
	if m.entered != nil {
		m.entered <- struct{}{}
	}
	return m.workerModule.Start(ctx)
}

func newGatedChild(name string, deps ...string) *dependentModule {
	child := &dependentModule{workerModule: newWorkerModule(name), deps: deps, entered: make(chan struct{}, 1)}
	child.gate = make(chan struct{})
	return child
}

func awaitEntered(t *testing.T, m *dependentModule) {
	t.Helper()
	select {
	case <-m.entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: Start was not reached", m.name)
	}
}

// Disabling a dependency while one of its dependents is being enabled: the
// admin handler checks CheckCanDisable, then stops. A dependent whose start
// is in flight when the check runs must not end up running on a stopped
// dependency: the stop waits for that start and then refuses.
func TestStopModule_RefusesWhileADependentStarts(t *testing.T) {
	dep := newWorkerModule("base")
	child := newGatedChild("child", "base")
	r := registryWith(t, dep, child)
	if err := r.StartModule(context.Background(), "base"); err != nil {
		t.Fatal(err)
	}

	startDone := make(chan error, 1)
	go func() { startDone <- r.StartModule(context.Background(), "child") }()
	// The dependent's Start is now blocked on its gate: it is not started yet.
	awaitEntered(t, child)

	if err := r.CheckCanDisable("base"); err != nil {
		t.Fatalf("precondition: the check runs before the dependent is started: %v", err)
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- r.StopModule(context.Background(), "base") }()
	time.Sleep(50 * time.Millisecond)
	close(child.gate)

	if err := <-startDone; err != nil {
		t.Fatalf("start of the dependent: %v", err)
	}
	stopErr := <-stopDone
	if !errors.Is(stopErr, ErrDependentRunning) {
		t.Fatalf("stop of the dependency = %v, want ErrDependentRunning", stopErr)
	}
	if !r.IsStarted("base") || !r.IsStarted("child") {
		t.Fatalf("base started=%v, child started=%v: want both running",
			r.IsStarted("base"), r.IsStarted("child"))
	}
	dep.assertAlive(t, 1)
}

// With no dependent running the stop goes through as before.
func TestStopModule_StopsADependencyNobodyUses(t *testing.T) {
	dep := newWorkerModule("base")
	child := &dependentModule{workerModule: newWorkerModule("child"), deps: []string{"base"}}
	r := registryWith(t, dep, child)
	if err := r.StartModule(context.Background(), "base"); err != nil {
		t.Fatal(err)
	}
	if err := r.StopModule(context.Background(), "base"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	dep.waitExit(t)
}

// newRaceHandler is an admin handler over mods, each with a module config
// document, disabled.
func newRaceHandler(t *testing.T, mods ...Module) (*ModuleAdminHandler, *fakeConfigRepo) {
	t.Helper()
	withEncryptionKey(t)
	repo := newFakeConfigRepo()
	for _, m := range mods {
		repo.docs[m.Name()] = &ModuleConfig{
			ModuleName: m.Name(), Category: CategoryToggleable, ActiveEnvironment: "production",
			ConfigValues: map[string]string{}, EncryptedValues: map[string]string{},
			Environments: map[string]EnvironmentConfig{
				"production": {ConfigValues: map[string]string{}, EncryptedValues: map[string]string{}},
			},
		}
	}
	svc := NewModuleConfigService(&lockedConfigRepo{fake: repo}, fakeRedisClient{}, slog.Default())
	svc.RegisterKnownModules(mods)
	reg := newTestRegistry(t)
	for _, m := range mods {
		reg.Register(m)
	}
	if err := reg.InitAll(reg.deps); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.StopAll(context.Background()) })
	return NewModuleAdminHandler(svc, reg), repo
}

// lockedConfigRepo serialises the fake repository, which is not safe for
// concurrent use, so that the requests below race in the registry only.
// Read the fake's documents after the requests have returned.
type lockedConfigRepo struct {
	mu   sync.Mutex
	fake *fakeConfigRepo
}

func (l *lockedConfigRepo) FindByName(ctx context.Context, name string) (*ModuleConfig, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.FindByName(ctx, name)
}

func (l *lockedConfigRepo) FindAll(ctx context.Context) ([]ModuleConfig, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.FindAll(ctx)
}

func (l *lockedConfigRepo) Upsert(ctx context.Context, c *ModuleConfig) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.Upsert(ctx, c)
}

func (l *lockedConfigRepo) UpdateEnabled(ctx context.Context, name string, enabled bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.UpdateEnabled(ctx, name, enabled)
}

func (l *lockedConfigRepo) MigrateToEnvironments(ctx context.Context, name string, cv, ev map[string]string, rev int64) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.MigrateToEnvironments(ctx, name, cv, ev, rev)
}

func (l *lockedConfigRepo) ClearNeedsRestart(ctx context.Context, name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.ClearNeedsRestart(ctx, name)
}

func (l *lockedConfigRepo) ClearNeedsRestartAt(ctx context.Context, name string, rev int64) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.ClearNeedsRestartAt(ctx, name, rev)
}

func (l *lockedConfigRepo) RefreshMetadata(ctx context.Context, m Module) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.RefreshMetadata(ctx, m)
}

func (l *lockedConfigRepo) CompareAndSwapEnvironment(ctx context.Context, name, env string, rev int64, next EnvironmentConfig, needsRestart bool) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.CompareAndSwapEnvironment(ctx, name, env, rev, next, needsRestart)
}

func (l *lockedConfigRepo) CompareAndSwapConfig(ctx context.Context, name string, m ConfigMutation) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fake.CompareAndSwapConfig(ctx, name, m)
}

func toggle(name string, on bool) *UpdateModuleInput {
	in := &UpdateModuleInput{Name: name}
	in.Body.Enabled = &on
	return in
}

// The same race seen from /admin/modules: both enable requests succeed.
func TestEnable_ConcurrentEnablesOfAFailedModuleBothSucceed(t *testing.T) {
	m := &flakyInitModule{name: "flaky", gate: make(chan struct{})}
	h, _ := newRaceHandler(t, m)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = h.UpdateModule(context.Background(), toggle("flaky", true))
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(m.gate)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("enable %d: %v", i, err)
		}
	}
	if got := m.inits.Load() - 1; got != 1 {
		t.Errorf("Init retried %d times, want 1", got)
	}
	if !h.registry.IsStarted("flaky") {
		t.Error("the module is not started")
	}
}

// A disable that loses the race against a dependent's start answers 409, as
// the pre-check does, and leaves the document enabled.
func TestDisable_RefusedWhenADependentStartsAfterThePreCheck(t *testing.T) {
	dep := newWorkerModule("base")
	child := newGatedChild("child", "base")
	h, repo := newRaceHandler(t, dep, child)
	ctx := context.Background()
	if _, err := h.UpdateModule(ctx, toggle("base", true)); err != nil {
		t.Fatalf("enable base: %v", err)
	}

	startDone := make(chan error, 1)
	go func() {
		_, err := h.UpdateModule(ctx, toggle("child", true))
		startDone <- err
	}()
	awaitEntered(t, child)
	stopDone := make(chan error, 1)
	go func() {
		_, err := h.UpdateModule(ctx, toggle("base", false))
		stopDone <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(child.gate)

	if err := <-startDone; err != nil {
		t.Fatalf("enable child: %v", err)
	}
	err := <-stopDone
	var status interface{ GetStatus() int }
	if !errors.As(err, &status) || status.GetStatus() != 409 {
		t.Fatalf("disable base = %v, want a 409", err)
	}
	if !repo.docs["base"].Enabled {
		t.Error("the document says disabled while the module runs")
	}
	if !h.registry.IsStarted("base") {
		t.Error("base was stopped under a running dependent")
	}
}

// A slow start holds up only the stop of the modules it depends on: an
// unrelated module stops while it is in flight.
func TestStopModule_UnrelatedModuleIsNotHeldUpByASlowStart(t *testing.T) {
	other := newWorkerModule("other")
	slow := newGatedChild("slow", "base")
	r := registryWith(t, newWorkerModule("base"), other, slow)
	for _, name := range []string{"base", "other"} {
		if err := r.StartModule(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	go func() { _ = r.StartModule(context.Background(), "slow") }()
	awaitEntered(t, slow)
	defer close(slow.gate)

	done := make(chan error, 1)
	go func() { done <- r.StopModule(context.Background(), "other") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stopping an unrelated module waited for another module's start")
	}
	other.waitExit(t)
}

// A module whose Init failed at boot, disabled and enabled again, has its
// Init retried: disabling clears the failed state (the console reads
// "disabled", as before), but the enable must not start a module that was
// never initialized.
func TestDisable_ThenEnableRetriesAFailedInit(t *testing.T) {
	m := &flakyInitModule{name: "flaky"}
	h, _ := newRaceHandler(t, m)
	ctx := context.Background()

	if _, err := h.UpdateModule(ctx, toggle("flaky", false)); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, failed := h.registry.FailedModules()["flaky"]; failed {
		t.Fatal("a disabled module still reads as failed")
	}
	if _, err := h.UpdateModule(ctx, toggle("flaky", true)); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := m.inits.Load(); got != 2 {
		t.Fatalf("Init ran %d times, want 2 (boot, then the retry)", got)
	}
	if !h.registry.IsStarted("flaky") {
		t.Error("the module is not started")
	}
}

// Lifecycle locks are taken in registration order whatever that order is: with
// a non-topological registration, two overlapping stops do not deadlock.
func TestStopModule_OverlappingStopsDoNotDeadlock(t *testing.T) {
	a := newWorkerModule("a")
	c := &dependentModule{workerModule: newWorkerModule("c"), deps: []string{"a", "b"}}
	b := &dependentModule{workerModule: newWorkerModule("b"), deps: []string{"a"}}
	r := registryWith(t, a, c, b) // c before b although c depends on b
	for i := 0; i < 200; i++ {
		var wg sync.WaitGroup
		for _, n := range []string{"a", "b"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = r.StopModule(context.Background(), n)
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("two overlapping stops deadlocked")
		}
	}
}
