package main

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
)

const (
	controllerVMIDMin         = 3000
	controllerVMIDMax         = 3899
	controllerTemplateVMIDMin = 3900
	controllerTemplateVMIDMax = 3902
	capacityModeProxmoxLXC    = "proxmox-lxc"
	capacityModeK3sPod        = "k3s-pod"
)

type environmentConfig struct {
	CapacityMode        string
	Proxmox             capacity.ProxmoxConfig
	Kubernetes          k3s.KubernetesConfig
	CapacityConfig      orchestrator.CapacityAdapterConfig
	Routes              modelrouter.RouteConfig
	SessionRuntime      *sessionruntime.Config
	SessionBootstrap    *sessionruntime.BootstrapDriverConfig
	SessionProxmoxToken string
}

// controllerEnvironmentVariables lists every variable this package reads.
// Tests clear all of them so the shell running them cannot change outcomes;
// TestControllerEnvironmentVariableListIsComplete keeps the list complete.
var controllerEnvironmentVariables = []string{
	"CODEX_CAPACITY_MODE",
	"PROXMOX_BASE_URL", "PROXMOX_NODE", "PROXMOX_TOKEN", "PROXMOX_TEMPLATE_VMID", "PROXMOX_POOL",
	"KUBERNETES_BASE_URL", "KUBERNETES_NAMESPACE", "KUBERNETES_TOKEN", "KUBERNETES_WORKER_IMAGE", "KUBERNETES_SERVICE_ACCOUNT",
	"KUBERNETES_CPU_REQUEST", "KUBERNETES_MEMORY_REQUEST", "KUBERNETES_CPU_LIMIT", "KUBERNETES_MEMORY_LIMIT", "KUEUE_QUEUE_NAME",
	"KUBERNETES_NODE_SELECTOR", "KUBERNETES_EPHEMERAL_STORAGE_LIMIT", "KUBERNETES_ACTIVE_DEADLINE_SECONDS", "KUBERNETES_POD_HARDENING",
	"KUBERNETES_RUNTIME_CLASS_NAME", "KUBERNETES_REPOSITORY_HOST_PATH", "KUBERNETES_TOOLCHAIN_HOST_PATH", "KUBERNETES_TOOLCHAIN_PATHS",
	"CODEX_WORKFLOW_ALLOWLIST_FILE",
	"SESSION_RUNTIME_TEMPLATE_VMID", "SESSION_WORKSPACE_SIZE_GIB", "SESSION_PROXMOX_TOKEN",
	"SESSION_BOOTSTRAP_ENABLED", "SESSION_BOOTSTRAP_CODEX_VERSION", "SESSION_SSH_MATERIAL_ROOT", "SESSION_SSH_KEYGEN",
	"SESSION_BOOTSTRAP_BACKUP_ROOT", "SESSION_BOOTSTRAP_ARTIFACT_ROOT", "SESSION_BOOTSTRAP_HELPER_PATH",
	"SESSION_BOOTSTRAP_HELPER_SHA256", "SESSION_SSH_EXECUTABLE",
	"CODEX_MODEL", "CODEX_MODEL_PROFILE", "CODEX_MODEL_REASONING_EFFORT", "CODEX_WIRE_API", "CODEX_OPENAI_BASE_URL",
	"CODEX_MODEL_SECRET_NAME", "CODEX_MODEL_SECRET_KEY",
	"CODEX_CONTROLLER_WORKER_MODEL", "CODEX_CONTROLLER_STRONG_WORKER_MODEL",
	"CODEX_OPENAI_ROUTE_BASE_URL", "CODEX_OPENAI_ROUTE_SECRET_NAME", "CODEX_OPENAI_ROUTE_SECRET_KEY",
	"CODEX_CCH_ROUTE_BASE_URL", "CODEX_CCH_ROUTE_SECRET_NAME", "CODEX_CCH_ROUTE_SECRET_KEY",
	"CODEX_ROUTING_STATE_TOKEN", "CODEX_SESSION_OPERATOR_TOKEN", "CODEX_TASK_RECOVERY_OPERATOR_TOKEN",
	"CODEX_SESSION_THREAD_MODEL_PROVIDER", "CODEX_SESSION_THREAD_MODEL", "CODEX_SESSION_THREAD_EFFORT",
	"CODEX_CONTROLLER_AUTH_MODE", "CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES", "CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL",
	"CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL", "CODEX_CONTROLLER_PRINCIPALS_FILE", "CODEX_CONTROLLER_EXECUTION_CONFIG",
	"CODEX_CONTROLLER_INTAKE_PAUSED", "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE",
}

