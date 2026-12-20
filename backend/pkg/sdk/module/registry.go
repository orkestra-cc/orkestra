package module

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/orkestra/backend/pkg/sdk/capability"
	"github.com/orkestra/backend/pkg/sdk/iface"
	"github.com/orkestra/backend/pkg/sdk/jobs"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// ModuleRegistry manages the lifecycle of all application modules.
// Use Register() for ordered insertion, or RegisterAll() for automatic
// dependency-based sorting via each module's Dependencies() declaration.
type ModuleRegistry struct {
	modules       []Module
	initialized   []Module          // populated by InitAll — modules that passed Init
	failed        map[string]error  // non-core modules that failed Init
	started       map[string]bool   // modules that have had Start() called
	moduleByName  map[string]Module // fast lookup by name
	configService *ModuleConfigService
	deps          *Dependencies    // stored during InitAll for RetryInit
	containerMgr  ContainerManager // may be nil; Start/Stop skip infra-container handling when unset
	logger        *slog.Logger
	mu            sync.RWMutex // protects started, failed, lifetimes and lifecycle for runtime changes

	// lifetimes holds, per started module, the cancel of the context its
	// Start received (see moduleLifetime). lifecycle serialises the start
	// and stop of each module, so two enable requests arriving together
	// cannot both call Start.
	lifetimes map[string]context.CancelFunc
	lifecycle map[string]*sync.Mutex
	stopping  bool // set by StopAll: StartModule refuses from then on

	// retry serialises RetryInit across modules: the service registry's
	// replace mode it toggles is registry-wide. Taken after the module's
	// lifecycle lock.
	retry sync.Mutex
}

// ErrDependentRunning is returned by StopModule when a started module
// depends on the one being stopped; the module is left running.
var ErrDependentRunning = errors.New("a running module depends on it")

// ErrDependencyNotRunning is returned by StartModule when a module that the
// one being started depends on is not started; the module is left stopped.
var ErrDependencyNotRunning = errors.New("a module it depends on is not running")

// ErrModuleNotFailed is returned by RetryInit for a module that is not in
// failed state — one that never failed, or that a concurrent retry has
// already recovered.
var ErrModuleNotFailed = errors.New("module is not in failed state")

// NewModuleRegistry creates a new registry.
func NewModuleRegistry(logger *slog.Logger) *ModuleRegistry {
	return &ModuleRegistry{
		logger:       logger,
		failed:       make(map[string]error),
		started:      make(map[string]bool),
		moduleByName: make(map[string]Module),
		lifetimes:    make(map[string]context.CancelFunc),
		lifecycle:    make(map[string]*sync.Mutex),
	}
}

// moduleLifetime returns the context a module's Start receives: it lives as
// long as the module runs, not as long as the call that started it. At
// runtime that call is the admin request that enabled the module, whose
// context ends with the response; a worker derived from it would die a
// moment after being started. The context is rooted in
// context.Background(), so it carries none of the caller's values (the
// request's principal, logger attributes or trace span), and the registry
// cancels it once the module's Stop has returned (StopModule, StopAll) or
// when its Start fails. Stop still stops what Start began: the cancel is a
// backstop, and it comes after Stop so that a Stop draining its workers
// sees them still running. Since the context is never done while the module
// runs, a Start that waits on something "bounded by ctx" must bring its own
// bound.
func moduleLifetime() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

// lifecycleLock returns the mutex that serialises Start and Stop of name.
func (r *ModuleRegistry) lifecycleLock(name string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.lifecycle[name]
	if !ok {
		l = &sync.Mutex{}
		r.lifecycle[name] = l
	}
	return l
}

// startWithLifetime calls m's Start with a fresh lifetime context and
// records its cancel; on failure the context is cancelled at once.
func (r *ModuleRegistry) startWithLifetime(m Module) error {
	lifeCtx, cancel := moduleLifetime()
	if err := StartModule(lifeCtx, m); err != nil {
		cancel()
		return err
	}
	r.mu.Lock()
	r.lifetimes[m.Name()] = cancel
	r.mu.Unlock()
	return nil
}

// endLifetime cancels the context name's Start received, if any.
func (r *ModuleRegistry) endLifetime(name string) {
	r.mu.Lock()
	cancel := r.lifetimes[name]
	delete(r.lifetimes, name)
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SetConfigService configures the registry to use a ModuleConfigService
// for seeding configs and checking module enabled state. Must be called before InitAll.
func (r *ModuleRegistry) SetConfigService(cs *ModuleConfigService) {
	r.configService = cs
}

// SetContainerManager wires a ContainerManager the registry uses to start
// and stop Docker containers declared by modules via InfraContainers().
// Must be called before StartAll / StartModule if infra containers matter.
func (r *ModuleRegistry) SetContainerManager(cm ContainerManager) {
	r.containerMgr = cm
}

// ContainerManager returns the configured container manager (possibly nil).
// Handlers use it to surface per-module infrastructure status.
func (r *ModuleRegistry) ContainerManager() ContainerManager {
	return r.containerMgr
}

// Register adds a module to the registry. Registration order determines
// initialization order — register producers before consumers.
func (r *ModuleRegistry) Register(m Module) {
	r.modules = append(r.modules, m)
	r.moduleByName[m.Name()] = m
}

// RegisterAll adds multiple modules and sorts them by Dependencies()
// so that producers always initialize before consumers. Callers don't
// need to worry about registration order.
func (r *ModuleRegistry) RegisterAll(modules []Module) error {
	sorted, err := topoSort(modules)
	if err != nil {
		return err
	}
	for _, m := range sorted {
		r.modules = append(r.modules, m)
		r.moduleByName[m.Name()] = m
	}
	return nil
}

// topoSort performs a topological sort on modules using Dependencies().
// Returns an error on dependency cycles.
func topoSort(modules []Module) ([]Module, error) {
	byName := make(map[string]Module, len(modules))
	for _, m := range modules {
		byName[m.Name()] = m
	}

	// Kahn's algorithm
	inDegree := make(map[string]int, len(modules))
	dependents := make(map[string][]string) // dep → modules that depend on it
	for _, m := range modules {
		name := m.Name()
		if _, exists := inDegree[name]; !exists {
			inDegree[name] = 0
		}
		for _, dep := range DependenciesOf(m) {
			// Only count dependencies that are in this batch.
			// Dependencies on modules outside this batch (e.g., core modules
			// already registered) are assumed satisfied.
			if _, inBatch := byName[dep]; inBatch {
				inDegree[name]++
				dependents[dep] = append(dependents[dep], name)
			}
		}
	}

	// Seed queue with modules that have no in-batch dependencies
	var queue []string
	for _, m := range modules {
		if inDegree[m.Name()] == 0 {
			queue = append(queue, m.Name())
		}
	}

	var sorted []Module
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		sorted = append(sorted, byName[name])

		for _, dependent := range dependents[name] {
			inDegree[dependent]--
			if inDegree[dependent] == 0 {
				queue = append(queue, dependent)
			}
		}
	}

	if len(sorted) != len(modules) {
		return nil, fmt.Errorf("module dependency cycle detected (sorted %d of %d modules)", len(sorted), len(modules))
	}
	return sorted, nil
}

