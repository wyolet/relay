// Service accounts are stored by the auth module's directory store; project_id, team_id and user_id are real columns there, so deleting a Project or a User drops its accounts (FK cascade) and deleting a Team that owns one is refused (FK restrict) without parsing JSONB.

package serviceaccount

import (
	"context"
	"fmt"

	"github.com/wyolet/relay/app/internal/directoryview"
	"github.com/wyolet/relay/auth/directory"
	authpg "github.com/wyolet/relay/auth/store/postgres"
	"github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

type Store struct {
	directoryview.Store[directory.ServiceAccount, ServiceAccount]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.Checked(authpg.New(db).ServiceAccounts, "serviceaccount", FromDirectory, func(r *directory.ServiceAccount) string { return r.Meta.Name })}
}

// Upsert expects Meta.ID set by the caller and fills the spec field that mirrors the owner.
func (s *Store) Upsert(ctx context.Context, sa *ServiceAccount) error {
	sa.StampOwner()
	r, err := sa.ToDirectory()
	if err != nil {
		return fmt.Errorf("serviceaccount.Upsert: %w", err)
	}
	return meta.FromDirectoryError(s.Directory().Upsert(ctx, r))
}
