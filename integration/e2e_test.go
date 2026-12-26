//go:build integration

// Package integration_test exercises the full request path against an
// ephemeral Postgres + an in-test mock upstream. It is the
// counterpart to the unit/orchestration suites: those check each layer
// in isolation; this one checks they compose correctly.
//
// Build tag `integration` keeps these out of the default `go test ./...`
// run. Bring up the test pg first:
//
//	docker compose -f deploy/compose/docker-compose.test.yml up -d --wait
//
// Then either:
//
//	RELAY_TEST_PG_DSN='postgres://relay:relay@127.0.0.1:5499/relay_test?sslmode=disable' \
//	  go test -tags=integration -race ./integration/
//
// or use `make test-integration` which wraps both steps.
package integration_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/wyolet/relay/app/account"
	"github.com/wyolet/relay/app/accountsync"
	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/budget"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/hostkey"
	"github.com/wyolet/relay/app/httpapi/control"
	"github.com/wyolet/relay/app/httpapi/inference"
	"github.com/wyolet/relay/app/key"
	"github.com/wyolet/relay/app/keypool"
	"github.com/wyolet/relay/app/limits/lua"
	"github.com/wyolet/relay/app/pipeline"
	"github.com/wyolet/relay/app/plan"
	"github.com/wyolet/relay/app/pool"
	"github.com/wyolet/relay/app/proxy"
	"github.com/wyolet/relay/app/revocation"
	"github.com/wyolet/relay/app/session"
	"github.com/wyolet/relay/app/settings"
	"github.com/wyolet/relay/app/user"
	"github.com/wyolet/relay/internal/adapterspecs"
	"github.com/wyolet/relay/internal/identity"
	storagemod "github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/internal/storage/gen"
	"github.com/wyolet/relay/internal/storage/storagetest"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/catalogkind/model"
	"github.com/wyolet/relay/pkg/catalogkind/policy"
	"github.com/wyolet/relay/pkg/catalogkind/provider"
	"github.com/wyolet/relay/pkg/clientprofile"
	"github.com/wyolet/relay/pkg/engine"
	"github.com/wyolet/relay/pkg/engine/cell"
	"github.com/wyolet/relay/pkg/ids"
	"github.com/wyolet/relay/pkg/kv"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/meta"
	"github.com/wyolet/relay/pkg/payload"
	pkgratelimit "github.com/wyolet/relay/pkg/ratelimit"
	"github.com/wyolet/relay/pkg/reqid"
	usagefile "github.com/wyolet/relay/pkg/usage/file"
	relayv1 "github.com/wyolet/relay/sdk/v1"
)

// uniqueEnvName returns a process-unique env var name. Each call produces a
// distinct name, so parallel tests that use os.Setenv don't interfere.
func uniqueEnvName(prefix string) string {
	id := strings.ToUpper(strings.ReplaceAll(ids.New(), "-", ""))
	return prefix + id[:16]
}

// stack is the in-process relay under test: a control listener, an
// inference listener, the live catalog, and the stores used to seed it.
type stack struct {
	t          *testing.T
	dsn        string // the stack's own database
	cat        *appcatalog.Catalog
	stores     *appcatalog.Stores
	users      *user.Store
	control    *httptest.Server
	inference  *httptest.Server
	adminToken string
	audit      *audit.Store
	usageLog   string // the usage records the control plane reads; empty until recordUsage
	payloads   *payloadMemory
	lifecycle  *lifecycle.Registry
	engine     *engine.Engine
	plans      *plan.Holder
	limitClock *limitClock
}

// limitClock is the time the stack's rate limits and budgets count in: the wall clock until freeze.
type limitClock struct{ frozen atomic.Pointer[time.Time] }

func (c *limitClock) now() time.Time {
	if at := c.frozen.Load(); at != nil {
		return *at
	}
	return time.Now()
}

// freeze stops the clock at the present, so every later request falls in one window or budget period.
func (c *limitClock) freeze() {
	at := time.Now()
	c.frozen.Store(&at)
}

// newStack boots the relay against a fresh database of its own. Returns a
// stack with two httptest servers for the two planes; t.Cleanup tears
// everything down.
func newStack(t *testing.T) *stack { return newStackAuthz(t, "") }