// requireSecurePlatformURL refuses a platform base URL that would send a
// bearer token in cleartext: http is accepted only for a loopback host (a
// literal loopback IP or localhost), matching the Session Proxmox runtime.
// Other URL validation stays with the platform packages. The error names the
// variable, never the value.
func requireSecurePlatformURL(name, value string) error {
	parsed, err := url.Parse(value)
	if err != nil || !strings.EqualFold(parsed.Scheme, "http") {
		return nil
	}
	host := parsed.Hostname()
	if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("%s must use https; plain http is accepted only for a loopback host", name)
}

// startupConfigurationWarnings lists settings that are accepted but have no
// effect in this assembly, so an operator learns at startup instead of never.
// Messages name variables only, never values.
func startupConfigurationWarnings(bootstrapEnabled, controlledExecution bool) []string {
	var warnings []string
	pinNames := []string{"CODEX_SESSION_THREAD_MODEL_PROVIDER", "CODEX_SESSION_THREAD_MODEL", "CODEX_SESSION_THREAD_EFFORT"}
	pinSet, pinComplete := false, true
	for _, name := range pinNames {
		if os.Getenv(name) != "" {
			pinSet = true
		} else {
			pinComplete = false
		}
	}
	switch {
	case pinSet && !bootstrapEnabled:
		warnings = append(warnings, "CODEX_SESSION_THREAD_* is set but Session bootstrap is disabled; the thread pin is ignored and not validated")
	case pinSet && pinComplete && os.Getenv("CODEX_SESSION_OPERATOR_TOKEN") == "":
		warnings = append(warnings, "CODEX_SESSION_THREAD_* is set but CODEX_SESSION_OPERATOR_TOKEN is not; the Session thread routes are not mounted")
	}
	if controlledExecution {
		var legacy []string
		for _, name := range []string{"CODEX_MODEL", "CODEX_MODEL_PROFILE", "CODEX_MODEL_REASONING_EFFORT", "CODEX_WIRE_API", "CODEX_OPENAI_BASE_URL", "CODEX_MODEL_SECRET_NAME", "CODEX_MODEL_SECRET_KEY"} {
			if strings.TrimSpace(os.Getenv(name)) != "" {
				legacy = append(legacy, name)
			}
		}
		if len(legacy) != 0 {
			warnings = append(warnings, strings.Join(legacy, ", ")+" set but ignored: controlled workers always run the resolved worker route")
		}
	}
	if os.Getenv("CODEX_CONTROLLER_WORKER_MODEL") != "" && strings.TrimSpace(os.Getenv("CODEX_CONTROLLER_STRONG_WORKER_MODEL")) != "gpt-6.3-astra" {
		var routes []string
		for _, name := range []string{"CODEX_OPENAI_ROUTE_BASE_URL", "CODEX_OPENAI_ROUTE_SECRET_NAME", "CODEX_OPENAI_ROUTE_SECRET_KEY"} {
			if strings.TrimSpace(os.Getenv(name)) != "" {
				routes = append(routes, name)
			}
		}
		if len(routes) != 0 {
			warnings = append(warnings, strings.Join(routes, ", ")+" set but ignored: CODEX_CONTROLLER_WORKER_MODEL selects the fixed GLM route (CODEX_OPENAI_ROUTE_* unused)")
		}
	}
	return warnings
}