// InitAll initializes all modules in registration order.
// Before initialization, it auto-creates MongoDB collections and seeds module configs.
// Core modules that fail Init are fatal; non-core modules are skipped with a warning.
func (r *ModuleRegistry) InitAll(deps *Dependencies) error {
	// Store deps for RetryInit use later.
	r.deps = deps

	// Make config service available to modules via deps.GetConfig/GetSecret.
	deps.ConfigService = r.configService

	// Phase 2.3: Auto-create MongoDB collections + indexes from module declarations.
	if err := r.ensureCollections(deps.DB); err != nil {
		r.logger.Error("Failed to ensure collections (non-fatal)",
			slog.String("error", err.Error()),
		)
	}

	// Phase 2.2: Seed module configs from ConfigSchema on first boot.
	if r.configService != nil {
		// Installed before seeding so the boot backfill (and every later
		// write) persists needsRestart from the module's own declaration.
		r.configService.SetHotReloadResolver(r.SupportsHotReload)

		if err := r.configService.SeedFromModules(
			context.Background(), r.modules,
		); err != nil {
			r.logger.Error("Failed to seed module configs (non-fatal)",
				slog.String("error", err.Error()),
			)
		}

		// Register config service so navigation module can filter by enabled status.
		deps.Services.Register(ServiceConfigService, r.configService)
	}

	// Collect ALL NavItems from ALL modules (not just enabled) upfront.
	// Stamp each item with its owning module name (for enabled filtering at
	// request time) and with a default ItemKey when the module didn't set one
	// (so persisted ordering/visibility overrides have a stable handle).
	var allNavItems []NavItemSpec
	for _, m := range r.modules {
		for _, item := range NavItemsOf(m) {
			stampNavItem(&item, m.Name(), "")
			allNavItems = append(allNavItems, item)
		}
	}
	deps.Services.Register(ServiceNavItems, allNavItems)

	// Register an empty capability registry so modules can resolve the
	// pointer during their Init if they want to hold a reference. It's
	// populated in registerCapabilities after all Init calls complete —
	// modules typically declare capabilities statically, but config-driven
	// Capabilities() calls must happen after Init configures the module.
	capReg := capability.NewRegistry()
	deps.Services.Register(ServiceCapabilityRegistry, capReg)
	prefReg := NewUserPreferenceRegistry()
	deps.Services.Register(ServiceUserPreferenceRegistry, prefReg)
	jobCatalog := jobs.NewCatalog()
	deps.Services.Register(ServiceJobCatalog, jobCatalog)

	// Initialize ALL modules in registration order.
	// Core modules: fatal on error. Non-core: attempt Init and track failures.
	// All modules get routes registered (gated by ModuleGate middleware for non-core).
	for _, m := range r.modules {
		if err := m.Init(r.depsFor(deps, m.Name())); err != nil {
			if m.Category() == CategoryCore {
				return fmt.Errorf("core module %s init: %w", m.Name(), err)
			}

			// Non-core failure: log and track — routes still registered behind gate.
			r.logger.Warn("Module init failed (routes will be gated)",
				slog.String("module", m.Name()),
				slog.String("category", string(m.Category())),
				slog.String("error", err.Error()),
			)
			r.failed[m.Name()] = err
			continue
		}

		r.initialized = append(r.initialized, m)
		r.logger.Info(fmt.Sprintf("Module %s initialized", m.Name()))
	}

	// Phase 4: Collect Permissions() from every initialized module and hand
	// them to the authz provider. This seeds the catalog that admins see
	// in the role editor and that the evaluator checks against. Running
	// after InitAll ensures addons have had a chance to declare their
	// permissions too.
	r.registerPermissions()

	// Collect NotificationTemplates() from every initialized module and hand
	// them to the notification module's seeder, mirroring the permissions
	// path above. Absent seeder (no notification module in this deployment)
	// degrades to a warning rather than a panic.
	r.registerNotificationTemplates()

	// Collect Capabilities() from every initialized module and populate the
	// shared capability registry. Runs after Init so modules that compute
	// their capability list from config have had a chance to configure
	// themselves. Tenants hold entitlements to capability IDs; middleware
	// and Cedar policies use this catalog to validate that grants refer to
	// a known capability and to surface the catalog in the admin UI.
	r.registerCapabilities(capReg)
	r.registerUserPreferences(prefReg)
	r.registerJobs(jobCatalog)

	// Every registered module's HasTenantPurge declaration becomes a tenant
	// purge hook — failed-Init modules included, since their data exists
	// either way. The tenant module registered its service during Init.
	r.registerTenantPurges(deps)

	return nil
}

