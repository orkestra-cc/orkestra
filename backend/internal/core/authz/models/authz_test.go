package models

import (
	"encoding/json"
	"strings"
	"testing"
)

// A computed list that came out empty is an answer: the caller may grant or
// revoke nothing here, and the console must offer nothing. It must reach the
// wire as [], never be dropped: a missing list is how a backend that could
// not compute the lists (or predates them) says so, and the console then
// offers every role.
func TestRoleListResponse_EmptyComputedListsStayOnTheWire(t *testing.T) {
	none, none2 := []string{}, []string{}
	b, err := json.Marshal(RoleListResponse{Roles: []Role{}, GrantableRoleIDs: &none, RevocableRoleIDs: &none2})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"grantableRoleIds":[]`, `"revocableRoleIds":[]`} {
		if !strings.Contains(got, want) {
			t.Fatalf("%s missing from %s", want, got)
		}
	}
}

func TestRoleListResponse_UnavailableListsAreOmitted(t *testing.T) {
	b, err := json.Marshal(RoleListResponse{Roles: []Role{}})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, absent := range []string{"grantableRoleIds", "revocableRoleIds"} {
		if strings.Contains(got, absent) {
			t.Fatalf("%s present in %s, want it omitted", absent, got)
		}
	}
}