// newStackAuthz boots the stack under the named authorizer mode; the empty
// mode is the single-user default every other test runs under. An optional
// identity dir wires the YAML user store and seeds it into the users table,
// the way the binary does at boot.
func newStackAuthz(t *testing.T, mode string, identityDir ...string) *stack {
	t.Helper()

	dsn := storagetest.DB(t)
	ctx := context.Background()
	st, err := storagemod.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(st.Close)

	cat, listener, stores, err := appcatalog.Bootstrap(ctx, appcatalog.BootstrapOptions{
		Pool: st.Pool(),
	})
	if err != nil {
		t.Fatalf("catalog.Bootstrap: %v", err)
	}

	usersStore := user.NewStore(st.Pool())
	// Token verification reads the per-user version off the snapshot. The
	// composition root attaches the source before the first build; Bootstrap
	// has already built one here, so refresh the map straight away. Before
	// the listener starts: its reload reads the source.
	cat.UseTokenVersions(usersStore)
	if err := cat.ReloadTokenVersions(ctx); err != nil {
		t.Fatalf("catalog.ReloadTokenVersions: %v", err)
	}

	// The plans the request path reads, over the same stores and fed by the same listener as the binary wires them.
	cells := cell.NewRegistry(cell.Options{IdleTTL: time.Hour})
	plans := &plan.Holder{}
	q := gen.New(st.Pool())
	syncer := accountsync.New(stores.Account)
	eng := engine.New(engine.Options{Cells: cells, Hooks: engine.Hooks{OnPublish: func(v *engine.View, s engine.PublishStats) {
		plans.OnPublish(v, s)
		syncer.OnPublish(v, s)
	}}})
	plan.Register(eng, cells, plan.Sources{
		Providers: stores.Provider, Hosts: stores.Host, Models: stores.Model, Bindings: stores.Binding, Pricings: stores.Pricing,
		Overlays: plan.OverlaySource{Store: stores.Overlay}, Policies: stores.Policy,
		RateLimits: stores.RateLimit, Budgets: budget.NewStore(q), Pools: pool.NewStore(st.Pool()), Accounts: account.NewStore(q),
		Credentials: stores.HostKey, Teams: stores.Team, Projects: stores.Project, ServiceAccounts: stores.ServiceAccount,
		Users: usersStore, Keys: stores.Key,
		Roles: stores.Role, RoleBindings: stores.RoleBinding, Groups: stores.Group, RBAC: mode == "rbac",
		AccountsSetting: plan.AccountsSettingSource{Store: stores.Settings},
	})
	if err := eng.Load(ctx); err != nil {
		t.Fatalf("plans load: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	syncCtx, stopSync := context.WithCancel(ctx)
	t.Cleanup(stopSync)
	go syncer.Run(syncCtx)
	syncer.OnPublish(eng.View(), engine.PublishStats{})
	cat.ForwardEvents(plan.Forwarder{Engine: eng})

	lctx, cancel := context.WithCancel(ctx)
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		_ = listener.Run(lctx)
	}()
	// One cleanup: cancel first, then wait. t.Cleanup runs in
	// reverse-registration order, so registering "wait" before
	// "cancel" would deadlock.
	t.Cleanup(func() {
		cancel()
		<-listenerDone
	})

	kvStore := kv.NewMem()
	t.Cleanup(func() { _ = kvStore.Close() })

	sessMgr := session.NewWithGroups(kvStore, false, func(userID string) []string { return cat.Current().GroupsForUser(userID) })
	limitTime := &limitClock{}
	counting := lua.New(pkgratelimit.New(kvStore, slog.Default(), limitTime.now))
	selector := keypool.New(kvStore, slog.Default(), nil, nil)
	lifecycleReg := lifecycle.New()
	pl := &pipeline.Pipeline{Limiter: counting, Selector: selector, Lifecycle: lifecycleReg, Logger: slog.Default()}
	proxyPipeline := proxy.New(counting, lifecycleReg, slog.Default())
	revoked := revocation.New(kvStore)

	openaiAuth := adapter.AuthStrategy{Header: "Authorization", Scheme: "Bearer"}
	anthropicAuth := adapter.AuthStrategy{
		Header:       "x-api-key",
		ExtraHeaders: map[string]string{"anthropic-version": "2023-06-01"},
	}
	prod := adapter.NewRegistry(adapterspecs.Specs()...)
	openaiCC, openaiResponses, anthropicMsgs := prod.Spec(adapters.OpenAI), prod.Spec(adapters.OpenAIResponses), prod.Spec(adapters.Anthropic)
	specRegistry := adapter.NewRegistry(
		(&adapter.Spec{
			Name:          adapters.OpenAI,
			InboundPaths:  []adapter.InboundPath{{Path: "/v1/chat/completions", OperationID: "chat_completions", Summary: "Create a chat completion (OpenAI-compatible)"}},
			DefaultPath:   "/v1/chat/completions",
			Auth:          openaiAuth,
			Translator:    openaiCC.Translator,
			ExtractTokens: openaiCC.ExtractTokens,
		}).Build(),
		(&adapter.Spec{
			Name:          adapters.OpenAIResponses,
			InboundPaths:  []adapter.InboundPath{{Path: "/v1/responses", OperationID: "responses_create", Summary: "Create a response (OpenAI Responses API)"}},
			DefaultPath:   "/v1/responses",
			Auth:          openaiAuth,
			Translator:    openaiResponses.Translator,
			ExtractTokens: openaiCC.ExtractTokens,
			UseHTTP1:      true,
			IsNativePath: func(b *binding.Binding, h *host.Host) bool {
				return b.Spec.Adapter == adapters.OpenAI && h.Meta.Name == "openai"
			},
		}).Build(),
		(&adapter.Spec{
			Name:          adapters.OpenAIEmbeddings,
			InboundPaths:  []adapter.InboundPath{{Path: "/v1/embeddings", OperationID: "embeddings_create", Summary: "Create embeddings (OpenAI-compatible)"}},
			DefaultPath:   "/v1/embeddings",
			Auth:          openaiAuth,
			BytePass:      true,
			ExtractTokens: openaiCC.ExtractTokens,
		}).Build(),
		// The canonical shape, as the composition root registers it: /v1/ws
		// serves it and refuses the upgrade when it is missing.
		(&adapter.Spec{
			Name:         adapters.Canonical,
			InboundPaths: []adapter.InboundPath{{Path: "/v1/generate", OperationID: "generate", Summary: "Generate (relay canonical shape)"}},
			Translator:   relayv1.IdentityTranslator{},
		}).Build(),
		(&adapter.Spec{
			Name:          adapters.Anthropic,
			InboundPaths:  []adapter.InboundPath{{Path: "/v1/messages", OperationID: "messages", Summary: "Create a message (Anthropic-compatible)"}},
			DefaultPath:   "/v1/messages",
			Auth:          anthropicAuth,
			Translator:    anthropicMsgs.Translator,
			ExtractTokens: anthropicMsgs.ExtractTokens,
		}).Build(),
	)

	const adminToken = "test-admin-token"

	auditStore := audit.NewStore(gen.New(st.Pool()))
	auditEmitter := audit.NewEmitter(auditStore, slog.Default())
	t.Cleanup(auditEmitter.Close)

	var idStore *identity.Store
	if len(identityDir) > 0 && identityDir[0] != "" {
		var err error
		if idStore, err = identity.LoadYAML(identityDir[0]); err != nil {
			t.Fatalf("identity.LoadYAML: %v", err)
		}
		if err := user.SeedFromIdentity(ctx, usersStore, idStore, slog.Default()); err != nil {
			t.Fatalf("seed users from identity: %v", err)
		}
	}

	// Inference tokens: one Ed25519 key held by both planes, so the control
	// plane mints what the data plane verifies. Key lifecycle (generation,
	// rotation, the retired verification half) belongs to the composition
	// root and is not modelled here.
	signer := &control.TokenSigner{}
	verifier := &inference.TokenVerifier{}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("generate token signing key: %v", err)
	}
	signer.SetSeed(seed)
	verifier.SetKey(signer.PublicKey())

	usageLog := filepath.Join(t.TempDir(), "usage.jsonl")
	payloads := &payloadMemory{records: map[string]payload.Record{}}
	ctrlRouter := chi.NewRouter()
	ctrlDeps := control.Deps{
		Identity:      idStore,
		Users:         usersStore,
		Sessions:      sessMgr,
		AdminToken:    adminToken,
		Authz:         audit.Authorizer{Inner: pickAuthorizer(mode, cat), Snap: cat.Current},
		Catalog:       cat,
		Stores:        stores,
		Plans:         plans,
		PlanView:      eng.View,
		Audit:         auditEmitter,
		AuditReader:   auditStore,
		UsageReader:   usagefile.NewReader(usageLog),
		PayloadReader: payloads,
		Adapters:      specRegistry,
		TokenSigner:   signer,
		TokenDenylist: revoked,
	}
	// Mirror prod: control API under /api so SPA routes aren't shadowed, SCIM at the root.
	ctrlRouter.Route("/api", func(r chi.Router) { control.Mount(r, ctrlDeps) })
	control.MountSCIM(ctrlRouter, ctrlDeps)

	profiles := clientprofile.New()
	if err := profiles.Register(clientprofile.ClaudeCode()); err != nil {
		t.Fatalf("register client profile: %v", err)
	}
	inferRouter := chi.NewRouter()
	inferRouter.Use(reqid.Middleware(slog.Default()))
	inference.Mount(inferRouter, inference.Deps{
		Pinger:        st,
		Catalog:       cat,
		Tokens:        verifier,
		Plans:         plans,
		Revoked:       revoked.Set(),
		Pipeline:      pl,
		Proxy:         proxyPipeline,
		Adapters:      specRegistry.AdapterMap(),
		Specs:         specRegistry,
		Profiles:      profiles,
		RouteMounters: []inference.RouteMounter{inference.MountRegistry(specRegistry)},
	})

	ctrlSrv := httptest.NewServer(ctrlRouter)
	t.Cleanup(ctrlSrv.Close)
	infSrv := httptest.NewServer(inferRouter)
	t.Cleanup(infSrv.Close)

	return &stack{
		t:          t,
		dsn:        dsn,
		cat:        cat,
		stores:     stores,
		users:      usersStore,
		control:    ctrlSrv,
		inference:  infSrv,
		adminToken: adminToken,
		audit:      auditStore,
		usageLog:   usageLog,
		payloads:   payloads,
		lifecycle:  lifecycleReg,
		engine:     eng,
		plans:      plans,
		limitClock: limitTime,
	}
}