// registerJobs collects the jobs modules declare. A module whose definitions
// are invalid contributes none of them: it is logged and skipped, and never
// blocks other modules.
func (r *ModuleRegistry) registerJobs(catalog *jobs.Catalog) {
	for _, m := range r.initialized {
		r.registerModuleJobs(catalog, m)
	}
	r.logger.Info("Registered job catalog", slog.Int("count", len(catalog.List())))
}

// registerModuleJobs adds one module's jobs to the catalog. InitAll calls it
// for every initialized module, RetryInit for a module recovered after a
// failed boot.
func (r *ModuleRegistry) registerModuleJobs(catalog *jobs.Catalog, m Module) {
	defs := JobsOf(m)
	if len(defs) == 0 {
		return
	}
	if err := catalog.Register(m.Name(), defs); err != nil {
		r.logger.Warn("job contribution rejected",
			slog.String("module", m.Name()),
			slog.String("error", err.Error()),
		)
	}
}

// registerUserPreferences collects the optional per-user preference schemas
// and profile sections modules declare. An invalid declaration is isolated
// to its owner: logged, skipped, and nothing else is affected.
func (r *ModuleRegistry) registerUserPreferences(reg *UserPreferenceRegistry) {
	fields, sections := 0, 0
	for _, m := range r.initialized {
		f, s := r.registerModulePreferences(reg, m)
		fields += f
		sections += s
	}
	r.logger.Info("Registered user preference catalog",
		slog.Int("modules_with_preferences", fields),
		slog.Int("profile_sections", sections))
}

