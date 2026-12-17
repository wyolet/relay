// Export emits a bundle POST /apply accepts back unchanged. Catalog template
// rows are left out because they come from the catalog, not from a tenant's
// repo; the overlays on them are tenant-owned and included.

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/apply"
	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/budget"
	"github.com/wyolet/relay/app/group"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/manifest"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/serviceaccount"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/meta"
)

type exportInput struct {
	Kinds  string `query:"kinds"  doc:"Comma-separated API plurals to include. Default: every exportable kind."`
	Scope  string `query:"scope"  doc:"Restrict to a subtree: team:<id> or project:<id>."`
	Format string `query:"format" doc:"yaml (default) or json."`

	IncludeSystem bool `query:"includeSystem" doc:"Also include system-owned rows, and catalog rows an operator has edited (dirty)."`
}

type exportOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// exportOrder is the emit order: tenancy, then the rows that reference it,
// then the bindings that reference those, then the catalog overlays. A
// bundle replayed top to bottom never forward-references.
var exportOrder = []string{
	"teams", "projects", "groups", "roles", "rate-limits", "budgets",
	"accounts", "host-keys", "pools", "policies", "service-accounts", "keys",
	"role-bindings", "overlays",
}

func registerExport(api huma.API, d Deps, protect huma.Middlewares) {
	huma.Register(api, huma.Operation{
		OperationID: "export",
		Method:      http.MethodGet,
		Path:        "/export",
		Summary:     "Export the tenant-owned rows as a manifest bundle",
		Description: "Secrets never leave: host-key values are omitted, and a Key exports " +
			"only its hash, prefix, and expiry.",
		Tags:        []string{"system"},
		Middlewares: protect,
		Errors:      []int{400, 401, 403, 500},
	}, func(ctx context.Context, in *exportInput) (*exportOutput, error) {
		// No endpoint gate: every row is filtered by Visible, so a scoped
		// caller exports their own subtree and nothing else.
		if d.Stores == nil {
			return nil, huma.Error500InternalServerError("stores not wired")
		}
		e, err := newExporter(ctx, d, in)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		docs, err := e.documents(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		// A bundle is the caller's whole visible configuration in one read.
		audit.Record(ctx, "system.export", audit.Resource{Kind: "system", Name: "export"}, audit.StatusAllowed)

		out := &exportOutput{}
		if in.Format == "json" {
			payloads := make([]any, 0, len(docs))
			for _, doc := range docs {
				payloads = append(payloads, doc.Payload())
			}
			body, err := json.Marshal(struct {
				Documents []any `json:"documents"`
			}{payloads})
			if err != nil {
				return nil, huma.Error500InternalServerError(err.Error())
			}
			out.ContentType, out.Body = "application/json", body
			return out, nil
		}
		body, err := manifest.Render(docs, d.PublicURL)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out.ContentType, out.Body = "application/yaml", body
		return out, nil
	})
}

type exporter struct {
	d     Deps
	rows  *apply.Rows
	rev   manifest.ReverseResolver
	kinds map[string]bool

	includeSystem bool

	// scoped narrows the export to one subtree; the id sets are the teams
	// and projects that subtree covers.
	scoped   bool
	teamIDs  map[string]bool
	projects map[string]bool
}

func newExporter(ctx context.Context, d Deps, in *exportInput) (*exporter, error) {
	if in.Format != "" && in.Format != "yaml" && in.Format != "json" {
		return nil, fmt.Errorf("format must be yaml or json")
	}
	rows, err := apply.Load(ctx, applyStores(d))
	if err != nil {
		return nil, err
	}
	return exportRows(d, rows, in)
}

func exportRows(d Deps, rows *apply.Rows, in *exportInput) (*exporter, error) {
	e := &exporter{d: d, rows: rows, rev: rows.ReverseResolver(), includeSystem: in.IncludeSystem}

	if in.Kinds != "" {
		e.kinds = map[string]bool{}
		for _, k := range strings.Split(in.Kinds, ",") {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if !slices.Contains(exportOrder, k) {
				return nil, fmt.Errorf("kind %q is not exportable", k)
			}
			e.kinds[k] = true
		}
	}

	if in.Scope != "" {
		kind, id, ok := strings.Cut(in.Scope, ":")
		if !ok || id == "" {
			return nil, fmt.Errorf("scope must be team:<id> or project:<id>")
		}
		e.scoped = true
		e.teamIDs, e.projects = map[string]bool{}, map[string]bool{}
		switch kind {
		case "team":
			e.teamIDs[id] = true
			for _, p := range rows.Projects {
				if p.Spec.TeamID == id {
					e.projects[p.Meta.ID] = true
				}
			}
		case "project":
			e.projects[id] = true
		default:
			return nil, fmt.Errorf("scope must be team:<id> or project:<id>")
		}
	}
	return e, nil
}

// tenantOwnedKinds are authored by tenants whatever their owner says; see
// app/apply's prunable, which draws the same line for the delete side.
var tenantOwnedKinds = map[string]bool{
	"team": true, "group": true, "role": true, "role-binding": true,
}

// wanted reports whether a row belongs in the bundle: an exportable
// provenance, inside the requested scope, and visible to the caller.
func (e *exporter) wanted(ctx context.Context, singular string, m *meta.Metadata) bool {
	// Teams, groups, roles and role bindings are the organization's by rule, so
	// the kind, not provenance, decides membership. The scope filter still
	// applies: a global row only survives an unscoped export.
	switch {
	case singular == "role" && role.IsBuiltin(m.Name):
		return false // relay's own rows, seeded on every deployment
	case tenantOwnedKinds[singular]:
	default:
		switch m.Owner.Kind {
		case meta.OwnerUser, meta.OwnerTeam, meta.OwnerProject, meta.OwnerOrganization:
		case meta.OwnerSystem:
			// The catalog's rows are host- or provider-owned, so a system-owned
			// one was written on this deployment and only it can back it up.
			if !e.includeSystem {
				return false
			}
		default:
			// A catalog row is backed up only once an operator has edited it.
			if !e.includeSystem || !m.Dirty {
				return false
			}
		}
	}
	if e.scoped {
		switch {
		case singular == "team":
			if !e.teamIDs[m.ID] {
				return false
			}
		case singular == "project":
			if !e.projects[m.ID] {
				return false
			}
		case m.Owner.Kind == meta.OwnerTeam && e.teamIDs[m.Owner.ID]:
		case m.Owner.Kind == meta.OwnerProject && e.projects[m.Owner.ID]:
		default:
			return false
		}
	}
	return visibleTo(ctx, e.d.Authz, singular, m.ID, m.Owner)
}

func (e *exporter) documents(ctx context.Context) ([]manifest.Document, error) {
	var docs []manifest.Document
	for _, plural := range exportOrder {
		if e.kinds != nil && !e.kinds[plural] {
			continue
		}
		switch plural {
		case "teams":
			docs = appendKind(ctx, e, docs, "team", e.rows.Teams, teamResource.metaOf, func(row *team.Team) manifest.Document {
				return manifest.Document{Team: new(manifest.FromTeam(row, e.rev))}
			})
		case "projects":
			docs = appendKind(ctx, e, docs, "project", e.rows.Projects, projectResource.metaOf, func(row *project.Project) manifest.Document {
				return manifest.Document{Project: new(manifest.FromProject(row, e.rev))}
			})
		case "groups":
			docs = appendKind(ctx, e, docs, "group", e.rows.Groups, groupResource.metaOf, func(row *group.Group) manifest.Document {
				return manifest.Document{Group: new(manifest.FromGroup(row, e.rev))}
			})
		case "roles":
			docs = appendKind(ctx, e, docs, "role", e.rows.Roles, roleResource.metaOf, func(row *role.Role) manifest.Document {
				return manifest.Document{Role: new(manifest.FromRole(row, e.rev))}
			})
		case "rate-limits":
			docs = appendKind(ctx, e, docs, "rate-limit", e.rows.RateLimits, rateLimitResource.metaOf, func(row *ratelimit.RateLimit) manifest.Document {
				return manifest.Document{RateLimit: new(manifest.FromRateLimit(row, e.rev))}
			})
		case "budgets":
			docs = appendKind(ctx, e, docs, "budget", e.rows.Budgets, budgetResource.metaOf, func(row *budget.Budget) manifest.Document {
				return manifest.Document{Budget: new(manifest.FromBudget(row, e.rev))}
			})
		case "accounts":
			// Caller accounts follow the tenancy rows they stand for, so a bundle carries a caller account only for the policy it names; keys still name caller accounts.
			exported := make([]*account.Account, 0, len(e.rows.Accounts))
			for _, a := range e.rows.Accounts {
				if a.IsProvider() || a.Spec.PolicyID != "" {
					exported = append(exported, a)
				}
			}
			docs = appendKind(ctx, e, docs, "account", exported, accountResource.metaOf, func(row *account.Account) manifest.Document {
				return manifest.Document{Account: new(manifest.FromAccount(row, e.rev))}
			})
		case "pools":
			docs = appendKind(ctx, e, docs, "pool", e.rows.Pools, poolResource.metaOf, func(row *pool.Pool) manifest.Document {
				return manifest.Document{Pool: new(manifest.FromPool(row, e.rev))}
			})
		case "policies":
			docs = appendKind(ctx, e, docs, "policy", e.rows.Policies, policyResource.metaOf, func(row *policy.Policy) manifest.Document {
				return manifest.Document{Policy: new(manifest.FromPolicy(row, e.rev))}
			})
		case "host-keys":
			docs = appendKind(ctx, e, docs, "host-key", e.rows.HostKeys, hostKeyResource.metaOf, func(row *hostkey.HostKey) manifest.Document {
				return manifest.Document{HostKey: new(manifest.FromHostKey(row, e.rev))}
			})
		case "service-accounts":
			docs = appendKind(ctx, e, docs, "service-account", e.rows.ServiceAccounts, serviceAccountResource.metaOf, func(row *serviceaccount.ServiceAccount) manifest.Document {
				return manifest.Document{ServiceAccount: new(manifest.FromServiceAccount(row, e.rev))}
			})
		case "keys":
			docs = appendKind(ctx, e, docs, "key", e.rows.Keys, keyResource.metaOf, func(row *key.Key) manifest.Document {
				return manifest.Document{Key: new(manifest.FromKey(row, e.rev))}
			})
		case "role-bindings":
			docs = appendKind(ctx, e, docs, "role-binding", e.rows.RoleBindings, roleBindingResource.metaOf, func(row *rolebinding.RoleBinding) manifest.Document {
				return manifest.Document{RoleBinding: new(manifest.FromRoleBinding(row, e.rev))}
			})
		case "overlays":
			// Overlays are keyed by their target row, not by a tenant, so a
			// scoped export leaves them out rather than guessing.
			if e.scoped {
				continue
			}
			var ovs []manifest.Document
			for _, o := range e.rows.Overlays {
				dto, err := manifest.FromOverlay(o, e.rev)
				if err != nil {
					return nil, err
				}
				ovs = append(ovs, manifest.Document{Overlay: &dto})
			}
			sort.Slice(ovs, func(i, j int) bool {
				return ovs[i].Overlay.Metadata.Name < ovs[j].Overlay.Metadata.Name
			})
			docs = append(docs, ovs...)
		}
	}
	return docs, nil
}

func appendKind[T any](
	ctx context.Context,
	e *exporter,
	docs []manifest.Document,
	singular string,
	rows []*T,
	metaOf func(*T) *meta.Metadata,
	doc func(*T) manifest.Document,
) []manifest.Document {
	kept := make([]*T, 0, len(rows))
	for _, r := range rows {
		if e.wanted(ctx, singular, metaOf(r)) {
			kept = append(kept, r)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return metaOf(kept[i]).Name < metaOf(kept[j]).Name })
	for _, r := range kept {
		d := doc(r)
		e.nameOwner(d.Meta())
		docs = append(docs, d)
	}
	return docs
}
