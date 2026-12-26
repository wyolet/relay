package inference

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/sdk/polyfill"
)

// asyncToolsHops returns the hops that can serve a request with body in inbound's shape: all of them unless it uses the shape's own async tools, else those that get its body untouched and whose model takes async tools there. body is only searched when that would change where it goes.
func asyncToolsHops(specs *adapter.Registry, inbound *adapter.Spec, body []byte, hops []plan.RouteHop) []plan.RouteHop {
	if inbound.AsyncTools == nil {
		return hops
	}
	serves := func(h *plan.RouteHop) bool {
		return sentUntouched(specs, inbound, h) && polyfill.AsyncToolsAccepted(inbound.Shape, hopTarget(h))
	}
	matters := !serves(&hops[0])
	for i := 1; i < len(hops) && !matters; i++ {
		// A route that starts at a host getting the body untouched never calls one that does not.
		matters = sentUntouched(specs, inbound, &hops[i]) && !serves(&hops[i])
	}
	if !matters || !inbound.AsyncTools.Used(body) {
		return hops
	}
	return keepHops(hops, serves)
}

// sentUntouched reports whether h is sent a body in inbound's shape without translation.
func sentUntouched(specs *adapter.Registry, inbound *adapter.Spec, h *plan.RouteHop) bool {
	if inbound.IsNativePath != nil && inbound.IsNativePath(h.Binding, h.Host) {
		return true
	}
	return h.Binding.Spec.Adapter == inbound.Name || specs.Spec(h.Binding.Spec.Adapter).FamilyName() == inbound.Name
}

// refuseAsyncTools answers a request with async tools that no hop of its route can serve, in the caller's shape.
func refuseAsyncTools(ctx context.Context, d Deps, w http.ResponseWriter, inbound *adapter.Spec, model string) {
	const code = "async_tools_unsupported"
	msg := fmt.Sprintf("model %q does not support async tools", model)
	refusal := inbound.AsyncTools.Refusal(code, msg)
	d.fireFailure(ctx, &lifecycle.PostFlightEvent{Status: refusal.Status, ErrorKind: code, ErrorMessage: msg})
	slog.Warn("inference: error response", "status", refusal.Status, "code", code, "msg", msg)
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(HeaderOrigin, "relay")
	setShouldRetry(w, refusal.Status)
	w.WriteHeader(refusal.Status)
	_, _ = w.Write(refusal.Body)
}
