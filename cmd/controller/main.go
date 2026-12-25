package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionaccount"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionthread"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

// guestLoginTimeout matches the lifetime of a Codex ChatGPT device code.
const guestLoginTimeout = 15 * time.Minute

func main() {
	if os.Getenv("HOMELAB_LEGACY_EXECUTABLE_UNFREEZE") != "owner-break-glass-retained-line" {
		fmt.Fprintln(os.Stderr, "controller is retired and frozen; refusing to run. See docs/migration/frozen-audit-disposition-2026-10-14.md.")
		os.Exit(1)
	}

	listenAddress := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	databasePath := flag.String("database", "controller.sqlite", "SQLite database path")
	flag.Parse()

	os.Exit(runController(context.Background(), controllerRunOptions{
		listen:          *listenAddress,
		database:        *databasePath,
		build:           newHandlerFromEnvironment,
		grace:           shutdownGracePeriod,
		storeCloseGrace: storeCloseGracePeriod,
	}))
}

// principalsFileMaxBytes matches the controllerauth loader's size limit.
const principalsFileMaxBytes = 64 << 10

func newHandler(databasePath string) (http.Handler, func(), error) {
	return newHandlerWithDispatcher(databasePath, nil)
}

func newHandlerFromEnvironment(stopping context.Context, databasePath string) (http.Handler, func(), error) {
	assembly := productionControllerAssembly()
	assembly.stopping = stopping
	return newHandlerFromEnvironmentWithInstanceLock(databasePath, sessionadmission.AcquireInstanceLock, assembly)
}

func newHandlerFromEnvironmentWithLock(databasePath string, acquire func(string) error, options ...controllerAssemblyOptions) (http.Handler, func(), error) {
	if acquire == nil {
		return nil, nil, errors.New("controller instance lock is required")
	}
	return newHandlerFromEnvironmentWithInstanceLock(databasePath, func(path string) (*sessionadmission.InstanceLock, error) {
		return nil, acquire(path)
	}, options...)
}