// registerModulePreferences adds one module's preference schema and profile
// sections to reg, returning how many of each it accepted (the schema
// counts once). InitAll calls it for every initialized module, RetryInit
// for a module recovered after a failed boot.
func (r *ModuleRegistry) registerModulePreferences(reg *UserPreferenceRegistry, m Module) (fields, sections int) {
	if f := UserPreferenceFieldsOf(m); f != nil {
		if err := reg.RegisterFields(m.Name(), f); err != nil {
			r.logger.Warn("user preference schema rejected",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
		} else {
			fields = 1
		}
	}
	if s := ProfileSectionsOf(m); s != nil {
		if err := reg.RegisterSections(m.Name(), s); err != nil {
			r.logger.Warn("profile sections rejected",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
		} else {
			sections = len(s)
		}
	}
	return fields, sections
}

// registerCapabilities collects Capabilities() from every initialized module
// into the shared registry. Module-level collisions with different bodies are
// logged as warnings — the first declaration wins. Empty declarations are
// normal: not every module owns a capability.
func (r *ModuleRegistry) registerCapabilities(reg *capability.Registry) {
	count := 0
	for _, m := range r.initialized {
		caps := CapabilitiesOf(m)
		if len(caps) == 0 {
			continue
		}
		if err := reg.Register(caps...); err != nil {
			r.logger.Warn("capability registration collision",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
			continue
		}
		count += len(caps)
	}
	r.logger.Info("Registered capability catalog",
		slog.Int("count", reg.Count()),
		slog.Int("added_from_this_run", count),
	)
}

// registerPermissions collects Permissions() from all initialized modules
// and registers them with the authz provider.
func (r *ModuleRegistry) registerPermissions() {
	authz, ok := GetTyped[iface.AuthzProvider](r.deps.Services, ServiceAuthzProvider)
	if !ok {
		r.logger.Warn("authz provider not registered — permission catalog not seeded")
		return
	}

	var allPerms []iface.PermissionSpec
	for _, m := range r.initialized {
		allPerms = append(allPerms, PermissionsOf(m)...)
	}
	if err := authz.RegisterPermissions(context.Background(), allPerms); err != nil {
		r.logger.Warn("Failed to register permissions catalog",
			slog.String("error", err.Error()),
		)
	} else {
		r.logger.Info("Registered permissions catalog",
			slog.Int("count", len(allPerms)),
		)
	}
	// Seed the six system roles using the now-complete catalog.
	if seeder, ok := authz.(interface {
		SeedSystemRoles(ctx context.Context) error
	}); ok {
		if err := seeder.SeedSystemRoles(context.Background()); err != nil {
			r.logger.Warn("Failed to seed system roles",
				slog.String("error", err.Error()),
			)
		} else {
			r.logger.Info("Seeded system roles")
		}
	} else {
		r.logger.Warn("authz provider does not implement SeedSystemRoles",
			slog.String("dynamic_type", fmt.Sprintf("%T", authz)))
	}
}

// registerNotificationTemplates collects the template declarations of every
// initialized module and hands them to the notification module's seeder.
// Absent seeder = no notification module in this deployment; warn and move
// on, exactly like the authz catalog path.
func (r *ModuleRegistry) registerNotificationTemplates() {
	seeder, ok := GetTyped[NotificationTemplateSeeder](r.deps.Services, ServiceNotificationTemplateSeeder)
	if !ok {
		r.logger.Warn("notification template seeder not registered — module templates not seeded")
		return
	}

	var all []NotificationTemplateSpec
	for _, m := range r.initialized {
		all = append(all, NotificationTemplatesOf(m)...)
	}
	if len(all) == 0 {
		return
	}
	if err := seeder.SeedModuleTemplates(context.Background(), all); err != nil {
		r.logger.Warn("Failed to seed module notification templates",
			slog.String("error", err.Error()),
		)
		return
	}
	r.logger.Info("Seeded module notification templates", slog.Int("count", len(all)))
}

// RegisterAllRoutes calls RegisterRoutes on ALL modules (not just enabled).
// Non-core modules are gated by ModuleGate middleware which checks DB enabled status.
// Modules that don't implement Routable contribute no routes.
func (r *ModuleRegistry) RegisterAllRoutes(ri *RouteInfo) {
	for _, m := range r.modules {
		RegisterRoutes(m, ri)
	}
}

// StartAll starts background jobs for modules in the startSet.
// Modules not in the startSet are skipped. Non-core modules that fail Start
// are logged and tracked in the failed map rather than being fatal.
// ctx is used by Preflight and the infra-container start (which detaches
// from it); each module's Start receives its own lifetime context
// instead (see moduleLifetime).
func (r *ModuleRegistry) StartAll(ctx context.Context, startSet map[string]bool) error {
	for _, m := range r.initialized {
		if !startSet[m.Name()] {
			continue
		}
		if err := Preflight(ctx, m); err != nil {
			if m.Category() == CategoryCore {
				return fmt.Errorf("module %s preflight: %w", m.Name(), err)
			}
			r.logger.Warn("Module preflight failed",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
			r.mu.Lock()
			r.failed[m.Name()] = fmt.Errorf("preflight: %w", err)
			r.mu.Unlock()
			continue
		}
		if err := r.startInfraContainers(ctx, m); err != nil {
			if m.Category() == CategoryCore {
				return fmt.Errorf("module %s infra start: %w", m.Name(), err)
			}
			r.logger.Warn("Module infra container start failed",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
			r.mu.Lock()
			r.failed[m.Name()] = fmt.Errorf("infra: %w", err)
			r.mu.Unlock()
			continue
		}
		lock := r.lifecycleLock(m.Name())
		lock.Lock()
		err := r.startWithLifetime(m)
		lock.Unlock()
		if err != nil {
			if m.Category() == CategoryCore {
				return fmt.Errorf("module %s start: %w", m.Name(), err)
			}
			r.logger.Warn("Module start failed",
				slog.String("module", m.Name()),
				slog.String("error", err.Error()),
			)
			r.mu.Lock()
			r.failed[m.Name()] = fmt.Errorf("start: %w", err)
			r.mu.Unlock()
			continue
		}
		r.mu.Lock()
		r.started[m.Name()] = true
		r.mu.Unlock()
	}
	return nil
}

// startInfraContainers brings up every container declared by the module.
// Returns on the first failure; earlier containers stay running so the
// caller can retry or tear them down explicitly.
//
// A detached context is used so that short HTTP request timeouts on the
// admin toggle endpoint don't cancel the health-wait for containers that
// legitimately need ~60s to become ready. The ReadyTimeout on the spec
// still caps the wait internally.
func (r *ModuleRegistry) startInfraContainers(ctx context.Context, m Module) error {
	specs := InfraContainersOf(m)
	if len(specs) == 0 || r.containerMgr == nil {
		return nil
	}
	for _, spec := range specs {
		ready := spec.ReadyTimeout
		if ready <= 0 {
			ready = 60 * time.Second
		}
		// +30s headroom for image pull + container create before the
		// readiness wait starts ticking against ReadyTimeout.
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ready+30*time.Second)
		err := r.containerMgr.EnsureStarted(opCtx, spec)
		cancel()
		if err != nil {
			return fmt.Errorf("container %q: %w", spec.Name, err)
		}
	}
	return nil
}

// stopInfraContainers tears down every container declared by the module.
// Errors are logged but do not interrupt the stop sequence so a partially
// broken container state never blocks module disabling.
func (r *ModuleRegistry) stopInfraContainers(ctx context.Context, m Module) {
	specs := InfraContainersOf(m)
	if len(specs) == 0 || r.containerMgr == nil {
		return
	}
	const stopTimeout = 10 * time.Second
	for _, spec := range specs {
		if err := r.containerMgr.EnsureStopped(ctx, spec.Name, stopTimeout); err != nil {
			r.logger.Warn("Infra container stop failed",
				slog.String("module", m.Name()),
				slog.String("container", spec.Name),
				slog.String("error", err.Error()),
			)
		}
	}
}

// StartModule starts a single module by name at runtime.
// Idempotent: returns nil if already started, and concurrent calls for the
// same module start it once; once StopAll has begun it refuses. ctx — at
// runtime the admin request's — is used by Preflight and the infra-container
// rollback only (container start detaches from it); Start receives the
// module's lifetime context (see moduleLifetime), so a worker it launches
// outlives the request and stops with the module. Start must not block
// indefinitely: Stop of the same module, StopAll included, waits for it.
func (r *ModuleRegistry) StartModule(ctx context.Context, name string) error {
	m, ok := r.moduleByName[name]
	if !ok {
		return fmt.Errorf("module %q not registered", name)
	}

	lock := r.lifecycleLock(name)
	lock.Lock()
	defer lock.Unlock()

	r.mu.RLock()
	started, stopping := r.started[name], r.stopping
	stoppedDep := r.stoppedDependencyLocked(m)
	r.mu.RUnlock()
	if started {
		return nil
	}
	// A module started once StopAll has begun would get a lifetime nothing
	// cancels and run on while the process tears down its connections.
	if stopping {
		return fmt.Errorf("module %q not started: the registry is shutting down", name)
	}
	// Read under this module's lifecycle lock, which StopModule of any of
	// its dependencies also takes: a dependency cannot stop between this
	// check and the start below.
	if stoppedDep != "" {
		return dependencyNotRunning(name, stoppedDep)
	}

	// Preflight runs before any side effects so we never spin up
	// containers for a module whose prerequisites aren't met.
	if err := Preflight(ctx, m); err != nil {
		return fmt.Errorf("module %s preflight: %w", name, err)
	}

	if err := r.startInfraContainers(ctx, m); err != nil {
		return fmt.Errorf("module %s infra: %w", name, err)
	}

	if err := r.startWithLifetime(m); err != nil {
		// Try to roll back infra so the next retry isn't hampered by a
		// half-started dependency. Best-effort — errors just get logged.
		r.stopInfraContainers(ctx, m)
		return fmt.Errorf("module %s start: %w", name, err)
	}

	r.mu.Lock()
	r.started[name] = true
	delete(r.failed, name) // clear any previous start failure
	r.mu.Unlock()

	r.logger.Info("Module started at runtime", slog.String("module", name))
	return nil
}

// StopModule stops a single module by name at runtime. Also tears down any
// declared infra containers even if the module never finished starting
// (e.g. it's in the failed map because its infra health check timed out),
// so disabling always leaves the system clean. Once the module's Stop has
// returned without error it cancels the module's lifetime context (see
// moduleLifetime); a failed Stop leaves the module, and that context, running.
// It refuses with ErrDependentRunning while a started module depends on name.
// The check and the stop are one step: StopModule holds the lifecycle lock of
// each module that declares name as a dependency until it returns, so a
// dependent whose start is in flight is waited for and then counted, and none
// can start in between; an enable of a dependent waits for the whole stop,
// infra teardown included. Unrelated modules are not held up.
func (r *ModuleRegistry) StopModule(ctx context.Context, name string) error {
	m, ok := r.moduleByName[name]
	if !ok {
		return fmt.Errorf("module %q not registered", name)
	}

	unlock := r.lockModuleAndDependents(name)
	defer unlock()

	if err := r.CheckCanDisable(name); err != nil {
		return err
	}

	r.mu.Lock()
	wasStarted := r.started[name]
	r.mu.Unlock()

	if wasStarted {
		if err := StopModule(ctx, m); err != nil {
			// The module keeps running, and so does its lifetime context.
			return fmt.Errorf("module %s stop: %w", name, err)
		}
		r.endLifetime(name)
	}

	// Tear down declared infra containers whether the module was started
	// or not — a failed module may still have a half-started container.
	r.stopInfraContainers(ctx, m)

	r.mu.Lock()
	delete(r.started, name)
	// Disabling clears failure state, so the module reads "disabled". A
	// module whose Init failed is still not initialized: the next enable
	// retries its Init through RetryInit, which goes by that, not by this map.
	delete(r.failed, name)
	r.mu.Unlock()

	r.logger.Info("Module stopped at runtime", slog.String("module", name), slog.Bool("wasStarted", wasStarted))
	return nil
}

var _ ModuleStatusReader = (*ModuleRegistry)(nil)

// IsStarted returns true if the named module has been started.
func (r *ModuleRegistry) IsStarted(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.started[name]
}

// lockModuleAndDependents takes the lifecycle locks of name and of every
// module that declares name as a dependency, and returns the function that
// releases them. The locks are taken in registration order, whatever that
// order is, so two callers whose sets overlap always take the shared locks in
// the same order; StartAll, StartModule, StopAll and RetryInit hold one
// lifecycle lock at a time. r.modules does not change after registration.
func (r *ModuleRegistry) lockModuleAndDependents(name string) func() {
	var locks []*sync.Mutex
	seen := make(map[string]bool)
	for _, m := range r.modules {
		n := m.Name()
		if seen[n] {
			continue
		}
		member := n == name
		for _, dep := range DependenciesOf(m) {
			if dep == name {
				member = true
				break
			}
		}
		if !member {
			continue
		}
		seen[n] = true
		l := r.lifecycleLock(n)
		l.Lock()
		locks = append(locks, l)
	}
	if !seen[name] { // registered under another value: StopModule found it by name
		l := r.lifecycleLock(name)
		l.Lock()
		locks = append(locks, l)
	}
	return func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
	}
}

// needsRetry reports whether an enable must retry name's Init first: it is in
// the failed map, or InitAll has run and name did not pass Init.
func (r *ModuleRegistry) needsRetry(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, failed := r.failed[name]; failed {
		return true
	}
	return r.deps != nil && !r.isInitializedLocked(name)
}

// isInitializedLocked reports whether name passed Init. Callers hold r.mu.
func (r *ModuleRegistry) isInitializedLocked(name string) bool {
	for _, m := range r.initialized {
		if m.Name() == name {
			return true
		}
	}
	return false
}

// CheckCanDisable verifies that no currently-started module depends on the
// named module. Returns an error describing the blocker if found, wrapping
// ErrDependentRunning. It is a pre-check only: a dependent may start right
// after it returns, and StopModule checks again in the same step as the stop.
func (r *ModuleRegistry) CheckCanDisable(name string) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for modName, isStarted := range r.started {
		if !isStarted || modName == name {
			continue
		}
		m := r.moduleByName[modName]
		for _, dep := range DependenciesOf(m) {
			if dep == name {
				return fmt.Errorf("cannot disable %q: module %q depends on it and is currently running: %w", name, modName, ErrDependentRunning)
			}
		}
	}
	return nil
}

// RetryInit re-attempts Init() for a module that previously failed.
// On success, the module is moved from the failed map to the initialized list.
// Uses ServiceRegistry.Replace() so re-registration doesn't panic.
// It runs under the module's lifecycle lock and reads the module's state
// there, so of two concurrent retries one runs Init and the other, once the
// first has recovered the module, gets ErrModuleNotFailed. A module counts as
// failed when it is in the failed map, or when InitAll has run and the module
// is not initialized (disabling clears the failed map, not the need for Init).
func (r *ModuleRegistry) RetryInit(name string) error {
	m, ok := r.moduleByName[name]
	if !ok {
		return fmt.Errorf("module %q not registered", name)
	}

	lock := r.lifecycleLock(name)
	lock.Lock()
	defer lock.Unlock()
	r.retry.Lock()
	defer r.retry.Unlock()

	if !r.needsRetry(name) {
		return fmt.Errorf("module %q: %w", name, ErrModuleNotFailed)
	}

	// Enable replacement mode so the module can re-register its services.
	r.deps.Services.SetReplaceMode(true)
	defer r.deps.Services.SetReplaceMode(false)

	if err := m.Init(r.depsFor(r.deps, name)); err != nil {
		r.mu.Lock()
		r.failed[name] = err
		r.mu.Unlock()
		return fmt.Errorf("module %s retry init: %w", name, err)
	}

	r.mu.Lock()
	delete(r.failed, name)
	// A module whose Start failed at boot is in failed state while already
	// initialized: list it once.
	if !r.isInitializedLocked(name) {
		r.initialized = append(r.initialized, m)
	}
	r.mu.Unlock()

	r.logger.Info("Module re-initialized after retry", slog.String("module", name))

	// Re-register permissions to include the newly initialized module.
	r.registerPermissions()

	// Re-register notification templates for the same reason — a module
	// retried into service after a failed boot must still get its
	// templates seeded, not silently skipped for the life of the process.
	r.registerNotificationTemplates()

	// And its preference schema and profile sections, which InitAll only
	// collected from the modules that initialized at boot.
	if reg, ok := GetTyped[*UserPreferenceRegistry](r.deps.Services, ServiceUserPreferenceRegistry); ok {
		r.registerModulePreferences(reg, m)
	}

	// And its jobs, for the same reason.
	if catalog, ok := GetTyped[*jobs.Catalog](r.deps.Services, ServiceJobCatalog); ok {
		r.registerModuleJobs(catalog, m)
		r.logger.Info("Registered job catalog", slog.Int("count", len(catalog.List())))
	}

	return nil
}

// StopAll shuts down all started modules in reverse initialization order.
// Like StopModule, it marks each module not started; it does so just before
// calling its Stop, so IsStarted already reports false while the module
// shuts down and a consumer (the jobs scheduler) stops using it. After Stop
// it cancels the module's lifetime context (see moduleLifetime). From its
// first line StartModule refuses, and a start already in flight is waited
// for and then stopped, so no module is left running behind it.
func (r *ModuleRegistry) StopAll(ctx context.Context) {
	r.mu.Lock()
	r.stopping = true
	r.mu.Unlock()

	// Every initialized module in reverse init order. Whether it is started
	// is read under its lifecycle lock, not before: a StartModule already
	// past its stopping check holds that lock until its Start returns, so a
	// module whose start was in flight is seen started here and stopped.
	r.mu.RLock()
	toStop := make([]Module, 0, len(r.initialized))
	for i := len(r.initialized) - 1; i >= 0; i-- {
		toStop = append(toStop, r.initialized[i])
	}
	r.mu.RUnlock()

	for _, m := range toStop {
		lock := r.lifecycleLock(m.Name())
		lock.Lock()
		r.mu.Lock()
		wasStarted := r.started[m.Name()]
		delete(r.started, m.Name())
		r.mu.Unlock()
		if !wasStarted {
			lock.Unlock()
			continue
		}
		if err := StopModule(ctx, m); err != nil {
			r.logger.Error(fmt.Sprintf("Module %s stop failed", m.Name()),
				slog.String("error", err.Error()))
		}
		// The process is shutting down: end the lifetime even when Stop
		// failed, so nothing the module started outlives the registry.
		r.endLifetime(m.Name())
		r.stopInfraContainers(ctx, m)
		lock.Unlock()
	}
}

// HealthCheckAll runs health checks on all started modules.
// Returns the first error encountered.
func (r *ModuleRegistry) HealthCheckAll(ctx context.Context) error {
	r.mu.RLock()
	var toCheck []Module
	for _, m := range r.initialized {
		if r.started[m.Name()] {
			toCheck = append(toCheck, m)
		}
	}
	r.mu.RUnlock()

	for _, m := range toCheck {
		if err := CheckHealth(ctx, m); err != nil {
			return fmt.Errorf("module %s health: %w", m.Name(), err)
		}
	}
	return nil
}

// AllModules returns all registered modules (initialized, failed, and disabled).
func (r *ModuleRegistry) AllModules() []Module {
	return r.modules
}

// EnabledModules returns the names of all started modules.
func (r *ModuleRegistry) EnabledModules() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var names []string
	for name, isStarted := range r.started {
		if isStarted {
			names = append(names, name)
		}
	}
	return names
}

// FailedModules returns modules that failed initialization with their errors.
func (r *ModuleRegistry) FailedModules() map[string]error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	// Return a copy to avoid data races.
	cp := make(map[string]error, len(r.failed))
	for k, v := range r.failed {
		cp[k] = v
	}
	return cp
}

