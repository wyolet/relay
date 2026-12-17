package wal

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestStreamReloadDuringFlush(t *testing.T) {
	for _, kind := range []string{"usage", "payload"} {
		t.Run(kind, func(t *testing.T) {
			cfg := Config{Dir: t.TempDir(), Kind: kind, Logger: slog.New(slog.DiscardHandler), MaxLines: 2, FlushInterval: time.Hour, FlushWorkers: 4}
			if kind == "payload" {
				cfg.FlushWorkers = 1
				cfg.FlushOnRotate = true
			}
			var stream Stream[testRecord]
			started, release := make(chan struct{}), make(chan struct{})
			notify := sync.OnceFunc(func() { close(started) })
			old, err := stream.Open(cfg, func([]testRecord) error {
				notify()
				<-release
				return errors.New("insert failed")
			})
			if err != nil {
				t.Fatal(err)
			}
			recs := testRecords(8)
			if err := old.WriteBatch(recs[:3]); err != nil {
				t.Fatal(err)
			}
			if !cfg.FlushOnRotate {
				go old.FlushPending()
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("flush never started")
			}

			var sink collector
			ready := make(chan *Writer[testRecord], 1)
			go func() {
				next, err := stream.Open(cfg, func(batch []testRecord) error { sink.add(batch); return nil })
				if err != nil {
					t.Error(err)
				}
				ready <- next
			}()
			// The emitter can rotate under the old writer while the insert is stalled.
			if err := old.WriteBatch(recs[3:5]); err != nil {
				t.Error(err)
			}
			close(release)
			next := <-ready
			if next == nil {
				t.FailNow()
			}
			// A batch already draining through the old sink can finish after Build.
			if err := old.Write(recs[5]); err != nil {
				t.Fatal(err)
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			if err := next.WriteBatch(recs[6:]); err != nil {
				t.Fatal(err)
			}
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			if got := sink.sorted(); !slices.Equal(got, recordIDs(recs)) {
				t.Fatalf("flushed %v, want every record once", got)
			}
			if left := pendingIDs(t, cfg.Dir); len(left) != 0 {
				t.Fatalf("pending after close: %v", left)
			}
		})
	}
}

func TestStreamDirectoryChanges(t *testing.T) {
	var stream Stream[testRecord]
	cfg := Config{Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), MaxLines: 10, FlushInterval: time.Hour}
	var a, b collector
	open := func(dir string, sink *collector) *Writer[testRecord] {
		t.Helper()
		cfg.Dir = dir
		w, err := stream.Open(cfg, func(batch []testRecord) error { sink.add(batch); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	dir := cfg.Dir
	old := open(dir, &a)
	if err := old.Write(testRecord{ID: "before"}); err != nil {
		t.Fatal(err)
	}
	cfg.MaxLines++
	if _, err := stream.Open(cfg, noFlush[testRecord]); err == nil {
		t.Fatal("changed limits on a live queue")
	}
	cfg.MaxLines--
	cfg.Dir = filepath.Join(dir, ActiveName)
	if _, err := stream.Open(cfg, noFlush[testRecord]); err == nil {
		t.Fatal("opened a file as a WAL directory")
	}
	if err := old.Write(testRecord{ID: "after"}); err != nil {
		t.Fatal(err)
	}
	old.Recover()
	if got := a.sorted(); !slices.Equal(got, []string{"after", "before"}) {
		t.Fatalf("original writer after failed reload: %v", got)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	same := open(alias, &a)
	if same.Queue != old.Queue {
		t.Fatal("second queue opened through directory alias")
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := same.Write(testRecord{ID: "pending"}); err != nil {
		t.Fatal(err)
	}
	other := open(t.TempDir(), &b)
	if err := same.Close(); err != nil {
		t.Fatal(err)
	}
	if got := a.sorted(); !slices.Equal(got, []string{"after", "before", "pending"}) {
		t.Fatalf("original directory flushed %v", got)
	}
	if err := other.Write(testRecord{ID: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if got := b.sorted(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("new directory flushed %v", got)
	}
	reopened := open(cfg.Dir, &b)
	if reopened.Queue == other.Queue {
		t.Fatal("reused a closed queue")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryOwnershipAcrossSinks(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Dir: dir, Kind: "usage", MaxLines: 5, FlushInterval: time.Hour, Logger: slog.Default()}
	q := openTestQueue(t, cfg, noFlush[testRecord])
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	cfg.Kind, cfg.Dir = "payload", alias
	var other Stream[string]
	if w, err := other.Open(cfg, noFlush[string]); err == nil {
		w.Close()
		t.Fatal("allowed another sink to recover a live WAL")
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	w, err := other.Open(cfg, noFlush[string])
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
