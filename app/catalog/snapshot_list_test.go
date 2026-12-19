package catalog

import (
	"encoding/json"
	"testing"
)

func TestEmptySnapshotListsEncodeAsArrays(t *testing.T) {
	s := &Snapshot{}
	for _, list := range []any{
		s.AllModels(), s.AllProviders(), s.AllPolicies(), s.AllRateLimits(), s.AllPricings(), s.Hosts(), s.AllBindings(),
		s.AllHostKeys(), s.AllKeys(), s.AllTeams(), s.AllProjects(), s.AllServiceAccounts(), s.AllGroups(), s.AllRoles(),
	} {
		data, err := json.Marshal(list)
		if err != nil || string(data) != "[]" {
			t.Errorf("%T encoded as %s (%v)", list, data, err)
		}
	}
}
