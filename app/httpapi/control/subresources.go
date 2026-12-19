// subresources.go binds the catalogview read projections to chi/huma as
// resource-navigation endpoints — "API UX":
//
//	GET /models/{ref}/hosts     hosts serving this model (+ binding + pricing)
//	GET /models/{ref}/pricing   pricing per host for this model
//	GET /models/{ref}/policies  policies granting this model (+ per-model limits)
//	GET /hosts/{ref}/models      models this host serves (+ binding + pricing)
//	GET /hosts/{ref}/keys        upstream credentials this host owns (secret-free)
//	GET /hosts/{ref}/policies    host-tier serving policies this host owns
//	GET /policies/{ref}/models       models this policy grants (+ per-model limits)
//	GET /policies/{ref}/hosts        hosts this policy reaches (+ host-keys)
//	GET /policies/{ref}/rate-limits  rate-limit rule sets this policy references
//	GET /pools/{ref}/keys            the pool's keys in pool order (secret-free)
//	GET /accounts/{ref}/keys         host keys belonging to this account
//
// All composition lives in app/catalogview (PG-backed, full state incl.
// disabled rows). These handlers are thin: build the Service from the stores,
// call the projection, return its rows. {ref} is a slug or UUID id.

package control

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/catalogview"
	"github.com/wyolet/relay/pkg/meta"
)

// viewService builds the read-projection service for one request. When the
// configured Authorizer scopes reads, the service drops rows the caller may
// not see (foreign policies, foreign host-keys) and 404s policy-rooted
// projections on invisible policies.
func viewService(ctx context.Context, d Deps) *catalogview.Service {
	svc := &catalogview.Service{
		Models:     d.Stores.Model,
		Hosts:      d.Stores.Host,
		Bindings:   d.Stores.Binding,
		Pricings:   d.Stores.Pricing,
		Policies:   d.Stores.Policy,
		RateLimits: d.Stores.RateLimit,
		Providers:  d.Stores.Provider,
		HostKeys:   d.Stores.HostKey,
		Pools:      d.Stores.Pool,
		Accounts:   d.Stores.Account,
		PersonalAccountOff: func(userID string) bool {
			p := personalAccountState(d, userID)
			return p != nil && !p.On
		},
	}
	if s, ok := d.Authz.(authz.Scoper); ok {
		svc.Visible = func(kind, id string, owner meta.Owner) bool {
			return s.Visible(ctx, kind, id, owner)
		}
		probe := unaudited(d.Authz)
		svc.Owns = func(kind, id string, owner meta.Owner) bool {
			return probe.Authorize(ctx, authz.Plural(kind)+".update", authz.Resource{Kind: kind, ID: id, Owner: &owner}) == nil
		}
	}
	return svc
}

func notFound(err error, msg string) error {
	if errors.Is(err, catalogview.ErrNotFound) {
		return huma.Error404NotFound(msg)
	}
	return huma.Error500InternalServerError(err.Error())
}

