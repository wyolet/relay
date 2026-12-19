package catalogstore

import (
	"context"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
)

type HostStore struct{ q *gen.Queries }

func NewHostStore(q *gen.Queries) *HostStore { return &HostStore{q: q} }

var hostDoc = document[host.Host, host.Spec]{
	kind:   "host",
	fields: func(item *host.Host) (*meta.Metadata, *host.Spec) { return &item.Meta, &item.Spec },
}

func (s *HostStore) List(ctx context.Context) ([]*host.Host, error) {
	rows, err := s.q.ListHosts(ctx)
	return listDocuments(hostDoc, rows, err)
}

func (s *HostStore) Get(ctx context.Context, id string) (*host.Host, error) {
	row, err := s.q.GetHost(ctx, id)
	return hostDoc.get(documentRow(row), err)
}

func (s *HostStore) Upsert(ctx context.Context, item *host.Host) error {
	params, err := hostDoc.encode(item)
	if err != nil {
		return err
	}
	return meta.StaleIfNoRows(s.q.UpsertHost(ctx, gen.UpsertHostParams(params)))
}

func (s *HostStore) Delete(ctx context.Context, id string) error {
	return s.q.DeleteHost(ctx, id)
}