func newHandlerFromEnvironmentWithInstanceLock(databasePath string, acquire func(string) (*sessionadmission.InstanceLock, error), options ...controllerAssemblyOptions) (http.Handler, func(), error) {
	// An unreadable pause switch fails closed before the lifetime lock,
	// SQLite or any loop: the Controller refuses to start rather than guess.
	intakePaused, err := intakePausedFromEnvironment()
	if err != nil {
		return nil, nil, err
	}
	requestAuth, err := requestAuthFromEnvironment()
	if err != nil {
		return nil, nil, fmt.Errorf("configure Controller request authentication: %w", err)
	}
	if acquire == nil {
		return nil, nil, errors.New("controller instance lock is required")
	}
	assembly := productionControllerAssembly()
	if len(options) > 1 {
		return nil, nil, errors.New("invalid Controller assembly dependencies")
	}
	if len(options) == 1 {
		assembly = options[0]
	}
	config, configErr := loadEnvironmentConfig()
	if configErr != nil && (!assembly.allowUnavailable || os.Getenv("CODEX_SESSION_OPERATOR_TOKEN") != "" || os.Getenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN") != "") {
		return nil, nil, fmt.Errorf("configure Controller runtime before startup: %w", configErr)
	}
	var prepared *preparedExecution
	if configErr == nil {
		if assembly.prepare == nil {
			return nil, nil, errExecutionConfiguration
		}
		prepared, err = assembly.prepare(databasePath, &config)
		if err != nil || prepared == nil {
			// Keep a named, value-free reason; anything else stays opaque.
			if errors.Is(err, errExecutionConfiguration) {
				return nil, nil, err
			}
			return nil, nil, errExecutionConfiguration
		}
		for _, warning := range startupConfigurationWarnings(config.SessionBootstrap != nil, !prepared.archivalForTest) {
			log.Printf("WARNING: controller configuration: %s", warning)
		}
	}
	instanceLock, err := acquire(databasePath)
	if err != nil {
		return nil, nil, fmt.Errorf("acquire controller lifetime lock before SQLite: %w", err)
	}
	admission := sessionadmission.NewRegistry()
	if instanceLock != nil {
		admission = instanceLock.AdmissionRegistry()
		if admission == nil {
			return nil, nil, errors.New("controller acquired no genuine instance admission registry")
		}
	}
	// 3900-3902 are privileged template containers. The legacy template IDs
	// remain reserved during migration, and 3006 is the dedicated P13 worker;
	// none of them may be allocated dynamically.
	database, err := store.OpenWithCapacityConfig(databasePath, store.CapacityConfig{ReservedVMIDs: []int{3004, 3005, 3006, 3013, 3090, 3900, 3901, 3902}})
	if err != nil {
		return nil, nil, fmt.Errorf("open controller store: %w", err)
	}
	startupCtx, startupCancel := context.WithTimeout(context.Background(), time.Minute)
	err = database.PrepareSessionStartup(startupCtx, time.Now().UTC())
	startupCancel()
	if err != nil {
		_ = database.Close()
		return nil, nil, fmt.Errorf("prepare Session startup before admission: %w", err)
	}
	runtimeContext, cancelRuntime := context.WithCancel(context.Background())
	var observationDone <-chan struct{}
	closeStore := func() {
		cancelRuntime()
		if observationDone != nil {
			<-observationDone
		}
		if err := database.Close(); err != nil {
			log.Printf("close controller store: %v", err)
		}
	}

	if configErr != nil {
		server := api.NewServerWithRoutingStateAndRoutes(database, nil, nil, nil, nil, routingStateTokenFromEnvironment(), modelrouter.RouteConfig{}, true)
		if err := server.EnableRequestAuth(requestAuth, log.Default()); err != nil {
			closeStore()
			return nil, nil, err
		}
		server.EnablePrincipalRateLimits(api.DefaultPrincipalRateLimitConfig())
		applyIntakePause(intakePaused, server)
		return server, closeStore, nil
	}

	kubernetesRuntime := k3s.NewProductionKubernetesRuntime(config.Kubernetes)
	var proxmoxRuntime *capacity.ProxmoxRuntime
	var manager *capacity.Manager
	if config.CapacityMode != capacityModeK3sPod {
		proxmoxRuntime = capacity.NewProxmoxRuntime(config.Proxmox)
		manager = capacity.NewManager(proxmoxRuntime, capacity.VMIDRange{Min: controllerVMIDMin, Max: controllerVMIDMax})
		config.CapacityConfig.ReleaseOperations = orchestrator.NewReleaseOperations(kubernetesRuntime, proxmoxRuntime).WithRouteSource(database)
		if !prepared.archivalForTest {
			config.CapacityConfig.ReleaseOperations.(*orchestrator.ReleaseOperations).WithExecutionSource(database)
		}
	}
	var capacityImpl orchestrator.Capacity
	var releaser api.ReleaseReconciler
	var executor *k3s.Executor
	var dispatcher *orchestrator.Broker
	var completer *orchestrator.ResultConsumer
	var maintenance *orchestrator.ExecutionMaintenance
	if prepared.archivalForTest {
		if config.CapacityMode == capacityModeK3sPod {
			closeStore()
			return nil, nil, errors.New("k3s-pod capacity mode requires controlled execution")
		}
		capacityAdapter := orchestrator.NewCapacityAdapterWithConfig(database, manager, config.CapacityConfig)
		capacityImpl = capacityAdapter
		releaser = capacityAdapter
		executor = k3s.New(kubernetesRuntime, database)
		dispatcher = orchestrator.New(capacityImpl, executor)
		completer = orchestrator.NewLegacyResultConsumer(database, executor, capacityImpl)
	} else {
		coordinator, err := k3s.NewWorkerCoordinator(kubernetesRuntime, database, prepared.resolver, prepared.objects, prepared.signer, prepared.keyID)
		if err != nil {
			closeStore()
			return nil, nil, fmt.Errorf("configure worker coordinator: %w", err)
		}
		// Set before the coordinator is shared with any handler or the
		// observation loop: a paused Controller sends no initial worker turn.
		if intakePaused {
			coordinator.PauseIntake()
		}
		if assembly.observeCoordinator != nil {
			assembly.observeCoordinator(coordinator)
		}
		if config.CapacityMode == capacityModeK3sPod {
			podAdapter, err := orchestrator.NewControlledPodCapacityAdapter(database, kubernetesRuntime, coordinator)
			if err != nil {
				closeStore()
				return nil, nil, err
			}
			capacityImpl = podAdapter
			releaser = podAdapter
		} else {
			capacityAdapter, err := orchestrator.NewControlledCapacityAdapter(database, manager, config.CapacityConfig, coordinator)
			if err != nil {
				closeStore()
				return nil, nil, err
			}
			capacityImpl = capacityAdapter
			releaser = capacityAdapter
		}
		executor, err = k3s.NewControlled(kubernetesRuntime, database, coordinator)
		if err != nil {
			closeStore()
			return nil, nil, err
		}
		dispatcher, err = orchestrator.NewPrepared(capacityImpl, executor, coordinator)
		if err != nil {
			closeStore()
			return nil, nil, err
		}
		completer = orchestrator.NewResultConsumer(database, executor, capacityImpl)
		maintenance, err = orchestrator.NewExecutionMaintenance(database, coordinator, capacityImpl)
		if err != nil {
			closeStore()
			return nil, nil, err
		}
	}
	// Set before the dispatcher is shared with any handler.
	if assembly.stopping != nil {
		dispatcher.StopWith(assembly.stopping)
	}
	var sessionManager *sessionruntime.Manager
	var accountService *sessionaccount.Service
	var threadService *sessionthread.Service
	if config.SessionRuntime != nil {
		sessionProxmoxRuntime, runtimeErr := newSessionProxmoxRuntime(config)
		if runtimeErr != nil {
			closeStore()
			return nil, nil, fmt.Errorf("configure Session Proxmox runtime: %w", runtimeErr)
		}
		sessionConfig := *config.SessionRuntime
		sessionConfig.Admission = admission
		sessionConfig.InstanceLock = instanceLock
		if config.SessionBootstrap != nil {
			bootstrapDriver, driverErr := sessionruntime.NewBootstrapDriver(sessionProxmoxRuntime, *config.SessionBootstrap)
			if driverErr != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session bootstrap driver: %w", driverErr)
			}
			bootstrapCoordinator, coordinatorErr := sessionruntime.NewBootstrapCoordinator(database, bootstrapDriver)
			if coordinatorErr != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session bootstrap coordinator: %w", coordinatorErr)
			}
			sessionConfig.Bootstrap = bootstrapCoordinator
			resolver, resolverErr := sessionruntime.NewAppServerConfigResolver(sessionProxmoxRuntime, config.SessionBootstrap.SSHMaterialRoot, config.SessionBootstrap.SSHKeygen, config.SessionBootstrap.SSHExecutable)
			if resolverErr != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session App Server resolver: %w", resolverErr)
			}
			accountService, resolverErr = sessionaccount.NewService(database, resolver, sessionaccount.SSHOpener, guestLoginTimeout, admission)
			if resolverErr != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session account service: %w", resolverErr)
			}
			if pin, enabled, pinErr := sessionThreadPinFromEnvironment(); pinErr != nil {
				closeStore()
				return nil, nil, pinErr
			} else if enabled {
				threadService, resolverErr = sessionthread.NewService(database, resolver, sessionthread.SSHOpener, pin, admission)
				if resolverErr != nil {
					closeStore()
					return nil, nil, fmt.Errorf("configure Session thread service: %w", resolverErr)
				}
			}
		}
		sessionManager, runtimeErr = sessionruntime.NewManager(database, sessionProxmoxRuntime, sessionConfig)
		if runtimeErr != nil {
			closeStore()
			return nil, nil, fmt.Errorf("configure Session runtime manager: %w", runtimeErr)
		}
	}
	server := api.NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, dispatcher, completer, releaser, executor, routingStateTokenFromEnvironment(), config.Routes, true, sessionManager)
	toolchains := k3s.ToolchainNames(config.Kubernetes.ToolchainPaths)
	server.EnableToolchainSummary(toolchains)
	if prepared != nil && prepared.objects != nil {
		server.EnableCustodyStore(prepared.objects)
	}
	if prepared != nil && prepared.workflowAllowlist != nil {
		reader := func(ctx context.Context, repository, baseRef string) ([]byte, bool, error) {
			gitBin, repoDir, ok := prepared.resolver.LocalMirrorInfo(repository)
			if !ok {
				return nil, false, nil
			}
			return workflowcontract.ReadFromBareRepo(ctx, gitBin, repoDir, baseRef)
		}
		server.EnableWorkflowContracts(reader, prepared.workflowAllowlist, toolchains)
	}
	if maintenance != nil {
		if err := server.EnableTaskCancellation(maintenance); err != nil {
			closeStore()
			return nil, nil, err
		}
	}
	if err := server.EnableRequestAuth(requestAuth, log.Default()); err != nil {
		closeStore()
		return nil, nil, err
	}
	server.EnablePrincipalRateLimits(api.DefaultPrincipalRateLimitConfig())
	// The operator-only Session runtime routes are opt-in. A configured token
	// that cannot be honoured is a deployment error, not a silent downgrade.
	if operatorToken := os.Getenv("CODEX_SESSION_OPERATOR_TOKEN"); operatorToken != "" {
		if err := server.EnableSessionRuntimeOperator(operatorToken); err != nil {
			closeStore()
			return nil, nil, fmt.Errorf("configure Session runtime operator routes: %w", err)
		}
		// Guest login needs bootstrap's pinned SSH material; without it the
		// account routes are simply absent.
		if accountService != nil {
			if err := server.EnableSessionAccountOperator(accountService); err != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session account operator routes: %w", err)
			}
		}
		if threadService != nil {
			if err := server.EnableSessionThreadOperator(threadService); err != nil {
				closeStore()
				return nil, nil, fmt.Errorf("configure Session thread operator routes: %w", err)
			}
		}
	}
	// Task recovery routes are opt-in under a dedicated break-glass token
	// that must differ from every other operator credential. A configured
	// token that cannot be honoured is a deployment error, not a silent
	// downgrade; otherwise recovery stays fail-closed.
	if recoveryToken := os.Getenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN"); recoveryToken != "" {
		if err := server.EnableTaskRecoveryOperator(recoveryToken); err != nil {
			closeStore()
			return nil, nil, fmt.Errorf("configure task recovery operator routes: %w", err)
		}
	}
	applyIntakePause(intakePaused, server)
	observationDone = startObservationLoop(runtimeContext, orchestrator.NewObservationLoop(database, completer).WithMaintenance(maintenance))
	return server, closeStore, nil
}

