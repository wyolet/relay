package apply

import (
	"context"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/license"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/policy/policytest"
	"github.com/wyolet/relay/pkg/meta"
)

// A manifest whose policy holds a reference no policy accepts plans nothing, whether the policy is new or stored.
func TestApplyRefusesModelRefs(t *testing.T) {
	for _, plan := range []struct {
		name string
		rows *Rows
	}{
		{"create", &Rows{}},
		{"update", &Rows{Policies: []*policy.Policy{{Meta: meta.Metadata{ID: meta.NewID(), Name: "p", Owner: meta.Global}}}}},
	} {
		for _, tc := range policytest.Refused() {
			t.Run(plan.name+" "+tc.Ref, func(t *testing.T) {
				docs, err := manifest.Parse(strings.NewReader(policytest.Manifest(t, tc.Ref)))
				if err != nil {
					t.Fatal(err)
				}
				b := &builder{opts: Options{Stores: &Stores{}}, rows: plan.rows, idx: newIndex(plan.rows), admin: true, lic: license.Community}
				err = b.run(context.Background(), docs)
				if want := `apply: Policy "p": policy "p": ` + tc.Err; err == nil || err.Error() != want {
					t.Errorf("apply = %v, want %s", err, want)
				}
				if len(b.entries) != 0 {
					t.Errorf("planned %+v, want nothing", b.entries)
				}
			})
		}
	}
}