// proxmoxExchangeTimeout bounds one worker Proxmox request and its reply. Task
// completion is observed separately by polling, so one exchange is short.
const proxmoxExchangeTimeout = 60 * time.Second

func loadCapacityMode() (string, error) {
	mode := strings.TrimSpace(os.Getenv("CODEX_CAPACITY_MODE"))
	switch mode {
	case "", capacityModeProxmoxLXC:
		return capacityModeProxmoxLXC, nil
	case capacityModeK3sPod:
		return capacityModeK3sPod, nil
	default:
		return "", fmt.Errorf("CODEX_CAPACITY_MODE must be %q or %q", capacityModeProxmoxLXC, capacityModeK3sPod)
	}
}

func parseNodeSelector(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	selector := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || key == "" || value == "" {
			return nil, fmt.Errorf("KUBERNETES_NODE_SELECTOR entries must be key=value")
		}
		if _, dup := selector[key]; dup {
			return nil, fmt.Errorf("KUBERNETES_NODE_SELECTOR contains duplicate key %q", key)
		}
		selector[key] = value
	}
	return selector, nil
}

func parsePodHardening(capacityMode string) (bool, error) {
	raw := strings.TrimSpace(os.Getenv("KUBERNETES_POD_HARDENING"))
	switch raw {
	case "":
		return capacityMode == capacityModeK3sPod, nil
	case "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	default:
		return false, fmt.Errorf("KUBERNETES_POD_HARDENING must be 1, true, 0, false or empty")
	}
}

