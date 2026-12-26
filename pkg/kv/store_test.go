package kv

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Behaviour every backend shares lives in contract_test.go; these reach Mem's
// internals.

func newStore(t *testing.T) *Mem {
	t.Helper()
	s := NewMem()
	t.Cleanup(func() { s.Close() })
	return s
}

func TestIncrExpiredKeyCreatesPersistentCounter(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	s.data.Store("counter", &entry{value: []byte("41"), deadline: time.Now().Add(-time.Second)})

	got, err := s.Incr(ctx, "counter", 1)
	if err != nil {
		t.Fatalf("Incr: %v", err)
	}
	if got != 1 {
		t.Fatalf("Incr returned %d, want 1 from a fresh counter", got)
	}
	v, err := s.Get(ctx, "counter")
	if err != nil {
		t.Fatalf("Get after Incr: %v", err)
	}
	if string(v) != "1" {
		t.Fatalf("Get after Incr = %q, want %q", v, "1")
	}
}

func TestExpireZeroClearsExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		s := newStore(t)

		if err := s.Set(ctx, "persist", []byte("v"), time.Second); err != nil {
			t.Fatal(err)
		}
		if err := s.Expire(ctx, "persist", 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)

		if _, err := s.Get(ctx, "persist"); err != nil {
			t.Fatalf("expected key to persist after Expire(0), got %v", err)
		}
	})
}

func TestExpireExtendsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		s := newStore(t)

		if err := s.Set(ctx, "k", []byte("v"), time.Second); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := s.Expire(ctx, "k", time.Hour); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if _, err := s.Get(ctx, "k"); err != nil {
			t.Fatalf("an hour after Expire(1h): %v", err)
		}
		time.Sleep(time.Millisecond)
		if _, err := s.Get(ctx, "k"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("past the new deadline: err = %v, want ErrNotFound", err)
		}
	})
}

// Deadlines on a fake clock: hash fields, ExpireNX and the janitor.
func TestMemDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		s := NewMem()
		defer s.Close()
		get := func(read func() ([]byte, error)) string {
			v, err := read()
			if errors.Is(err, ErrNotFound) {
				return "<gone>"
			}
			return string(v)
		}
		field := func(name string) string {
			return get(func() ([]byte, error) { return s.HGet(ctx, "h", name) })
		}

		// A field written without a ttl keeps the deadline it has, or gets none.
		_ = s.HSet(ctx, "h", "timed", []byte("1"), time.Second)
		_ = s.HSet(ctx, "h", "timed", []byte("2"), 0)
		_ = s.HSet(ctx, "h", "plain", []byte("3"), 0)
		// ExpireNX gives a deadline only to a live key that has none.
		_ = s.Set(ctx, "nx", []byte("v"), 0)
		for i, want := range []bool{true, false} {
			if set, err := s.ExpireNX(ctx, "nx", time.Second); set != want || err != nil {
				t.Fatalf("ExpireNX call %d = %v, %v; want %v", i+1, set, err, want)
			}
		}
		if set, err := s.ExpireNX(ctx, "missing", time.Second); set || err != nil {
			t.Fatalf("ExpireNX on a missing key = %v, %v", set, err)
		}
		_ = s.Set(ctx, "swept", []byte("v"), time.Second)

		time.Sleep(time.Second) // exactly at the deadline: still there
		if got := [3]string{field("timed"), field("plain"), get(func() ([]byte, error) { return s.Get(ctx, "nx") })}; got != [3]string{"2", "3", "v"} {
			t.Fatalf("at the deadline: timed, plain, nx = %v", got)
		}
		time.Sleep(time.Millisecond)
		if got := [3]string{field("timed"), field("plain"), get(func() ([]byte, error) { return s.Get(ctx, "nx") })}; got != [3]string{"<gone>", "3", "<gone>"} {
			t.Fatalf("past the deadline: timed, plain, nx = %v", got)
		}
		if set, err := s.ExpireNX(ctx, "nx", time.Second); set || err != nil {
			t.Fatalf("ExpireNX on an expired key = %v, %v", set, err)
		}

		// The janitor removes an expired key nobody reads.
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		if _, ok := s.data.Load("swept"); ok {
			t.Fatal("the janitor left an expired key in the map")
		}
	})
}

