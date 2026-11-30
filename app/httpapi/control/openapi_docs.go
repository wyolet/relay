package control

import (
	"net/http"
	"reflect"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
)

// The 409 answers of the generic CRUD operations, by operation.
const (
	createConflicts = "A conflict with stored rows: managed_by_source (a provisioning source owns the row), or account_shared (a host key naming a shared account, which holds no keys: add it to the real account)."
	updateConflicts = "stale_resource_version (metadata.resourceVersion no longer matches; reload and reapply), resource_in_use (an owner move would strand referencing rows; blockers lists them), managed_by_source, or account_shared."
	deleteConflicts = "Without plan, resource_in_use: other rows still reference the target; blockers lists them, and groups marked detachable can be released with POST …/detach (for a provider account, the accounts shared from it, which detach deletes). With plan, resource_in_use: the plan has blocks; delete_plan_changed: the plan is no longer the one the fingerprint names; either way plan is the plan as it is now and nothing was deleted, and conflict: another change touched the same rows, read the plan again. Also managed_by_source for a row a provisioning source owns, and account_managed for a team, project, personal, service or open member account, which goes with its own row."
)

// controlTags describes each tag the control operations use, one per kind or area.
var controlTags = []*huma.Tag{
	{Name: "accounts", Description: "Accounts: what policies bind to and usage is charged to. Relay keeps a team's and a project's own account, a personal account per user, an account per service account and a member account per team or project membership; those are made and removed with their rows, and closed when the membership ends. A provider account is one organization at one host: its host keys share its upstream limits, and a tier policy bound to it caps them. A host key joins its owner's default provider account at its host unless it names one. A provider account can be shared with a user, team, project or service account (POST /accounts/{ref}/shares): the receiver gets an account of its own, spec.sourceAccountId naming the real one, that holds no keys and never shows a secret; its requests use the real account's keys and tier, usage rows keep account_id on the real account and add via_account_id."},
	{Name: "audit", Description: "The admin audit log."},
	{Name: "auth", Description: "Sign-in, sessions, inference tokens and access review."},
	{Name: "budgets", Description: "Budgets: recurring USD spend caps over a calendar period. A policy links budgets; every request under it must fit each one."},
	{Name: "catalog", Description: "Read views over the model catalog for pickers and model-reference resolution."},
	{Name: "debug", Description: "Operator diagnostics."},
	{Name: "groups", Description: "Groups of users, local or provisioned by SCIM. Role bindings can name a group; a group holds no account, so it takes no policy."},
	{Name: "host-bindings", Description: "Host bindings: which host serves which model, over which wire shape, at what price. One per (model, host) pair."},
	{Name: "host-keys", Description: "Host keys: credentials relay uses to call a host. Each belongs to an account at its host; pools and policies link keys by id."},
	{Name: "hosts", Description: "Hosts: serving endpoints (a provider's API, a cloud, a self-hosted server). Host-owned policies are the host's tier presets."},
	{Name: "keys", Description: "Relay keys: bearer credentials callers send to the inference API. A key acts as its principal (a service account or a user) and runs in one of the principal's accounts, its default lane: the policies bound to that account and to the project and team accounts above it govern it."},
	{Name: "logs", Description: "Per-request log records with captured bodies."},
	{Name: "models", Description: "Models in the catalog, with their snapshots, capabilities and aliases."},
	{Name: "policies", Description: "Policies: reusable rule sets. A policy names the models it allows and links pools, rate limits and budgets, each counted once for the account naming it (shared) or once per account under it; an account names it in spec.policyId. Every account a request climbs (team, project, the lane, and each candidate key's provider account) may have one policy, and each only narrows. An update reaches every account the policy is applied to, so it needs the right to set each one's policy; POST /policies/{ref}/duplicate copies a policy to edit instead."},
	{Name: "pools", Description: "Pools: ordered sets of host keys at one host, with a selection algorithm. Policies draw keys from pools, tried in order; nothing in a pool is reserved for one policy."},
	{Name: "pricings", Description: "Pricing sheets: a host's rates for a set of models."},
	{Name: "projects", Description: "Projects inside a team; the service accounts a project owns and their keys live here."},
	{Name: "providers", Description: "Providers: the vendors whose models the catalog lists."},
	{Name: "rate-limits", Description: "Rate limits: rule sets a policy links. Each rule counts one meter over a window."},
	{Name: "role-bindings", Description: "Role bindings: grant a role to users, groups or service accounts at a scope."},
	{Name: "roles", Description: "Roles: named sets of rules over control-API kinds and verbs."},
	{Name: "scim", Description: "SCIM provisioning clients."},
	{Name: "secret-keys", Description: "The data keys stored secrets are sealed under."},
	{Name: "service-accounts", Description: "Service accounts: non-human principals holding relay keys, owned by a project, by a team with no project in between, or by a user as their personal bot (metadata.owner). A create that names only spec.projectId is owned by that project; a user creates one for themselves, the admin token for any user. A user's service account climbs the user's personal account, is closed while the user's personal accounts are off, and goes with the user. The owner is fixed at create."},
	{Name: "settings", Description: "Typed, hot-reloaded settings sections."},
	{Name: "system", Description: "Health, version, license, manifests and operator actions."},
	{Name: "teams", Description: "Teams: the top tenancy scope, holding projects."},
	{Name: "usage", Description: "Usage events and aggregates."},
	{Name: "users", Description: "User accounts."},
}

