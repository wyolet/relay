package refcheck

import (
	"context"
	"errors"
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/meta"
)

var member = meta.Owner{Kind: meta.OwnerUser, ID: "u-member"}

// scopeChecker is the link rows with a policy per owner, the caller accounts of t-1, p-1, p-2, a service account of p-1 and a member of p-1 ("u-member") who may update p-1's accounts, plus that member's personal account; t-1 holds p-1, t-2 holds p-2. The policies named links-* are the system's and link the pool their name says; pool-holding is a system pool holding p-1's key, pool-drawing one drawing on p-1's account.
func scopeChecker(a authz.Authorizer) Checker {
	rows := newLinkRows()
	for _, a := range []*account.Account{
		account.ForTeam("t-1", "t-1", ""), account.ForProject("p-1", "p-1", ""), account.ForProject("p-2", "p-2", ""),
		account.ForServiceAccount("sa-p-1", "sa-p-1", "", projectOne), account.Personal("u-member", "u-member"),
		account.Member("u-member", "u-member", projectOne, "p-1", ""),
	} {
		a.Meta.ID = "caller-" + a.Meta.Name
		rows.accounts[a.Meta.ID] = a
	}
	rows.pools["pool-holding"] = &pool.Pool{Meta: meta.Metadata{ID: "pool-holding", Name: "pool-holding", Owner: system}, Spec: pool.Spec{HostID: "h-1", CredentialIDs: []string{"key-gone", "key-project"}}}
	rows.pools["pool-drawing"] = &pool.Pool{Meta: meta.Metadata{ID: "pool-drawing", Name: "pool-drawing", Owner: system}, Spec: pool.Spec{HostID: "h-1", AccountIDs: []string{"acct-gone", "acct-p-1"}}}
	c := rows.checker(a)
	pols := map[string]*policy.Policy{}
	for id, o := range map[string]meta.Owner{
		"pol-system": system,
		"pol-host":   {Kind: meta.OwnerHost, ID: "h-1"},
		"pol-t-1":    teamOne,
		"pol-t-2":    teamTwo,
		"pol-p-1":    projectOne,
		"pol-p-2":    projectTwo,
		"pol-user":   member,
		"pol-other":  {Kind: meta.OwnerUser, ID: "u-stranger"},
		"pol-broken": {Kind: meta.OwnerUser, ID: "u-broken"},
	} {
		pols[id] = &policy.Policy{Meta: meta.Metadata{ID: id, Name: id, Owner: o}}
	}
	for id, poolID := range map[string]string{
		"links-system-pool": "pool-shared", "links-team-1-pool": "pool-team-1", "links-team-2-pool": "pool-team-2", "links-p-1-pool": "pool-p-1",
		"links-pool-holding": "pool-holding", "links-pool-drawing": "pool-drawing", "links-pool-gone": "pool-gone",
	} {
		pols[id] = &policy.Policy{Meta: meta.Metadata{ID: id, Name: id, Owner: system}, Spec: policy.Spec{PoolIDs: []string{poolID}}}
	}
	c.Rows.Policy = func(_ context.Context, id string) *policy.Policy { return pols[id] }
	c.Rows.UserMayUpdateAccountsIn = func(_ context.Context, userID string, scope meta.Owner) (bool, error) {
		if userID == "u-broken" {
			return false, errors.New("store down")
		}
		return userID == "u-member" && scope == projectOne, nil
	}
	return c
}

// ownedAccount is a provider account of owner naming policyID.
func ownedAccount(owner meta.Owner, policyID string) *account.Account {
	return &account.Account{Meta: meta.Metadata{Name: "a", Owner: owner}, Spec: account.Spec{HostID: "h-1", PolicyID: policyID}}
}

