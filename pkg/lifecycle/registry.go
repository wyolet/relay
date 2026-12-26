package lifecycle

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Registry holds the registered pre-flight middleware, post-flight Hooks
// (producers), and Collectors (the janitors that store). Construct one at
// the composition root, register during boot, pass into every
// request-runner.
//
// Safe for concurrent Register* / Run* / Finalize calls. Registration is
// typically a boot-time operation; the hot side is the dispatch methods.
type Registry struct {
	pending      sync.WaitGroup
	upgrades     context.Context
	stopUpgrades context.CancelFunc

	mu               sync.RWMutex
	draining         bool
	preFlight        []PreFlightMiddleware
	hooks            []Hook
	collectors       []Collector
	streamFactories  []StreamObserverFactory
	finalizeObserver func(time.Duration)
}

// New returns an empty Registry.
func New() *Registry {
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{upgrades: ctx, stopUpgrades: cancel}
}

// TrackRequests keeps the registry alive until a forced disconnect has
// unwound the handler and registered its final accounting work. Server.Close
// closes connections but does not wait for their handlers.
func (r *Registry) TrackRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.RLock()
		if r.draining {
			r.mu.RUnlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.pending.Add(1)
		r.mu.RUnlock()
		defer r.pending.Done()
		next.ServeHTTP(w, req)
	})
}

// PostFlight starts detached work, including any response tail drain and
// settlement. Register before returning to the handler that produced it.
func (r *Registry) PostFlight(f func()) {
	if r == nil {
		go f()
		return
	}
	r.pending.Go(f)
}

// TrackUpgrade transfers responsibility for a connection from net/http
// to the registry. Call before hijacking it and release after its last
// frame handler returns, so those handlers can still enqueue post-flight.
func (r *Registry) TrackUpgrade(parent context.Context) (context.Context, func()) {
	if r == nil || r.upgrades == nil {
		return parent, func() {}
	}
	r.pending.Add(1)
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(r.upgrades, cancel)
	return ctx, func() { stop(); cancel(); r.pending.Done() }
}

