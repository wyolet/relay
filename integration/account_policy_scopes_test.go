//go:build integration

// account_policy_scopes_test.go drives PUT /api/accounts/{ref}/policy under RELAY_AUTHZ=rbac: a team admin sets a policy of the team on its accounts, the organization's policies are set by an admin, and a policy outside the account's scope is refused.

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
)

func setPolicyBody(policyID string) string { return `{"policyId":"` + policyID + `"}` }

func TestIntegration_AccountPolicyScopes(t *testing.T) {
	t.Parallel()
	st := newStackAuthz(t, "rbac")
	ctx := context.Background()
	roles := seedBuiltinRoles(t, st)
	teamA, teamB := st.mkTeam(t, "owners-a"), st.mkTeam(t, "owners-b")
	projA := st.mkProject(t, "owners-a-one", teamA)
	hst := &host.Host{Meta: meta.Metadata{ID: ids.New(), Name: "owners-host", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: host.Spec{BaseURL: "https://api.example.com"}}
	if err := st.stores.Host.Upsert(ctx, hst); err != nil {
		t.Fatalf("upsert host: %v", err)
	}
	org := &account.Account{Meta: meta.Metadata{ID: ids.New(), Name: "owners-org", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: account.Spec{HostID: hst.Meta.ID}}
	if err := st.stores.Account.Upsert(ctx, org); err != nil {
		t.Fatalf("upsert provider account: %v", err)
	}
	mkPolicy := func(name, owner string) string {
		code, raw := st.adminDo(http.MethodPost, "/api/policies", `{"metadata":{"name":"`+name+`"`+owner+`},"spec":{}}`)
		if code != http.StatusCreated {
			t.Fatalf("POST /api/policies %s = %d: %s", name, code, raw)
		}
		var row tenancyRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode policy: %v", err)
		}
		return row.Metadata.ID
	}
	shared := mkPolicy("owners-shared", "")
	ownPolicy := mkPolicy("owners-a-policy", `,"owner":{"kind":"team","id":"`+teamA+`"}`)
	siblings := mkPolicy("owners-b-policy", `,"owner":{"kind":"team","id":"`+teamB+`"}`)

	leadID := st.seedLogin(t, "owners-lead", "pw-owners-lead")
	st.bindRole(t, "owners-a-admins", roles["team-admin"].Meta.ID, leadID, "team", teamA)
	if err := st.cat.Reload(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	lead := st.login(t, "owners-lead", "pw-owners-lead")
	projectA, teamAccount := st.accountAt(t, "project:"+projA), st.accountAt(t, "team:"+teamA)

	for _, tc := range []struct {
		name      string
		as        func(method, path, body string) (int, []byte)
		accountID string
		policyID  string
		want      int
	}{
		{"a team admin sets the team's policy on a project of it", lead.do, projectA, ownPolicy, http.StatusOK},
		// The admin token's policy is the organization's, which only an admin sees.
		{"a team admin cannot set the organization's policy", lead.do, teamAccount, shared, http.StatusNotFound},
		{"the operator sets the organization's policy on a team account", st.adminDo, teamAccount, shared, http.StatusOK},
		{"the operator sets the organization's policy on a provider account", st.adminDo, org.Meta.ID, shared, http.StatusOK},
		{"a team account cannot use a sibling team's policy", st.adminDo, teamAccount, siblings, http.StatusBadRequest},
		{"a team admin cannot set a policy on a provider account outside the team", lead.do, org.Meta.ID, ownPolicy, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, raw := tc.as(http.MethodPut, "/api/accounts/"+tc.accountID+"/policy", setPolicyBody(tc.policyID))
			if code != tc.want {
				t.Fatalf("PUT = %d, want %d: %s", code, tc.want, raw)
			}
			if code != http.StatusOK {
				return
			}
			got, err := st.stores.Account.Get(ctx, tc.accountID)
			if err != nil || got == nil || got.Spec.PolicyID != tc.policyID {
				t.Fatalf("account after the write = %+v, %v; want it naming %s", got, err, tc.policyID)
			}
		})
	}
}

// The organization's policies are an admin's to set: a project admin does not see them, and even an admin cannot set one linking another team's pool on the project's account, which would put the project's traffic on that team's credentials.
func TestIntegration_AccountPolicyRefusesAnotherTeamsPool(t *testing.T) {
	t.Parallel()
	st := newStackAuthz(t, "rbac")
	ctx := context.Background()
	roles := seedBuiltinRoles(t, st)
	teamA, teamB := st.mkTeam(t, "borrow-a"), st.mkTeam(t, "borrow-b")
	projA := st.mkProject(t, "borrow-a-one", teamA)
	hst := &host.Host{Meta: meta.Metadata{ID: ids.New(), Name: "borrow-host", Owner: meta.Owner{Kind: meta.OwnerSystem}}, Spec: host.Spec{BaseURL: "https://api.example.com"}}
	if err := st.stores.Host.Upsert(ctx, hst); err != nil {
		t.Fatalf("upsert host: %v", err)
	}
	create := func(path, body string) string {
		code, raw := st.adminDo(http.MethodPost, path, body)
		if code != http.StatusCreated {
			t.Fatalf("POST %s = %d: %s", path, code, raw)
		}
		var row tenancyRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return row.Metadata.ID
	}
	poolB := create("/api/pools", `{"metadata":{"name":"borrow-b-pool","owner":{"kind":"team","id":"`+teamB+`"}},"spec":{"hostId":"`+hst.Meta.ID+`"}}`)
	borrowing := create("/api/policies", `{"metadata":{"name":"borrow-shared"},"spec":{"poolIds":["`+poolB+`"]}}`)
	plain := create("/api/policies", `{"metadata":{"name":"borrow-plain"},"spec":{}}`)

	adminID := st.seedLogin(t, "borrow-admin", "pw-borrow-admin")
	st.bindRole(t, "borrow-a-admins", roles["project-admin"].Meta.ID, adminID, "project", projA)
	if err := st.cat.Reload(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	admin := st.login(t, "borrow-admin", "pw-borrow-admin")
	path := "/api/accounts/" + st.accountAt(t, "project:"+projA) + "/policy"
	for _, id := range []string{borrowing, plain} {
		if code, raw := admin.do(http.MethodPut, path, setPolicyBody(id)); code != http.StatusNotFound {
			t.Fatalf("a project admin setting an organization policy = %d, want 404: %s", code, raw)
		}
	}
	if code, raw := st.adminDo(http.MethodPut, path, setPolicyBody(borrowing)); code != http.StatusBadRequest || !strings.Contains(string(raw), "borrow-b-pool") {
		t.Fatalf("setting an organization policy on another team's pool = %d, want 400 naming the pool: %s", code, raw)
	}
	if code, raw := st.adminDo(http.MethodPut, path, setPolicyBody(plain)); code != http.StatusOK {
		t.Fatalf("setting an organization policy without links = %d, want 200: %s", code, raw)
	}
}
