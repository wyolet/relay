package inference

import (
	"fmt"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// hopWireRules returns the wire rules hop's host reads its binding's shape under; zero when the shape's spec has none.
func hopWireRules(specs *adapter.Registry, hop *plan.RouteHop) v1.WireRules {
	s := specs.Spec(hop.Binding.Spec.Adapter)
	if s == nil || s.WireRules == nil {
		return v1.WireRules{}
	}
	return s.WireRules(hopTarget(hop))
}

// hopTarget is what the catalog and the route know of where hop sends a request.
func hopTarget(hop *plan.RouteHop) polyfill.Target {
	return polyfill.Target{
		Providers:     hop.Providers,
		Model:         hop.Snapshot,
		UpstreamModel: hop.UpstreamModel,
		Host:          hop.Host.Meta.Name,
		BaseURL:       hop.Host.Spec.BaseURL,
	}
}

// serializeWithRules serializes req through t under rules, those with a canonical form first; when none are left t's plain SerializeRequest runs. The outputs of running calls go out as text; req keeps them as they came.
func serializeWithRules(t v1.Translator, req *v1.Request, rules v1.WireRules) ([]byte, error) {
	req, rules = v1.ApplyCanonicalRules(polyfill.AsyncToolsFallback(req), rules)
	if rules == (v1.WireRules{}) {
		return t.SerializeRequest(req)
	}
	rs, ok := t.(v1.WireRulesSerializer)
	if !ok {
		return nil, fmt.Errorf("translator %T does not apply wire rules", t)
	}
	return rs.SerializeRequestWithRules(req, rules)
}

// hopBodyWithRules returns hopBody, made to first re-serialize req through t for a hop whose wire rules differ from first, the rules the request body was serialized under; hopBody itself when every hop shares them. A hop whose re-serialization fails is sent the body as serialized.
func hopBodyWithRules(hopBody func(*plan.RouteHop, adapters.Name, []byte) ([]byte, []string), specs *adapter.Registry, hops []plan.RouteHop, first v1.WireRules, t v1.Translator, req *v1.Request) func(*plan.RouteHop, adapters.Name, []byte) ([]byte, []string) {
	differs := false
	for i := 1; i < len(hops) && !differs; i++ {
		differs = hopWireRules(specs, &hops[i]) != first
	}
	if !differs {
		return hopBody
	}
	return func(hop *plan.RouteHop, shape adapters.Name, body []byte) ([]byte, []string) {
		if rules := hopWireRules(specs, hop); rules != first {
			if b, err := serializeWithRules(t, req, rules); err == nil {
				body = b
			}
		}
		return hopBody(hop, shape, body)
	}
}
