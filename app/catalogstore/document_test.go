package catalogstore

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"

	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/meta"
)

func TestDocumentReadWrite(t *testing.T) {
	want := &provider.Provider{
		Meta: meta.Metadata{ID: "id", Name: "vendor", DisplayName: "Vendor", Description: "about", ResourceVersion: "42"},
		Spec: provider.Spec{HomepageURL: "https://example.com"},
	}
	p, err := providerDoc.encode(want)
	if err != nil {
		t.Fatal(err)
	}
	if !p.ExpectedVersion.Valid || p.ExpectedVersion.Int64 != 42 {
		t.Fatalf("version = %+v", p.ExpectedVersion)
	}
	row := documentRow{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName, Metadata: p.Metadata, Spec: p.Spec, ResourceVersion: 42}
	one, err := providerDoc.get(row, nil)
	if err != nil {
		t.Fatal(err)
	}
	many, err := listDocuments(providerDoc, []gen.ListProvidersRow{gen.ListProvidersRow(row)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]*provider.Provider{want, want}, append(many, one)); diff != "" {
		t.Fatal(diff)
	}
	want.Meta.ResourceVersion = "stale"
	if _, err = providerDoc.encode(want); !errors.Is(err, meta.ErrStaleResourceVersion) {
		t.Fatalf("stale update: %v", err)
	}
	if item, err := providerDoc.get(documentRow{}, pgx.ErrNoRows); item != nil || err != nil {
		t.Fatalf("missing row = %v, %v", item, err)
	}
}

func TestDocumentRejectsBrokenRows(t *testing.T) {
	for _, row := range []gen.Host{{Metadata: []byte("{")}, {Spec: []byte("{")}} {
		if _, err := listDocuments(hostDoc, []gen.Host{row}, nil); err == nil {
			t.Fatal("accepted malformed row")
		}
	}
}
