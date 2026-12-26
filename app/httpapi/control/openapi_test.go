package control

import (
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/wyolet/relay/app/httpapi/openapitest"
)

// The UI's client is generated from this document, so it must describe every operation and field, carry the policy model, sharing and refusal surface the UI reads, and not offer fields the policy model retired.
func TestControlOpenAPI(t *testing.T) {
	doc := controlDoc(t)
	paths, _ := doc["paths"].(map[string]any)

	t.Run("every operation and field is documented", func(t *testing.T) {
		for _, p := range openapitest.Problems(doc) {
			t.Error(p)
		}
	})

	t.Run("retired fields are gone", func(t *testing.T) {
		for _, name := range []string{"hostKeyIds", "rlBindings", "keySelection", "defaultPolicy", "allowMissingPolicy", "priority"} {
			if at := openapitest.PropertyPaths(doc, name); len(at) > 0 {
				t.Errorf("retired field %q appears at %v", name, at)
			}
		}
		// Names that survive elsewhere with another meaning, but not on these schemas.
		for schema, fields := range map[string][]string{
			"PolicySpec":         {"rateLimitId", "modelIds", "policyId", "credentialIds", "budgetIds", "includeDeprecated", "payloadLoggingEnabled"},
			"HostKeySpec":        {"policyId"},
			"KeySpec":            {"policyId"},
			"ServiceAccountSpec": {"policyId"},
			"HostSpec":           {"policies", "policyIds"},
			"TeamSpec":           {"budget", "budgetId", "budgetIds"},
			"ProjectSpec":        {"budget", "budgetId", "budgetIds"},
			"Event":              {"session_parent_id", "session_title", "session_metadata", "running_calls"},
		} {
			props := schemaProps(t, doc, schema)
			for _, f := range fields {
				if _, ok := props[f]; ok {
					t.Errorf("%s still has retired field %q", schema, f)
				}
			}
		}
	})

	t.Run("schemas carry the fields the UI reads", func(t *testing.T) {
		for schema, fields := range map[string][]string{
			"PolicySpec":             {"models", "poolIds", "rateLimits", "budgets"},
			"PolicyRateLimitLink":    {"rateLimitId", "models", "shared"},
			"PolicyBudgetLink":       {"budgetId", "shared"},
			"HostKeySpec":            {"hostId", "accountId"},
			"HostKeyView":            {"readOnly", "prefix"},
			"KeySpec":                {"principal", "accountId"},
			"AccountSpec":            {"kind", "holder", "hostId", "orgId", "groupedByRelay", "policyId", "payloadLogging", "closed", "sourceAccountId", "sharedBy"},
			"AccountShare":           {"sharedAccount", "receiver", "usage"},
			"ShareUsage":             {"requests", "costNanos", "unpriced"},
			"AccountShareParty":      {"kind", "id", "name"},
			"AccountReceiver":        {"kind", "id"},
			"PoolSpec":               {"hostId", "accountIds", "credentialIds", "selection"},
			"BudgetSpec":             {"amountUsd", "period", "mode"},
			"Event":                  {"lane_account_id", "via_account_id", "session_id", "response_id", "last_message_id", "seq", "request_shape"},
			"Session":                {"account_id", "id", "parent_id", "title", "metadata", "first_seen", "last_seen", "requests", "error_count", "tokens", "cache_hit_share", "cost_nanos", "unpriced", "models"},
			"sessionWithTurns":       {"account_id", "id", "requests", "running_calls", "turns", "next_cursor"},
			"RunningCall":            {"call_id", "status", "running_seconds", "silent_seconds"},
			"sessionTurn":            {"request_id", "ts", "status", "model", "response_id", "last_message_id", "seq", "content", "shape", "messages", "reply", "reply_incomplete"},
			"conflictBody":           {"blockers"},
			"deletePlanConflictBody": {"error", "plan"},
			"DeletePlan":             {"target", "deletes", "deletesHidden", "changes", "changesHidden", "blocks", "blocksHidden", "implicit", "fingerprint"},
			"DeletePlanDelete":       {"kind", "id", "name", "via", "otherScope"},
			"DeletePlanChange":       {"kind", "id", "name", "field", "change"},
			"DeletePlanBlock":        {"kind", "id", "name", "field", "reason", "target"},
			"Policy":                 {"editable", "editBlockedBy"},
			"PolicyEditBlockers":     {"accounts", "hidden"},
			"policyInUseBody":        {"error", "blockedBy"},
		} {
			props := schemaProps(t, doc, schema)
			for _, f := range fields {
				if _, ok := props[f]; !ok {
					t.Errorf("%s lacks %q", schema, f)
				}
			}
		}
	})

	t.Run("closed sets are enums", func(t *testing.T) {
		for _, tc := range []struct {
			schema, prop string
			want         []string
		}{
			{"AccountSpec", "kind", []string{"team", "project", "personal", "member", "service", "provider"}},
			{"Event", "refusal", []string{"model_not_allowed", "host_not_reachable", "no_capacity"}},
			{"APIErrorBody", "refusal", []string{"model_not_allowed", "host_not_reachable", "no_capacity"}},
			{"sessionTurn", "content", []string{"available", "not_captured", "truncated", "unreadable", "no_access", "unsupported"}},
			{"BudgetSpec", "period", []string{"day", "week", "month"}},
			{"BudgetSpec", "mode", []string{"hard", "alert"}},
			{"DeletePlanBlock", "reason", []string{"uses_policy", "links_budget", "links_rate_limit", "names_secret", "required_reference", "last_entry", "not_permitted"}},
			{"DeletePlanChange", "change", []string{"drops_entry", "clears_field", "moves_account"}},
			{"ReachedByHop", "kind", []string{"owner", "policy", "pool", "share", "everyCredential", "credential", "account", "budget", "rateLimit"}},
		} {
			if got := enumOf(t, doc, tc.schema, tc.prop); !slices.Equal(got, tc.want) {
				t.Errorf("%s.%s enum = %v, want %v", tc.schema, tc.prop, got, tc.want)
			}
		}
		for schema, prop := range map[string]string{"PoolSpec": "selection", "Owner": "kind"} {
			if len(enumOf(t, doc, schema, prop)) == 0 {
				t.Errorf("%s.%s declares no enum", schema, prop)
			}
		}
	})

	t.Run("policy model routes", func(t *testing.T) {
		want := []string{"/accounts/{ref}/policy", "/policies/{ref}/models", "/hosts/{ref}/policies", "/accounts/{ref}/keys", "/pools/{ref}/keys"}
		for _, kind := range []string{"accounts", "pools", "budgets"} {
			for _, p := range []string{"", "/{ref}", "/by-id/{id}", "/by-id/{id}/references", "/by-id/{id}/detach", "/by-id/{id}/delete-plan"} {
				want = append(want, "/"+kind+p)
			}
		}
		for _, kind := range []string{"host-keys", "accounts", "pools", "policies", "budgets", "rate-limits"} {
			want = append(want, "/"+kind+"/{ref}/reached-by")
		}
		for _, p := range want {
			if _, ok := paths[p]; !ok {
				t.Errorf("no path %s", p)
			}
		}
		for _, p := range []string{"/policy-bindings", "/policy-bindings/{ref}", "/policy-bindings/by-id/{id}"} {
			if _, ok := paths[p]; ok {
				t.Errorf("path %s is still served: an account names its policy", p)
			}
		}
	})

	// Deletes answer 200 with what they detached, or 409 with what blocks them; the account pages read named schemas.
	t.Run("answers are named schemas", func(t *testing.T) {
		for _, tc := range []struct{ path, method, code, schema string }{
			{"/pools/by-id/{id}", "delete", "200", "deleteDetachedBody"},
			{"/pools/by-id/{id}", "delete", "409", "conflictBody"},
			{"/projects/by-id/{id}/delete-plan", "get", "200", "DeletePlan"},
			{"/projects/by-id/{id}/delete-plan", "post", "200", "DeletePlan"},
			{"/projects/by-id/{id}/delete-plan", "post", "409", "deletePlanConflictBody"},
			{"/keys/by-id/{id}/delete-plan", "get", "200", "DeletePlan"},
			{"/accounts/{ref}/shares", "post", "201", "Account"},
			{"/accounts/{ref}/shares", "get", "200", "AccountShares"},
			{"/accounts/{ref}/policy", "put", "200", "Account"},
			{"/policies/{ref}/duplicate", "post", "201", "Policy"},
			{"/policies/by-id/{id}", "put", "403", "policyInUseBody"},
			{"/rate-limits/by-id/{id}", "put", "403", "policyInUseBody"},
			{"/budgets/by-id/{id}", "put", "403", "policyInUseBody"},
		} {
			if ref := responseRef(operation(t, doc, tc.path, tc.method), tc.code); ref != "#/components/schemas/"+tc.schema {
				t.Errorf("%s %s %s answers %q, want %s", tc.method, tc.path, tc.code, ref, tc.schema)
			}
		}
	})

	// Create derives an omitted name, so its body is a named schema of its own; update and the answers keep the kind's schema, where name is required.
	t.Run("create bodies are named schemas", func(t *testing.T) {
		for _, tc := range []struct{ base, kind string }{{"/providers", "Provider"}, {"/host-keys", "HostKey"}, {"/rate-limits", "RateLimit"}} {
			if ref := bodyRef(operation(t, doc, tc.base, "post")); ref != "#/components/schemas/"+tc.kind+"Create" {
				t.Errorf("POST %s takes %q, want %sCreate", tc.base, ref, tc.kind)
			}
			if ref := responseRef(operation(t, doc, tc.base, "post"), "201"); ref != "#/components/schemas/"+tc.kind {
				t.Errorf("POST %s answers %q, want %s", tc.base, ref, tc.kind)
			}
			if ref := bodyRef(operation(t, doc, tc.base+"/by-id/{id}", "put")); ref != "#/components/schemas/"+tc.kind {
				t.Errorf("PUT %s/by-id/{id} takes %q, want %s", tc.base, ref, tc.kind)
			}
		}
		comps, _ := doc["components"].(map[string]any)
		schemas, _ := comps["schemas"].(map[string]any)
		for name, wantName := range map[string]bool{"Metadata": true, "MetadataCreate": false} {
			s, _ := schemas[name].(map[string]any)
			required, _ := s["required"].([]any)
			if slices.Contains(required, any("name")) != wantName {
				t.Errorf("%s requires name: %v, want %v", name, !wantName, wantName)
			}
		}
	})

	t.Run("usage and logs filter on lane, share, refusal and session", func(t *testing.T) {
		for _, path := range []string{"/usage/events", "/usage/summary", "/usage/timeseries", "/usage/facets", "/logs"} {
			params, _ := operation(t, doc, path, "get")["parameters"].([]any)
			var names []string
			for _, p := range params {
				name, _ := p.(map[string]any)["name"].(string)
				names = append(names, name)
			}
			for _, name := range []string{"refusal", "lane_account_id", "via_account_id", "session_id", "parent_id"} {
				if !slices.Contains(names, name) {
					t.Errorf("GET %s does not filter on %s", path, name)
				}
			}
		}
	})

	t.Run("a disabled service account's keys answer 401", func(t *testing.T) {
		p, _ := schemaProps(t, doc, "ServiceAccountSpec")["enabled"].(map[string]any)
		if desc, _ := p["description"].(string); !strings.Contains(desc, "401") || strings.Contains(desc, "403") {
			t.Errorf("ServiceAccountSpec.enabled: %q, want the 401 its keys answer", desc)
		}
	})
}