// reload rebuilds the catalog snapshot and resyncs the plans from the stores, returning once the request path reads the resynced plans: a seed written straight to the stores must not race their notifications.
func (s *stack) reload(ctx context.Context) error {
	if err := s.cat.Reload(ctx); err != nil {
		return err
	}
	if err := s.engine.Resync(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	// The account writer makes the caller accounts the rows call for off the engine; wait until it has and their plans are published.
	for len(plan.Pending(s.engine.View())) > 0 {
		if time.Now().After(deadline) {
			return fmt.Errorf("caller accounts never settled: %d pending", len(plan.Pending(s.engine.View())))
		}
		time.Sleep(time.Millisecond)
	}
	want := uint64(s.engine.View().Gen())
	for r := s.plans.Load(); r == nil || r.Gen < want; r = s.plans.Load() {
		if time.Now().After(deadline) {
			return fmt.Errorf("plans generation %d never published", want)
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// seedHappyPath wires the minimum catalog needed for a successful
// /v1/chat/completions: one Provider, one Host (pointing at upstreamURL),
// one HostKey, one Model with an openai-adapter binding, one Policy
// granting model + hostkey, one Key.
//
// Returns the cleartext key bearer the inference call should use.
func (s *stack) seedHappyPath(upstreamURL, hostKeyValue string) string {
	s.t.Helper()
	ctx := context.Background()

	prov := &provider.Provider{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-provider", DisplayName: "Test", Owner: meta.Owner{Kind: meta.OwnerSystem}},
	}
	mustUpsert(s.t, s.stores.Provider.Upsert(ctx, prov), "provider")

	hst := &host.Host{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-host", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: host.Spec{BaseURL: upstreamURL},
	}
	mustUpsert(s.t, s.stores.Host.Upsert(ctx, hst), "host")

	// Use stored-mode for the host key so we get a cleartext Value
	// round-tripped through the encryption + the snapshot. The
	// integration is the point.
	envName := uniqueEnvName("HK_")
	if err := os.Setenv(envName, hostKeyValue); err != nil {
		s.t.Fatalf("setenv: %v", err)
	}
	s.t.Cleanup(func() { _ = os.Unsetenv(envName) })
	// System-owned, so every principal reaches it without a caller policy linking it.
	hk := &hostkey.HostKey{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-hostkey", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: hostkey.Spec{
			HostID:    hst.Meta.ID,
			AccountID: providerAccount(s.t, s.stores, "test-account", meta.Owner{Kind: meta.OwnerSystem}, hst.Meta.ID),
			ValueFrom: hostkey.ValueFrom{Kind: hostkey.ValueKindEnv, Env: envName},
		},
	}
	mustUpsert(s.t, s.stores.HostKey.Upsert(ctx, hk), "hostkey")

	mdl := &model.Model{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-model", Owner: meta.Owner{Kind: meta.OwnerProvider, ID: prov.Meta.ID}},
		Spec: model.Spec{
			Snapshots: []model.Snapshot{{Name: "test-model"}},
			Pointer:   "test-model",
			// Declared aliases (inert for the other tests; exercised by
			// TestE2E_AliasModel): one exact bracket form, one wildcard.
			Aliases: []string{"test-model[1m]", "test-modelx[*]"},
		},
	}
	mustUpsert(s.t, s.stores.Model.Upsert(ctx, mdl), "model")
	bnd := &binding.Binding{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-model-on-host", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: binding.Spec{ModelID: mdl.Meta.ID, HostID: hst.Meta.ID, Adapter: adapters.OpenAI},
	}
	mustUpsert(s.t, s.stores.Binding.Upsert(ctx, bnd), "binding")

	pol := &policy.Policy{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-policy", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: policy.Spec{Models: []string{prov.Meta.Name + "/" + mdl.Meta.Name}},
	}
	mustUpsert(s.t, s.stores.Policy.Upsert(ctx, pol), "policy")

	const keyPlain = "rk_test_secret_value_e2e"
	relayKeyHash := sha256Hex(keyPlain)
	userID := s.seedUser("e2e-owner")
	rk := &key.Key{
		Meta: meta.Metadata{ID: ids.New(), Name: "test-key", Owner: meta.Owner{Kind: meta.OwnerUser, ID: userID}},
		Spec: key.Spec{
			Principal: key.Principal{Kind: key.PrincipalUser, ID: userID},
			KeyHash:   relayKeyHash,
			Prefix:    "rk_test",
		},
	}
	mustUpsert(s.t, s.stores.Key.Upsert(ctx, rk), "relaykey")

	// Force a rebuild rather than racing the NOTIFY debouncer.
	if err := s.reload(ctx); err != nil {
		s.t.Fatalf("reload: %v", err)
	}

	return keyPlain
}

// TestE2E_ChatCompletions exercises the OpenAI-shape inference path
// end-to-end: caller → relay key auth → routing → adapter dispatch →
// mock upstream → response stream → post-flight token extraction.
func TestE2E_ChatCompletions(t *testing.T) {
	t.Parallel()
	// Mock upstream. Records the inbound request so we can assert
	// the relay forwarded the right URL, auth, and body.
	captured := newCapturedRequest()
	const mockHostKey = "sk-mock-upstream-key"
	const mockResponse = `{
		"id":"chatcmpl-e2e",
		"object":"chat.completion",
		"model":"test-model",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hello from mock"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}
	}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.record(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, mockResponse)
	}))
	defer upstream.Close()

	st := newStack(t)
	key := st.seedHappyPath(upstream.URL, mockHostKey)

	// Issue the call.
	body := []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`)
	req, err := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: want 200, got %d. body=%s", resp.StatusCode, respBody)
	}
	if !bytes.Equal(respBody, []byte(mockResponse)) {
		t.Fatalf("response body mismatch:\nwant: %s\ngot:  %s", mockResponse, respBody)
	}

	// Assert the relay forwarded the request to the mock upstream
	// with the host-key bearer (NOT the customer's relay key).
	got := captured.snapshot()
	if got.path != "/v1/chat/completions" {
		t.Errorf("upstream path: want /v1/chat/completions, got %q", got.path)
	}
	wantAuth := "Bearer " + mockHostKey
	if got.auth != wantAuth {
		t.Errorf("upstream auth: want %q, got %q (the customer's relay key should NEVER reach upstream)", wantAuth, got.auth)
	}
	if !bytes.Equal(got.body, body) {
		t.Errorf("upstream body mismatch:\nwant: %s\ngot:  %s", body, got.body)
	}
	if got.count != 1 {
		t.Errorf("upstream hit count: want 1, got %d", got.count)
	}

	// Wait for post-flight to fire (detached goroutine). The pipeline
	// triggers post-flight on Body.Close; we already closed above.
	// Selector.RecordSuccess runs through kv.Mem so its observable
	// effect is hard to assert without instrumenting the Selector.
	// What we CAN assert: the read completed cleanly + tokens were
	// available to extract. Indirect: the upstream's usage block was
	// in the response body; the adapter would have surfaced it on the
	// post-flight Tokens map. A focused test of post-flight lifecycle
	// firing lives in app/pipeline/pipeline_test.go
	// (PostFlight_CommitsOnBodyClose).
	//
	// Sleep gives any racing goroutines a moment to settle so -race
	// catches latent issues. 100ms is generous.
	time.Sleep(100 * time.Millisecond)
}

// TestE2E_AliasModel exercises declared-alias resolution end-to-end:
// an alias-addressed request routes to the real
// model and the verbatim alias form goes upstream — the declared string
// for an exact alias (whatever the caller's spelling), the caller's raw
// string for a wildcard match.
func TestE2E_AliasModel(t *testing.T) {
	t.Parallel()
	captured := newCapturedRequest()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"m",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()

	st := newStack(t)
	key := st.seedHappyPath(upstream.URL, "sk-mock-upstream-key")

	cases := []struct {
		name     string
		send     string // model field the caller writes
		wantWire string // model field the upstream must receive
	}{
		{"exact alias declared spelling", "test-model[1m]", "test-model[1m]"},
		{"exact alias variant spelling", "TEST-MODEL.1M", "test-model[1m]"},
		{"wildcard alias raw verbatim", "test-modelx[exp-2027]", "test-modelx[exp-2027]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"` + tc.send + `","messages":[{"role":"user","content":"hi"}]}`)
			req, err := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/chat/completions", bytes.NewReader(body))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status: want 200, got %d. body=%s", resp.StatusCode, respBody)
			}

			got := captured.snapshot()
			want := `"model":"` + tc.wantWire + `"`
			if !bytes.Contains(got.body, []byte(want)) {
				t.Errorf("upstream body %s does not carry %s", got.body, want)
			}
		})
	}
	time.Sleep(100 * time.Millisecond)
}