// SupportsHotReload returns true if the named module is loaded and reports
// that it reads config lazily (HotReloadConfig() == true).
func (r *ModuleRegistry) SupportsHotReload(name string) bool {
	if m, ok := r.moduleByName[name]; ok {
		return HotReloadsConfig(m)
	}
	return false
}

// CollectNavItems aggregates NavItemSpec from all initialized modules.
// Used by the navigation module to build the dynamic menu.
func (r *ModuleRegistry) CollectNavItems() []NavItemSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	items := make([]NavItemSpec, 0, len(r.initialized))
	for _, m := range r.initialized {
		items = append(items, NavItemsOf(m)...)
	}
	return items
}

// --- Collection auto-setup ---

// ensureCollections creates MongoDB collections and indexes declared by all registered modules.
// Most failures are logged as warnings — collection creation is idempotent and non-fatal.
// An index-spec conflict (a live index whose definition no longer matches the
// declared spec) is logged as an ERROR instead: ensureCollection is create-only,
// so the conflict is never self-healing and needs an operator-run reconcile
// migration — see isIndexSpecConflict below.
func (r *ModuleRegistry) ensureCollections(db *mongo.Database) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, m := range r.modules {
		for _, coll := range CollectionsOf(m) {
			if err := ensureCollection(ctx, db, coll, m.Name(), r.logger); err != nil {
				if isIndexSpecConflict(err) {
					r.logger.Error("Index spec drift — database index does not match the declared spec; it will NOT be corrected automatically. Run a reconcile migration (see docs/migrations/)",
						slog.String("module", m.Name()),
						slog.String("collection", coll.Name),
						slog.String("error", err.Error()),
					)
					continue
				}
				r.logger.Warn("Failed to ensure collection",
					slog.String("module", m.Name()),
					slog.String("collection", coll.Name),
					slog.String("error", err.Error()),
				)
			}
		}
	}
	return nil
}

