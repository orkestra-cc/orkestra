package main

import (
	"testing"

	"github.com/orkestra/backend/pkg/sdk/module"
)

// TestEveryTenantPermissionDeclaresItsTenantAccess is the guard of the
// tenant access classes: the seeded tenant roles carry a non-System key
// by its declared class (iface.PermissionSpec.TenantAccess), so a key that
// declares none would fall back to the old suffix rule without anyone
// deciding which tenant role it belongs to. Every non-System key of every
// module this binary can boot must declare a valid class; a System key must
// declare none (the tenant roles never carry it). GrantedWith, on a key
// split out of an older one, must name a declared non-System key.
func TestEveryTenantPermissionDeclaresItsTenantAccess(t *testing.T) {
	declared := map[string]bool{} // key -> System
	var specs []struct {
		module string
		key    string
	}
	for _, m := range purgeCatalogModules() {
		for _, p := range module.PermissionsOf(m) {
			declared[p.Key] = p.System
			specs = append(specs, struct {
				module string
				key    string
			}{m.Name(), p.Key})
		}
	}
	for _, m := range purgeCatalogModules() {
		for _, p := range module.PermissionsOf(m) {
			switch {
			case p.System && p.TenantAccess != "":
				t.Errorf("module %s: System key %s declares TenantAccess %q: tenant roles never carry a System key", m.Name(), p.Key, p.TenantAccess)
			case !p.System && !p.TenantAccess.Valid():
				t.Errorf("module %s: key %s declares no valid TenantAccess (%q): say which tenant roles carry it (read, self, work, delete, manage, owner)", m.Name(), p.Key, p.TenantAccess)
			}
			if p.GrantedWith == "" {
				continue
			}
			if p.System {
				t.Errorf("module %s: System key %s declares GrantedWith: only a tenant key is copied onto custom roles", m.Name(), p.Key)
			}
			system, ok := declared[p.GrantedWith]
			switch {
			case !ok:
				t.Errorf("module %s: key %s is GrantedWith %s, which no module declares", m.Name(), p.Key, p.GrantedWith)
			case system:
				t.Errorf("module %s: key %s is GrantedWith %s, a System key that no custom role holds", m.Name(), p.Key, p.GrantedWith)
			case p.GrantedWith == p.Key:
				t.Errorf("module %s: key %s is GrantedWith itself", m.Name(), p.Key)
			}
		}
	}
	if len(specs) == 0 {
		t.Fatal("no permission declared by any module: the guard checked nothing")
	}
}
