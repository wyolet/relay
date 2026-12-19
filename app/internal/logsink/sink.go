// Package logsink coordinates sink replacement and shutdown for the usage
// and payload emitters. Each controller owns its settings and build policy.
package logsink

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
)

type Sink[T any] interface{ Write(T) error }

type Reloadable[T any] struct {
	log   *slog.Logger
	items string
	kick  chan struct{}
	// Shutdown must wait for a build that may already have taken over the WAL.
	lifecycle sync.Mutex
	closed    bool

	mu  sync.RWMutex
	cur Sink[T]
}

func New[T any](log *slog.Logger, items string, initial Sink[T]) *Reloadable[T] {
	return &Reloadable[T]{log: log, items: items, cur: initial, kick: make(chan struct{}, 1)}
}

func (r *Reloadable[T]) Signal() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

func (r *Reloadable[T]) Run(ctx context.Context, reconcile func(context.Context)) {
	for {
		r.lifecycle.Lock()
		if r.closed || ctx.Err() != nil {
			r.lifecycle.Unlock()
			return
		}
		reconcile(ctx)
		r.lifecycle.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-r.kick:
		}
	}
}

func (r *Reloadable[T]) Write(item T) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.cur == nil {
		return nil
	}
	return r.cur.Write(item)
}

func (r *Reloadable[T]) WriteBatch(batch []T) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.cur == nil {
		return nil
	}
	if bw, ok := r.cur.(interface{ WriteBatch([]T) error }); ok {
		return bw.WriteBatch(batch)
	}
	var first error
	failed := 0
	for i := range batch {
		if err := r.cur.Write(batch[i]); err != nil {
			failed++
			if first == nil {
				first = err
			}
		}
	}
	if first != nil {
		return fmt.Errorf("%d of %d %s failed: %w", failed, len(batch), r.items, first)
	}
	return nil
}

// Swap waits for in-flight writes, then lets new writes proceed during close.
func (r *Reloadable[T]) Swap(next Sink[T]) {
	r.mu.Lock()
	old := r.cur
	r.cur = next
	r.mu.Unlock()
	if c, ok := old.(io.Closer); ok {
		if err := c.Close(); err != nil {
			r.log.Warn("sink close failed", "items", r.items, "err", err)
		}
	}
}

func (r *Reloadable[T]) Close() error {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	r.closed = true
	r.Signal()
	r.Swap(nil)
	return nil
}
