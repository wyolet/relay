package wal

import (
	"fmt"
	"os"
	"sync"
)

// Stream belongs to one reloadable sink. Build its replacement before
// closing the previous writer, then retire that writer before the next build.
type Stream[T any] struct {
	mu      sync.Mutex
	current *Writer[T]
}

type Writer[T any] struct {
	*Queue[T]
	stream  *Stream[T]
	retired bool
}

// Open must be the last fallible step of a build. A same-directory reload
// transfers flush and shutdown responsibility while both writers can append.
func (s *Stream[T]) Open(cfg Config, flush func([]T) error) (*Writer[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir, err := prepareDir(cfg)
	if err != nil {
		return nil, err
	}
	w := &Writer[T]{stream: s}
	if old := s.current; old != nil && os.SameFile(old.dir, dir) {
		q := old.Queue
		cfg.Dir = q.cfg.Dir
		cfg.Logger = q.cfg.Logger
		if cfg != q.cfg {
			return nil, fmt.Errorf("wal/%s: cannot change queue limits on a live directory", cfg.Kind)
		}
		// Wait for every worker using the old connection, without blocking appends.
		q.flushMu.Lock()
		q.flush = flush
		q.flushMu.Unlock()
		old.retired = true
		w.Queue = q
	} else {
		q, err := openQueue(cfg, dir, flush)
		if err != nil {
			return nil, err
		}
		q.Recover()
		w.Queue = q
	}
	s.current = w
	return w, nil
}

func (w *Writer[T]) Close() error {
	s := w.stream
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.retired {
		return nil
	}
	w.retired = true
	if s.current == w {
		s.current = nil
	}
	return w.Queue.Close()
}
