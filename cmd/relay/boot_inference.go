package main

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/batch"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/cataloghook"
	"github.com/wyolet/relay/app/httpapi"
	"github.com/wyolet/relay/app/httpapi/inference"
	"github.com/wyolet/relay/app/otlpreceiver"
	"github.com/wyolet/relay/app/pipeline"
	"github.com/wyolet/relay/app/proxy"
	"github.com/wyolet/relay/app/seed"
	"github.com/wyolet/relay/app/tokencount"
	"github.com/wyolet/relay/internal/config"
	storagemod "github.com/wyolet/relay/internal/storage"
	"github.com/wyolet/relay/pkg/clientprofile"
	"github.com/wyolet/relay/pkg/httpmw"
	"github.com/wyolet/relay/pkg/lifecycle"
	"github.com/wyolet/relay/pkg/reqid"
)

func startInference(cfg *config.Config, st *storagemod.Storage, auth *inference.Auth,
	pl *pipeline.Pipeline, proxyPipeline *proxy.Pipeline, lifecycleReg *lifecycle.Registry,
	specRegistry *adapter.Registry, profiles *clientprofile.Registry, tokenCalibrator *tokencount.Calibrator,
	admission *httpapi.Admission, kvPoolBusy func() bool, batchSvc *batch.Service, otlpReceiver *otlpreceiver.Handler,
	catalogFollower *appcatalog.Follower) (*http.Server, <-chan error) {
	// Inference plane (data plane): /v1/*, /healthz on RELAY_PORT.
	inferRouter := chi.NewRouter()
	inferRouter.Use(reqid.Middleware(slog.Default()))
	maxBody := cfg.MaxRequestBytes
	if maxBody <= 0 {
		maxBody = httpmw.DefaultMaxRequestBytes
	}
	inferRouter.Use(httpmw.LimitBody(maxBody))
	inference.Mount(inferRouter, inference.Deps{
		Pinger:             st,
		Catalog:            auth.Catalog,
		Tokens:             auth.Tokens,
		Plans:              auth.Plans,
		Revoked:            auth.Revoked,
		Pipeline:           pl,
		Proxy:              proxyPipeline,
		Lifecycle:          lifecycleReg,
		Adapters:           specRegistry.AdapterMap(),
		Specs:              specRegistry,
		Profiles:           profiles,
		RouteMounters:      []inference.RouteMounter{inference.MountRegistry(specRegistry)},
		Admission:          admission,
		KVPoolBusy:         kvPoolBusy,
		PublicURL:          cfg.Runtime.InferenceAPIURL,
		TokenCalibrator:    tokenCalibrator,
		StreamKeepAlive:    cfg.StreamKeepAlive,
		RequestStreamUsage: cfg.StreamUsage,
		MaxRequestBytes:    maxBody,
		ProxyBodyIdle:      cfg.ProxyBodyIdle,
		AccountDomain:      cfg.AccountDomain,
		TrustEventTime:     cfg.DevTrustEventTime,
	})

	// /v1/batches rides the same auth chain as /v1/* (readiness → classify →
	// key auth), mounted directly on chi like /v1/ws since it isn't a
	// huma operation.
	inferRouter.With(
		inference.ReadinessMiddleware(auth.Catalog),
		inference.ClassifyMiddleware(),
		inference.PrincipalMiddleware(auth),
	).Mount("/v1/batches", batchSvc.Routes())

	// OpenTelemetry exports authenticate like /v1/* but refuse nothing the caller ladder would: a reporter needs a credential, not a route.
	otlpRoutes := inferRouter.With(
		inference.ReadinessMiddleware(auth.Catalog),
		inference.ClassifyMiddleware(),
		inference.AuthenticateMiddleware(auth),
	)
	otlpRoutes.Method(http.MethodPost, otlpreceiver.TracesPath, otlpReceiver.Traces())
	otlpRoutes.Method(http.MethodPost, otlpreceiver.LogsPath, otlpReceiver.Logs())

	// Public and unauthenticated: a release webhook only nudges a check that
	// trusts nothing in it. Mounted only on a following relay; others answer 404.
	if catalogFollower != nil {
		inferRouter.Method(http.MethodPost, cataloghook.ReleasePath, cataloghook.ReleaseHandler(seed.Channel(), catalogFollower.Nudge))
	}

	inferSrv := &http.Server{
		Addr:              cfg.InferenceAddr(),
		Handler:           lifecycleReg.TrackRequests(inferRouter),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB
		// WriteTimeout stays 0 (unbounded): SSE responses are long-lived streams,
		// and a write deadline is absolute — it would truncate a generation
		// mid-flight. Header/idle limits plus the in-flight admission cap bound
		// resource use instead of a response-duration cap.
	}
	connAdmission := inferenceAdmission(cfg)
	slog.Info("relay inference listening", "addr", inferSrv.Addr, "max_conns", connAdmission.MaxConns, "conn_queue", connAdmission.QueueSize, "conn_queue_timeout", connAdmission.QueueTimeout)
	_, inferErr := serve(inferSrv, connAdmission)
	return inferSrv, inferErr
}
