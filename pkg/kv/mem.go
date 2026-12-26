package kv

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// entry is immutable once stored: the pointer identifies one write of a key.
type entry struct {
	value    []byte
	deadline time.Time // zero means no expiry
}

func (m *Mem) expired(e *entry) bool {
	return !e.deadline.IsZero() && m.now().After(e.deadline)
}

// live returns the unexpired entry under key, or nil. It deletes an expired one.
func (m *Mem) live(key string) *entry {
	v, ok := m.data.Load(key)
	if !ok {
		return nil
	}
	e := v.(*entry)
	if m.expired(e) {
		m.data.CompareAndDelete(key, e)
		return nil
	}
	return e
}

// replace stores next only when key still holds old, as live returned it, and reports whether it did.
func (m *Mem) replace(key string, old, next *entry) bool {
	if old == nil {
		_, loaded := m.data.LoadOrStore(key, next)
		return !loaded
	}
	return m.data.CompareAndSwap(key, old, next)
}

// Mem is an in-memory Store backed by sync.Map.
type Mem struct {
	data    sync.Map // string -> *entry
	mu      sync.Map // string -> *sync.Mutex (per-key locks for WithLock)
	scripts sync.Map // string -> ScriptImpl
	now     func() time.Time
	stopCh  chan struct{}
	stopped chan struct{}
}

// RegisterScript registers a Go emulator for a named script.
func (m *Mem) RegisterScript(name string, fn ScriptImpl) {
	m.scripts.Store(name, fn)
}

// RunScript looks up the named emulator and invokes it.
func (m *Mem) RunScript(ctx context.Context, name, _ string, keys []string, args ...any) ([]byte, error) {
	v, ok := m.scripts.Load(name)
	if !ok {
		return nil, fmt.Errorf("state: script %q not registered", name)
	}
	return v.(ScriptImpl)(ctx, m, keys, args)
}

// RunScriptBatch runs each call sequentially. Mem is in-process, so there is
// no round-trip to batch away; running the emulators in order is semantically
// identical to a Redis pipeline of independent single-slot scripts.
func (m *Mem) RunScriptBatch(ctx context.Context, calls []ScriptCall) []ScriptResult {
	results := make([]ScriptResult, len(calls))
	for i, c := range calls {
		v, err := m.RunScript(ctx, c.Name, c.Script, c.Keys, c.Args...)
		results[i] = ScriptResult{Value: v, Err: err}
	}
	return results
}

// NewMem constructs a Mem and starts the TTL janitor.
func NewMem() *Mem {
	return newMem(time.Now)
}

func newMem(now func() time.Time) *Mem {
	m := &Mem{
		now:     now,
		stopCh:  make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go m.janitor()
	return m
}

func (m *Mem) janitor() {
	defer close(m.stopped)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			m.data.Range(func(k, v any) bool {
				if m.expired(v.(*entry)) {
					m.data.CompareAndDelete(k, v)
				}
				return true
			})
		case <-m.stopCh:
			return
		}
	}
}

func (m *Mem) Get(_ context.Context, key string) ([]byte, error) {
	e := m.live(key)
	if e == nil {
		return nil, ErrNotFound
	}
	return e.value, nil
}

func (m *Mem) Del(_ context.Context, key string) error {
	m.data.Delete(key)
	return nil
}

func (m *Mem) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	e := &entry{value: value}
	if ttl > 0 {
		e.deadline = m.now().Add(ttl)
	}
	m.data.Store(key, e)
	return nil
}

func (m *Mem) keyMu(key string) *sync.Mutex {
	mu := &sync.Mutex{}
	actual, _ := m.mu.LoadOrStore(key, mu)
	return actual.(*sync.Mutex)
}

func (m *Mem) Incr(_ context.Context, key string, delta int64) (int64, error) {
	for {
		old := m.live(key)
		var cur int64
		var deadline time.Time
		if old != nil {
			n, err := strconv.ParseInt(string(old.value), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("state: Incr on non-integer key %s: %w", redactKey(key), err)
			}
			cur = n
			deadline = old.deadline
		}
		cur += delta
		if m.replace(key, old, &entry{value: []byte(strconv.FormatInt(cur, 10)), deadline: deadline}) {
			return cur, nil
		}
	}
}

func (m *Mem) Expire(_ context.Context, key string, ttl time.Duration) error {
	for {
		old := m.live(key)
		if old == nil {
			return ErrNotFound
		}
		next := &entry{value: old.value}
		if ttl != 0 {
			next.deadline = m.now().Add(ttl)
		}
		if m.replace(key, old, next) {
			return nil
		}
	}
}

// ExpireNX is Redis EXPIRE NX: it sets ttl only on a live key with no expiry and reports whether it did.
func (m *Mem) ExpireNX(_ context.Context, key string, ttl time.Duration) (bool, error) {
	for {
		old := m.live(key)
		if old == nil || !old.deadline.IsZero() {
			return false, nil
		}
		if m.replace(key, old, &entry{value: old.value, deadline: m.now().Add(ttl)}) {
			return true, nil
		}
	}
}

func (m *Mem) Range(_ context.Context, prefix string) ([]Entry, error) {
	var entries []Entry
	m.data.Range(func(k, v any) bool {
		key := k.(string)
		if !strings.HasPrefix(key, prefix) {
			return true
		}
		e := v.(*entry)
		if m.expired(e) {
			m.data.CompareAndDelete(k, v)
			return true
		}
		entries = append(entries, Entry{Key: key, Value: e.value})
		return true
	})
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Key < entries[j].Key
	})
	return entries, nil
}

func (m *Mem) WithLock(ctx context.Context, keys []string, fn func(context.Context) error) error {
	sorted := make([]string, len(keys))
	copy(sorted, keys)
	sort.Strings(sorted)

	// deduplicate to avoid self-deadlock
	deduped := sorted[:0]
	for i, k := range sorted {
		if i == 0 || k != sorted[i-1] {
			deduped = append(deduped, k)
		}
	}

	mutexes := make([]*sync.Mutex, len(deduped))
	for i, k := range deduped {
		mutexes[i] = m.keyMu(k)
	}
	for _, mu := range mutexes {
		mu.Lock()
	}
	defer func() {
		for i := len(mutexes) - 1; i >= 0; i-- {
			mutexes[i].Unlock()
		}
	}()
	return fn(ctx)
}

// HGet reads one field of a hash stored as synthetic keys "key\x00field".
// Returns ErrNotFound when either the hash key or the field is absent.
func (m *Mem) HGet(_ context.Context, key, field string) ([]byte, error) {
	return m.Get(context.Background(), key+"\x00"+field)
}

// HSet writes one field of a hash stored as synthetic keys "key\x00field".
// When ttl > 0 the field entry gets that TTL; ttl == 0 preserves existing TTL.
func (m *Mem) HSet(_ context.Context, key, field string, value []byte, ttl time.Duration) error {
	fkey := key + "\x00" + field
	if ttl != 0 {
		return m.Set(context.Background(), fkey, value, ttl)
	}
	for {
		old := m.live(fkey)
		next := &entry{value: value}
		if old != nil {
			next.deadline = old.deadline
		}
		if m.replace(fkey, old, next) {
			return nil
		}
	}
}

func (m *Mem) Close() error {
	close(m.stopCh)
	<-m.stopped
	return nil
}