// schemaOf registers v's type and returns a reference to its schema.
func schemaOf(api huma.API, v any) *huma.Schema {
	return api.OpenAPI().Components.Schemas.Schema(reflect.TypeOf(v), true, "")
}

// jsonResponse documents a JSON response whose body is v's type.
func jsonResponse(api huma.API, desc string, v any) *huma.Response {
	return &huma.Response{Description: desc, Content: map[string]*huma.MediaType{"application/json": {Schema: schemaOf(api, v)}}}
}

// oneOfResponse documents a JSON response whose body is one of the types of vs.
func oneOfResponse(api huma.API, desc string, vs ...any) *huma.Response {
	s := &huma.Schema{}
	for _, v := range vs {
		s.OneOf = append(s.OneOf, schemaOf(api, v))
	}
	return &huma.Response{Description: desc, Content: map[string]*huma.MediaType{"application/json": {Schema: s}}}
}

// conflictResponse documents a 409, whose body may carry blockers.
func conflictResponse(api huma.API, desc string) *huma.Response {
	return jsonResponse(api, desc, conflictBody{})
}

// errorDescriptions replaces huma's bare status texts on error responses.
var errorDescriptions = map[int]string{
	http.StatusBadRequest:          "The request breaks a rule the schema cannot express, such as a cross-row reference or an unknown filter parameter; error.message says which.",
	http.StatusUnauthorized:        "No valid session cookie or admin bearer token.",
	http.StatusForbidden:           "Authenticated, but a role, a governance setting or a scope rule does not allow it.",
	http.StatusNotFound:            "No such row, or one the caller may not see.",
	http.StatusConflict:            "The request conflicts with the stored state; error.code says how.",
	http.StatusUnprocessableEntity: "The request does not match the schema; error.details lists each failing field.",
	http.StatusTooManyRequests:     "Too many requests; retry after the Retry-After header.",
	http.StatusInternalServerError: "The server failed; error.message carries the cause.",
	http.StatusNotImplemented:      "This deployment has not wired the backend the operation needs.",
	http.StatusServiceUnavailable:  "A backend the operation needs is not configured or not reachable.",
}

// describeErrors gives every error response that still carries a bare status text a description of what it means on this API.
func describeErrors(api huma.API) {
	for _, item := range api.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Put, item.Post, item.Delete, item.Patch} {
			if op == nil {
				continue
			}
			for code, resp := range op.Responses {
				status, err := strconv.Atoi(code)
				if err != nil || resp.Description != http.StatusText(status) {
					continue
				}
				if d, ok := errorDescriptions[status]; ok {
					resp.Description = d
				}
			}
		}
	}
}

