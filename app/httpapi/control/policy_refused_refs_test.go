package control

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/policy/policytest"
	"github.com/wyolet/relay/pkg/meta"
)

// A reference no policy accepts is refused on create and on update with the same text as ever, and nothing is stored.
func TestPolicyWritesRefuseModelRefs(t *testing.T) {
	const id = "01950000-0000-7000-8000-0000000000c1"
	polmeta := func(p *policy.Policy) *meta.Metadata { return &p.Meta }
	stored := func() *policy.Policy {
		return &policy.Policy{
			Meta: meta.Metadata{ID: id, Name: "p", Owner: meta.Owner{Kind: meta.OwnerOrganization}},
			Spec: policy.Spec{Models: []string{"openai/gpt-4o"}},
		}
	}
	refuse := func(t *testing.T, method, path, ref, want string, rows ...*policy.Policy) {
		t.Helper()
		before := newMemStore(polmeta)
		if len(rows) > 0 {
			before = newMemStore(polmeta, stored())
		}
		store := newMemStore(polmeta, rows...)
		d := Deps{Authz: authz.AlwaysAllowAuthenticated{}, Catalog: resolveCatalog().Load(t)}
		r, api := testAPI(t, scopeActors)
		registerKind(api, nil, policyChecks(d), store, polmeta, routeOptions[policy.Policy]{defaultOwner: meta.OwnerUser})
		models, err := json.Marshal([]string{ref})
		if err != nil {
			t.Fatal(err)
		}
		body := `{"metadata":{"name":"p","owner":{"kind":"organization"}},"spec":{"models":` + string(models) + `}}`
		wantAPIError(t, scopeReq(t, r, "root", method, path, body), http.StatusBadRequest, "", want)
		if diff := cmp.Diff(before.items, store.items); diff != "" {
			t.Errorf("a refused %s changed the store (-before +after):\n%s", method, diff)
		}
	}
	create := func(t *testing.T, ref, want string) {
		t.Helper()
		refuse(t, http.MethodPost, "/policies", ref, want)
	}
	update := func(t *testing.T, ref, want string) {
		t.Helper()
		refuse(t, http.MethodPut, "/policies/by-id/"+id, ref, want, stored())
	}

	for _, tc := range policytest.Malformed() {
		// Create canonicalizes the references before the row's own validation; update validates first.
		t.Run("create "+tc.Ref, func(t *testing.T) { create(t, tc.Ref, `policy "p": models: `+tc.Err) })
		t.Run("update "+tc.Ref, func(t *testing.T) {
			want := `policy "p": ` + tc.Err
			if tc.Ref == "" {
				want = "Key: 'Policy.Spec.Models[0]' Error:Field validation for 'Models[0]' failed on the 'min' tag"
			}
			update(t, tc.Ref, want)
		})
	}
	for _, tc := range policytest.NamingAHost() {
		t.Run("create "+tc.Ref, func(t *testing.T) { create(t, tc.Ref, `policy "p": `+tc.Err) })
		t.Run("update "+tc.Ref, func(t *testing.T) { update(t, tc.Ref, `policy "p": `+tc.Err) })
	}
}

func TestCatalogResolveRefusesModelRefs(t *testing.T) {
	r, api := testAPI(t, scopeActors)
	registerResolve(api, Deps{Catalog: resolveCatalog().Load(t)}, nil)
	for _, tc := range policytest.Malformed() {
		t.Run(tc.Ref, func(t *testing.T) {
			want := tc.Err
			if tc.Ref == "" {
				want = "ref is required"
			}
			path := "/catalog/resolve?ref=openai&ref=" + url.QueryEscape(tc.Ref)
			wantAPIError(t, scopeReq(t, r, "alice", http.MethodGet, path, ""), http.StatusBadRequest, "", want)
		})
	}
}
