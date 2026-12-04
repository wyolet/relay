//go:build integration

package control

import (
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/catalogkind/policy"
)

// everyCredential on a policy that links a pool the caller may not see would leave the account reaching only that pool: refused with 409 hidden_pools_kept, nothing written.
func TestPseudoAccess_EveryCredentialWithHiddenPools(t *testing.T) {
	w := newPolicyStepWorld(t)
	hidden := w.hiddenPool(t)
	w.usePolicy(t, w.policy(t, "two-app-own", w.owner, policy.Spec{PoolIDs: []string{w.twoPool.Meta.ID, hidden.Meta.ID}}), w.projTwoOwn)
	w.loadPlans(t)
	before := w.rowCounts(t)
	rec, _ := w.access(t, "bob", target("project", w.projTwo.Meta.ID), map[string]any{"everyCredential": true}, false)
	if r := refusalOf(t, rec); rec.Code != http.StatusConflict || r.Err.Code != codeHiddenPoolsKept || r.Pointer != "/spec/access/everyCredential" {
		t.Errorf("%d %s, want 409 %s", rec.Code, rec.Body, codeHiddenPoolsKept)
	}
	if diff := cmp.Diff(before, w.rowCounts(t)); diff != "" {
		t.Errorf("a refused request wrote (-before +after):\n%s", diff)
	}
}
