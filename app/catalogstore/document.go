package catalogstore

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/meta"
)

// These four kinds store their entire spec in one JSONB column. Explicit
// conversions make a change to any sqlc row layout a compile-time error.
// Bindings, policies and pricing have additional columns or junctions.
type documentRow gen.Host
type documentParams gen.UpsertHostParams

type document[T, S any] struct {
	kind   string
	fields func(*T) (*meta.Metadata, *S)
}

func (d document[T, S]) decode(row documentRow) (*T, error) {
	md, err := meta.UnmarshalJSONB(row.ID, row.Name, row.DisplayName, row.Metadata)
	if err != nil {
		return nil, err
	}
	md.CreatedAt = row.CreatedAt.Time
	md.UpdatedAt = row.UpdatedAt.Time
	md.ResourceVersion = meta.FormatResourceVersion(row.ResourceVersion)
	out := new(T)
	target, spec := d.fields(out)
	*target = md
	if err := json.Unmarshal(row.Spec, spec); err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	return out, nil
}

func (d document[T, S]) get(row documentRow, err error) (*T, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s.Get: %w", d.kind, err)
	}
	return d.decode(row)
}

func listDocuments[T, S any, R gen.Host | gen.ListModelsRow | gen.ListProvidersRow | gen.ListRateLimitsRow](d document[T, S], rows []R, err error) ([]*T, error) {
	if err != nil {
		return nil, fmt.Errorf("%s.List: %w", d.kind, err)
	}
	out := make([]*T, 0, len(rows))
	for _, r := range rows {
		row := documentRow(r)
		item, err := d.decode(row)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", d.kind, row.Name, err)
		}
		out = append(out, item)
	}
	return out, nil
}

func (d document[T, S]) encode(item *T) (documentParams, error) {
	md, spec := d.fields(item)
	m, err := meta.MarshalJSONB(*md)
	if err != nil {
		return documentParams{}, fmt.Errorf("%s.Upsert: metadata: %w", d.kind, err)
	}
	data, err := json.Marshal(*spec)
	if err != nil {
		return documentParams{}, fmt.Errorf("%s.Upsert: spec: %w", d.kind, err)
	}
	ver, ok, err := md.ExpectedVersion()
	if err != nil {
		return documentParams{}, fmt.Errorf("%s.Upsert: %w", d.kind, err)
	}
	return documentParams{
		ID: md.ID, Name: md.Name, DisplayName: md.DisplayName,
		Metadata: m, Spec: data, ExpectedVersion: pgtype.Int8{Int64: ver, Valid: ok},
	}, nil
}