// ensureCollection creates a single collection and its indexes if they don't exist.
// Each step is retried on transient auth errors because the Mongo driver's
// background monitoring connections re-authenticate for several seconds after
// a container first boots, and they can briefly poison the connection pool
// even after the main client has completed a successful auth probe.
func ensureCollection(ctx context.Context, db *mongo.Database, coll CollectionSpec, moduleName string, logger *slog.Logger) error {
	if err := retryTransient(ctx, logger, "create collection "+coll.Name, func(opCtx context.Context) error {
		err := db.CreateCollection(opCtx, coll.Name)
		if err != nil && !isCollectionAlreadyExists(err) {
			return err
		}
		return nil
	}); err != nil {
		return fmt.Errorf("create collection %q: %w", coll.Name, err)
	}

	if len(coll.Indexes) > 0 {
		indexModels := buildIndexModels(coll.Indexes)
		if err := retryTransient(ctx, logger, "create indexes "+coll.Name, func(opCtx context.Context) error {
			_, err := db.Collection(coll.Name).Indexes().CreateMany(opCtx, indexModels)
			return err
		}); err != nil {
			return fmt.Errorf("create indexes for %q: %w", coll.Name, err)
		}
	}

	logger.Debug("Collection ensured",
		slog.String("module", moduleName),
		slog.String("collection", coll.Name),
		slog.Int("indexes", len(coll.Indexes)),
	)
	return nil
}