type modelHostsOut struct {
	Body struct {
		Model catalogview.ModelRef       `json:"model" doc:"The model."`
		Hosts []catalogview.ModelHostRow `json:"hosts" doc:"Hosts bound to the model, disabled ones included."`
	}
}
type modelPricingOut struct {
	Body struct {
		Model   catalogview.ModelRef        `json:"model"   doc:"The model."`
		Pricing []catalogview.ModelPriceRow `json:"pricing" doc:"One pricing sheet per host that prices the model."`
	}
}
type modelPoliciesOut struct {
	Body struct {
		Model    catalogview.ModelRef         `json:"model"    doc:"The model."`
		Policies []catalogview.ModelPolicyRow `json:"policies" doc:"Policies the caller may see that allow the model."`
	}
}
type hostModelsOut struct {
	Body struct {
		Host   catalogview.HostRef        `json:"host"   doc:"The host."`
		Models []catalogview.HostModelRow `json:"models" doc:"Models bound to the host."`
	}
}
type hostKeysOut struct {
	Body struct {
		Host catalogview.HostRef       `json:"host" doc:"The host."`
		Keys []catalogview.HostKeyView `json:"keys" doc:"Host keys for the host the caller may see, secret-free."`
	}
}
type hostPoliciesOut struct {
	Body struct {
		Host     catalogview.HostRef         `json:"host"     doc:"The host."`
		Policies []catalogview.HostPolicyRow `json:"policies" doc:"Policies the host owns: its tier presets."`
	}
}
type policyModelsInput struct {
	Ref   string `path:"ref" doc:"Policy slug or UUIDv7 id."`
	Debug bool   `query:"debug" doc:"Also return the models this policy does NOT grant, each with the reason."`
}
type policyModelsOut struct {
	Body struct {
		Policy   catalogview.PolicyRef              `json:"policy"             doc:"The policy."`
		Models   []catalogview.PolicyBindingRow     `json:"models"             doc:"One row per (model, host) binding the policy allows, with the limits it applies there."`
		Excluded []catalogview.PolicyModelExclusion `json:"excluded,omitempty" doc:"With debug=true: the models it does not allow, each with the reason."`
	}
}
type policyHostsOut struct {
	Body struct {
		Policy catalogview.PolicyRef       `json:"policy" doc:"The policy."`
		Hosts  []catalogview.PolicyHostRow `json:"hosts"  doc:"Hosts serving a model the policy allows, with the host keys that reach each."`
	}
}
type policyRateLimitsOut struct {
	Body struct {
		Policy      catalogview.PolicyRef            `json:"policy"      doc:"The policy."`
		RateLimits  []catalogview.PolicyRateLimitRow `json:"rateLimits"  doc:"The rate limits the policy links."`
		Unthrottled []catalogview.UnthrottledModel   `json:"unthrottled" doc:"Allowed models no linked rate limit covers."`
	}
}

func registerSubresource[Parent, Row, Out any](
	api huma.API, d Deps, protect huma.Middlewares, kind string, op huma.Operation,
	list func(*catalogview.Service, context.Context, string) (Parent, []Row, error),
	fill func(*Out, Parent, []Row),
) {
	op.Method = "GET"
	op.Tags = []string{authz.Plural(kind)}
	op.Middlewares = protect
	op.Errors = []int{401, 404}
	huma.Register(api, op, func(ctx context.Context, in *refInput) (*Out, error) {
		parent, rows, err := list(viewService(ctx, d), ctx, in.Ref)
		if err != nil {
			return nil, notFound(err, kind+" not found")
		}
		out := new(Out)
		fill(out, parent, rows)
		return out, nil
	})
}

