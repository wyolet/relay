// Role bindings are stored by the auth module's directory store. Subjects live in the role_binding_subjects junction, where a subject with an id also fills the matching FK column so deleting a user or service account drops it from every binding.

package rolebinding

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
	directoryview.Store[directory.RoleBinding, RoleBinding]
}

func NewStore(db storage.DB) *Store {
	return &Store{directoryview.New(authpg.New(db).RoleBindings, "rolebinding", FromDirectory)}
}

// Upsert re-derives Owner from Spec.Scope.
func (s *Store) Upsert(ctx context.Context, b *RoleBinding) error {
	b.StampOwner()
	if err := s.Directory().Upsert(ctx, b.ToDirectory()); err != nil {
		return fmt.Errorf("rolebinding.Upsert: %w", meta.FromDirectoryError(err))
	}
	return nil
}
