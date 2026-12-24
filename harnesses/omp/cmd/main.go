// Command kagent-omp runs oh-my-pi (omp) as a BYO Harness: it serves Kagent's
// private A2A contract and runs each turn as `omp --mode rpc` on the Actor's
// omp session.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/kagent-dev/kagent/go/adk/pkg/app"
	"github.com/kagent-dev/kagent/go/adk/pkg/bootstrap"
	processconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
	runtimea2a "github.com/kagent-dev/kagent/go/harness/runtime/a2a"
	"github.com/kagent-dev/kagent/go/harness/runtime/continuation"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/telemetry"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
	"golang.org/x/sys/unix"

	"github.com/giantswarm/harness-images/harnesses/omp/internal/adapter"
	"github.com/giantswarm/harness-images/harnesses/omp/internal/config"
)

const (
	dataDir     = "/data"
	privatePort = "80"
	executable  = "omp"
)

// sessionIDPattern admits omp's session IDs and nothing --resume would read
// as a path.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

func main() {
	check := flag.Bool("check", false, "validate configuration and omp version, then exit")
	flag.Parse()
	logger, err := logging.New(os.Stderr, "info")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx := logging.IntoContext(context.Background(), logger)
	// omp and the commands it runs share this process's user. Not dumpable,
	// its /proc entries (the environment with every placeholder, its memory
	// with the compiled configuration) are root's, so they cannot read them.
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		logger.ErrorContext(ctx, "omp harness stopped", "error", fmt.Errorf("make the harness process non-dumpable: %w", err))
		os.Exit(1)
	}
	if err := run(ctx, *check, os.Getenv, os.Environ()); err != nil { //nolint:forbidigo // Reads only the bootstrap descriptor and the header variables the configuration names.
		logger.ErrorContext(ctx, "omp harness stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, check bool, getenv func(string) string, environment []string) error {
	bundle, err := bootstrap.FromEnvironment(ctx, getenv)
	if err != nil {
		return err
	}
	var card a2atype.AgentCard
	if err := json.Unmarshal(bundle.GetAgentCardJson(), &card); err != nil {
		return fmt.Errorf("decode agent card: %w", err)
	}
	if strings.TrimSpace(card.Name) == "" {
		return fmt.Errorf("agent card name is required")
	}
	// Telemetry and logging are compiled into the runtime configuration, so
	// the configuration is read before either starts.
	cfg, err := config.Parse(bundle.GetConfigJson(), config.LookupEnvironment(environment))
	if err != nil {
		return err
	}
	process := cfg.Runtime
	if process.GetControlPlaneUrl() == "" {
		return fmt.Errorf("runtime.control_plane_url is required")
	}
	logger, err := logging.New(os.Stderr, cmp.Or(process.GetLogLevel(), "info"))
	if err != nil {
		return err
	}
	ctx = logging.IntoContext(ctx, logger)
	// tracing.Runtime names no BYO runtime and the identity is all or nothing,
	// so spans carry no runtime or agent identity; the service is still named
	// after the Agent unless the environment names it.
	runtimeTelemetry := processconfig.RuntimeTelemetry(process.GetTelemetry()).WithEnvironment(environment)
	service := tracing.RuntimeTelemetry{AgentName: process.GetName(), AgentNamespace: process.GetNamespace()}
	providers, err := telemetry.Init(ctx, telemetry.Options{
		Config: runtimeTelemetry.ExporterConfig(), Defaults: service.ResourceDefaults(card.Name),
		// Substrate restores every session from one snapshot taken after Init, so metrics started
		// here would give all sessions one identity and their totals would overwrite each other.
		DeferMetrics: true,
	})
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "failed to initialize harness telemetry", "error", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := providers.Shutdown(shutdownCtx); err != nil {
			logging.FromContext(ctx).ErrorContext(ctx, "failed to shutdown harness telemetry", "error", err)
		}
	}()

	runner, err := adapter.New(ctx, adapter.Input{
		Config: cfg, Executable: executable,
		Workspace: dataDir + "/workspace", DurableDir: dataDir, Environment: environment,
	})
	if err != nil {
		return fmt.Errorf("configure omp Harness: %w", err)
	}
	validateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := runner.Validate(validateCtx); err != nil {
		return err
	}
	if check {
		return nil
	}
	store, err := continuation.New(dataDir+"/adapter", "omp", validateSessionID)
	if err != nil {
		return err
	}
	executor, err := runtimea2a.New(runner, store, runtimeTelemetry)
	if err != nil {
		return err
	}
	application, err := app.New(app.AppConfig{
		AgentCard: card, Port: privatePort, AppName: card.Name,
		ControlPlaneURL: process.GetControlPlaneUrl(), MaxContentLength: process.MaxContentLength,
		Logger: logging.FromContext(ctx), Telemetry: runtimeTelemetry, Flush: providers.ForceFlush,
		HandlerOpts: []a2asrv.RequestHandlerOption{a2asrv.WithExecutorContextInterceptor(startMetrics(providers.StartMetrics))},
	}, executor)
	if err != nil {
		return fmt.Errorf("construct private A2A app: %w", err)
	}
	return application.Run()
}

// startMetrics starts metrics on the first execution, which runs after the snapshot restore.
type startMetrics func()

func (start startMetrics) Intercept(ctx context.Context, _ *a2asrv.ExecutorContext) (context.Context, error) {
	start()
	return ctx, nil
}

func validateSessionID(id string) error {
	if !sessionIDPattern.MatchString(id) {
		return fmt.Errorf("invalid omp session ID")
	}
	return nil
}
