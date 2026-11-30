package control

import (
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/pkg/meta"
)

func TestDeletePlanRuleFor(t *testing.T) {
	plain := &planNode{row: &account.Account{}}
	shared := &planNode{row: &account.Account{Spec: account.Spec{SourceAccountID: meta.NewID()}}}
	for _, tc := range []struct {
		name   string
		parent *planNode
		item   referenceItem
		want   refRule
	}{
		{"owned row goes", plain, referenceItem{Kind: "policy", Via: "metadata.owner.id"}, refRule{effect: effectGoes}},
		{"service account's key goes", plain, referenceItem{Kind: "key", Via: "spec.principal.id"}, refRule{effect: effectGoes}},
		{"key in a deleted lane goes", plain, referenceItem{Kind: "key", Via: "spec.accountId"}, refRule{effect: effectGoes}},
		{"key in a revoked share moves", shared, referenceItem{Kind: "key", Via: "spec.accountId"}, refRule{effect: effectMovesAccount, revoked: true}},
		{"host key in a deleted account blocks", plain, referenceItem{Kind: "host-key", Via: "spec.accountId"}, refRule{effect: effectBlocks, reason: blockRequiredReference}},
		{"account naming a policy blocks", plain, referenceItem{Kind: "account", Via: "spec.policyId"}, refRule{effect: effectBlocks, reason: blockUsesPolicy}},
		{"policy linking a budget blocks", plain, referenceItem{Kind: "policy", Via: "spec.budgets[].budgetId"}, refRule{effect: effectBlocks, reason: blockLinksBudget}},
		{"policy linking a rate limit blocks", plain, referenceItem{Kind: "policy", Via: "spec.rateLimits[].rateLimitId"}, refRule{effect: effectBlocks, reason: blockLinksRateLimit}},
		{"policy linking a pool blocks", plain, referenceItem{Kind: "policy", Via: "spec.poolIds"}, refRule{effect: effectBlocks, reason: blockLinksPool}},
		{"settings naming a secret blocks", plain, referenceItem{Kind: "settings", Via: "auth.secretRef"}, refRule{effect: effectBlocks, reason: blockNamesSecret}},
		{"pool drops an account", plain, referenceItem{Kind: "pool", Via: "spec.accountIds"}, refRule{effect: effectDropsEntry}},
		{"pool drops a revoked share", shared, referenceItem{Kind: "pool", Via: "spec.accountIds"}, refRule{effect: effectDropsEntry, revoked: true}},
		{"role binding drops a subject", plain, referenceItem{Kind: "role-binding", Via: "spec.subjects"}, refRule{effect: effectDropsEntry}},
		{"binding clears its pricing", plain, referenceItem{Kind: "host-binding", Via: "spec.pricingId"}, refRule{effect: effectClearsField}},
		{"binding naming a role blocks", plain, referenceItem{Kind: "role-binding", Via: "spec.roleId"}, refRule{effect: effectBlocks, reason: blockRequiredReference}},
		{"an unknown field blocks", plain, referenceItem{Kind: "pool", Via: "spec.somethingNew"}, refRule{effect: effectBlocks, reason: blockRequiredReference}},
	} {
		if got := ruleFor(tc.parent, tc.item); got != tc.want {
			t.Errorf("%s: ruleFor = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestDeletePlanFingerprint(t *testing.T) {
	a := planLine("delete", "project", "p-1", "3")
	b := planLine("change", "pool", "pl-1", "7", "spec.accountIds")
	c := planLine("block", "account", "a-1", "spec.policyId", blockUsesPolicy, "policy", "po-1")
	got := planFingerprint([]string{a, b, c})
	if again := planFingerprint([]string{c, a, b}); again != got {
		t.Errorf("fingerprint depends on order: %s != %s", again, got)
	}
	if bumped := planFingerprint([]string{planLine("delete", "project", "p-1", "4"), b, c}); bumped == got {
		t.Error("a new resource version left the fingerprint as it was")
	}
	if fewer := planFingerprint([]string{a, b}); fewer == got {
		t.Error("a block gone left the fingerprint as it was")
	}
	if len(got) != len("sha256:")+64 || got[:7] != "sha256:" {
		t.Errorf("fingerprint %q is not sha256:<hex>", got)
	}
}
