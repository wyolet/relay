package catalogstore

import (
	"context"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

type RateLimitStore struct{ q *gen.Queries }

func NewRateLimitStore(q *gen.Queries) *RateLimitStore { return &RateLimitStore{q: q} }

var ratelimitDoc = document[ratelimit.RateLimit, ratelimit.Spec]{
	kind:   "ratelimit",
	fields: func(item *ratelimit.RateLimit) (*meta.Metadata, *ratelimit.Spec) { return &item.Meta, &item.Spec },
}

func (s *RateLimitStore) List(ctx context.Context) ([]*ratelimit.RateLimit, error) {
	rows, err := s.q.ListRateLimits(ctx)
	return listDocuments(ratelimitDoc, rows, err)
}

func (s *RateLimitStore) Get(ctx context.Context, id string) (*ratelimit.RateLimit, error) {
	row, err := s.q.GetRateLimit(ctx, id)
	return ratelimitDoc.get(documentRow(row), err)
}

func (s *RateLimitStore) Upsert(ctx context.Context, item *ratelimit.RateLimit) error {
	params, err := ratelimitDoc.encode(item)
	if err != nil {
		return err
	}
	return meta.StaleIfNoRows(s.q.UpsertRateLimit(ctx, gen.UpsertRateLimitParams(params)))
}

func (s *RateLimitStore) Delete(ctx context.Context, id string) error {
	return s.q.DeleteRateLimit(ctx, id)
}
