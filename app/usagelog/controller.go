package usagelog

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/wyolet/relay/app/internal/logsink"
	"github.com/wyolet/relay/app/settings"
)

// Backend bundles the sink (write) and reader (read) a log backend provides.
// For clickhouse/postgres/valkey, Sink and Reader are the same instance; for
// file they differ. The composition root names the backend packages and
// builds this; everything else consumes it through the Controller.
type Backend struct {
	Sink   Sink
	Reader Reader
}

// BackendBuilder constructs the Backend for a resolved config. Injected by
// the composition root so backend packages stay named only there.
type BackendBuilder func(ctx context.Context, cfg settings.UsageLogging) (Backend, error)

// SettingsSource reads a live settings section + subscribes to changes.
// Satisfied by *app/catalog.Catalog.
type SettingsSource interface {
	Setting(section string) (any, bool)
	OnSettingsChange(section string, fn func())
}

// Controller owns the log backend's runtime lifecycle: a long-lived Emitter
// draining into a reloadable sink, plus a reloadable reader the control
// plane queries. It reconciles the backend (file ↔ clickhouse ↔ postgres ↔
// valkey) on settings changes without a restart — a reroute is a clean break
// (new events go to the new store; old data stays put, no migration).
//
// Unlike payload-logging there is no enable/maxbytes gate: logging is
// constant. The swap closes the old sink after in-flight writes drain
// (the reloadable sink's RWMutex); the old reader (== old sink for ch/pg/valkey,
// or a resource-less file reader) needs no separate close.
type Controller struct {
	src     SettingsSource
	build   BackendBuilder
	emitter *Emitter
	rsink   *logsink.Reloadable[Event]
	reader  *reloadableReader
	log     *slog.Logger

	mu      sync.Mutex
	applied settings.UsageLogging
	has     bool
}

// NewController wires the emitter → reloadable-sink chain and the reloadable
// reader. The sink/reader start empty until the first reconcile. queue sizes
// the emitter's queues; its Logger is replaced by log.
func NewController(src SettingsSource, build BackendBuilder, queue EmitterOptions, log *slog.Logger) *Controller {
	if log == nil {
		log = slog.Default()
	}
	queue.Logger = log
	rsink := logsink.New[Event](log, "events", nil)
	return &Controller{
		src:     src,
		build:   build,
		emitter: NewEmitter(queue, rsink),
		rsink:   rsink,
		reader:  &reloadableReader{},
		log:     log,
	}
}

// Emitter returns the long-lived emitter (the collector registers on it).
func (c *Controller) Emitter() *Emitter { return c.emitter }

// Reader returns the stable reader handle the control plane queries; it
// delegates to whichever backend reader is currently live.
func (c *Controller) Reader() Reader { return c.reader }

// ReaderReady reports whether the live reader is the backend the current
// settings name. Before the first reconcile the Reader answers every read
// empty, and until a settings change is reconciled it answers from the old
// backend, often an empty one at boot: neither is an answer about traffic.
func (c *Controller) ReaderReady() bool {
	cfg := c.current()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.has && c.applied == cfg
}

// Subscribe registers the settings-change callback (cheap, non-blocking —
// signals the kick channel; the rebuild runs on Run's goroutine).
func (c *Controller) Subscribe() {
	c.src.OnSettingsChange(settings.SectionUsageLogging, c.rsink.Signal)
}

// Run does the initial reconcile then reconciles on each kick until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	c.rsink.Run(ctx, c.reconcile)
}

// Close drains the emitter (which closes the live sink).
func (c *Controller) Close() { c.emitter.Close() }

func (c *Controller) reconcile(ctx context.Context) {
	cfg := c.current()
	c.mu.Lock()
	applied, has := c.applied, c.has
	c.mu.Unlock()
	if has && cfg == applied {
		return
	}

	be, err := c.build(ctx, cfg)
	if err != nil {
		c.log.Error("usagelog: backend build failed; keeping previous", "err", err, "backend", cfg.Backend)
		return // leave applied unchanged → retry on next kick
	}
	c.reader.swap(be.Reader) // repoint reads (no close — see type doc)
	c.rsink.Swap(be.Sink)    // install + close old sink after writes drain

	c.mu.Lock()
	c.applied, c.has = cfg, true
	c.mu.Unlock()
	c.log.Debug("usagelog: reconciled", "backend", cfg.Backend)
}

// Applied returns the section the live sink was built from, and false until the first backend is installed. It trails the stored setting while a changed section has not been built yet.
func (c *Controller) Applied() (settings.UsageLogging, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applied, c.has
}

func (c *Controller) current() settings.UsageLogging {
	v, ok := c.src.Setting(settings.SectionUsageLogging)
	if !ok {
		return settings.UsageLogging{}
	}
	u, ok := v.(*settings.UsageLogging)
	if !ok || u == nil {
		return settings.UsageLogging{}
	}
	return *u
}

// reloadableReader delegates the read methods to a swappable inner reader
// under an RWMutex. No close on swap: the inner reader is either the same
// instance as the sink (closed via the reloadable sink) or a resource-less file
// reader.
type reloadableReader struct {
	mu  sync.RWMutex
	cur Reader
}

func (r *reloadableReader) swap(rd Reader) {
	r.mu.Lock()
	r.cur = rd
	r.mu.Unlock()
}

func (r *reloadableReader) Events(ctx context.Context, q EventQuery) ([]Event, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return nil, nil
	}
	return cur.Events(ctx, q)
}

func (r *reloadableReader) Count(ctx context.Context, q EventQuery, limit int) (int64, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return 0, nil
	}
	return cur.Count(ctx, q, limit)
}

func (r *reloadableReader) Summary(ctx context.Context, q SummaryQuery) (SummaryResult, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return SummaryResult{}, nil
	}
	return cur.Summary(ctx, q)
}

func (r *reloadableReader) TimeSeries(ctx context.Context, q TimeSeriesQuery) (TimeSeriesResult, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return TimeSeriesResult{}, nil
	}
	return cur.TimeSeries(ctx, q)
}

func (r *reloadableReader) Facet(ctx context.Context, q FacetQuery) ([]FacetValue, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return nil, nil
	}
	return cur.Facet(ctx, q)
}

func (r *reloadableReader) Sessions(ctx context.Context, q SessionQuery) ([]Session, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return nil, nil
	}
	return cur.Sessions(ctx, q)
}

func (r *reloadableReader) RunningCalls(ctx context.Context, q EventQuery) ([]RunningCall, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return nil, nil
	}
	return cur.RunningCalls(ctx, q)
}

func (r *reloadableReader) SessionStats(ctx context.Context, q EventQuery) (SessionStats, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return SessionStats{}, nil
	}
	return cur.SessionStats(ctx, q)
}

// errNoBackend keeps an erase from reading as done before a backend is there to do it.
var errNoBackend = errors.New("usagelog: no usage backend is running")

func (r *reloadableReader) EraseSessions(ctx context.Context, e SessionErase) (int64, error) {
	r.mu.RLock()
	cur := r.cur
	r.mu.RUnlock()
	if cur == nil {
		return 0, errNoBackend
	}
	return cur.EraseSessions(ctx, e)
}
