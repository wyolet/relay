package directoryview

import (
	"errors"
	"testing"

	"github.com/wyolet/relay/auth/directory"
	"github.com/wyolet/relay/auth/directory/memstore"
)

func TestDirectoryView(t *testing.T) {
	ctx := t.Context()
	rows := memstore.New().Stores().Teams
	names := New(rows, "team", func(r *directory.Team) *string { return &r.Meta.Name })
	for _, id := range []string{"beta", "alpha"} {
		if err := names.Directory().Upsert(ctx, &directory.Team{Meta: directory.Metadata{ID: id, Name: id}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := names.List(ctx)
	if err != nil || len(got) != 2 || *got[0] != "alpha" || *got[1] != "beta" {
		t.Fatalf("unexpected directory order: %v, %v", got, err)
	}
	bad := errors.New("invalid row")
	checked := Checked(rows, "team", func(r *directory.Team) (*string, error) {
		if r.Meta.ID == "beta" {
			return nil, bad
		}
		return &r.Meta.Name, nil
	}, func(r *directory.Team) string { return r.Meta.Name })
	if got, err := checked.List(ctx); got != nil || !errors.Is(err, bad) || err.Error() != "team beta: invalid row" {
		t.Fatalf("partial list or lost row context: %v, %v", got, err)
	}
	if _, err := checked.Get(ctx, "beta"); err != bad {
		t.Fatalf("Get: %v", err)
	}
	if err := names.Delete(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	if got, err := checked.Get(ctx, "beta"); got != nil || err != nil {
		t.Fatalf("deleted row: %v, %v", got, err)
	}
	if got, err := checked.Get(ctx, "alpha"); err != nil || got == nil || *got != "alpha" {
		t.Fatalf("remaining row: %v, %v", got, err)
	}
}
