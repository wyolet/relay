package catalogvalidate

import (
	"fmt"

	"github.com/wyolet/relay/app/manifest"
)

// checkAccountPolicies validates the policy each Account names in spec.policy:
//   - it exists
//   - it is usable from the account's owner scope
func checkAccountPolicies(g *graph) []Issue {
	var out []Issue
	for _, a := range g.Accounts {
		if a.Spec.Policy == "" {
			continue
		}
		src := Ref{Kind: "Account", Name: a.Metadata.Name}
		p, ok := g.Policies[a.Spec.Policy]
		if !ok {
			out = append(out, refMissing(src, "spec.policy", "Policy", a.Spec.Policy))
			continue
		}
		scope := string(a.Metadata.Owner.Kind)
		if scope == "" {
			scope = "organization"
		}
		out = append(out, checkPolicyUsable(g, src, p, scope, ownerName(a.Metadata.Owner.Name, a.Metadata.Owner.ID))...)
	}
	return out
}

// checkPolicyUsable mirrors the control-plane rule: an account uses a policy
// of its own scope, an ancestor of it, the organization, or a host (a tier
// preset). A personal policy governs its owner's own accounts or a team's or
// project's, where the server checks the owner may update accounts; an
// ownerless user row is the operator's shared row and stays usable.
func checkPolicyUsable(g *graph, src Ref, p *manifest.PolicyDTO, scope, scopeName string) []Issue {
	field := Ref{Kind: src.Kind, Name: src.Name, Field: "spec.policy"}
	target := Ref{Kind: "Policy", Name: p.Metadata.Name}
	owner := p.Metadata.Owner
	name := ownerName(owner.Name, owner.ID)
	refuse := func(msg string) []Issue {
		return []Issue{{Severity: SeverityError, Kind: KindInvariant, Source: field, Target: target, Message: msg}}
	}
	switch owner.Kind {
	case "project":
		if scope != "project" || name != scopeName {
			return refuse(fmt.Sprintf("policy %q belongs to project %q, outside this account's %s scope", p.Metadata.Name, name, scope))
		}
	case "team":
		inTeam := scope == "team" && scopeName == name
		if pr, ok := g.Projects[scopeName]; scope == "project" && ok && pr.Spec.Team == name {
			inTeam = true
		}
		if !inTeam {
			return refuse(fmt.Sprintf("policy %q belongs to team %q, outside this account's %s scope", p.Metadata.Name, name, scope))
		}
	case "user":
		switch {
		case name == "", scope == "team", scope == "project":
		case scope == "user" && scopeName == name:
		default:
			return refuse(fmt.Sprintf("policy %q is personal: it governs its owner's own accounts, or a team's or project's", p.Metadata.Name))
		}
	}
	return nil
}