func newSessionProxmoxRuntime(config environmentConfig) (*sessionruntime.ProxmoxRuntime, error) {
	return sessionruntime.NewProxmoxRuntime(sessionruntime.ProxmoxConfig{
		BaseURL: config.Proxmox.BaseURL,
		Node:    config.Proxmox.Node,
		Token:   config.SessionProxmoxToken,
	})
}

func startObservationLoop(ctx context.Context, loop *orchestrator.ObservationLoop) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := loop.Run(ctx, 5*time.Second); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("controller observation loop stopped: %v", err)
		}
	}()
	return done
}

// newHandlerWithDispatcher is an isolated handler seam for archival tests.
// The executable uses the controlled production assembly above.
func newHandlerWithDispatcher(databasePath string, dispatcher api.Dispatcher) (http.Handler, func(), error) {
	database, err := store.Open(databasePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open controller store: %w", err)
	}
	return api.NewServerWithDispatcher(database, dispatcher), func() {
		if err := database.Close(); err != nil {
			log.Printf("close controller store: %v", err)
		}
	}, nil
}

// intakePausedEnvironment names the deployment switch that pauses intake.
const intakePausedEnvironment = "CODEX_CONTROLLER_INTAKE_PAUSED"

// intakePausedFromEnvironment reads the intake pause switch. Only the exact
// values "1" and "true" pause; empty (or unset), "0" and "false" leave intake
// open. Any other value, including surrounding whitespace or another
// spelling, is a configuration error so a typo cannot silently reopen intake.
func intakePausedFromEnvironment() (bool, error) {
	switch os.Getenv(intakePausedEnvironment) {
	case "1", "true":
		return true, nil
	case "", "0", "false":
		return false, nil
	default:
		return false, errors.New(intakePausedEnvironment + " must be 1, true, 0, false or empty")
	}
}

