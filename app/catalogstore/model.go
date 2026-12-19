package catalogstore

import (
	"context"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/meta"
)

type ModelStore struct{ q *gen.Queries }

func NewModelStore(q *gen.Queries) *ModelStore { return &ModelStore{q: q} }

var modelDoc = document[model.Model, model.Spec]{
	kind:   "model",
	fields: func(item *model.Model) (*meta.Metadata, *model.Spec) { return &item.Meta, &item.Spec },
}

func (s *ModelStore) List(ctx context.Context) ([]*model.Model, error) {
	rows, err := s.q.ListModels(ctx)
	return listDocuments(modelDoc, rows, err)
}

func (s *ModelStore) Get(ctx context.Context, id string) (*model.Model, error) {
	row, err := s.q.GetModel(ctx, id)
	return modelDoc.get(documentRow(row), err)
}

func (s *ModelStore) Upsert(ctx context.Context, item *model.Model) error {
	params, err := modelDoc.encode(item)
	if err != nil {
		return err
	}
	return meta.StaleIfNoRows(s.q.UpsertModel(ctx, gen.UpsertModelParams(params)))
}

func (s *ModelStore) Delete(ctx context.Context, id string) error {
	return s.q.DeleteModel(ctx, id)
}