// An account names a policy of its own scope, an ancestor of it, the system, or a host; a sibling's or a descendant's is refused. A person's policy goes on that person's accounts, or a team's or project's where that person may update accounts.
func TestAccountPolicyComesFromItsScopeOrAbove(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		authz  authz.Authorizer
		owner  meta.Owner
		policy string
		want   string
	}{
		{"team, its own policy", nil, teamOne, "pol-t-1", ""},
		{"team, a sibling team's policy", nil, teamOne, "pol-t-2", `400: an account of team "t-1" cannot use policy "pol-t-2" of team "t-2": a team's account can use policies of the team or the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the team, or move this one there.`},
		{"team, its project's policy", nil, teamOne, "pol-p-1", `400: an account of team "t-1" cannot use policy "pol-p-1" of project "p-1": a team's account can use policies of the team or the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the team, or move this one there.`},
		{"team, a system policy", nil, teamOne, "pol-system", ""},
		{"team, a host tier preset", nil, teamOne, "pol-host", ""},
		{"project, its team's policy", nil, projectOne, "pol-t-1", ""},
		{"project, another project's policy", nil, projectOne, "pol-p-2", `400: an account of project "p-1" cannot use policy "pol-p-2" of project "p-2": a project's account can use policies of the project, its team or the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the project or its team, or move this one there.`},
		{"project, a personal policy of someone managing its accounts", nil, projectOne, "pol-user", ""},
		{"project, a personal policy of someone who may not manage its accounts", nil, projectOne, "pol-other", `400: another user's personal policy "pol-other" cannot govern accounts of project "p-1": its owner may not update accounts there. Use a policy of the project, its team or the system instead.`},
		{"project, a personal policy whose owner's permissions cannot be read", nil, projectOne, "pol-broken", "500: store down"},
		{"user, their own policy", nil, member, "pol-user", ""},
		{"user, another user's policy", nil, member, "pol-other", `400: an account of another user's personal scope cannot use another user's personal policy "pol-other": a personal policy governs its owner's own accounts, or accounts of a team or project where its owner may update accounts. Use a policy of the same user or the system instead.`},
		{"user, a project's policy", nil, member, "pol-p-1", `400: an account of another user's personal scope cannot use policy "pol-p-1" of project "p-1": a personal account can use policies of the same user or the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the same personal scope, or move this one there.`},
		{"system, a personal policy", nil, system, "pol-user", `400: an account of the organization cannot use another user's personal policy "pol-user": a personal policy governs its owner's own accounts, or accounts of a team or project where its owner may update accounts. Use a policy of the system instead.`},
		{"system, a team's policy", nil, system, "pol-t-1", `400: an account of the organization cannot use policy "pol-t-1" of team "t-1": a system account can use policies of the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the system, or move this one there.`},
		{"system, a host tier preset", nil, system, "pol-host", ""},
		{"a policy that does not exist", nil, system, "pol-gone", `400: policy "pol-gone" does not exist`},
		{"a policy the caller cannot see", hiding("pol-system"), system, "pol-system", `404: policy "pol-system" not found`},
		{"no policy", nil, system, "", ""},
	} {
		wantRefused(t, tc.name, scopeChecker(tc.authz).AccountPolicy(ctx, ownedAccount(tc.owner, tc.policy)), tc.want)
	}
	// Without a permission lookup (a loader) a project's account takes any personal policy; the plans re-check.
	loader := scopeChecker(nil)
	loader.Rows.UserMayUpdateAccountsIn = nil
	wantRefused(t, "loader, a stranger's personal policy in a project", loader.AccountPolicy(ctx, ownedAccount(projectOne, "pol-other")), "")
}

