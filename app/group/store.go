// Groups are stored by the auth module's directory store, which keeps Spec.MemberIDs in the group_members junction so the FK to users drops a deleted user's memberships.

package group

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
	directoryview.Store[directory.Group, Group]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.New(authpg.New(db).Groups, "group", FromDirectory)}
}

func (s *Store) Upsert(ctx context.Context, g *Group) error {
	if err := s.Directory().Upsert(ctx, g.ToDirectory()); err != nil {
		return fmt.Errorf("group.Upsert: %w", meta.FromDirectoryError(err))
	}
	return nil
}
