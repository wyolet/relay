// Package control is the admin-plane HTTP API: /auth/*, CRUD across the
// catalog and tenancy kinds, /version, /master-key/*, /secret-keys, /reload.
//
// Mount(r, deps) wires huma+chi onto an existing chi router and returns the
// huma.API. main.go constructs Deps and calls Mount.
package control

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/catalogprune"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/license"
	"github.com/wyolet/relay/app/limits"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/session"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/internal/identity"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/ratelimit"
	"github.com/wyolet/relay/pkg/engine"
)

// Deps is the typed dependency bundle for the admin plane.
type Deps struct {
	// HealthChecks are the backends /healthz pings, keyed by the name it reports them under. Empty reports ok with no backends.
	HealthChecks map[string]Pinger
	// MasterKeyConfigured reports whether RELAY_MASTER_KEY is set, so stored host keys can be encrypted.
	MasterKeyConfigured bool

	// Identity is the YAML-backed user store used by /auth/login.
	Identity *identity.Store

	// Users is the DB-backed user store. Login consults it before the YAML
	// fallback; the OIDC callback provisions into it. nil disables both
	// (YAML-only deployments).
	Users *user.Store

	// Sessions is the cookie-backed session manager. Login/Logout write to
	// it; the session middleware (installed by Mount) reads from it.
	Sessions *session.Manager

	// TokenSigner holds the inference-token signing key. nil (or an empty
	// signer) disables minting and revoke-by-token.
	TokenSigner *TokenSigner

	// TokenDenylist records a revoked token's jti for the data plane to
	// refuse. nil disables per-token revocation (the token-version bump
	// still works).
	TokenDenylist TokenDenylist

	// MintLimiter caps how often one user may mint an inference token.
	// nil leaves minting unmetered.
	MintLimiter MintLimiter

	// RotateTokenKey generates a fresh signing key, installs it on both
	// planes (keeping the outgoing one on the verifier) and records the new
	// ref in the auth:tokens section. Wired by the composition root, which
	// owns the secret store and the master key; nil disables the endpoint.
	RotateTokenKey func(ctx context.Context) error

	// SecretKeys manages the key ring stored secrets are sealed under. nil disables /secret-keys.
	SecretKeys SecretKeyManager

	// AdminToken is the cleartext break-glass bearer. Empty disables the
	// bypass. Validated by the authenticator chain; not used directly by
	// handlers.
	AdminToken string

	// Authz is the policy-decision interface. Handlers call
	// d.Authz.Authorize before mutations; RELAY_AUTHZ picks the impl.
	Authz authz.Authorizer

	// License is the gate for licensed features and the backing of the
	// /license endpoints. nil is a community deployment.
	License license.Service

	// Catalog is the in-memory snapshot used for slug→id resolution on
	// reads. Writes go through Stores.
	Catalog *appcatalog.Catalog

	// Stores is the bundle of typed stores used by CRUD writes.
	Stores *appcatalog.Stores

	// CatalogSync runs one catalog check for POST /catalog/sync. nil means the
	// relay doesn't follow the catalog, and the endpoint answers 409.
	CatalogSync func(ctx context.Context) (appcatalog.CheckResult, error)

	// CatalogPrune judges the detached catalog rows for POST /catalog/prune and,
	// with apply, deletes the ones nothing holds; idle 0 uses the configured
	// window. nil answers 503.
	CatalogPrune func(ctx context.Context, idle time.Duration, apply bool) (catalogprune.Report, error)

	// Plans lets a token mint or key create answer once this pod serves what it wrote; nil answers at once.
	Plans PlanWaiter

	// CookieSecure controls the Secure attribute on the session cookie.
	// Surfaced here so the OpenAPI doc can reflect deployment posture.
	CookieSecure bool

	// UsageReader serves /usage/* read-side endpoints. nil disables
	// them — useful for deployments where usage events are consumed
	// from a separate store.
	UsageReader usagelog.Reader

	// Audit receives one event per audited admin request. nil disables
	// audit capture entirely (no middleware, no rows).
	Audit *audit.Emitter

	// AuditReader serves GET /audit. nil disables the endpoint.
	AuditReader audit.Reader

	// TrustedProxies is the proxy set the audit middleware honours
	// X-Forwarded-For behind. nil records the peer address.
	TrustedProxies []*net.IPNet

	// AllowOrigins is the control API's CORS allowlist; OIDC sign-in also returns the browser to these origins.
	AllowOrigins []string

	// PayloadReader serves /payloads/* read-side endpoints (the Logs view).
	// nil disables them — e.g. minimal builds or deployments where captured
	// bodies are consumed from a separate store.
	PayloadReader payloadlog.Reader

	// Selector is the keypool circuit-breaker owner, shared with the data
	// plane. The host-key health endpoint reads per-key breaker state through
	// it. nil disables that endpoint.
	Selector *keypool.Selector

	// Adapters is the wire-shape registry; detecting a host key's account probes the key's host through it. nil answers that detection with 422.
	Adapters *adapter.Registry

	// HostHealth reads per-host runtime reachability (observed state), shared
	// with the data plane. Overlays host.Status on host reads. nil disables
	// the overlay (Status stays absent → UI shows "unknown").
	HostHealth HostHealthReader

	// PlanView returns the plan engine's current view: plan issues, the caller's accounts and their limits are read from it. nil answers the issues read with an empty list and the account reads 503.
	PlanView func() *engine.View

	// PlanCheck checks the rows of a pseudo object against PlanView before they are written. nil answers the pseudo routes 503.
	PlanCheck *plan.Check

	// PseudoKinds are the pseudo kinds whose routes are registered (RELAY_PSEUDO_KINDS: kind names such as agents, or all); the others have no route.
	PseudoKinds []string

	// Counters reads current counts for the limits reads; the data plane's limiter. nil answers them 503.
	Counters CounterReader

	// PublicURL is the deployment's externally reachable control-plane
	// origin. Exported manifests reference the schema endpoint under it;
	// empty renders the reference relative.
	PublicURL string

	// RuntimeConfig is the public config served at GET /config.json for the
	// embedded admin UI. Zero value is fine (UI falls back to origin defaults).
	RuntimeConfig RuntimeConfig
}