// An account names a policy only when its scope may use every pool the policy links and every credential and account inside them: a shared policy never hands one scope another scope's credentials.
func TestAccountPolicyLinksStayInsideTheScope(t *testing.T) {
	c := scopeChecker(nil)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		owner  meta.Owner
		policy string
		want   string
	}{
		{"project, a system pool", projectOne, "links-system-pool", ""},
		{"project, its team's pool", projectOne, "links-team-1-pool", ""},
		{"project, another team's pool", projectOne, "links-team-2-pool", `400: policy "links-team-2-pool" uses pool "pool-team-2" of team "t-2"; an account of project "p-1" can use pools of the project, its team or the system. Create the pool in the project or its team, or move this one there.`},
		{"project, its own pool", projectOne, "links-p-1-pool", ""},
		{"project, another project's pool", projectTwo, "links-p-1-pool", `400: policy "links-p-1-pool" uses pool "pool-p-1" of project "p-1"; an account of project "p-2" can use pools of the project, its team or the system. Create the pool in the project or its team, or move this one there.`},
		{"project, a system pool holding another project's key", projectTwo, "links-pool-holding", `400: policy "links-pool-holding" uses system pool "pool-holding", which holds host key "key-project" of project "p-1"; an account of project "p-2" can use host keys of the project, its team or the system. Take the key out of the pool, or move it to the project or its team.`},
		{"project, a system pool holding its own key", projectOne, "links-pool-holding", ""},
		{"project, a system pool drawing on another project's account", projectTwo, "links-pool-drawing", `400: policy "links-pool-drawing" uses system pool "pool-drawing", which draws on account "acct-p-1" of project "p-1"; an account of project "p-2" can draw on accounts of the project, its team or the system. Take the account out of the pool, or share it with project "p-2".`},
		{"project, a system pool drawing on its own account", projectOne, "links-pool-drawing", ""},
		{"a pool that does not exist is left to the plan", projectOne, "links-pool-gone", ""},
	} {
		wantRefused(t, tc.name, c.AccountPolicy(ctx, ownedAccount(tc.owner, tc.policy)), tc.want)
	}
}

// Editing a policy an account names to link a pool that account's scope may not use is refused, as naming it would be.
func TestPolicyInUseCannotGainAnUnusableLink(t *testing.T) {
	c := scopeChecker(nil)
	ctx := context.Background()
	var asked []string
	var lookupErr error
	c.Rows.AccountsWithPolicy = func(_ context.Context, id string) ([]*account.Account, error) {
		asked = append(asked, id)
		return []*account.Account{ownedAccount(projectTwo, id)}, lookupErr
	}
	edited := *c.Rows.Policy(ctx, "links-system-pool")
	wantRefused(t, "policy in use on a system pool", c.Policy(ctx, &edited), "")
	edited.Spec.PoolIDs = []string{"pool-shared", "pool-team-1"}
	wantRefused(t, "policy in use gaining another team's pool", c.Policy(ctx, &edited), `400: policy "links-system-pool" uses pool "pool-team-1" of team "t-1"; an account of project "p-2" can use pools of the project, its team or the system. Create the pool in the project or its team, or move this one there.`)
	lookupErr = errors.New("store down")
	wantRefused(t, "the account lookup failing", c.Policy(ctx, &edited), "500: store down")
	if len(asked) != 3 || asked[0] != "links-system-pool" {
		t.Errorf("accounts read for %v, want links-system-pool three times", asked)
	}
}

// An edit that keeps an account's policy and owner leaves the policy unchecked; one that picks a policy, or moves the account, checks it.
func TestAccountPolicyChangeChecksOnlyWhatTheWritePicks(t *testing.T) {
	c := scopeChecker(nil)
	ctx := context.Background()
	stored := ownedAccount(projectOne, "pol-p-2")
	same := *stored
	wantRefused(t, "an edit keeping the policy", c.AccountPolicyChange(ctx, stored, &same), "")
	wantRefused(t, "a create", c.AccountPolicyChange(ctx, nil, &same), `400: an account of project "p-1" cannot use policy "pol-p-2" of project "p-2": a project's account can use policies of the project, its team or the system, a host's tier policies, or a personal policy of someone who may update accounts there. Create the policy in the project or its team, or move this one there.`)
	moved := *stored
	moved.Meta.Owner = projectTwo
	wantRefused(t, "a move to the policy's project", c.AccountPolicyChange(ctx, stored, &moved), "")
	picked := *stored
	picked.Spec.PolicyID = "pol-t-2"
	if err := c.AccountPolicyChange(ctx, stored, &picked); err == nil {
		t.Error("picking another team's policy was not checked")
	}
}
