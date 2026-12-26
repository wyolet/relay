package inference

import (
	"fmt"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/pipeline"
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

// asyncToolsForm returns the form the outputs of req's running calls get on hop, with the reason when that is not the native one req asked for.
func asyncToolsForm(specs *adapter.Registry, hop *plan.RouteHop, req *v1.Request) (polyfill.Version, polyfill.NoNativeReason) {
	return polyfill.AsyncToolsForm(hopShape(specs, hop), hopTarget(hop), req)
}

// waitToolAdded reports whether req, a canonical request, was sent to hop with a wait tool declared beside the caller's own.
func waitToolAdded(specs *adapter.Registry, hop *plan.RouteHop, req *v1.Request) bool {
	form, _ := asyncToolsForm(specs, hop, req)
	return form == polyfill.AsyncToolsNative && polyfill.DeclaresWaitTool(hopShape(specs, hop), req)
}

// hopShape is the wire shape hop is called in; empty when its spec names none.
func hopShape(specs *adapter.Registry, hop *plan.RouteHop) polyfill.Shape {
	if s := specs.Spec(hop.Binding.Spec.Adapter); s != nil {
		return s.Shape
	}
	return ""
}

// hopBodies writes the body of one parsed request for each hop of its route.
type hopBodies struct {
	specs *adapter.Registry
	// to is the translator every hop shares, and shape the shape it writes.
	to    v1.Translator
	shape polyfill.Shape
	req   *v1.Request
	// canonical says that req came in relay's own shape. Only then are the statuses of its outputs and the placeholder in its system prompt part of the contract that gives them a form.
	canonical bool
}

// rules returns all that makes hop's body differ from another hop's: two hops with equal rules are sent the same body.
func (b hopBodies) rules(hop *plan.RouteHop) v1.WireRules {
	rules := hopWireRules(b.specs, hop)
	if b.canonical {
		form, _ := asyncToolsForm(b.specs, hop, b.req)
		rules.AsyncToolsNative = form == polyfill.AsyncToolsNative
	}
	return rules
}

// serialize writes the request under rules, those with a canonical form first; when none are left the translator's plain SerializeRequest runs.
func (b hopBodies) serialize(rules v1.WireRules) ([]byte, error) {
	req := b.req
	if b.canonical {
		form := polyfill.AsyncToolsText
		if rules.AsyncToolsNative {
			form = polyfill.AsyncToolsNative
		}
		req = polyfill.WriteAsyncTools(req, b.shape, form)
	}
	req, rules = v1.ApplyCanonicalRules(req, rules)
	if rules == (v1.WireRules{}) {
		return b.to.SerializeRequest(req)
	}
	rs, ok := b.to.(v1.WireRulesSerializer)
	if !ok {
		return nil, fmt.Errorf("translator %T does not apply wire rules", b.to)
	}
	return rs.SerializeRequestWithRules(req, rules)
}

// readerFor is pipeline.Request.ReaderFor for the bodies of b.
func (b hopBodies) readerFor(hop *plan.RouteHop, tr v1.Translator) v1.Translator {
	return v1.TranslatorFor(tr, b.req, b.rules(hop))
}

// forHops returns next, made to first write the request anew for a hop whose rules differ from first, the rules the request body was written under; next itself when every hop shares them. A hop whose body cannot be written gets the error, never the body of another hop.
func (b hopBodies) forHops(next pipeline.HopBody, hops []plan.RouteHop, first v1.WireRules) pipeline.HopBody {
	differs := false
	for i := 1; i < len(hops) && !differs; i++ {
		differs = b.rules(&hops[i]) != first
	}
	if !differs {
		return next
	}
	return func(hop *plan.RouteHop, shape adapters.Name, body []byte) ([]byte, []string, error) {
		if rules := b.rules(hop); rules != first {
			var err error
			if body, err = b.serialize(rules); err != nil {
				return nil, nil, err
			}
		}
		return next(hop, shape, body)
	}
}