// A write that lands after an operation has read the key and before it changes it.
// Mem reads the clock between those two steps, so the clock makes the write.
func TestMemKeepsWriteMadeDuringOperation(t *testing.T) {
	const key = "h\x00f" // the entry of hash "h", field "f"
	type step func(ctx context.Context, s *Mem) error
	set := func(value string, ttl time.Duration) step {
		return func(ctx context.Context, s *Mem) error { return s.Set(ctx, key, []byte(value), ttl) }
	}
	del := func(ctx context.Context, s *Mem) error { return s.Del(ctx, key) }
	get := func(ctx context.Context, s *Mem) error {
		_, err := s.Get(ctx, key)
		return err
	}
	scan := func(ctx context.Context, s *Mem) error {
		_, err := s.Range(ctx, "h")
		return err
	}
	expire := func(ctx context.Context, s *Mem) error { return s.Expire(ctx, key, time.Minute) }
	expireNX := func(ctx context.Context, s *Mem) error {
		_, err := s.ExpireNX(ctx, key, time.Minute)
		return err
	}
	incr := func(ctx context.Context, s *Mem) error {
		_, err := s.Incr(ctx, key, 1)
		return err
	}
	hset := func(ctx context.Context, s *Mem) error { return s.HSet(ctx, "h", "f", []byte("7"), 0) }
	janitor := func(context.Context, *Mem) error {
		time.Sleep(time.Second)
		return nil
	}

	const (
		expired = time.Millisecond
		live    = 10 * time.Second
	)
	tests := []struct {
		name    string
		ttl     time.Duration // of the value the operation reads first
		op      step
		during  step
		wantErr error
		want    string        // "" when the key must be gone
		wantTTL time.Duration // 0 when the key must not expire
	}{
		{name: "Get, expired", ttl: expired, op: get, during: set("50", time.Hour), wantErr: ErrNotFound, want: "50", wantTTL: time.Hour},
		{name: "Range, expired", ttl: expired, op: scan, during: set("50", time.Hour), want: "50", wantTTL: time.Hour},
		{name: "janitor, expired", ttl: expired, op: janitor, during: set("50", time.Hour), want: "50", wantTTL: time.Hour},
		{name: "Expire, expired", ttl: expired, op: expire, during: set("50", time.Hour), wantErr: ErrNotFound, want: "50", wantTTL: time.Hour},
		{name: "Expire, live", ttl: live, op: expire, during: set("50", time.Hour), want: "50", wantTTL: time.Minute},
		{name: "Expire, live then deleted", ttl: live, op: expire, during: del, wantErr: ErrNotFound},
		{name: "ExpireNX, expired", ttl: expired, op: expireNX, during: set("50", time.Hour), want: "50", wantTTL: time.Hour},
		{name: "ExpireNX, live", op: expireNX, during: set("50", 0), want: "50", wantTTL: time.Minute},
		{name: "ExpireNX, live then deleted", op: expireNX, during: del},
		{name: "Incr, expired", ttl: expired, op: incr, during: set("50", time.Hour), want: "51", wantTTL: time.Hour},
		{name: "Incr, live", ttl: live, op: incr, during: set("50", time.Hour), want: "51", wantTTL: time.Hour},
		{name: "HSet, expired", ttl: expired, op: hset, during: set("50", time.Hour), want: "7", wantTTL: time.Hour},
		{name: "HSet, live", ttl: live, op: hset, during: set("50", time.Hour), want: "7", wantTTL: time.Hour},
		{name: "HSet, live then deleted", ttl: live, op: hset, during: del, want: "7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				var during atomic.Pointer[func()]
				s := newMem(func() time.Time {
					if write := during.Swap(nil); write != nil {
						(*write)()
					}
					return time.Now()
				})
				defer s.Close()

				if err := s.Set(ctx, key, []byte("1"), tt.ttl); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * expired)
				var written time.Time
				write := func() {
					written = time.Now()
					if err := tt.during(ctx, s); err != nil {
						t.Error(err)
					}
				}
				during.Store(&write)
				if err := tt.op(ctx, s); !errors.Is(err, tt.wantErr) {
					t.Fatalf("operation: err = %v, want %v", err, tt.wantErr)
				}
				synctest.Wait()
				if during.Load() != nil {
					t.Fatal("the write did not land during the operation")
				}

				read := func() string {
					v, err := s.Get(ctx, key)
					if err != nil && !errors.Is(err, ErrNotFound) {
						t.Fatal(err)
					}
					return string(v)
				}
				if got := read(); got != tt.want {
					t.Fatalf("value after the operation = %q, want %q", got, tt.want)
				}
				if tt.wantTTL == 0 {
					time.Sleep(2 * time.Hour)
					if got := read(); got != tt.want {
						t.Fatalf("value two hours later = %q, want %q", got, tt.want)
					}
					return
				}
				time.Sleep(time.Until(written.Add(tt.wantTTL)))
				if got := read(); got != tt.want {
					t.Fatalf("value at its deadline = %q, want %q", got, tt.want)
				}
				time.Sleep(time.Millisecond)
				if got := read(); got != "" {
					t.Fatalf("value past its deadline = %q, want it gone", got)
				}
			})
		})
	}
}

func TestMemRunScriptUnregistered(t *testing.T) {
	s := newStore(t)
	const want = `state: script "nope" not registered`
	if _, err := s.RunScript(context.Background(), "nope", "return 1", nil); err == nil || err.Error() != want {
		t.Fatalf("RunScript: err = %v, want %q", err, want)
	}
	results := s.RunScriptBatch(context.Background(), []ScriptCall{{Name: "nope"}})
	if len(results) != 1 || results[0].Err == nil || results[0].Err.Error() != want {
		t.Fatalf("RunScriptBatch = %+v, want one result with %q", results, want)
	}
}

func TestCloseStopsJanitor(t *testing.T) {
	s := NewMem()
	if err := s.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}
	// stopped channel is closed, confirming the janitor goroutine exited
	select {
	case <-s.stopped:
	default:
		t.Fatal("janitor did not stop after Close")
	}
}
