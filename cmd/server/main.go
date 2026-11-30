package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/health"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/logging"
	"github.com/turnip-sh/turnip/internal/metrics"
	"github.com/turnip-sh/turnip/internal/orchestrator"
	"github.com/turnip-sh/turnip/internal/rpc"
	"github.com/turnip-sh/turnip/internal/runnerauth"
)

func main() {
	// One registry for the whole Server: the Catalog TURNIP_ALLOWED_IMAGES
	// is checked against at start and the Plugins that run its Projects
	// must be the same ones.
	plugins := orchestrator.NewPluginRegistry()
	cfg, err := orchestrator.ConfigFromEnv(os.Getenv, plugins)
	if err != nil {
		// TURNIP_LOG_LEVEL is read as part of Config, so a Config load
		// error leaves no level to set the logger up with; fall back to
		// slog.LevelInfo for this one message, the same default
		// logging.ParseLevel itself uses for an empty or unrecognized
		// value.
		slog.SetDefault(logging.New(os.Stderr, slog.LevelInfo))
		slog.Error("loading config", "error", err)
		os.Exit(1)
	}
	slog.SetDefault(logging.New(os.Stderr, cfg.LogLevel))
	warnUnknownSettings(os.Environ())

	if err := run(cfg, plugins); err != nil {
		slog.Error("running server", "error", err)
		os.Exit(1)
	}
	slog.Info("server stopped")
}

func run(cfg orchestrator.Config, plugins orchestrator.PluginRegistry) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	redisOpts, transport, err := orchestrator.RedisOptions(cfg)
	if err != nil {
		return err
	}
	redisClient := redis.NewClient(redisOpts)
	defer func() { _ = redisClient.Close() }()

	appAuth, err := github.NewAppAuth(cfg.GitHubAppID, cfg.GitHubPrivateKey)
	if err != nil {
		return fmt.Errorf("constructing GitHub App auth: %w", err)
	}

	kubeConfig, err := kubernetesConfig()
	if err != nil {
		return fmt.Errorf("loading Kubernetes config: %w", err)
	}
	clientset, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return fmt.Errorf("constructing Kubernetes client: %w", err)
	}

	runnerNamespace, err := resolveRunnerNamespace(cfg.RunnerNamespace, kubernetesClientConfig())
	if err != nil {
		return err
	}

	orch := orchestrator.New(
		appAuth,
		lock.NewRedisLockManager(redisClient, lock.Records{Key: orchestrator.OperationKey, TTL: orchestrator.OperationTTL}),
		jobs.NewClient(clientset, runnerNamespace),
		plugins,
		cfg.Catalog,
		redisClient,
		cfg.MinimizeOutdatedPlanComments,
		cfg.MaxCommentsPerProject,
		cfg.RunnerServerAddr,
		cfg.RunnerImage,
		cfg.RunnerServiceAccount,
		cfg.AllowedOverrides,
		cfg.CloneSubmodules,
		cfg.MutationRequirements,
	).WithRunnerTimeouts(cfg.RunnerIdleTimeout, cfg.RunnerDeadline)

	pingRedis := func(ctx context.Context) error { return redisClient.Ping(ctx).Err() }
	readyTransport := health.RedisTransport{
		Addr:     transport.Addr,
		TLS:      transport.TLS,
		Auth:     transport.Auth,
		CustomCA: transport.CustomCA,
	}
	go logRedisConnected(ctx, pingRedis, readyTransport)
	webhook := github.NewWebhookHandler([]byte(cfg.GitHubWebhookSecret), orch)

	httpServer := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: newMux(webhook, pingRedis, readyTransport),
	}

	grpcListener, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.GRPCAddr, err)
	}
	grpcServer := rpc.NewServer(orch,
		rpc.WithAuthenticator(runnerauth.New(clientset, runnerNamespace)),
	)

	slog.Info("server starting",
		"http_addr", cfg.HTTPAddr,
		"grpc_addr", grpcListener.Addr().String(),
		"runner_namespace", runnerNamespace,
		"runner_server_addr", cfg.RunnerServerAddr,
		"log_level", cfg.LogLevel.String(),
	)

	return runConcurrently(ctx,
		func(ctx context.Context) error {
			<-ctx.Done()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return httpServer.Shutdown(shutdownCtx)
		},
		func(ctx context.Context) error {
			err := httpServer.ListenAndServe()
			if err == http.ErrServerClosed {
				return nil
			}
			return err
		},
		func(ctx context.Context) error {
			go func() {
				<-ctx.Done()
				grpcServer.GracefulStop()
			}()
			return grpcServer.Serve(grpcListener)
		},
		orch.Run,
	)
}

