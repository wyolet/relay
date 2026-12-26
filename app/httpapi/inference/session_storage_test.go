package inference

import (
	"log/slog"
	"math/rand"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/limits/lua"
	"github.com/wyolet/relay/app/pipeline"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/kv"
	"github.com/wyolet/relay/pkg/kv/kvtest"
	pkgratelimit "github.com/wyolet/relay/pkg/ratelimit"
	"github.com/wyolet/relay/pkg/usage"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
)

// blockedSink holds every write back until release is closed.
type blockedSink struct {
	usage.Sink
	entered chan struct{}
	release chan struct{}
}

func (s blockedSink) Write(ev usage.Event) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	return s.Sink.Write(ev)
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A usage backend that blocks holds back no answer. The record its full queue drops takes the title it carried with it and nothing else, and the next request that sends a title sets it.
func TestSessionConfig_BlockedUsageBackend(t *testing.T) {
	d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	file, err := usagefile.NewSink(path)
	if err != nil {
		t.Fatal(err)
	}
	sink := blockedSink{Sink: file, entered: make(chan struct{}, 1), release: make(chan struct{})}
	emitter := usagelog.NewEmitter(usagelog.EmitterOptions{QueueSize: 1, Logger: slog.New(slog.DiscardHandler)}, sink)
	t.Cleanup(emitter.Close)
	d.Lifecycle.RegisterCollector(usagelog.NewSinkCollector(emitter))

	send := func(session string) {
		t.Helper()
		if w := post(d, pr, adapters.Canonical, canonicalBody(session, "sync")); w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		events.next(t)
	}
	send(`{"id":"s","metadata":{"k":"v"}}`)
	<-sink.entered
	send(`{"id":"s"}`)
	eventually(t, "the queue to fill", func() bool { return emitter.QueueDepth() == 1 })
	send(`{"id":"s","title":"dropped"}`)
	eventually(t, "the drop", func() bool { return emitter.Dropped() == 1 })
	close(sink.release)

	account := pr.Caller.Lane.Meta.ID
	stored := func(requests int64) *usage.Session {
		t.Helper()
		var s *usage.Session
		eventually(t, "the records to be written", func() bool {
			var err error
			if s, err = usage.ReadSession(t.Context(), usagefile.NewReader(path), account, "s", usage.EventQuery{}); err != nil {
				t.Fatal(err)
			}
			return s != nil && s.Requests == requests
		})
		return s
	}
	if s := stored(2); s.Title != "" || s.Metadata["k"] != "v" {
		t.Errorf("after the drop: title %q metadata %v, want no title and the metadata sent before", s.Title, s.Metadata)
	}
	send(`{"id":"s","title":"sent again"}`)
	if s := stored(3); s.Title != "sent again" {
		t.Errorf("title = %q, want the one sent after the drop", s.Title)
	}
}

// Dispatch holds no Postgres handle, so the key-value calls are every store call a request makes.
func TestSessionConfig_AddsNoStoreCall(t *testing.T) {
	calls := func(session string) (int, []string) {
		d, pr, events, _ := sessionDeps(t, adapters.OpenAI, http.StatusOK, sessionReply[adapters.OpenAI])
		limitCaller(t, d.Catalog, 100)
		mem := kv.NewMem()
		t.Cleanup(func() { _ = mem.Close() })
		pkgratelimit.RegisterScripts(mem)
		store := kvtest.NewRecording(mem)
		reg := d.Pipeline.Lifecycle
		d.Pipeline = &pipeline.Pipeline{Limiter: lua.New(pkgratelimit.New(store, slog.Default(), nil)), Selector: keypool.New(store, slog.Default(), nil, rand.New(rand.NewSource(1))), Logger: slog.Default(), Lifecycle: reg}
		if w := post(d, pr, adapters.Canonical, canonicalBody(session, "sync")); w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		events.next(t)
		if err := reg.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		var scripts []string
		for _, c := range store.Scripts() {
			scripts = append(scripts, c.Name)
		}
		return store.RoundTrips(), scripts
	}
	plainTrips, plainScripts := calls("")
	trips, scripts := calls(fullSessionConfig)
	if plainTrips == 0 {
		t.Fatal("the store recorded no call")
	}
	if trips != plainTrips {
		t.Errorf("%d round trips with session_config, %d without", trips, plainTrips)
	}
	if diff := cmp.Diff(plainScripts, scripts, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("scripts (-without +with session_config):\n%s", diff)
	}
}