// TestE2E_OverlaySurvivesReseed is the overlay feature's end-to-end
// contract: a user patch set via the control API
// merges into the live snapshot via NOTIFY, routes traffic, and SURVIVES
// a template re-seed — while un-overridden template changes flow through.
func TestE2E_OverlaySurvivesReseed(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"m",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()

	st := newStack(t)
	key := st.seedHappyPath(upstream.URL, "sk-mock-upstream-key")
	models := st.cat.Current().ModelsByName("test-model")
	if len(models) != 1 {
		t.Fatalf("seeded model missing")
	}
	modelID := models[0].Meta.ID

	infer := func(modelName string) int {
		body := []byte(`{"model":"` + modelName + `","messages":[{"role":"user","content":"hi"}]}`)
		req, _ := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("infer: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for: %s", desc)
	}
	ctrl := func(method, path string, body []byte) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, st.control.URL+"/api"+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+st.adminToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, raw
	}
	overlayPath := "/models/by-id/" + modelID + "/overlay"

	// 1. Invalid patch is rejected at write time (not quarantined later).
	if resp, _ := ctrl(http.MethodPut, overlayPath, []byte(`{"patch":{"pointer":"nope"}}`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid patch: want 400, got %d", resp.StatusCode)
	}

	// 2. Set the overlay via the control API; NOTIFY merges it fleet-wide.
	resp, raw := ctrl(http.MethodPut, overlayPath, []byte(`{"patch":{"aliases":["team-fast"],"family":"custom"}}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT overlay: want 200, got %d: %s", resp.StatusCode, raw)
	}
	var view struct {
		Template  struct{ Family string } `json:"template"`
		Effective struct {
			Family  string
			Aliases []string
		} `json:"effective"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode overlay view: %v", err)
	}
	if view.Effective.Family != "custom" || view.Template.Family != "" {
		t.Fatalf("provenance view wrong: %s", raw)
	}
	waitFor("overlay alias routes", func() bool { return infer("team-fast") == http.StatusOK })

	// 3. Re-seed: overwrite the TEMPLATE row (what a catalog upgrade does).
	tmpl, err := st.stores.Model.Get(context.Background(), modelID)
	if err != nil || tmpl == nil {
		t.Fatalf("template fetch: %v", err)
	}
	tmpl.Spec.Version = "v2"
	tmpl.Spec.Aliases = []string{"catalog-shipped[1m]"}
	if err := st.stores.Model.Upsert(context.Background(), tmpl); err != nil {
		t.Fatalf("template reseed: %v", err)
	}
	waitFor("template alias routes after reseed", func() bool { return infer("catalog-shipped[1m]") == http.StatusOK })
	if got := infer("team-fast"); got != http.StatusOK {
		t.Fatalf("overlay alias clobbered by reseed: %d", got)
	}
	if _, raw := ctrl(http.MethodGet, overlayPath, nil); !bytes.Contains(raw, []byte(`"version":"v2"`)) || !bytes.Contains(raw, []byte(`"family":"custom"`)) {
		t.Fatalf("effective must carry template v2 AND overlay family: %s", raw)
	}

	// 4. Factory reset: overlay alias stops routing, template stays.
	if resp, _ := ctrl(http.MethodDelete, overlayPath, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE overlay: %d", resp.StatusCode)
	}
	waitFor("overlay alias gone after factory reset", func() bool { return infer("team-fast") == http.StatusNotFound })
	if got := infer("catalog-shipped[1m]"); got != http.StatusOK {
		t.Fatalf("template alias lost after factory reset: %d", got)
	}
}

// TestE2E_KeyAuth_RejectsBadBearer confirms the inference plane
// rejects unauthenticated traffic before any routing or upstream call.
func TestE2E_KeyAuth_RejectsBadBearer(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("upstream should NOT be hit on a 401 path")
		http.Error(w, "test bug", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	st := newStack(t)
	_ = st.seedHappyPath(upstream.URL, "irrelevant")

	for _, tc := range []struct {
		name string
		auth string
	}{
		{"no_authorization", ""},
		{"empty_bearer", "Bearer "},
		{"unknown_key", "Bearer rk_does_not_exist"},
		{"malformed", "rk_no_bearer_prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/chat/completions",
				bytes.NewReader([]byte(`{"model":"test-model","messages":[]}`)))
			req.Header.Set("Content-Type", "application/json")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status: want 401, got %d", resp.StatusCode)
			}
		})
	}
}