// Drain runs once HTTP has stopped admitting requests. Upgraded
// connections outlive Server.Shutdown and must stop producing work too.
func (r *Registry) Drain(ctx context.Context) error {
	// Exclude late admissions before waiting for a possibly empty group.
	r.mu.Lock()
	r.draining = true
	r.mu.Unlock()
	if r.stopUpgrades != nil {
		r.stopUpgrades()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { r.pending.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- registration ---

// RegisterPreFlight appends m to the pre-flight middleware chain.
// Middlewares run sequentially in registration order from
// RunPreFlight. Nil middlewares are silently skipped.
func (r *Registry) RegisterPreFlight(m PreFlightMiddleware) {
	if m == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.preFlight = append(r.preFlight, m)
}

// RegisterHook appends h to the producer set. Nil hooks are skipped.
func (r *Registry) RegisterHook(h Hook) {
	if h == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks = append(r.hooks, h)
}

// RegisterCollector appends c to the janitor set. Nil collectors are
// skipped.
func (r *Registry) RegisterCollector(c Collector) {
	if c == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collectors = append(r.collectors, c)
}

// SetFinalizeObserver installs fn to receive the wall-clock duration of
// each Finalize fan-out. A callback rather than a metric so this package
// stays decoupled from any metrics backend — the composition root wires
// the histogram. Last call wins; nil clears.
func (r *Registry) SetFinalizeObserver(fn func(time.Duration)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finalizeObserver = fn
}

// RegisterStreamObserver appends f to the stream-observer factory set.
// Nil factories are skipped.
func (r *Registry) RegisterStreamObserver(f StreamObserverFactory) {
	if f == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamFactories = append(r.streamFactories, f)
}

// --- dispatch ---

// RunPreFlight invokes every registered middleware sequentially with
// lc and ev. Returns the first non-nil error a middleware produces —
// no further middlewares run after an abort. Returns nil if every
// middleware returned nil or none are registered.
//
// Called synchronously from the runner before the upstream call. The
// returned error is the abort signal; the runner surfaces it to the
// HTTP caller via the normal error envelope.
func (r *Registry) RunPreFlight(ctx context.Context, lc *Context, ev *PreFlightEvent) error {
	r.mu.RLock()
	mws := r.preFlight
	r.mu.RUnlock()
	for _, m := range mws {
		if err := m(ctx, lc, ev); err != nil {
			return err
		}
	}
	return nil
}

// Fill runs every Hook and attaches its result to lc, serially (the
// Registry is the sole writer of the collected set). Idempotent: a second
// call is a no-op, so a pre-send fill (usage echo, which needs the
// collected results before the response is written) isn't repeated by the
// post-send Finalize. Nil-safe on lc.
func (r *Registry) Fill(lc *Context, ev *PostFlightEvent) {
	if lc == nil || lc.filled {
		return
	}
	r.mu.RLock()
	hooks := r.hooks
	r.mu.RUnlock()
	for _, h := range hooks {
		if v := safeFill(h, lc, ev); v != nil {
			lc.attach(h.Name(), v)
		}
	}
	lc.filled = true
}

// Finalize runs the end-of-lifecycle pass: Fill (if not already done
// pre-send) then every Collector stores the collected results to its sink,
// sequentially in registration order on the calling goroutine. Panics in a
// hook or collector are recovered and logged; the rest proceed.
//
// Called from the runner's detached post-flight goroutine, never the
// caller's. Collectors run inline rather than one goroutine each: they are
// non-blocking by contract, and per-request fan-out goroutines pile up
// under CPU saturation.
func (r *Registry) Finalize(ctx context.Context, lc *Context, ev *PostFlightEvent) {
	r.mu.RLock()
	obs := r.finalizeObserver
	r.mu.RUnlock()
	if obs != nil {
		start := time.Now()
		defer func() { obs(time.Since(start)) }()
	}

	// A refusal discovered during upload takes priority over a broken copy.
	// Keep the provider body for extraction even on delivery failure.
	if lc != nil && lc.DeliveryFailure != nil && ev != nil && ev.ErrorKind == "" {
		failure := *lc.DeliveryFailure
		failure.ResponseBody = ev.ResponseBody
		ev = &failure
	}

	// Stream observers and usage echo can finish before the last client
	// write. Reconcile their outcome before publishing, without replaying
	// hooks or changing the usage and timing already sent to the caller.
	if lc != nil && lc.filled && ev != nil && ev.ErrorKind != "" {
		for _, value := range lc.collected {
			if outcome, ok := value.(interface{ SetDeliveryFailure(int, string, string) }); ok {
				func() {
					defer recoverLifecycle(lc, "delivery outcome")
					outcome.SetDeliveryFailure(ev.Status, ev.ErrorKind, ev.ErrorMessage)
				}()
			}
		}
	}
	// The usage echo collects its results before the response they are part of is written.
	if lc != nil && lc.filled && lc.ClientResponseID != nil {
		for _, value := range lc.collected {
			if v, ok := value.(interface{ SetResponseID(string) }); ok {
				func() {
					defer recoverLifecycle(lc, "client response id")
					v.SetResponseID(*lc.ClientResponseID)
				}()
			}
		}
	}
	r.Fill(lc, ev)

	r.mu.RLock()
	collectors := r.collectors
	r.mu.RUnlock()

	for _, c := range collectors {
		safeCollect(c, lc)
	}
}

// safeCollect runs one collector with panic recovery so a panicking
// collector doesn't skip the ones after it.
func safeCollect(c Collector, lc *Context) {
	defer recoverLifecycle(lc, "collector")
	c.Collect(lc)
}

// safeFill runs one hook's Fill with panic recovery. A panicking or
// erroring hook contributes nothing; siblings proceed.
func safeFill(h Hook, lc *Context, ev *PostFlightEvent) (out any) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("lifecycle: hook Fill panic recovered",
				"hook", h.Name(), "request_id", lc.RequestID, "panic", v)
			out = nil
		}
	}()
	v, err := h.Fill(lc, ev)
	if err != nil {
		slog.Warn("lifecycle: hook Fill error",
			"hook", h.Name(), "request_id", lc.RequestID, "err", err)
		return nil
	}
	return v
}

// recoverLifecycle isolates panics inside one collector from the others and
// the post-flight goroutine. A panicking collector is a bug; we log and
// continue. Never propagated — observers must not crash the runner.
func recoverLifecycle(lc *Context, kind string) {
	if v := recover(); v != nil {
		slog.Error("lifecycle: "+kind+" panic recovered",
			"request_id", lc.RequestID,
			"source", lc.Source,
			"panic", v,
		)
	}
}

// --- introspection ---

// PreFlightCount returns the number of registered middlewares.
func (r *Registry) PreFlightCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.preFlight)
}

// HookCount returns the number of registered producer hooks.
func (r *Registry) HookCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.hooks)
}

// CollectorCount returns the number of registered collectors.
func (r *Registry) CollectorCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.collectors)
}

// StreamObserverCount returns the number of registered stream-observer
// factories.
func (r *Registry) StreamObserverCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.streamFactories)
}
