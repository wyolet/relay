package control

import (
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/meta"
)

// nameOwner rewrites an owner reference from the stored id to the slug the
// manifest names it by, so a bundle in git reads as slugs, not UUIDs.
func (e *exporter) nameOwner(m *manifest.WireMeta) {
	if m == nil || !ids.Valid(m.Owner.Name) {
		return
	}
	var (
		name string
		ok   bool
	)
	switch m.Owner.Kind {
	case meta.OwnerTeam:
		name, ok = e.rev.TeamName(m.Owner.Name)
	case meta.OwnerProject:
		name, ok = e.rev.ProjectName(m.Owner.Name)
	case meta.OwnerUser:
		name, ok = e.rev.Username(m.Owner.Name)
	case meta.OwnerHost:
		name, ok = e.rev.HostName(m.Owner.Name)
	}
	if ok {
		m.Owner.Name = name
	}
}