// --- helpers --------------------------------------------------------

// capturedRequest is a goroutine-safe recorder for the mock upstream's
// inbound traffic. Tests assert against snapshot().
type capturedRequest struct {
	mu    sync.Mutex
	path  string
	auth  string
	body  []byte
	count int32
}

func newCapturedRequest() *capturedRequest { return &capturedRequest{} }

func (c *capturedRequest) record(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	c.mu.Lock()
	c.path = r.URL.Path
	c.auth = r.Header.Get("Authorization")
	c.body = body
	c.mu.Unlock()
	atomic.AddInt32(&c.count, 1)
}

func (c *capturedRequest) snapshot() struct {
	path  string
	auth  string
	body  []byte
	count int32
} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return struct {
		path  string
		auth  string
		body  []byte
		count int32
	}{c.path, c.auth, append([]byte(nil), c.body...), atomic.LoadInt32(&c.count)}
}

func mustUpsert(t *testing.T, err error, kind string) {
	t.Helper()
	if err != nil {
		t.Fatalf("upsert %s: %v", kind, err)
	}
}

// providerAccount stores a provider account of owner at hostID and returns its id, for the host keys that name it.
func providerAccount(t *testing.T, stores *appcatalog.Stores, name string, owner meta.Owner, hostID string) string {
	t.Helper()
	a := &account.Account{Meta: meta.Metadata{ID: ids.New(), Name: name, Owner: owner}, Spec: account.Spec{HostID: hostID}}
	mustUpsert(t, stores.Account.Upsert(context.Background(), a), "account "+name)
	return a.Meta.ID
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// truncateAll wipes every catalog table in one atomic TRUNCATE. Per-
// table truncate would leave the schema inconsistent if any single
// statement failed silently and dropped through — TRUNCATE x, y, z
// CASCADE applies the cascade across the whole set in one go.
func truncateAll(t *testing.T, st *storagemod.Storage) {
	t.Helper()
	ctx := context.Background()
	// HostKey rows live in the `secrets` table (legacy PG name retained
	// across the rename to HostKey at the domain layer).
	const stmt = `TRUNCATE TABLE
		pricing_models, pricings,
		policy_pools, policy_rate_limits, policy_budgets, policies,
		relay_keys,
		pool_credentials, pools, accounts, budgets,
		secrets,
		models,
		hosts,
		providers,
		rate_limits,
		settings,
		group_members, groups,
		role_binding_subjects, role_bindings,
		roles,
		service_accounts,
		users,
		projects, teams,
		audit_events
		RESTART IDENTITY CASCADE`
	if _, err := st.Pool().Exec(ctx, stmt); err != nil {
		t.Fatalf("truncateAll: %v", err)
	}
}

// accountAt is the id of the caller account relay keeps at place ("team:<id>", "project:<id>", "personal:<user>", "service:<sa>", "member:project:<id>:<user>"), waiting for the account writer to make it.
func (s *stack) accountAt(t *testing.T, place string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		accounts, err := s.stores.Account.List(context.Background())
		if err != nil {
			t.Fatalf("list accounts: %v", err)
		}
		for _, a := range accounts {
			if a.ManagedKey() == place {
				return a.Meta.ID
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no account at %s", place)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// seedUser inserts a user row so a key fixture has a principal to belong
// to (principal_user_id is a real FK).
func (s *stack) seedUser(username string) string {
	s.t.Helper()
	u := &user.User{ID: ids.New(), Username: username}
	if err := s.users.Upsert(context.Background(), u); err != nil {
		s.t.Fatalf("seed user %q: %v", username, err)
	}
	return u.ID
}

// TestE2E_OpenAPI_AllRefsResolve fetches the generated spec from each
// plane and walks every "$ref", asserting it resolves to a schema in
// components.schemas. Catches schema-registration mismatches before
// downstream codegen tools (openapi-typescript, openapi-generator) hit
// them at build time.
//
// The bug this guards against: when response types are declared as
// anonymous structs inside a generic function, each instantiation
// produces a local type with an unstable reflect.Type.Name(); huma's
// schema registry registers under one synthesised name and the $ref
// gets emitted under another, leaving references unresolvable.
func TestE2E_OpenAPI_AllRefsResolve(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"inference", st.inference.URL + "/openapi.json"},
		{"control", st.control.URL + "/api/openapi.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get(tc.url)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.url, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status: want 200, got %d", resp.StatusCode)
			}

			var spec map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&spec); err != nil {
				t.Fatalf("decode spec: %v", err)
			}

			defined := extractSchemaNames(spec)
			if len(defined) == 0 {
				t.Fatalf("components.schemas is empty; spec generation broken")
			}

			bad := findUnresolvedRefs(spec, defined)
			if len(bad) > 0 {
				t.Fatalf("%d unresolved $refs in %s spec:\n  %s",
					len(bad), tc.name, strings.Join(bad, "\n  "))
			}
		})
	}
}