func loadEnvironmentConfig() (environmentConfig, error) {
	capacityMode, err := loadCapacityMode()
	if err != nil {
		return environmentConfig{}, err
	}
	sessionRuntimeConfig, err := loadSessionRuntimeConfig()
	if err != nil {
		return environmentConfig{}, err
	}
	sessionBootstrapConfig, err := loadSessionBootstrapConfig(sessionRuntimeConfig != nil)
	if err != nil {
		return environmentConfig{}, err
	}
	required := []string{
		"KUBERNETES_BASE_URL", "KUBERNETES_NAMESPACE", "KUBERNETES_TOKEN",
		"KUBERNETES_WORKER_IMAGE", "KUBERNETES_SERVICE_ACCOUNT",
	}
	if capacityMode == capacityModeProxmoxLXC {
		required = append([]string{"PROXMOX_BASE_URL", "PROXMOX_NODE", "PROXMOX_TOKEN", "PROXMOX_TEMPLATE_VMID"}, required...)
	} else if sessionRuntimeConfig != nil {
		required = append([]string{"PROXMOX_BASE_URL", "PROXMOX_NODE"}, required...)
	}

	values := map[string]string{}
	var missing []string
	for _, name := range required {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			missing = append(missing, name)
			continue
		}
		values[name] = value
	}
	if capacityMode == capacityModeK3sPod && sessionRuntimeConfig == nil {
		for _, name := range []string{"PROXMOX_BASE_URL", "PROXMOX_NODE"} {
			if value := strings.TrimSpace(os.Getenv(name)); value != "" {
				values[name] = value
			}
		}
	}
	if len(missing) != 0 {
		return environmentConfig{}, fmt.Errorf("missing required controller environment variables: %s", strings.Join(missing, ", "))
	}

	for _, name := range []string{"PROXMOX_BASE_URL", "KUBERNETES_BASE_URL"} {
		if values[name] == "" {
			continue
		}
		if err := requireSecurePlatformURL(name, values[name]); err != nil {
			return environmentConfig{}, err
		}
	}
	var templateVMID int
	if capacityMode == capacityModeProxmoxLXC {
		templateVMID, err = strconv.Atoi(values["PROXMOX_TEMPLATE_VMID"])
		if err != nil || templateVMID < controllerTemplateVMIDMin || templateVMID > controllerTemplateVMIDMax {
			return environmentConfig{}, fmt.Errorf("PROXMOX_TEMPLATE_VMID must be an integer in %d-%d", controllerTemplateVMIDMin, controllerTemplateVMIDMax)
		}
	}
	sessionProxmoxToken := ""
	if sessionRuntimeConfig != nil {
		sessionProxmoxToken = strings.TrimSpace(os.Getenv("SESSION_PROXMOX_TOKEN"))
		if sessionProxmoxToken == "" {
			return environmentConfig{}, fmt.Errorf("SESSION_PROXMOX_TOKEN is required when Session runtime is configured")
		}
		if workerToken := strings.TrimSpace(os.Getenv("PROXMOX_TOKEN")); workerToken != "" && sessionProxmoxToken == workerToken {
			return environmentConfig{}, fmt.Errorf("SESSION_PROXMOX_TOKEN must be distinct from PROXMOX_TOKEN")
		}
	}
	model := strings.TrimSpace(os.Getenv("CODEX_MODEL"))
	modelProfile := strings.TrimSpace(os.Getenv("CODEX_MODEL_PROFILE"))
	baseURL := strings.TrimSpace(os.Getenv("CODEX_OPENAI_BASE_URL"))
	secretName := strings.TrimSpace(os.Getenv("CODEX_MODEL_SECRET_NAME"))
	wireAPI := strings.TrimSpace(os.Getenv("CODEX_WIRE_API"))
	reasoningEffort, reasoningErr := configuredReasoningEffort(model, modelProfile, os.Getenv("CODEX_MODEL_REASONING_EFFORT"))
	if reasoningErr != nil {
		return environmentConfig{}, reasoningErr
	}
	if model != "" || wireAPI != "" || baseURL != "" || secretName != "" {
		if model == "" || wireAPI == "" || baseURL == "" || secretName == "" {
			return environmentConfig{}, fmt.Errorf("CODEX_MODEL, CODEX_WIRE_API, CODEX_OPENAI_BASE_URL, and CODEX_MODEL_SECRET_NAME must be configured together")
		}
		if wireAPI != "responses" && wireAPI != "chat-completions" {
			return environmentConfig{}, fmt.Errorf("unsupported CODEX_WIRE_API %q", wireAPI)
		}
		if model == "glm-5.3-flash" && wireAPI != "chat-completions" {
			return environmentConfig{}, fmt.Errorf("glm-5.3-flash requires CODEX_WIRE_API=chat-completions")
		}
	}
	routes, routeErr := loadRouteConfig()
	if routeErr != nil {
		return environmentConfig{}, routeErr
	}
	queueName := strings.TrimSpace(os.Getenv("KUEUE_QUEUE_NAME"))
	cpuRequest := strings.TrimSpace(os.Getenv("KUBERNETES_CPU_REQUEST"))
	memoryRequest := strings.TrimSpace(os.Getenv("KUBERNETES_MEMORY_REQUEST"))
	cpuLimit := strings.TrimSpace(os.Getenv("KUBERNETES_CPU_LIMIT"))
	memoryLimit := strings.TrimSpace(os.Getenv("KUBERNETES_MEMORY_LIMIT"))
	nodeSelector, err := parseNodeSelector(os.Getenv("KUBERNETES_NODE_SELECTOR"))
	if err != nil {
		return environmentConfig{}, err
	}
	ephemeralStorageLimit := strings.TrimSpace(os.Getenv("KUBERNETES_EPHEMERAL_STORAGE_LIMIT"))
	var activeDeadlineSeconds int64
	if rawDeadline := strings.TrimSpace(os.Getenv("KUBERNETES_ACTIVE_DEADLINE_SECONDS")); rawDeadline != "" {
		parsedDeadline, convErr := strconv.ParseInt(rawDeadline, 10, 64)
		if convErr != nil || parsedDeadline <= 0 {
			return environmentConfig{}, fmt.Errorf("KUBERNETES_ACTIVE_DEADLINE_SECONDS must be a positive integer")
		}
		activeDeadlineSeconds = parsedDeadline
	}
	hardenedPodSecurity, err := parsePodHardening(capacityMode)
	if err != nil {
		return environmentConfig{}, err
	}
	repositoryHostPath := strings.TrimSpace(os.Getenv("KUBERNETES_REPOSITORY_HOST_PATH"))
	toolchainHostPath := strings.TrimSpace(os.Getenv("KUBERNETES_TOOLCHAIN_HOST_PATH"))
	if toolchainHostPath != "" {
		toolchainHostPath = path.Clean(toolchainHostPath)
	}
	var toolchainPaths []string
	if rawToolchainPaths := strings.TrimSpace(os.Getenv("KUBERNETES_TOOLCHAIN_PATHS")); rawToolchainPaths != "" {
		for _, entry := range strings.FieldsFunc(rawToolchainPaths, func(r rune) bool { return r == ',' || r == ':' }) {
			if cleaned := strings.TrimSpace(entry); cleaned != "" {
				toolchainPaths = append(toolchainPaths, cleaned)
			}
		}
	}
	config := environmentConfig{
		CapacityMode: capacityMode,
		Proxmox: capacity.ProxmoxConfig{
			BaseURL: values["PROXMOX_BASE_URL"],
			Node:    values["PROXMOX_NODE"],
			Token:   values["PROXMOX_TOKEN"],
			Pool:    strings.TrimSpace(os.Getenv("PROXMOX_POOL")),
			Range:   capacity.VMIDRange{Min: controllerVMIDMin, Max: controllerVMIDMax},
			// A finite deadline for every exchange, covering response headers
			// and body: a stalled clone reply would otherwise hold the clone
			// gate indefinitely. A deadline after submission is reported by
			// the runtime as an unknown outcome, never as success.
			Client: &http.Client{Timeout: proxmoxExchangeTimeout},
		},
		Kubernetes: k3s.KubernetesConfig{
			BaseURL:               values["KUBERNETES_BASE_URL"],
			Namespace:             values["KUBERNETES_NAMESPACE"],
			Token:                 values["KUBERNETES_TOKEN"],
			WorkerImage:           values["KUBERNETES_WORKER_IMAGE"],
			ServiceAccount:        values["KUBERNETES_SERVICE_ACCOUNT"],
			Model:                 model,
			ModelProfile:          modelProfile,
			WireAPI:               wireAPI,
			ReasoningEffort:       reasoningEffort,
			OpenAIBaseURL:         baseURL,
			ModelSecretName:       secretName,
			ModelSecretKey:        strings.TrimSpace(os.Getenv("CODEX_MODEL_SECRET_KEY")),
			QueueName:             queueName,
			CPURequest:            cpuRequest,
			MemoryRequest:         memoryRequest,
			CPULimit:              cpuLimit,
			MemoryLimit:           memoryLimit,
			NodeSelector:          nodeSelector,
			EphemeralStorageLimit: ephemeralStorageLimit,
			ActiveDeadlineSeconds: activeDeadlineSeconds,
			HardenedPodSecurity:   hardenedPodSecurity,
			RuntimeClassName:      strings.TrimSpace(os.Getenv("KUBERNETES_RUNTIME_CLASS_NAME")),
			RepositoryHostPath:    repositoryHostPath,
			ToolchainHostPath:     toolchainHostPath,
			ToolchainPaths:        toolchainPaths,

			// Match the entry-point guard exactly; do not trim or case-fold.
			LegacyAgentdUnfreeze: os.Getenv("HOMELAB_LEGACY_EXECUTABLE_UNFREEZE") == "owner-break-glass-retained-line",
		},
		CapacityConfig: orchestrator.CapacityAdapterConfig{
			TemplateVMID: templateVMID,
			Priority:     1,
		},
		Routes:              routes,
		SessionRuntime:      sessionRuntimeConfig,
		SessionBootstrap:    sessionBootstrapConfig,
		SessionProxmoxToken: sessionProxmoxToken,
	}
	if capacityMode == capacityModeProxmoxLXC {
		if err := config.Proxmox.ValidateConfig(); err != nil {
			return environmentConfig{}, fmt.Errorf("invalid Proxmox configuration: %w", err)
		}
	}
	if err := config.Kubernetes.ValidateConfig(); err != nil {
		return environmentConfig{}, fmt.Errorf("invalid Kubernetes configuration: %w", err)
	}
	return config, nil
}

