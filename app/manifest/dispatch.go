package manifest

import (
	"errors"

	"gopkg.in/yaml.v3"

	authmanifest "github.com/wyolet/relay/auth/manifest"
	catalogmanifest "github.com/wyolet/relay/pkg/catalogkind/manifest"
)

type decoded[S any] struct {
	APIVersion string
	Kind       string
	Metadata   WireMeta
	Spec       S
}

func registerSpec[S any](p *catalogmanifest.Parser, kind string, wrap func(decoded[S]) Document) {
	p.Register(kind, catalogmanifest.KindDecoder{
		RemovedFields: removedFields[kind],
		ReshapedHint:  reshapedHints[kind],
		Decode: func(env *catalogmanifest.Envelope) (catalogmanifest.Document, error) {
			var spec S
			if err := env.Spec.Decode(&spec); err != nil {
				return catalogmanifest.Document{}, err
			}
			return toParsed(wrap(decoded[S]{
				APIVersion: env.APIVersion, Kind: env.Kind, Metadata: env.Metadata, Spec: spec,
			})), nil
		},
	})
}

func newRelayParser() *catalogmanifest.Parser {
	p := catalogmanifest.NewParser()
	p.Intercept(interceptAuthAndForeign)
	registerSpec(p, "HostKey", func(d decoded[HostKeySpec]) Document {
		return Document{HostKey: new(HostKeyDTO(d))}
	})
	registerSpec(p, "Account", func(d decoded[AccountSpec]) Document {
		return Document{Account: new(AccountDTO(d))}
	})
	registerSpec(p, "Pool", func(d decoded[PoolSpec]) Document {
		return Document{Pool: new(PoolDTO(d))}
	})
	registerSpec(p, "Budget", func(d decoded[BudgetSpec]) Document {
		return Document{Budget: new(BudgetDTO(d))}
	})
	registerSpec(p, "Key", func(d decoded[KeySpec]) Document {
		return Document{Key: new(KeyDTO(d))}
	})
	p.Register("PolicyBinding", catalogmanifest.KindDecoder{
		Decode: func(env *catalogmanifest.Envelope) (catalogmanifest.Document, error) {
			return catalogmanifest.Document{}, errors.New("the kind is gone: name the policy in spec.policy of each Account it bound")
		},
	})
	registerSpec(p, "Overlay", func(d decoded[OverlaySpec]) Document {
		return Document{Overlay: new(OverlayDTO(d))}
	})
	// Spec stays a raw node — its shape is per-section and is validated
	// when the settings store decodes it against the named section.
	p.Register("Setting", catalogmanifest.KindDecoder{Decode: func(env *catalogmanifest.Envelope) (catalogmanifest.Document, error) {
		return toParsed(Document{Setting: &SettingDTO{APIVersion: env.APIVersion, Kind: env.Kind, Metadata: env.Metadata, Spec: env.Spec}}), nil
	}})

	// Relay's apiVersion accepts metadata.owner and ignores stray fields on auth kinds.
	registerSpec(p, authmanifest.KindTeam, func(d decoded[TeamSpec]) Document {
		return Document{Team: new(TeamDTO(d))}
	})
	registerSpec(p, authmanifest.KindProject, func(d decoded[ProjectSpec]) Document {
		return Document{Project: new(ProjectDTO(d))}
	})
	registerSpec(p, authmanifest.KindServiceAccount, func(d decoded[ServiceAccountSpec]) Document {
		return Document{ServiceAccount: new(ServiceAccountDTO(d))}
	})
	registerSpec(p, authmanifest.KindGroup, func(d decoded[GroupSpec]) Document {
		return Document{Group: new(GroupDTO(d))}
	})
	registerSpec(p, authmanifest.KindRole, func(d decoded[RoleSpec]) Document {
		return Document{Role: new(RoleDTO(d))}
	})
	registerSpec(p, authmanifest.KindRoleBinding, func(d decoded[RoleBindingSpec]) Document {
		return Document{RoleBinding: new(RoleBindingDTO(d))}
	})
	return p
}

func interceptAuthAndForeign(index int, env *catalogmanifest.Envelope, node *yaml.Node) (catalogmanifest.Document, bool, error) {
	if env.APIVersion == authmanifest.APIVersion && authmanifest.IsKind(env.Kind) {
		d, err := AuthManifests.Decode(index, node)
		if err != nil {
			return catalogmanifest.Document{}, true, err
		}
		doc, err := fromAuthDoc(&d)
		if err != nil {
			return catalogmanifest.Document{}, true, &authmanifest.Error{Doc: index, Kind: d.Kind, Name: d.Metadata.Name, Err: err}
		}
		return toParsed(doc), true, nil
	}
	// Only User belongs to the identity loader. Passing other unknown kinds
	// through here would silently skip misspelled kinds during seeding.
	if env.Kind == authmanifest.KindUser {
		return catalogmanifest.Document{Foreign: env.Kind}, true, nil
	}
	return catalogmanifest.Document{}, false, nil
}