func extractSchemaNames(spec map[string]any) map[string]struct{} {
	out := map[string]struct{}{}
	comp, ok := spec["components"].(map[string]any)
	if !ok {
		return out
	}
	schemas, ok := comp["schemas"].(map[string]any)
	if !ok {
		return out
	}
	for name := range schemas {
		out[name] = struct{}{}
	}
	return out
}

func findUnresolvedRefs(node any, defined map[string]struct{}) []string {
	const prefix = "#/components/schemas/"
	var bad []string
	var walk func(n any, path string)
	walk = func(n any, path string) {
		switch v := n.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok && strings.HasPrefix(ref, prefix) {
				name := ref[len(prefix):]
				if _, has := defined[name]; !has {
					bad = append(bad, path+" -> "+ref)
				}
			}
			for k, child := range v {
				walk(child, path+"/"+k)
			}
		case []any:
			for i, child := range v {
				walk(child, path+"/"+strconvI(i))
			}
		}
	}
	walk(node, "")
	return bad
}

// strconvI is a tiny int-to-string helper to avoid pulling strconv into
// the test file's import surface for this single call site.
func strconvI(i int) string { return fmt.Sprintf("%d", i) }

// TestE2E_Settings_ProxyMode_RoundTrip exercises GET/PUT on the
// proxy-mode section and confirms the catalog cache picks up the
// change via NOTIFY.
func TestE2E_Settings_ProxyMode_RoundTrip(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	const path = "/settings/proxy-mode"

	// GET before any write returns defaults.
	{
		req, _ := http.NewRequest(http.MethodGet, st.control.URL+"/api"+path, nil)
		req.Header.Set("Authorization", "Bearer "+st.adminToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET status: want 200, got %d", resp.StatusCode)
		}
		var body struct {
			Section string             `json:"section"`
			Value   settings.ProxyMode `json:"value"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Section != "proxy-mode" {
			t.Fatalf("section: want proxy-mode, got %q", body.Section)
		}
		if body.Value.Enabled {
			t.Fatalf("defaults: Enabled should be false")
		}
	}

	// PUT a non-default value.
	{
		raw, _ := json.Marshal(settings.ProxyMode{
			Enabled:              true,
			AllowUnauthenticated: true,
		})
		req, _ := http.NewRequest(http.MethodPut, st.control.URL+"/api"+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+st.adminToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("PUT status: want 200, got %d; body=%s", resp.StatusCode, body)
		}
		var body struct {
			Section string             `json:"section"`
			Value   settings.ProxyMode `json:"value"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !body.Value.Enabled {
			t.Fatalf("PUT echo: Enabled should be true")
		}
		if !body.Value.AllowUnauthenticated {
			t.Fatalf("PUT echo: AllowUnauthenticated should be true")
		}
	}

	// NOTIFY propagation: poll the catalog cache until it sees the write.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v, ok := st.cat.Setting("proxy-mode"); ok {
			if pm, ok := v.(*settings.ProxyMode); ok && pm.Enabled {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("catalog cache did not see proxy-mode update within deadline")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// seedProxyHost installs a Host pointing at upstreamURL, serving the model
// "claude-opus-4-7", and a passthrough Key under a wildcard Policy.
// Returns the cleartext key bearer.
func (s *stack) seedProxyHost(upstreamURL string) (hostSlug, keyPlaintext string) {
	s.t.Helper()
	ctx := context.Background()

	hst := &host.Host{
		Meta: meta.Metadata{ID: ids.New(), Name: "proxy-host", DisplayName: "Proxy Host",
			Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: host.Spec{BaseURL: upstreamURL},
	}
	mustUpsert(s.t, s.stores.Host.Upsert(ctx, hst), "host")

	// A pinned request must route its model at the host, so the model the proxy tests send has a binding there.
	prov := &provider.Provider{
		Meta: meta.Metadata{ID: ids.New(), Name: "proxy-provider", Owner: meta.Owner{Kind: meta.OwnerSystem}},
	}
	mustUpsert(s.t, s.stores.Provider.Upsert(ctx, prov), "provider")
	mdl := &model.Model{
		Meta: meta.Metadata{ID: ids.New(), Name: "claude-opus-4-7", Owner: meta.Owner{Kind: meta.OwnerProvider, ID: prov.Meta.ID}},
		Spec: model.Spec{Snapshots: []model.Snapshot{{Name: "claude-opus-4-7"}}, Pointer: "claude-opus-4-7"},
	}
	mustUpsert(s.t, s.stores.Model.Upsert(ctx, mdl), "model")
	bnd := &binding.Binding{
		Meta: meta.Metadata{ID: ids.New(), Name: "claude-opus-4-7-on-proxy-host", Owner: meta.Owner{Kind: meta.OwnerSystem}},
		Spec: binding.Spec{ModelID: mdl.Meta.ID, HostID: hst.Meta.ID, Adapter: adapters.Anthropic},
	}
	mustUpsert(s.t, s.stores.Binding.Upsert(ctx, bnd), "binding")

	// Proxy mode needs no host key.
	const keyPlain = "rk_test_proxy_secret"
	userID := s.seedUser("proxy-owner")
	rk := &key.Key{
		Meta: meta.Metadata{ID: ids.New(), Name: "proxy-key",
			Owner: meta.Owner{Kind: meta.OwnerUser, ID: userID}},
		Spec: key.Spec{
			Principal:          key.Principal{Kind: key.PrincipalUser, ID: userID},
			KeyHash:            sha256Hex(keyPlain),
			Prefix:             "rk_test",
			PassthroughAllowed: true,
		},
	}
	mustUpsert(s.t, s.stores.Key.Upsert(ctx, rk), "relaykey")

	if err := s.reload(ctx); err != nil {
		s.t.Fatalf("Reload: %v", err)
	}
	return hst.Meta.Name, keyPlain
}

// enableProxyMode flips the proxy-mode settings section and waits for
// the snapshot cache to reflect it.
func (s *stack) enableProxyMode(allowAnon bool) {
	s.t.Helper()
	raw, _ := json.Marshal(settings.ProxyMode{Enabled: true, AllowUnauthenticated: allowAnon})
	req, _ := http.NewRequest(http.MethodPut, s.control.URL+"/api/settings/proxy-mode", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+s.adminToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("PUT settings: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.t.Fatalf("PUT settings status: %d", resp.StatusCode)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v, ok := s.cat.Setting("proxy-mode"); ok {
			if pm, ok := v.(*settings.ProxyMode); ok && pm.Enabled && pm.AllowUnauthenticated == allowAnon {
				return
			}
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("proxy-mode setting did not propagate (Enabled=true, AllowUnauthenticated=%v)", allowAnon)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestE2E_ProxyMode_Authed exercises X-WR-Proxy-Mode + X-WR-API-Key.
// Caller's Authorization is forwarded verbatim; relay does NOT swap it.
func TestE2E_ProxyMode_Authed(t *testing.T) {
	t.Parallel()
	captured := newCapturedRequest()
	const mockResponse = `{"id":"msg_1","type":"message","content":[],"usage":{"input_tokens":7,"output_tokens":2}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.record(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, mockResponse)
	}))
	defer upstream.Close()

	st := newStack(t)
	hostSlug, key := st.seedProxyHost(upstream.URL)
	st.enableProxyMode(false)

	const callerUpstreamKey = "sk-ant-oauth-customer-supplied"
	body := []byte(`{"model":"claude-opus-4-7","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`)
	req, _ := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WR-Proxy-Mode", "Proxy")
	req.Header.Set("X-WR-API-Key", key)
	req.Header.Set("X-WR-Upstream-Host", hostSlug)
	req.Header.Set("Authorization", "Bearer "+callerUpstreamKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: want 200, got %d. body=%s", resp.StatusCode, respBody)
	}
	if !bytes.Equal(respBody, []byte(mockResponse)) {
		t.Fatalf("body mismatch: %s", respBody)
	}

	got := captured.snapshot()
	if got.path != "/v1/messages" {
		t.Errorf("upstream path: want /v1/messages, got %q", got.path)
	}
	wantAuth := "Bearer " + callerUpstreamKey
	if got.auth != wantAuth {
		t.Errorf("upstream auth: want %q (caller's verbatim), got %q", wantAuth, got.auth)
	}
	if !bytes.Equal(got.body, body) {
		t.Errorf("upstream body mismatch")
	}

	time.Sleep(100 * time.Millisecond)
}

// TestE2E_ProxyMode_UnknownHostSlug confirms a bogus X-WR-Upstream-Host
// rejects at 400 without hitting any upstream.
func TestE2E_ProxyMode_UnknownHostSlug(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("upstream must NOT be hit on unknown-slug rejection")
	}))
	defer upstream.Close()

	st := newStack(t)
	_, key := st.seedProxyHost(upstream.URL)
	st.enableProxyMode(false)

	req, _ := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/messages",
		bytes.NewReader([]byte(`{"model":"x","messages":[]}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WR-Proxy-Mode", "Proxy")
	req.Header.Set("X-WR-API-Key", key)
	req.Header.Set("X-WR-Upstream-Host", "does-not-exist")
	req.Header.Set("Authorization", "Bearer sk-x")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status: want 400, got %d", resp.StatusCode)
	}
}

// TestE2E_KeyRotate exercises POST /keys/by-id/{id}/rotate:
// the new plaintext authenticates, the old one stops, and the policy of
// the key's account survives the rotation.
func TestE2E_KeyRotate(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-rot","object":"chat.completion","model":"test-model","choices":[],"usage":{}}`)
	}))
	defer upstream.Close()

	st := newStack(t)
	oldKey := st.seedHappyPath(upstream.URL, "sk-mock-upstream-key")
	ctx := context.Background()

	keys, err := st.stores.Key.List(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("list keys: err=%v len=%d", err, len(keys))
	}
	keyID := keys[0].Meta.ID
	oldHash := keys[0].Spec.KeyHash
	principal := keys[0].Spec.Principal

	infer := func(bearer string) int {
		req, _ := http.NewRequest(http.MethodPost, st.inference.URL+"/v1/chat/completions",
			bytes.NewReader([]byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := infer(oldKey); got != http.StatusOK {
		t.Fatalf("pre-rotate inference with old key: want 200, got %d", got)
	}

	req, _ := http.NewRequest(http.MethodPost, st.control.URL+"/api/keys/by-id/"+keyID+"/rotate", nil)
	req.Header.Set("Authorization", "Bearer "+st.adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("rotate status: want 200, got %d; body=%s", resp.StatusCode, body)
	}
	var rot struct {
		Plaintext string   `json:"plaintext"`
		Key       *key.Key `json:"key"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rot); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	if rot.Plaintext == "" || rot.Plaintext == oldKey {
		t.Fatalf("rotate must return a fresh plaintext, got %q", rot.Plaintext)
	}
	if rot.Key.Spec.KeyHash == oldHash {
		t.Fatalf("KeyHash unchanged after rotate")
	}
	if rot.Key.Spec.KeyHash != sha256Hex(rot.Plaintext) {
		t.Fatalf("KeyHash does not match sha256(plaintext)")
	}
	if got := rot.Key.Spec.Principal; got.Kind != principal.Kind || got.ID != principal.ID {
		t.Fatalf("rotation must not change the principal: want %+v, got %+v", principal, rot.Key.Spec.Principal)
	}

	// Force a rebuild rather than racing the NOTIFY debouncer.
	if err := st.reload(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := infer(oldKey); got != http.StatusUnauthorized {
		t.Fatalf("post-rotate inference with OLD key: want 401, got %d", got)
	}
	if got := infer(rot.Plaintext); got != http.StatusOK {
		t.Fatalf("post-rotate inference with NEW key: want 200, got %d", got)
	}
}