// describePolicyInUse documents the edit guard on the updates it runs on: their description says when it refuses, and their 403 carries the blocking accounts.
func describePolicyInUse(api huma.API) {
	for path, what := range map[string]string{
		"/policies/by-id/{id}":    "The update is refused with 403 policy_in_use while an account whose policy the caller may not set names the policy (the check PUT /accounts/{ref}/policy runs: update on the account); blockedBy lists those accounts. An admin is never refused. A policy no account names is not checked. POST /policies/{ref}/duplicate makes a copy to edit instead.",
		"/rate-limits/by-id/{id}": "The update is refused with 403 policy_in_use while a policy linking the rate limit is applied to an account whose policy the caller may not set, as an update of that policy would be; blockedBy lists those accounts.",
		"/budgets/by-id/{id}":     "The update is refused with 403 policy_in_use while a policy linking the budget is applied to an account whose policy the caller may not set, as an update of that policy would be; blockedBy lists those accounts.",
	} {
		item := api.OpenAPI().Paths[path]
		if item == nil || item.Put == nil {
			continue
		}
		item.Put.Description += " " + what
		item.Put.Responses["403"] = jsonResponse(api, "Authenticated, but a role, a governance setting or a scope rule does not allow it; with the code policy_in_use, the edit reaches accounts whose policy the caller may not set.", policyInUseBody{})
	}
}

const metadataDescription = "Identity and provenance: id, name, owner, labels."

// entityEnvelope documents the metadata and spec every kind carries, on every schema that holds both.
func entityEnvelope(api huma.API) {
	for _, s := range api.OpenAPI().Components.Schemas.Map() {
		md, spec := s.Properties["metadata"], s.Properties["spec"]
		if md == nil || spec == nil || md.Ref != "#/components/schemas/Metadata" {
			continue
		}
		if md.Description == "" {
			md.Description = metadataDescription
		}
		if spec.Description == "" {
			spec.Description = "The row's configuration."
		}
	}
}

// stringEnum projects a closed set onto huma's enum form.
func stringEnum[S ~string](set []S) []any {
	out := make([]any, len(set))
	for i, v := range set {
		out[i] = string(v)
	}
	return out
}

// documentDomainSchemas adds what the domain types carry no tags for: the rate-limit shape, closed sets kept as data, and types owned by the sdk and secret modules.
func documentDomainSchemas(api huma.API) {
	describe := func(schema, prop, desc string) {
		patchProp(api, schema, prop, func(s *huma.Schema) { s.Description = desc })
	}
	itemsEnum := func(schema, prop string, enum []any) {
		patchProp(api, schema, prop, func(s *huma.Schema) {
			if s.Items != nil {
				s.Items.Enum = enum
				s.Items.PrecomputeMessages()
			}
		})
	}

	describe("RateLimitSpec", "rules", "Rules a request must fit, each counted separately. An enabled rate limit needs at least one; no two may share meter, strategy and window.")
	describe("RateLimitSpec", "enabled", "False stops enforcing the rules. Omitted means true.")
	describe("RateLimitRule", "meter", "What the rule counts: requests, concurrent requests, all tokens, or one token kind.")
	describe("RateLimitRule", "amount", "How much of the meter the window allows.")
	describe("RateLimitRule", "strategy", "Counting algorithm. session-window starts its window at the first request and idles after it ends, as subscription quotas do.")
	patchProp(api, "RateLimitRule", "strategy", func(s *huma.Schema) {
		s.Enum = stringEnum([]ratelimit.Strategy{
			ratelimit.StrategyTokenBucket, ratelimit.StrategySlidingWindow, ratelimit.StrategyFixedWindow,
			ratelimit.StrategyLeakyBucket, ratelimit.StrategySessionWindow,
		})
		s.PrecomputeMessages()
	})
	itemsEnum("RoleRule", "kinds", stringEnum(role.Kinds))
	itemsEnum("RoleRule", "verbs", stringEnum(role.Verbs))

	describe("SecretRef", "kind", "Where the secret lives: env, stored, oauth, or an external backend (aws, gcp, azure, bitwarden, onepassword).")
	describe("SecretRef", "env", "Environment variable name, for kind env.")
	describe("SecretRef", "id", "Id of the stored secret, for kind stored or oauth.")
	describe("SecretRef", "path", "Backend-specific locator, for the external backends.")
	describe("SecretRef", "provider", "OAuth provider configuration that refreshes the credential, for kind oauth.")
	describe("UpstreamTiming", "start", "Microseconds from request start until the upstream call began.")
	describe("UpstreamTiming", "response_start", "Microseconds from request start until the first upstream byte.")
	describe("UpstreamTiming", "response_end", "Microseconds from request start until the upstream response ended.")
	describe("ReasoningTiming", "start", "Microseconds from request start until the first reasoning frame.")
	describe("ReasoningTiming", "end", "Microseconds from request start until the last reasoning frame.")
}
