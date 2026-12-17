// Package directoryview adapts auth directory rows to Relay resources.
// Each resource retains its own write rules and owner derivation.
package directoryview

import (
	"context"
	"fmt"

	"github.com/wyolet/relay/auth/directory"
)

type Store[R, T any] struct {
	rows   directory.Store[R]
	kind   string
	decode func(*R) (*T, error)
	name   func(*R) string
}

// New is for resources whose directory rows need no further validation.
func New[R, T any](rows directory.Store[R], kind string, decode func(*R) *T) Store[R, T] {
	return Store[R, T]{rows: rows, kind: kind, decode: func(r *R) (*T, error) { return decode(r), nil }}
}

// Checked identifies a malformed row by name when it prevents a full listing.
func Checked[R, T any](rows directory.Store[R], kind string, decode func(*R) (*T, error), name func(*R) string) Store[R, T] {
	return Store[R, T]{rows: rows, kind: kind, decode: decode, name: name}
}

func (s *Store[R, T]) Directory() directory.Store[R] { return s.rows }

func (s *Store[R, T]) List(ctx context.Context) ([]*T, error) {
	rows, err := s.rows.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s.List: %w", s.kind, err)
	}
	out := make([]*T, 0, len(rows))
	for _, row := range rows {
		item, err := s.decode(row)
		if err != nil {
			if s.name == nil {
				return nil, fmt.Errorf("%s.List: %w", s.kind, err)
			}
			return nil, fmt.Errorf("%s %s: %w", s.kind, s.name(row), err)
		}
		out = append(out, item)
	}
	return out, nil
}

// Get returns (nil, nil) when the id does not exist.
func (s *Store[R, T]) Get(ctx context.Context, id string) (*T, error) {
	row, err := s.rows.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%s.Get: %w", s.kind, err)
	}
	if row == nil {
		return nil, nil
	}
	return s.decode(row)
}

func (s *Store[R, T]) Delete(ctx context.Context, id string) error { return s.rows.Delete(ctx, id) }
