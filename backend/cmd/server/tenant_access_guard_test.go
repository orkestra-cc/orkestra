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
// declare none (the tenant roles never carry it).
func TestEveryTenantPermissionDeclaresItsTenantAccess(t *testing.T) {
	checked := 0
	for _, m := range purgeCatalogModules() {
		for _, p := range module.PermissionsOf(m) {
			checked++
			switch {
			case p.System && p.TenantAccess != "":
				t.Errorf("module %s: System key %s declares TenantAccess %q: tenant roles never carry a System key", m.Name(), p.Key, p.TenantAccess)
			case !p.System && !p.TenantAccess.Valid():
				t.Errorf("module %s: key %s declares no valid TenantAccess (%q): say which tenant roles carry it (read, self, work, delete, manage, owner)", m.Name(), p.Key, p.TenantAccess)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no permission declared by any module: the guard checked nothing")
	}
}
