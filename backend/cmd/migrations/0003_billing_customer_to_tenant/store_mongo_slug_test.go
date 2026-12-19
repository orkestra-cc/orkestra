package main

import (
	"testing"

	"github.com/orkestra/backend/cmd/migrations/0003_billing_customer_to_tenant/migrator"
)

// The migrator creates one tenant per customer in a tight loop, and the
// tenants' slug index is unique. Its slug used to be the first 8
// characters of a UUIDv7 — the timestamp, the same for every tenant minted
// in the same ~65 seconds — so the second customer of a run failed the
// insert with a duplicate slug.
func TestShortIDDiffersForTenantsMintedTogether(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := shortID(migrator.MintTenantUUID())
		if seen[id] {
			t.Fatalf("slug suffix %q repeated after %d tenants", id, i)
		}
		seen[id] = true
	}
}