// retryTransient runs op with exponential backoff on transient errors
// (notably "connection pool cleared" caused by the Mongo driver's
// background auth reconnection during container first-boot).
func retryTransient(ctx context.Context, logger *slog.Logger, label string, op func(context.Context) error) error {
	const maxAttempts = 10
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		opCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := op(opCtx)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		if !isTransientMongoError(err) || attempt == maxAttempts {
			return err
		}
		backoff := time.Duration(1<<uint(attempt-1)) * 200 * time.Millisecond
		if backoff > 3*time.Second {
			backoff = 3 * time.Second
		}
		logger.Debug("Transient mongo error, retrying",
			slog.String("op", label),
			slog.Int("attempt", attempt),
			slog.Duration("backoff", backoff),
			slog.String("error", err.Error()),
		)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
	}
	return lastErr
}

// isTransientMongoError matches errors worth retrying at startup:
// pool cleared from a background auth handshake failure, or the
// AuthenticationFailed (code 18) from a command hitting the window
// before SCRAM users are fully provisioned.
func isTransientMongoError(err error) bool {
	if err == nil {
		return false
	}
	var cmdErr mongo.CommandError
	if errors.As(err, &cmdErr) && cmdErr.Code == 18 {
		return true
	}
	msg := err.Error()
	return containsAny(msg,
		"connection pool",
		"AuthenticationFailed",
		"SCRAM",
		"server selection",
	)
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		for i := 0; i+len(n) <= len(s); i++ {
			if s[i:i+len(n)] == n {
				return true
			}
		}
	}
	return false
}

// isCollectionAlreadyExists checks for MongoDB error code 48 (NamespaceExists).
func isCollectionAlreadyExists(err error) bool {
	var cmdErr mongo.CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Code == 48
	}
	return false
}

// indexKeySpecsConflict is the server code for "an index with this name
// already exists with a different specification". It means the declared Go
// spec and the provisioned database have drifted apart — ensureCollection
// cannot fix it (index modification requires an explicit drop), so it must be
// surfaced loudly rather than logged as routine noise.
const indexKeySpecsConflict = 86

func isIndexSpecConflict(err error) bool {
	var ce mongo.CommandError
	if errors.As(err, &ce) {
		return ce.Code == indexKeySpecsConflict
	}
	return false
}

