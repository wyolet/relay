package control

import (
	"context"
	"fmt"

	"github.com/wyolet/relay/app/internal/relationship"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
)

func policiesLinking(field relationship.PolicyField) referenceScan {
	return func(ctx context.Context, d Deps, id string) ([]referenceItem, error) {
		pols, err := d.Stores.Policy.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list policies: %w", err)
		}
		return policyReferences(pols, field, id), nil
	}
}

func policyReferences(pols []*policy.Policy, field relationship.PolicyField, id string) []referenceItem {
	var out []referenceItem
	for _, p := range pols {
		for linked := range field.IDs(p) {
			if linked == id {
				out = append(out, referenceItem{Kind: "policy", ID: p.Meta.ID, Name: p.Meta.Name, Via: string(field), owner: p.Meta.Owner})
				break
			}
		}
	}
	return out
}
