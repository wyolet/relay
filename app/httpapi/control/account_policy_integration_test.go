//go:build integration

package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
)

// policyWorld adds to the shares world two policies of team one, one of team two, and dave's member account in team one; team one's provider account and dave's account both name pol-a.
type policyWorld struct {
	*sharesWorld
	polA, polB, farPol *policy.Policy
	daveAcct           string
}

func newPolicyWorld(t *testing.T, opts ...func(*Deps)) *policyWorld {
	t.Helper()
	ctx := t.Context()
	w := &policyWorld{sharesWorld: newSharesWorld(t, opts...)}
	teamOne := meta.Owner{Kind: meta.OwnerTeam, ID: w.teamOne.Meta.ID}
	mkPolicy := func(name string, owner meta.Owner) *policy.Policy {
		p := &policy.Policy{Meta: meta.Metadata{ID: ids.New(), Name: name, Owner: owner}}
		must(t, "policy "+name, w.stores.Policy.Upsert(ctx, p))
		return p
	}
	w.polA, w.polB = mkPolicy("pol-a", teamOne), mkPolicy("pol-b", teamOne)
	w.farPol = mkPolicy("pol-far", meta.Owner{Kind: meta.OwnerTeam, ID: w.teamTwo.Meta.ID})
	var err error
	w.daveAcct, err = w.stores.Account.EnsureManaged(ctx, account.Member(w.users["dave"], "dave", teamOne, "scope", ""))
	must(t, "dave's member account", err)
	must(t, "team account policy", w.stores.Account.SetPolicy(ctx, w.teamAcct.Meta.ID, w.polA.Meta.ID))
	must(t, "dave's account policy", w.stores.Account.SetPolicy(ctx, w.daveAcct, w.polA.Meta.ID))
	must(t, "reload", w.cat.Reload(ctx))
	return w
}

func (w *policyWorld) setPolicy(who, accountID string, policyID *string) (*httptest.ResponseRecorder, account.Account) {
	body := `{"policyId":null}`
	if policyID != nil {
		body = `{"policyId":"` + *policyID + `"}`
	}
	rec := w.send(who, http.MethodPut, "/accounts/"+accountID+"/policy", body)
	var out account.Account
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// policyOf is the policy the stored account names.
func (w *policyWorld) policyOf(t *testing.T, accountID string) string {
	t.Helper()
	a, err := w.stores.Account.Get(t.Context(), accountID)
	must(t, "get account", err)
	return a.Spec.PolicyID
}

// Setting a policy changes that account alone, others naming the old policy keep it; null clears it; the same policy again writes nothing.
func TestAccountPolicy_SetClearAndNoop(t *testing.T) {
	w := newPolicyWorld(t)
	acct := w.teamAcct.Meta.ID

	rec, out := w.setPolicy("dave", acct, &w.polB.Meta.ID)
	wantStatus(t, rec, http.StatusOK)
	if out.Meta.ID != acct || out.Spec.PolicyID != w.polB.Meta.ID {
		t.Fatalf("answer = %+v, want the account naming pol-b", out)
	}
	if got := w.policyOf(t, acct); got != w.polB.Meta.ID {
		t.Fatalf("stored policy = %q, want pol-b", got)
	}
	if got := w.policyOf(t, w.daveAcct); got != w.polA.Meta.ID {
		t.Fatalf("dave's account = %q, want it left on pol-a", got)
	}

	version := out.Meta.ResourceVersion
	rec, out = w.setPolicy("dave", acct, &w.polB.Meta.ID)
	wantStatus(t, rec, http.StatusOK)
	if out.Meta.ResourceVersion != version {
		t.Fatalf("the same policy again wrote the account: version %s → %s", version, out.Meta.ResourceVersion)
	}

	rec, out = w.setPolicy("dave", acct, nil)
	wantStatus(t, rec, http.StatusOK)
	if out.Spec.PolicyID != "" || w.policyOf(t, acct) != "" {
		t.Fatalf("clear = %+v, want no policy", out.Spec)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || raw["spec"] == nil || strings.Contains(string(raw["spec"]), "policyId") {
		t.Errorf("clear body = %s, want an account naming no policy", rec.Body)
	}
}

// A caller who may not update the account, or a policy the account's scope may not use, changes nothing, with the answer PUT /accounts would give.
func TestAccountPolicy_Refusals(t *testing.T) {
	w := newPolicyWorld(t)
	acct := w.teamAcct.Meta.ID
	unchanged := func(t *testing.T) {
		t.Helper()
		if got := w.policyOf(t, acct); got != w.polA.Meta.ID {
			t.Fatalf("account policy = %q, want pol-a untouched", got)
		}
	}

	// erin views team one: she sees the account but may not update it.
	if rec, _ := w.setPolicy("erin", acct, &w.polB.Meta.ID); rec.Code != http.StatusForbidden {
		t.Fatalf("a viewer's change: %d %s, want 403", rec.Code, rec.Body)
	}
	unchanged(t)

	// A team-one account cannot use team two's policy, which dave sees as a viewer there.
	if rec, _ := w.setPolicy("dave", acct, &w.farPol.Meta.ID); rec.Code != http.StatusBadRequest {
		t.Fatalf("another team's policy: %d %s, want 400", rec.Code, rec.Body)
	}
	unchanged(t)

	missing := ids.New()
	if rec, _ := w.setPolicy("dave", acct, &missing); rec.Code != http.StatusBadRequest {
		t.Fatalf("a policy that does not exist: %d %s, want 400", rec.Code, rec.Body)
	}
	unchanged(t)

	empty := ""
	if rec, _ := w.setPolicy("dave", acct, &empty); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "policyId is empty") {
		t.Fatalf("an empty policy id: %d %s, want 400 naming policyId", rec.Code, rec.Body)
	}
	unchanged(t)

	if rec, _ := w.setPolicy("carol", acct, &w.polB.Meta.ID); rec.Code != http.StatusNotFound {
		t.Fatalf("a stranger's change: %d %s, want 404", rec.Code, rec.Body)
	}
	unchanged(t)

}

// POST and PUT /accounts never change the policy: an omitted or unchanged policyId keeps the stored one, any other value answers 422 naming PUT /accounts/{ref}/policy, a valid one included.
func TestAccountPolicy_AccountRoutesKeepIt(t *testing.T) {
	w := newPolicyWorld(t)
	acct := w.teamAcct.Meta.ID
	put := func(spec map[string]any) *httptest.ResponseRecorder {
		stored, err := w.stores.Account.Get(t.Context(), acct)
		must(t, "get account", err)
		spec["hostId"] = stored.Spec.HostID
		body, _ := json.Marshal(map[string]any{"metadata": map[string]any{"name": stored.Meta.Name, "displayName": "Renamed"}, "spec": spec})
		return w.send("dave", http.MethodPut, "/accounts/by-id/"+acct, string(body))
	}
	for name, spec := range map[string]map[string]any{
		"omitted":   {},
		"unchanged": {"policyId": w.polA.Meta.ID},
	} {
		wantStatus(t, put(spec), http.StatusOK)
		if got := w.policyOf(t, acct); got != w.polA.Meta.ID {
			t.Fatalf("%s policyId: account policy = %q, want pol-a kept", name, got)
		}
	}
	for name, id := range map[string]string{"another valid policy": w.polB.Meta.ID, "another team's": w.farPol.Meta.ID} {
		rec := put(map[string]any{"policyId": id})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "PUT /accounts/{ref}/policy") || !strings.Contains(rec.Body.String(), "body.spec.policyId") {
			t.Fatalf("%s through PUT /accounts: %d %s, want 422 pointing at the policy route", name, rec.Code, rec.Body)
		}
		if got := w.policyOf(t, acct); got != w.polA.Meta.ID {
			t.Fatalf("%s: account policy = %q, want pol-a kept", name, got)
		}
	}
}