// logRedisConnected logs the Redis Transport once, at info, after the first
// Ping succeeds, retrying until it does or ctx ends. The fields describe the
// connection only; no credential is ever among them.
func logRedisConnected(ctx context.Context, ping func(context.Context) error, t health.RedisTransport) {
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := ping(pingCtx)
		cancel()
		if err == nil {
			slog.Info("redis connected",
				"addr", t.Addr,
				"tls", t.TLS,
				"auth", t.Auth,
				"custom_ca", t.CustomCA,
			)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// newMux builds the Server's HTTP routes.
//
// Separated from run so that routing is testable: run dials Redis and
// Kubernetes and then blocks, none of which a routing assertion should
// require. The parameters are deliberately narrow — a constructed handler
// and the readiness probe's dependency — so a test can pass a stub that
// records whether it was called, which is the only way to assert that an
// unmatched path does *not* reach the webhook handler.
func newMux(webhook http.Handler, ready func(context.Context) error, transport health.RedisTransport) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Healthz())
	mux.Handle("GET /readyz", health.Readyz(ready, transport))
	mux.Handle("GET /metrics", metrics.Handler())
	// Registered at an exact path, with its method: the handler performs
	// no method check of its own, so without "POST " a GET here would
	// reach signature validation and be answered 401 rather than 405.
	//
	// Nothing is registered at "/". ServeMux answers 404 for anything
	// unmatched, so the *absence* of a route is what produces it —
	// registering a "/" handler to make that visible would reintroduce
	// the catch-all it was meant to document.
	mux.Handle("POST "+github.WebhookPath, webhook)
	return mux
}

// kubernetesConfig loads an in-cluster config when available, falling
// back to KUBECONFIG/~/.kube/config for local development — the same
// fallback client-go's own tooling conventionally uses.
func kubernetesConfig() (*rest.Config, error) {
	if cfg, err := rest.InClusterConfig(); err == nil {
		return cfg, nil
	}
	return kubernetesClientConfig().ClientConfig()
}

// kubernetesClientConfig is the deferred loading config the Server's
// client is built from (KUBECONFIG, then ~/.kube/config), also asked for
// the Server's own namespace.
func kubernetesClientConfig() clientcmd.ClientConfig {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
}

// resolveRunnerNamespace returns set as is when non-empty, without
// consulting kc. Otherwise it returns the namespace kc resolves (the
// in-cluster ServiceAccount namespace, or the current kubeconfig
// context's, or "default"). A failure names TURNIP_RUNNER_NAMESPACE.
func resolveRunnerNamespace(set string, kc clientcmd.ClientConfig) (string, error) {
	if set != "" {
		return set, nil
	}
	ns, _, err := kc.Namespace()
	if err != nil {
		return "", fmt.Errorf("resolving the Server's namespace for Runner Jobs; set TURNIP_RUNNER_NAMESPACE: %w", err)
	}
	return ns, nil
}

// runConcurrently runs every fn concurrently, returning the first
// non-nil error any of them produce (or nil once they've all returned).
// A hand-rolled equivalent of golang.org/x/sync/errgroup.Group, avoiding
// a new dependency for three goroutines and a first-error latch. As soon
// as any fn returns — successfully or not — every other fn's context is
// canceled, so e.g. a gRPC listener failing to bind promptly shuts down
// the HTTP server and sweep loop too, rather than leaving them running
// forever alongside a dead component.
func runConcurrently(ctx context.Context, fns ...func(context.Context) error) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for _, fn := range fns {
		wg.Add(1)
		go func(fn func(context.Context) error) {
			defer wg.Done()
			defer cancel()
			if err := fn(runCtx); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(fn)
	}
	wg.Wait()
	return firstErr
}

// serviceVarShape matches the variables Kubernetes injects for a Service:
// _SERVICE_HOST, _SERVICE_PORT, _SERVICE_PORT_<name>, _PORT, and
// <prefix>_PORT_<number>_<protocol> optionally followed by _PROTO, _PORT
// or _ADDR. They are not settings.
var serviceVarShape = regexp.MustCompile(
	`_SERVICE_HOST$|_SERVICE_PORT(_[A-Z0-9_]+)?$|_PORT$|_PORT_[0-9]+_[A-Z]+(_PROTO|_PORT|_ADDR)?$`)

// unknownSettings returns, in the order given, the TURNIP_* names in
// environ ("NAME=value" entries) that are not a Server setting and not
// a Service-variable shape.
func unknownSettings(environ []string) []string {
	known := orchestrator.SettingNames()
	var unknown []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, "TURNIP_") || slices.Contains(known, name) || serviceVarShape.MatchString(name) {
			continue
		}
		unknown = append(unknown, name)
	}
	return unknown
}

// warnUnknownSettings logs one warning naming every unknown TURNIP_*
// variable, and nothing when there are none.
func warnUnknownSettings(environ []string) {
	if names := unknownSettings(environ); len(names) > 0 {
		slog.Warn("unknown settings", "names", names)
	}
}
