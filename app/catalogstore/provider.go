package catalogstore

import (
	"context"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/meta"
)

type ProviderStore struct{ q *gen.Queries }

func NewProviderStore(q *gen.Queries) *ProviderStore { return &ProviderStore{q: q} }

var providerDoc = document[provider.Provider, provider.Spec]{
	kind:   "provider",
	fields: func(item *provider.Provider) (*meta.Metadata, *provider.Spec) { return &item.Meta, &item.Spec },
}

func (s *ProviderStore) List(ctx context.Context) ([]*provider.Provider, error) {
	rows, err := s.q.ListProviders(ctx)
	return listDocuments(providerDoc, rows, err)
}

func (s *ProviderStore) Get(ctx context.Context, id string) (*provider.Provider, error) {
	row, err := s.q.GetProvider(ctx, id)
	return providerDoc.get(documentRow(row), err)
}

func (s *ProviderStore) Upsert(ctx context.Context, item *provider.Provider) error {
	params, err := providerDoc.encode(item)
	if err != nil {
		return err
	}
	return meta.StaleIfNoRows(s.q.UpsertProvider(ctx, gen.UpsertProviderParams(params)))
}

func (s *ProviderStore) Delete(ctx context.Context, id string) error {
	return s.q.DeleteProvider(ctx, id)
}