// The write is audited as the account's update.
func TestAccountPolicy_Audit(t *testing.T) {
	sink := &auditSink{}
	em := audit.NewEmitter(sink, slog.New(slog.DiscardHandler))
	w := newPolicyWorld(t, func(d *Deps) { d.Audit = em })

	rec, _ := w.setPolicy("dave", w.teamAcct.Meta.ID, &w.polB.Meta.ID)
	wantStatus(t, rec, http.StatusOK)
	em.Close()

	var got []string
	for _, ev := range sink.all() {
		if ev.Actor.ID != w.users["dave"] || ev.Outcome.Status != audit.StatusAllowed || ev.Resource.Kind != "account" {
			t.Errorf("event %s on %s: actor %+v outcome %+v kind %q", ev.Action, ev.Resource.ID, ev.Actor, ev.Outcome, ev.Resource.Kind)
		}
		if ev.Change == nil || !slices.Contains(ev.Change.Fields, "spec.policyId") {
			t.Errorf("%s changed %+v, want spec.policyId", ev.Action, ev.Change)
		}
		got = append(got, ev.Action+" "+ev.Resource.ID)
	}
	if want := []string{"accounts.update " + w.teamAcct.Meta.ID}; !slices.Equal(got, want) {
		t.Fatalf("audit entries = %v, want %v", got, want)
	}
}

// Concurrent calls on one account each land whole or answer 409; the account ends naming one of the policies.
func TestAccountPolicy_Concurrent(t *testing.T) {
	w := newPolicyWorld(t)
	acct := w.teamAcct.Meta.ID
	const calls = 8
	codes := make([]int, calls)
	var wg sync.WaitGroup
	for i := range calls {
		pol := &w.polA.Meta.ID
		if i%2 == 0 {
			pol = &w.polB.Meta.ID
		}
		wg.Go(func() {
			rec, _ := w.setPolicy("dave", acct, pol)
			codes[i] = rec.Code
		})
	}
	wg.Wait()
	t.Logf("codes: %v", codes)
	ok := 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Fatalf("codes = %v, want only 200 and 409", codes)
		}
	}
	if ok == 0 {
		t.Fatalf("codes = %v, want at least one call through", codes)
	}
	if got := w.policyOf(t, acct); got != w.polA.Meta.ID && got != w.polB.Meta.ID {
		t.Fatalf("account policy = %q, want pol-a or pol-b", got)
	}
}
