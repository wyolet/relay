// Roles are stored by the auth module's directory store; the rules live in the spec JSONB and a Role has no relational columns of its own.

package role

import (
	"context"

	"github.com/wyolet/relay/app/internal/directoryview"
	"github.com/wyolet/relay/auth/directory"
	authpg "github.com/wyolet/relay/auth/store/postgres"
	"github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/meta"
)

type Store struct {
	directoryview.Store[directory.Role, Role]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.New(authpg.New(db).Roles, "role", FromDirectory)}
}

// Upsert expects Meta.ID set by the caller.
func (s *Store) Upsert(ctx context.Context, r *Role) error {
	return meta.FromDirectoryError(s.Directory().Upsert(ctx, r.ToDirectory()))
}