// applyIntakePause pauses the server's work-creating routes when configured
// and logs the intake state once at startup.
func applyIntakePause(paused bool, server *api.Server) {
	if !paused {
		log.Printf("controller intake open (%s unset or false)", intakePausedEnvironment)
		return
	}
	server.PauseIntake()
	log.Printf("controller intake PAUSED (%s): work-creating routes refuse with 503 %s and initial worker turns are withheld; observation, cancellation, completion, release and recovery continue", intakePausedEnvironment, api.IntakePausedReason)
}

// sessionThreadPinFromEnvironment reads the per-epoch thread model pin
// (decision D13). The thread routes exist only when all three are set; a
// partial pin is a deployment error.
func sessionThreadPinFromEnvironment() (store.SessionThreadPin, bool, error) {
	pin := store.SessionThreadPin{
		ModelProvider: os.Getenv("CODEX_SESSION_THREAD_MODEL_PROVIDER"),
		Model:         os.Getenv("CODEX_SESSION_THREAD_MODEL"),
		Effort:        os.Getenv("CODEX_SESSION_THREAD_EFFORT"),
	}
	switch {
	case pin == (store.SessionThreadPin{}):
		return pin, false, nil
	case pin.ModelProvider == "" || pin.Model == "" || pin.Effort == "":
		return pin, false, errors.New("CODEX_SESSION_THREAD_MODEL_PROVIDER, CODEX_SESSION_THREAD_MODEL and CODEX_SESSION_THREAD_EFFORT must be set together")
	}
	return pin, true, nil
}

