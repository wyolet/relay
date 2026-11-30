//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"testing"

	storagemod "github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

// lastBindingSchema is the last schema with policy bindings; 49 moves each binding's policy onto its accounts.
const lastBindingSchema = 48

// policyBindingRow is a policy binding as a relay of schema 48 stored it.
type policyBindingRow struct {
	ID, Name, PolicyID string
	Owner              meta.Owner
	AccountIDs         []string
}

// downToBindings migrates dsn down to the last schema with policy bindings and writes rows there, for the tests of the migrations before it.
func downToBindings(t *testing.T, dsn string, rows ...policyBindingRow) {
	t.Helper()
	ctx := context.Background()
	if err := storagemod.MigrateTo(dsn, lastBindingSchema); err != nil {
		t.Fatalf("migrate down to %d: %v", lastBindingSchema, err)
	}
	conn := testPool(t, dsn)
	for _, b := range rows {
		md, err := json.Marshal(map[string]any{"owner": b.Owner})
		if err != nil {
			t.Fatal(err)
		}
		var project, team, user *string
		switch b.Owner.Kind {
		case meta.OwnerProject:
			project = &b.Owner.ID
		case meta.OwnerTeam:
			team = &b.Owner.ID
		case meta.OwnerUser:
			user = &b.Owner.ID
		}
		if _, err := conn.Exec(ctx, `INSERT INTO policy_bindings (id, name, project_id, team_id, user_id, policy_id, metadata, spec) VALUES ($1, $2, $3, $4, $5, $6, $7, '{}')`,
			b.ID, b.Name, project, team, user, b.PolicyID, md); err != nil {
			t.Fatalf("insert binding %s: %v", b.Name, err)
		}
		for i, a := range b.AccountIDs {
			if _, err := conn.Exec(ctx, `INSERT INTO policy_binding_accounts (binding_id, account_id, position) VALUES ($1, $2, $3)`, b.ID, a, i); err != nil {
				t.Fatalf("insert binding %s account %s: %v", b.Name, a, err)
			}
		}
	}
	conn.Close()
}