func loadSessionBootstrapConfig(sessionRuntimeConfigured bool) (*sessionruntime.BootstrapDriverConfig, error) {
	enabledValue := strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_ENABLED"))
	enabled := false
	switch strings.ToLower(enabledValue) {
	case "", "false":
	case "true":
		enabled = true
	default:
		return nil, fmt.Errorf("SESSION_BOOTSTRAP_ENABLED must be true or false")
	}
	paths := map[string]string{
		"SESSION_SSH_MATERIAL_ROOT":       strings.TrimSpace(os.Getenv("SESSION_SSH_MATERIAL_ROOT")),
		"SESSION_SSH_KEYGEN":              strings.TrimSpace(os.Getenv("SESSION_SSH_KEYGEN")),
		"SESSION_BOOTSTRAP_BACKUP_ROOT":   strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_BACKUP_ROOT")),
		"SESSION_BOOTSTRAP_ARTIFACT_ROOT": strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_ARTIFACT_ROOT")),
		"SESSION_BOOTSTRAP_HELPER_PATH":   strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_HELPER_PATH")),
		"SESSION_SSH_EXECUTABLE":          strings.TrimSpace(os.Getenv("SESSION_SSH_EXECUTABLE")),
	}
	helperPin := strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_HELPER_SHA256"))
	configuredPaths := helperPin != ""
	for _, value := range paths {
		configuredPaths = configuredPaths || value != ""
	}
	if !enabled {
		if configuredPaths {
			return nil, fmt.Errorf("Session bootstrap paths require SESSION_BOOTSTRAP_ENABLED=true")
		}
		return nil, nil
	}
	codexVersion := strings.TrimSpace(os.Getenv("SESSION_BOOTSTRAP_CODEX_VERSION"))
	if codexVersion == "" {
		codexVersion = "0.160.0"
	}
	if codexVersion != "0.155.0" && codexVersion != "0.160.0" {
		return nil, fmt.Errorf("SESSION_BOOTSTRAP_CODEX_VERSION must be a pinned supported release")
	}
	if !sessionRuntimeConfigured {
		return nil, fmt.Errorf("Session bootstrap requires Session runtime configuration")
	}
	for name, value := range paths {
		if value == "" {
			return nil, fmt.Errorf("%s is required when Session bootstrap is enabled", name)
		}
	}
	if len(helperPin) != 64 || strings.Trim(helperPin, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("SESSION_BOOTSTRAP_HELPER_SHA256 must be an explicit lowercase SHA256 pin")
	}
	return &sessionruntime.BootstrapDriverConfig{
		SSHMaterialRoot:    paths["SESSION_SSH_MATERIAL_ROOT"],
		SSHKeygen:          paths["SESSION_SSH_KEYGEN"],
		BackupRoot:         paths["SESSION_BOOTSTRAP_BACKUP_ROOT"],
		ArtifactRoot:       paths["SESSION_BOOTSTRAP_ARTIFACT_ROOT"],
		HelperArtifactPath: paths["SESSION_BOOTSTRAP_HELPER_PATH"],
		HelperSHA256:       helperPin,
		CodexVersion:       codexVersion,
		SSHExecutable:      paths["SESSION_SSH_EXECUTABLE"],
	}, nil
}