func registerSubresources(api huma.API, d Deps, protect huma.Middlewares) {
	registerSubresource(api, d, protect, "model", huma.Operation{
		OperationID: "model_hosts", Path: "/models/{ref}/hosts",
		Summary:     "List the hosts that serve this model, with binding + pricing",
		Description: "Every host bound to the model, disabled ones included, with the binding and its pricing. {ref} is a slug or id.",
	}, (*catalogview.Service).ModelHosts, func(out *modelHostsOut, model catalogview.ModelRef, rows []catalogview.ModelHostRow) {
		out.Body.Model, out.Body.Hosts = model, rows
	})

	registerSubresource(api, d, protect, "model", huma.Operation{
		OperationID: "model_pricing", Path: "/models/{ref}/pricing",
		Summary:     "List this model's pricing per host",
		Description: "The pricing sheet each host applies to the model. {ref} is a slug or id.",
	}, (*catalogview.Service).ModelPricing, func(out *modelPricingOut, model catalogview.ModelRef, rows []catalogview.ModelPriceRow) {
		out.Body.Model, out.Body.Pricing = model, rows
	})

	registerSubresource(api, d, protect, "model", huma.Operation{
		OperationID: "model_policies", Path: "/models/{ref}/policies",
		Summary:     "List the policies that grant this model, with the limits each applies to it",
		Description: "Policies the caller may see whose model list allows the model, host tier presets included, each with the rate-limit rules it applies to the model. {ref} is a slug or id.",
	}, (*catalogview.Service).ModelPolicies, func(out *modelPoliciesOut, model catalogview.ModelRef, rows []catalogview.ModelPolicyRow) {
		out.Body.Model, out.Body.Policies = model, rows
	})

	registerSubresource(api, d, protect, "host", huma.Operation{
		OperationID: "host_models", Path: "/hosts/{ref}/models",
		Summary:     "List the models this host serves, with binding + pricing",
		Description: "Every model bound to the host, with the binding and its pricing. {ref} is a slug or id.",
	}, (*catalogview.Service).HostModels, func(out *hostModelsOut, host catalogview.HostRef, rows []catalogview.HostModelRow) {
		out.Body.Host, out.Body.Models = host, rows
	})

	registerSubresource(api, d, protect, "host", huma.Operation{
		OperationID: "host_keys", Path: "/hosts/{ref}/keys",
		Summary:     "List the upstream credentials this host owns (secret-free)",
		Description: "Host keys that authenticate to the host, without secrets. Keys the caller may not see are left out. {ref} is a slug or id.",
	}, (*catalogview.Service).HostKeyList, func(out *hostKeysOut, host catalogview.HostRef, rows []catalogview.HostKeyView) {
		out.Body.Host, out.Body.Keys = host, rows
	})

	registerSubresource(api, d, protect, "host", huma.Operation{
		OperationID: "host_policies", Path: "/hosts/{ref}/policies",
		Summary:     "List the host-tier serving policies this host owns, with limits",
		Description: "The host's tier presets: policies the host owns, ready to bind to an account, host key or the host itself. Each lists the rate limits it links. {ref} is a slug or id.",
	}, (*catalogview.Service).HostPolicies, func(out *hostPoliciesOut, host catalogview.HostRef, rows []catalogview.HostPolicyRow) {
		out.Body.Host, out.Body.Policies = host, rows
	})

	huma.Register(api, huma.Operation{
		OperationID: "policy_models", Method: "GET", Path: "/policies/{ref}/models",
		Summary:     "List the models this policy grants, with the limits it applies to each",
		Description: "One row per (model, host) binding the policy allows and reaches through its pools and keys (a tier preset reaches its own host), with the matching model entries and the rate-limit rules. debug=true adds the models it does not allow, with why. A policy the caller may not see answers 404. {ref} is a slug or id.",
		Tags:        []string{"policies"}, Middlewares: protect, Errors: []int{401, 404},
	}, func(ctx context.Context, in *policyModelsInput) (*policyModelsOut, error) {
		svc := viewService(ctx, d)
		p, rows, err := svc.PolicyModels(ctx, in.Ref)
		if err != nil {
			return nil, notFound(err, "policy not found")
		}
		out := &policyModelsOut{}
		out.Body.Policy, out.Body.Models = p, rows
		if in.Debug {
			if _, excl, err := svc.PolicyModelExclusions(ctx, in.Ref); err == nil {
				out.Body.Excluded = excl
			}
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "policy_hosts", Method: "GET", Path: "/policies/{ref}/hosts",
		Summary:     "List the hosts this policy can reach, with the host-keys that reach each",
		Description: "Hosts the policy's pools and host keys reach, each with those keys and whether it alone serves some allowed model. A policy the caller may not see answers 404. {ref} is a slug or id.",
		Tags:        []string{"policies"}, Middlewares: protect, Errors: []int{401, 404},
	}, func(ctx context.Context, in *refInput) (*policyHostsOut, error) {
		p, rows, err := viewService(ctx, d).PolicyHosts(ctx, in.Ref)
		if err != nil {
			return nil, notFound(err, "policy not found")
		}
		out := &policyHostsOut{}
		out.Body.Policy, out.Body.Hosts = p, rows
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "policy_rate_limits", Method: "GET", Path: "/policies/{ref}/rate-limits",
		Summary:     "List the rate-limit rule sets this policy references",
		Description: "The rate limits the policy links, each with its model scope and rules, and the allowed models no linked limit covers. A policy the caller may not see answers 404. {ref} is a slug or id.",
		Tags:        []string{"policies"}, Middlewares: protect, Errors: []int{401, 404},
	}, func(ctx context.Context, in *refInput) (*policyRateLimitsOut, error) {
		p, view, err := viewService(ctx, d).PolicyRateLimits(ctx, in.Ref)
		if err != nil {
			return nil, notFound(err, "policy not found")
		}
		out := &policyRateLimitsOut{}
		out.Body.Policy = p
		out.Body.RateLimits, out.Body.Unthrottled = view.RateLimits, view.Unthrottled
		return out, nil
	})
	registerUpstreamSubresources(api, d, protect)
}
