// Projects are stored by the auth module's directory store; team_id is a real column there (FK cascade), so deleting a Team drops its Projects without parsing JSONB.

package project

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
	directoryview.Store[directory.Project, Project]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.Checked(authpg.New(db).Projects, "project", FromDirectory, func(r *directory.Project) string { return r.Meta.Name })}
}

// Upsert expects Meta.ID set by the caller and re-derives Owner from TeamID.
func (s *Store) Upsert(ctx context.Context, p *Project) error {
	p.StampOwner()
	r, err := p.ToDirectory()
	if err != nil {
		return fmt.Errorf("project.Upsert: %w", err)
	}
	return meta.FromDirectoryError(s.Directory().Upsert(ctx, r))
}