// requestAuthFromEnvironment validates all request-auth configuration before
// acquiring a lifetime lock, opening SQLite or launching any observation loop.
// Recovery deploys enforce-only: legacy audit/off/exempt settings are errors.
func requestAuthFromEnvironment() (*controllerauth.Authenticator, error) {
	mode := os.Getenv("CODEX_CONTROLLER_AUTH_MODE")
	if mode != "" && mode != "enforce" {
		return nil, errors.New("CODEX_CONTROLLER_AUTH_MODE must be enforce")
	}
	for _, key := range []string{"CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES", "CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL", "CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL"} {
		if os.Getenv(key) != "" {
			return nil, errors.New("Controller request authentication does not support exemptions or open windows")
		}
	}
	path := os.Getenv("CODEX_CONTROLLER_PRINCIPALS_FILE")
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("CODEX_CONTROLLER_PRINCIPALS_FILE is required")
	}
	// Same owned-file standard as the execution configuration. The expected
	// owner is the Controller's own uid: root in production, where the
	// root-owned 0600 execution configuration is readable only by root.
	owner := uint32(os.Geteuid())
	auth, err := controllerauth.LoadOwnedPrincipalsFile(path, owner)
	if errors.Is(err, controllerauth.ErrPrincipalsFileUntrusted) {
		return nil, fmt.Errorf("Controller principals file refused: %s", ownedFileRefusalReason(path, owner, principalsFileMaxBytes))
	}
	if err != nil {
		return nil, err
	}
	// Validate raw values before the routing helper can trim or disable one.
	specialTokens := []string{os.Getenv("CODEX_ROUTING_STATE_TOKEN"), os.Getenv("CODEX_SESSION_OPERATOR_TOKEN"), os.Getenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN")}
	for i, token := range specialTokens {
		if token != "" && (len(token) < 32 || strings.IndexFunc(token, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0) {
			return nil, errors.New("invalid Controller special-route token configuration")
		}
		for _, other := range specialTokens[:i] {
			if token != "" && token == other {
				return nil, errors.New("Controller special-route tokens must differ")
			}
		}

		if auth.UsesToken(token) {
			return nil, errors.New("Controller principal must not reuse a special-route token")
		}
	}
	return auth, nil
}