// buildIndexModels converts module IndexSpec declarations to MongoDB index models.
func buildIndexModels(specs []IndexSpec) []mongo.IndexModel {
	models := make([]mongo.IndexModel, 0, len(specs))
	for _, spec := range specs {
		var keys bson.D

		if spec.Text {
			// Text index: all keys become "text" type.
			if len(spec.OrderedKeys) > 0 {
				for _, k := range spec.OrderedKeys {
					keys = append(keys, bson.E{Key: k.Field, Value: "text"})
				}
			} else {
				for field := range spec.Keys {
					keys = append(keys, bson.E{Key: field, Value: "text"})
				}
			}
		} else if len(spec.OrderedKeys) > 0 {
			// Compound index with deterministic field order.
			for _, k := range spec.OrderedKeys {
				keys = append(keys, bson.E{Key: k.Field, Value: k.Direction})
			}
		} else {
			// Single-field index (map is fine for one key).
			for field, direction := range spec.Keys {
				keys = append(keys, bson.E{Key: field, Value: direction})
			}
		}

		opts := options.Index()
		if spec.Unique {
			opts.SetUnique(true)
		}
		if spec.Sparse {
			opts.SetSparse(true)
		}
		if len(spec.PartialFilter) > 0 {
			opts.SetPartialFilterExpression(spec.PartialFilter)
		}
		if spec.TTL > 0 {
			opts.SetExpireAfterSeconds(int32(spec.TTL.Seconds()))
		} else if spec.ExpireAt {
			// ExpireAfterSeconds=0 on a date-typed field means "reap the doc
			// when the field's timestamp passes". Used for absolute-expiry
			// indexes like tenant_org_invites.expiresAt.
			opts.SetExpireAfterSeconds(0)
		}

		models = append(models, mongo.IndexModel{Keys: keys, Options: opts})
	}
	return models
}

// stampNavItem fills ModuleName + ItemKey on item and its descendants. The
// owning module name is forced everywhere (it is registry-controlled). The
// ItemKey is only filled when the module left it empty, so modules can pin a
// stable key by setting it explicitly. The default key is
// "<moduleName>.<slug(name)>" for top-level items and
// "<parentKey>.<slug(name)>" for children — deterministic across boots.
func stampNavItem(item *NavItemSpec, moduleName, parentKey string) {
	item.ModuleName = moduleName
	if item.ItemKey == "" {
		item.ItemKey = defaultNavItemKey(moduleName, parentKey, item.Name)
	}
	for i := range item.Children {
		stampNavItem(&item.Children[i], moduleName, item.ItemKey)
	}
}

// defaultNavItemKey computes the fallback ItemKey for a NavItemSpec that did
// not declare one. The shape is "<owner>.<slug(name)>" at the root and
// "<parentKey>.<slug(name)>" for nested items. Two siblings with the same
// Name collide deliberately — a module that wants stability across renames
// is expected to set ItemKey itself.
func defaultNavItemKey(moduleName, parentKey, name string) string {
	slug := slugifyNavName(name)
	if slug == "" {
		slug = "item"
	}
	prefix := parentKey
	if prefix == "" {
		prefix = moduleName
		if prefix == "" {
			prefix = "module"
		}
	}
	return prefix + "." + slug
}

// slugifyNavName lowercases the input and collapses non-alphanumeric runs to
// a single "-". Leading/trailing hyphens are trimmed. Pure-ASCII output keeps
// keys safe to use in URLs, BSON field paths, and admin diff displays.
func slugifyNavName(s string) string {
	out := make([]byte, 0, len(s))
	prevHyphen := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			out = append(out, c+('a'-'A'))
			prevHyphen = false
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			out = append(out, c)
			prevHyphen = false
		default:
			if !prevHyphen && len(out) > 0 {
				out = append(out, '-')
				prevHyphen = true
			}
		}
	}
	// Trim trailing hyphen left by the loop.
	if n := len(out); n > 0 && out[n-1] == '-' {
		out = out[:n-1]
	}
	return string(out)
}

// depsFor returns a shallow copy of deps with Logger pre-decorated with
// slog.String("module", name). ADR-0005 §1.4 — every line emitted via
// deps.Logger automatically carries the module attribute, which is
// what backs the per-module level overrides (LOG_LEVEL_RAG=debug etc.)
// and the {module="rag"} Loki filter without any module-side code
// changes. Pointers (DB, RedisAdapter, Services, ConfigService) are
// shared deliberately — only the logger differs per call. nil deps and
// nil deps.Logger are tolerated so registry tests that pass partial
// fixtures don't panic.
func (r *ModuleRegistry) depsFor(deps *Dependencies, name string) *Dependencies {
	if deps == nil {
		return nil
	}
	scoped := *deps
	if scoped.Logger != nil && name != "" {
		scoped.Logger = scoped.Logger.With(slog.String("module", name))
	}
	return &scoped
}

// checkCanEnable reports, with ErrDependencyNotRunning, a module that name
// depends on and that is not started; nil when name is already started. It
// is a pre-check only: a dependency may stop right after it returns, and
// StartModule checks again under name's lifecycle lock.
func (r *ModuleRegistry) checkCanEnable(name string) error {
	m, ok := r.moduleByName[name]
	if !ok {
		return nil // StartModule answers the unknown name
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.started[name] {
		return nil
	}
	if dep := r.stoppedDependencyLocked(m); dep != "" {
		return dependencyNotRunning(name, dep)
	}
	return nil
}

// stoppedDependencyLocked returns the first of m's dependencies that is not
// started (a failed or an unregistered one included), or "". The caller
// holds r.mu.
func (r *ModuleRegistry) stoppedDependencyLocked(m Module) string {
	for _, dep := range DependenciesOf(m) {
		if !r.started[dep] {
			return dep
		}
	}
	return ""
}

func dependencyNotRunning(name, dep string) error {
	return fmt.Errorf("cannot enable %q: module %q, which it depends on, is not running; enable it first: %w", name, dep, ErrDependencyNotRunning)
}