func loadRouteConfig() (modelrouter.RouteConfig, error) {
	openAIBase := strings.TrimSpace(os.Getenv("CODEX_OPENAI_ROUTE_BASE_URL"))
	openAISecret := strings.TrimSpace(os.Getenv("CODEX_OPENAI_ROUTE_SECRET_NAME"))
	openAIKey := strings.TrimSpace(os.Getenv("CODEX_OPENAI_ROUTE_SECRET_KEY"))
	cchBase := strings.TrimSpace(os.Getenv("CODEX_CCH_ROUTE_BASE_URL"))
	cchSecret := strings.TrimSpace(os.Getenv("CODEX_CCH_ROUTE_SECRET_NAME"))
	cchKey := strings.TrimSpace(os.Getenv("CODEX_CCH_ROUTE_SECRET_KEY"))
	if fixed := os.Getenv("CODEX_CONTROLLER_WORKER_MODEL"); fixed != "" {
		if fixed != "glm-5.3-flash" {
			return modelrouter.RouteConfig{}, fmt.Errorf("CODEX_CONTROLLER_WORKER_MODEL must be glm-5.3-flash when set")
		}
		config := modelrouter.RouteConfig{
			FixedWorkerMode: modelrouter.ModeFixedGLM,
			GLM:             modelrouter.RouteSettings{Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: cchBase, SecretName: cchSecret, SecretKey: cchKey},
		}
		if _, err := modelrouter.Resolve(modelrouter.ModeFixedGLM, modelrouter.RoleWorker, config); err != nil {
			return modelrouter.RouteConfig{}, fmt.Errorf("fixed GLM worker route is not configured: %w", err)
		}
		switch strong := strings.TrimSpace(os.Getenv("CODEX_CONTROLLER_STRONG_WORKER_MODEL")); strong {
		case "":
		case "muse-spark-1.3-contributor":
			config.StrongWorkerMode = modelrouter.ModeFixedSpark
			config.Spark = modelrouter.RouteSettings{Provider: "cch", Model: "muse-spark-1.3-contributor", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "xhigh", BaseURL: cchBase, SecretName: cchSecret, SecretKey: cchKey}
			if _, err := modelrouter.Resolve(modelrouter.ModeFixedSpark, modelrouter.RoleWorker, config); err != nil {
				return modelrouter.RouteConfig{}, fmt.Errorf("strong spark worker route is not configured: %w", err)
			}
		case "muse-ember-1.1":
			config.StrongWorkerMode = modelrouter.ModeFixedEmber
			config.Ember = modelrouter.RouteSettings{Provider: "cch", Model: "muse-ember-1.1", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "xhigh", BaseURL: cchBase, SecretName: cchSecret, SecretKey: cchKey}
			if _, err := modelrouter.Resolve(modelrouter.ModeFixedEmber, modelrouter.RoleWorker, config); err != nil {
				return modelrouter.RouteConfig{}, fmt.Errorf("strong ember worker route is not configured: %w", err)
			}
		case "gpt-6.3-astra":
			if openAIBase == "" {
				openAIBase = "https://api.openai.com/v1"
			}
			config.StrongWorkerMode = modelrouter.ModeNormal
			config.OpenAI = modelrouter.RouteSettings{Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium", BaseURL: openAIBase, SecretName: openAISecret, SecretKey: openAIKey}
			if _, err := modelrouter.Resolve(modelrouter.ModeNormal, modelrouter.RoleWorker, config); err != nil {
				return modelrouter.RouteConfig{}, fmt.Errorf("strong OpenAI worker route is not configured: %w", err)
			}
		default:
			return modelrouter.RouteConfig{}, fmt.Errorf("CODEX_CONTROLLER_STRONG_WORKER_MODEL must be empty, muse-spark-1.3-contributor, muse-ember-1.1, or gpt-6.3-astra")
		}
		return config, nil
	}
	configured := openAIBase != "" || openAISecret != "" || openAIKey != "" || cchBase != "" || cchSecret != "" || cchKey != ""
	if !configured {
		return modelrouter.RouteConfig{}, nil
	}
	if openAIBase == "" {
		openAIBase = "https://api.openai.com/v1"
	}
	if cchBase == "" {
		return modelrouter.RouteConfig{}, fmt.Errorf("route configuration requires CODEX_CCH_ROUTE_BASE_URL")
	}
	if openAISecret == "" || openAIKey == "" || cchSecret == "" || cchKey == "" {
		return modelrouter.RouteConfig{}, fmt.Errorf("route configuration requires OpenAI and CC Hub Kubernetes Secret references")
	}
	return modelrouter.RouteConfig{
		OpenAI: modelrouter.RouteSettings{Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium", BaseURL: openAIBase, SecretName: openAISecret, SecretKey: openAIKey},
		Spark:  modelrouter.RouteSettings{Provider: "cch", Model: "muse-spark-1.3-contributor", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "xhigh", BaseURL: cchBase, SecretName: cchSecret, SecretKey: cchKey},
		GLM:    modelrouter.RouteSettings{Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: cchBase, SecretName: cchSecret, SecretKey: cchKey},
	}, nil
}

// routingStateTokenFromEnvironment fails closed: an absent or short token
// leaves the internal quota-state endpoint disabled.
func routingStateTokenFromEnvironment() string {
	token := strings.TrimSpace(os.Getenv("CODEX_ROUTING_STATE_TOKEN"))
	if len(token) < 32 {
		return ""
	}
	return token
}

func configuredReasoningEffort(model, profile, configured string) (string, error) {
	selected := strings.TrimSpace(model)
	if selected != "muse-spark-1.3-contributor" && selected != "muse-ember-1.1" && selected != "glm-5.3-flash" {
		selected = strings.TrimSpace(profile)
	}
	want := map[string]string{
		"glm-5.3-flash":              "max",
		"muse-spark-1.3-contributor": "xhigh",
		"muse-ember-1.1":             "xhigh",
		"gpt-6.3-astra":              "medium",
	}[selected]
	configured = strings.TrimSpace(configured)
	if want == "" {
		return configured, nil
	}
	if configured == "" {
		return want, nil
	}
	if configured != want {
		return "", fmt.Errorf("model %q requires CODEX_MODEL_REASONING_EFFORT=%q", selected, want)

	}
	return configured, nil
}

func loadSessionRuntimeConfig() (*sessionruntime.Config, error) {
	templateValue := strings.TrimSpace(os.Getenv("SESSION_RUNTIME_TEMPLATE_VMID"))
	workspaceSizeValue := strings.TrimSpace(os.Getenv("SESSION_WORKSPACE_SIZE_GIB"))
	if templateValue == "" && workspaceSizeValue == "" {
		return nil, nil
	}
	if templateValue == "" || workspaceSizeValue == "" {
		return nil, fmt.Errorf("SESSION_RUNTIME_TEMPLATE_VMID and SESSION_WORKSPACE_SIZE_GIB must be configured together")
	}
	templateVMID, err := strconv.Atoi(templateValue)
	if err != nil || templateVMID < controllerTemplateVMIDMin || templateVMID > controllerTemplateVMIDMax {
		return nil, fmt.Errorf("SESSION_RUNTIME_TEMPLATE_VMID must be an integer in %d-%d", controllerTemplateVMIDMin, controllerTemplateVMIDMax)
	}
	workspaceSizeGiB, err := strconv.Atoi(workspaceSizeValue)
	if err != nil || workspaceSizeGiB < 1 {
		return nil, fmt.Errorf("SESSION_WORKSPACE_SIZE_GIB must be a positive integer")
	}
	return &sessionruntime.Config{TemplateVMID: templateVMID, SystemStorage: sessionruntime.SessionSystemStorage, WorkspaceStorage: "pool", WorkspaceSizeGiB: workspaceSizeGiB}, nil
}