func controlDoc(t *testing.T) map[string]any {
	t.Helper()
	api := Mount(chi.NewRouter(), mountDeps(t))
	doc, err := openapitest.Decode(api.OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func schemaProps(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	comps, _ := doc["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	s, ok := schemas[name].(map[string]any)
	if !ok {
		t.Fatalf("no schema %s", name)
	}
	props, _ := s["properties"].(map[string]any)
	return props
}

func enumOf(t *testing.T, doc map[string]any, schema, prop string) []string {
	t.Helper()
	p, _ := schemaProps(t, doc, schema)[prop].(map[string]any)
	vals, _ := p["enum"].([]any)
	var out []string
	for _, v := range vals {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func operation(t *testing.T, doc map[string]any, path, method string) map[string]any {
	t.Helper()
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths[path].(map[string]any)
	op, ok := item[method].(map[string]any)
	if !ok {
		t.Fatalf("no %s %s", method, path)
	}
	return op
}

func bodyRef(op map[string]any) string {
	b, _ := op["requestBody"].(map[string]any)
	c, _ := b["content"].(map[string]any)
	j, _ := c["application/json"].(map[string]any)
	s, _ := j["schema"].(map[string]any)
	ref, _ := s["$ref"].(string)
	return ref
}

func responseRef(op map[string]any, code string) string {
	r, _ := op["responses"].(map[string]any)[code].(map[string]any)
	c, _ := r["content"].(map[string]any)
	j, _ := c["application/json"].(map[string]any)
	s, _ := j["schema"].(map[string]any)
	ref, _ := s["$ref"].(string)
	return ref
}
