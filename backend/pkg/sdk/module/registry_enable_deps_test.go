package module

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Enabling a module whose dependency is not running is refused: the
// dependent would start on top of services nobody started. The boot
// (StartAll) is not concerned: it starts in dependency order and is
// unchanged.

// stopGatedModule is a worker whose Stop blocks on a gate, so that a stop
// can be held in flight.
type stopGatedModule struct {
	*workerModule
	stopEntered chan struct{}
	stopGate    chan struct{}
}

func newStopGatedModule(name string) *stopGatedModule {
	return &stopGatedModule{workerModule: newWorkerModule(name), stopEntered: make(chan struct{}, 1), stopGate: make(chan struct{})}
}

func (m *stopGatedModule) Stop(ctx context.Context) error {
	m.stopEntered <- struct{}{}
	<-m.stopGate
	return m.workerModule.Stop(ctx)
}

func TestStartModule_RefusedWhileADependencyIsNotStarted(t *testing.T) {
	dep := newWorkerModule("base")
	child := &dependentModule{workerModule: newWorkerModule("child"), deps: []string{"base"}}
	r := registryWith(t, dep, child)

	err := r.StartModule(context.Background(), "child")
	if !errors.Is(err, ErrDependencyNotRunning) {
		t.Fatalf("StartModule(child) with base stopped = %v, want ErrDependencyNotRunning", err)
	}
	if r.IsStarted("child") || child.starts.Load() != 0 {
		t.Fatalf("child started=%v, Start called %d times: want neither", r.IsStarted("child"), child.starts.Load())
	}

	if err := r.StartModule(context.Background(), "base"); err != nil {
		t.Fatal(err)
	}
	if err := r.StartModule(context.Background(), "child"); err != nil {
		t.Fatalf("StartModule(child) with base running: %v", err)
	}
}

// A dependency in failed state is not running either.
func TestStartModule_RefusedWhileADependencyFailed(t *testing.T) {
	dep := &flakyInitModule{name: "base"}
	child := &dependentModule{workerModule: newWorkerModule("child"), deps: []string{"base"}}
	r := newTestRegistry(t)
	r.Register(dep)
	r.Register(child)
	if err := r.InitAll(r.deps); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.StopAll(context.Background()) })
	if _, failed := r.FailedModules()["base"]; !failed {
		t.Fatal("precondition: base must have failed Init")
	}
	if err := r.StartModule(context.Background(), "child"); !errors.Is(err, ErrDependencyNotRunning) {
		t.Fatalf("StartModule(child) with base failed = %v, want ErrDependencyNotRunning", err)
	}
}

// From /admin/modules: a 409 that names the dependency, and the document
// stays disabled, so the next boot does not start the module either.
func TestEnable_RefusedWhileADependencyIsDisabled(t *testing.T) {
	dep := newWorkerModule("base")
	child := &dependentModule{workerModule: newWorkerModule("child"), deps: []string{"base"}}
	h, repo := newRaceHandler(t, dep, child)

	_, err := h.UpdateModule(context.Background(), toggle("child", true))
	var status interface {
		GetStatus() int
		Error() string
	}
	if !errors.As(err, &status) || status.GetStatus() != 409 {
		t.Fatalf("enable child = %v, want a 409", err)
	}
	if want := `"base"`; !strings.Contains(status.Error(), want) {
		t.Errorf("the answer %q does not name the dependency %s", status.Error(), want)
	}
	if repo.docs["child"].Enabled {
		t.Error("the document says enabled after a refused enable")
	}
	if h.registry.IsStarted("child") {
		t.Error("child is running on a stopped dependency")
	}

	if _, err := h.UpdateModule(context.Background(), toggle("base", true)); err != nil {
		t.Fatalf("enable base: %v", err)
	}
	if _, err := h.UpdateModule(context.Background(), toggle("child", true)); err != nil {
		t.Fatalf("enable child after base: %v", err)
	}
	if !repo.docs["child"].Enabled || !h.registry.IsStarted("child") {
		t.Error("child is not enabled and running after base")
	}
}

// The dependency stops after the pre-check passed: the start refuses under
// the lock, and the handler answers the same 409 and puts the document back.
func TestEnable_RefusedWhenTheDependencyStopsAfterThePreCheck(t *testing.T) {
	dep := newStopGatedModule("base")
	child := &dependentModule{workerModule: newWorkerModule("child"), deps: []string{"base"}}
	h, repo := newRaceHandler(t, dep, child)
	ctx := context.Background()
	if _, err := h.UpdateModule(ctx, toggle("base", true)); err != nil {
		t.Fatalf("enable base: %v", err)
	}

	stopDone := make(chan error, 1)
	go func() {
		_, err := h.UpdateModule(ctx, toggle("base", false))
		stopDone <- err
	}()
	// base's Stop is in flight: base still reads as started, and the stop
	// holds child's lifecycle lock.
	select {
	case <-dep.stopEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("the stop of base was not reached")
	}
	startDone := make(chan error, 1)
	go func() {
		_, err := h.UpdateModule(ctx, toggle("child", true))
		startDone <- err
	}()
	// Wait until the enable has passed its pre-check and written the flag:
	// it then waits for child's lifecycle lock, held by the stop.
	deadline := time.Now().Add(2 * time.Second)
	for {
		doc, err := h.configService.GetConfig(ctx, "child")
		if err == nil && doc != nil && doc.Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the enable of child did not get past its pre-check")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(dep.stopGate)

	if err := <-stopDone; err != nil {
		t.Fatalf("disable base: %v", err)
	}
	err := <-startDone
	var status interface{ GetStatus() int }
	if !errors.As(err, &status) || status.GetStatus() != 409 {
		t.Fatalf("enable child = %v, want a 409", err)
	}
	if repo.docs["child"].Enabled {
		t.Error("the document says enabled after a refused enable")
	}
	if h.registry.IsStarted("child") {
		t.Error("child is running on a stopped dependency")
	}
}