// Pinger reports one backend's health for /healthz.
type Pinger interface {
	Ping(ctx context.Context) error
}

// CounterReader reads counters without counting. Implemented by every limits.Limiter.
type CounterReader interface {
	Peek(ctx context.Context, cs []limits.Counter) ([]limits.Reading, error)
}

// HostHealthReader reads observed host reachability. Implemented by
// app/hosthealth.Recorder.
type HostHealthReader interface {
	Read(ctx context.Context, hostID string) (host.Status, bool)
	ReadAll(ctx context.Context) map[string]host.Status
}

// Mount installs the control-plane huma API on r and registers all
// operations. Returns the huma.API so the caller can attach test-only ops.
//
// Middleware order on r (caller is responsible for wiring these onto the
// chi router before any operations are matched):
//
//  1. session.Manager.Middleware  — loads and saves the cookie session
//  2. authenticate                — admin token, then session; sets Actor in ctx
//
// Per-operation Middlewares attached by Mount enforce RequireActor on
// every protected route. Public ops (/auth/login, /version) omit it.
func Mount(r chi.Router, d Deps) huma.API {
	httpapi.InstallErrorRewriter()

	// Wire session loading + authentication onto the chi router so all
	// downstream operations see Actor in context when present.
	if d.Sessions != nil {
		r.Use(d.Sessions.Middleware)
	}
	r.Use(authenticate(d))
	// Audit last in the chain so it sees the Actor either auth path set.
	if d.Audit != nil {
		r.Use(audit.Middleware(d.Audit, d.TrustedProxies))
	}

	cfg := huma.DefaultConfig("Wyolet Relay — Control", httpapi.Version)
	cfg.Info.Description = "Admin plane. Authentication, catalog CRUD, and " +
		"operational endpoints. Firewalled separately from the data plane."
	cfg.OpenAPI.Components.Schemas = httpapi.NewRegistry()
	cfg.DocsPath = ""
	// Relative so the spec resolves under the /api mount.
	r.Get("/docs", httpapi.ScalarHandler("Wyolet Relay — Control", "openapi.json"))
	api := humachi.New(r, cfg)

	// Protected-route middleware: every op that mutates state or returns
	// data goes through RequireActor (via humaAuth-style adapter). Public
	// endpoints omit it.
	protect := huma.Middlewares{httpapi.HumaAuth(RequireActor)}

	registerVersion(api, d) // public (the license block only for authenticated callers)
	registerHealth(api, d)  // public: /healthz, /livez
	registerLicense(api, d, protect)
	registerConfigJSON(api, d)    // public: GET /config.json for the embedded UI
	registerAuth(api, d)          // /auth/login is public; whoami/logout don't need protect (whoami returns 401 itself)
	registerAuthOIDC(r, d)        // raw chi (browser redirects + cookies): /auth/oidc/{start,callback}
	registerMisc(api, d, protect) // /master-key/generate, /reload
	registerCatalogSync(api, d, protect)
	registerCatalogPrune(api, d, protect)
	registerSecretKeys(api, d, protect)
	// Generic CRUD for every registered kind; the rows are how each kind finds one.
	rows := registerCRUD(api, d, protect)
	registerHostKeyRotate(api, d, protect)
	registerKeyRotate(api, d, protect)
	registerHostKeyHealth(api, d, protect)
	registerHostKeyDetectAccount(api, d, protect)
	registerReferences(api, d, protect)
	registerDetach(api, d, protect)
	registerDeletePlans(api, d, protect)
	registerSettings(api, d, protect)
	registerResolve(api, d, protect)
	registerSubresources(api, d, protect)  // /models/{ref}/hosts, /models/{ref}/pricing, /hosts/{ref}/models
	registerOverlayRoutes(api, d, protect) // /models/by-id/{id}/overlay
	registerCatalogGraph(api, d, protect)
	registerMyAccounts(api, d, protect)
	registerMyContexts(api, d, protect)
	registerLimits(api, d, protect)
	registerReachable(api, d, protect)
	registerReachedBy(api, d, protect)
	registerAccountPolicy(api, d, protect)
	registerPolicyDuplicate(api, d, protect)
	registerPlanIssues(api, d, protect)
	registerDebug(api, d, protect)
	registerUsage(api, d, protect)
	registerUsageFacets(api, d, protect)
	registerLogs(api, d, protect)
	registerLogsErase(api, d, protect)
	registerSessions(api, d, protect)
	registerAudit(api, d, protect)
	registerApply(api, d, protect)
	registerExport(api, d, protect)
	registerSchemas(r) // public: the JSON Schemas the manifests reference
	registerTokens(api, d, protect)
	registerUsers(api, d, protect)
	registerAccessReview(api, d, protect, rows)
	registerSCIMClients(api, d, protect) // the /scim/v2 endpoint itself is MountSCIM, outside /api
	registerPseudoKinds(api, d, protect)

	// OpenAPI shim: enrich generated schemas with metadata the domain types
	// deliberately don't carry (no huma tags in pkg/catalogkind/ratelimit). The spec is
	// marshalled lazily on first /openapi.json hit, so patching here lands.
	// `meter` enum comes from the domain const set; `window` is documented as
	// seconds (ratelimit.Window marshals as integer seconds). No-op if renamed.
	patchProp(api, "RateLimitRule", "meter", func(s *huma.Schema) { s.Enum = meterEnum() })
	patchProp(api, "LimitsRule", "meter", func(s *huma.Schema) { s.Enum = meterEnum() })
	patchProp(api, "RateLimitRule", "window", func(s *huma.Schema) {
		s.Description = "Measurement period, in whole seconds."
	})
	documentDomainSchemas(api)
	describePolicyInUse(api)
	entityEnvelope(api)
	describeErrors(api)
	api.OpenAPI().Tags = controlTags

	// The control API is mounted in front of the SPA's NotFound fallback,
	// which answers HTML. A client calling a renamed or removed endpoint
	// must get a 404 it can parse, not the admin UI's index page.
	r.NotFound(writeNotFoundJSON)

	return api
}

func writeNotFoundJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(httpapi.APIError{
		Err: httpapi.APIErrorBody{
			Type:    "invalid_request_error",
			Code:    "not_found",
			Message: "no such endpoint: " + r.Method + " " + r.URL.Path,
		},
	})
}

// meterEnum projects the domain's closed meter set to []any for huma.Schema.Enum.
func meterEnum() []any {
	out := make([]any, len(ratelimit.AllMeters))
	for i, m := range ratelimit.AllMeters {
		out[i] = string(m)
	}
	return out
}

// patchProp mutates one property of a named generated schema. This is the
// openapi-shim seam: it keeps schema metadata (enums, units) out of the domain
// types and off the hot path. Safe no-op if the schema or property is absent.
func patchProp(api huma.API, schema, prop string, fn func(*huma.Schema)) {
	s := api.OpenAPI().Components.Schemas.SchemaFromRef("#/components/schemas/" + schema)
	if s == nil {
		return
	}
	if p, ok := s.Properties[prop]; ok && p != nil {
		fn(p)
	}
}
