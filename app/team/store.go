// Teams are stored by the auth module's directory store; this adapts its rows to the relay's Team.

package team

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
	directoryview.Store[directory.Team, Team]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.Checked(authpg.New(db).Teams, "team", FromDirectory, func(r *directory.Team) string { return r.Meta.Name })}
}

// Upsert expects Meta.ID set by the caller.
func (s *Store) Upsert(ctx context.Context, t *Team) error {
	r, err := t.ToDirectory()
	if err != nil {
		return fmt.Errorf("team.Upsert: %w", err)
	}
	return meta.FromDirectoryError(s.Directory().Upsert(ctx, r))
}
