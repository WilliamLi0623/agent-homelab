package k3s

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
)

var ErrWorkerNotReady = errors.New("Kubernetes worker Pod is not ready")
var ErrResultProtocol = errors.New("agentd result protocol is invalid")
var ErrExecutionNotFound = errors.New("Kubernetes execution Job not found")
var labelValuePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
var labelPrefixPattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?)*$`)
var resourceQuantityPattern = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+|n|u|m|k|M|G|T|P|E|Ki|Mi|Gi|Ti|Pi|Ei)?$`)

type KubernetesConfig struct {
	WorkerControlRoot       string
	WorkerPolicyPath        string
	WorkerPolicySecretName  string
	WorkerPolicySecretKey   string
	WorkerResultAuthorName  string
	WorkerResultAuthorEmail string
	BaseURL                 string
	Namespace               string
	Token                   string
	WorkerImage             string
	ServiceAccount          string
	Model                   string
	ModelProfile            string
	WireAPI                 string
	ReasoningEffort         string
	OpenAIBaseURL           string
	ModelSecretName         string
	ModelSecretKey          string
	QueueName               string
	CPURequest              string
	MemoryRequest           string
	CPULimit                string
	MemoryLimit             string
	NodeSelector            map[string]string
	EphemeralStorageLimit   string
	ActiveDeadlineSeconds   int64
	HardenedPodSecurity     bool
	RuntimeClassName        string
	RepositoryHostPath      string
	ToolchainHostPath       string
	ToolchainPaths          []string
	HTTPClient              *http.Client
	DrainTimeout            time.Duration
	DrainPollInterval       time.Duration

	// LegacyAgentdUnfreeze forwards the owner's explicit retained-line opt-in
	// to this runtime's workers. The runtime never reads process environment.
	LegacyAgentdUnfreeze bool
}

type KubernetesRuntime struct {
	config         KubernetesConfig
	requireRoute   bool
	requireControl bool
	// terminalRefusals holds the withheld platform-terminal proofs already
	// logged by this process.
	terminalRefusals sync.Map
}

// NewKubernetesRuntime is the compatibility constructor used by isolated
// runtime tests and legacy callers that still supply model settings directly.
// Production controller assembly must use NewProductionKubernetesRuntime.
func NewKubernetesRuntime(config KubernetesConfig) *KubernetesRuntime {
	return newKubernetesRuntime(config, false)
}

// NewProductionKubernetesRuntime constructs the fail-closed runtime used by
// the controller. Every Job must carry a validated, attempt-frozen worker
// route before this runtime will contact Kubernetes.
func NewProductionKubernetesRuntime(config KubernetesConfig) *KubernetesRuntime {
	runtime := newKubernetesRuntime(config, true)
	runtime.requireControl = true
	return runtime
}

func newKubernetesRuntime(config KubernetesConfig, requireRoute bool) *KubernetesRuntime {
	if config.HTTPClient == nil {
		config.HTTPClient = http.DefaultClient
	}
	client := *config.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	config.HTTPClient = &client
	return &KubernetesRuntime{config: config, requireRoute: requireRoute}
}

func (c KubernetesConfig) ValidateConfig() error {
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("Kubernetes BaseURL must be an http/https URL with a host")
	}
	if c.Namespace == "" || c.WorkerImage == "" || c.ServiceAccount == "" || c.Token == "" {
		return errors.New("Kubernetes namespace, worker image, service account, and token are required")
	}
	if err := validateNodeSelector(c.NodeSelector); err != nil {
		return err
	}
	if c.EphemeralStorageLimit != "" && !resourceQuantityPattern.MatchString(c.EphemeralStorageLimit) {
		return fmt.Errorf("invalid Kubernetes ephemeral-storage limit quantity %q", c.EphemeralStorageLimit)
	}
	if c.ActiveDeadlineSeconds < 0 {
		return errors.New("Kubernetes activeDeadlineSeconds must not be negative")
	}
	if err := validateRepositoryHostPath(c.RepositoryHostPath); err != nil {
		return err
	}
	if err := validateToolchainConfig(c.ToolchainHostPath, c.ToolchainPaths); err != nil {
		return err
	}
	if c.RuntimeClassName != "" {
		if len(c.RuntimeClassName) > 253 || !labelPrefixPattern.MatchString(c.RuntimeClassName) {
			return fmt.Errorf("invalid Kubernetes RuntimeClassName %q", c.RuntimeClassName)
		}
	}
	if c.QueueName == "" {
		if c.CPURequest != "" || c.MemoryRequest != "" || c.CPULimit != "" || c.MemoryLimit != "" {
			return errors.New("Kubernetes resource requests and limits require a Kueue queue")
		}
		return nil
	}
	if !validLabelValue(c.QueueName) {
		return errors.New("Kueue queue name must be a valid Kubernetes label value")
	}
	if c.CPURequest == "" || c.MemoryRequest == "" {
		return errors.New("Kueue queue requires CPU and memory requests")
	}
	for name, value := range map[string]string{
		"CPU request": c.CPURequest, "memory request": c.MemoryRequest,
		"CPU limit": c.CPULimit, "memory limit": c.MemoryLimit,
	} {
		if value != "" && !resourceQuantityPattern.MatchString(value) {
			return fmt.Errorf("invalid Kubernetes %s quantity %q", name, value)
		}
	}
	if (c.CPULimit == "") != (c.MemoryLimit == "") {
		return errors.New("Kubernetes CPU and memory limits must be configured together")
	}
	return nil
}

func validateRepositoryHostPath(hostPath string) error {
	if hostPath == "" {
		return nil
	}
	cleanHost := path.Clean(hostPath)
	if cleanHost != hostPath || !strings.HasPrefix(cleanHost, "/opt/") || len(cleanHost) <= len("/opt/") || strings.ContainsAny(hostPath, "\x00\r\n") {
		return fmt.Errorf("KUBERNETES_REPOSITORY_HOST_PATH must be a clean absolute path under /opt/: %q", hostPath)
	}
	return nil
}

func validateToolchainConfig(hostPath string, paths []string) error {
	if hostPath == "" {
		if len(paths) > 0 {
			return errors.New("KUBERNETES_TOOLCHAIN_PATHS requires KUBERNETES_TOOLCHAIN_HOST_PATH")
		}
		return nil
	}
	cleanHost := path.Clean(hostPath)
	if cleanHost != hostPath || !strings.HasPrefix(cleanHost, "/opt/") || strings.ContainsAny(hostPath, "\x00\r\n") {
		return fmt.Errorf("KUBERNETES_TOOLCHAIN_HOST_PATH must be a clean absolute path under /opt/: %q", hostPath)
	}
	for _, entry := range paths {
		cleanEntry := path.Clean(entry)
		if cleanEntry != entry || !strings.HasPrefix(cleanEntry, "/opt/codex-toolchains/") || strings.ContainsAny(entry, "\x00\r\n") {
			return fmt.Errorf("KUBERNETES_TOOLCHAIN_PATHS entry must be a clean absolute path under /opt/codex-toolchains/: %q", entry)
		}
	}
	return nil
}

// ToolchainNames extracts sorted, unique toolchain directory names (first path
// segment strictly under /opt/codex-toolchains/) without exposing host paths.
func ToolchainNames(paths []string) []string {
	seen := make(map[string]struct{})
	var names []string
	for _, entry := range paths {
		clean := path.Clean(entry)
		if !strings.HasPrefix(clean, "/opt/codex-toolchains/") {
			continue
		}
		rest := strings.TrimPrefix(clean, "/opt/codex-toolchains/")
		name, _, _ := strings.Cut(rest, "/")
		if name == "" || name == "." || name == ".." {
			continue
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

var dnsInvalid = regexp.MustCompile(`[^a-z0-9-]+`)

func jobName(taskID, attemptID string) string {
	h := sha256.Sum256([]byte(taskID + "\x00" + attemptID))
	base := strings.ToLower(dnsInvalid.ReplaceAllString(taskID, "-"))
	base = strings.Trim(base, "-")
	if base == "" {
		base = "task"
	}
	suffix := "-" + hex.EncodeToString(h[:])[:16]
	base = strings.Trim(base, "-")
	if len(base)+len(suffix) > 63 {
		base = strings.TrimRight(base[:63-len(suffix)], "-")
	}
	return base + suffix
}

type kJob struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Metadata   struct {
		Name      string            `json:"name"`
		Labels    map[string]string `json:"labels"`
		UID       string            `json:"uid"`
		Namespace string            `json:"namespace"`
	} `json:"metadata"`
	Status struct {
		Active      int `json:"active"`
		Succeeded   int `json:"succeeded"`
		Failed      int `json:"failed"`
		Terminating int `json:"terminating"`
		Conditions  []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"conditions"`
	} `json:"status"`
}

// podTypeMeta is a Pod object's own type metadata. List items may omit it;
// foreignType is the single item rule every Pod list consumer applies.
type podTypeMeta struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
}

type kPod struct {
	podTypeMeta
	Metadata struct {
		Name            string            `json:"name"`
		UID             string            `json:"uid"`
		Namespace       string            `json:"namespace"`
		Labels          map[string]string `json:"labels"`
		OwnerReferences []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			UID  string `json:"uid"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
}

// foreignType reports a Pod object that explicitly names another kind or API
// version. List items may omit TypeMeta; an explicit foreign one is no evidence.
func (p podTypeMeta) foreignType() bool {
	return (p.Kind != "" && p.Kind != "Pod") || (p.APIVersion != "" && p.APIVersion != "v1")
}

type kPodList struct {
	podListEvidence
	Items []kPod `json:"items"`
}

// localCreateRefusal marks a CreateJob failure found before the creation was
// submitted: nothing was created, so it is a definitive refusal.
func localCreateRefusal(err error) error {
	return fmt.Errorf("%w: %w", ErrRejected, err)
}

func (r *KubernetesRuntime) CreateJob(ctx context.Context, request JobRequest) (Job, error) {
	if err := r.config.ValidateConfig(); err != nil {
		return Job{}, localCreateRefusal(err)
	}
	if r.requireRoute && request.Route == nil {
		return Job{}, localCreateRefusal(errors.New("resolved worker route is required"))
	}
	var route *modelrouter.ResolvedRoute
	if request.Route != nil {
		routeCopy := *request.Route
		if err := modelrouter.ValidateResolvedRoute(routeCopy); err != nil {
			return Job{}, localCreateRefusal(fmt.Errorf("invalid resolved route: %w", err))
		}
		if routeCopy.Role != modelrouter.RoleWorker {
			return Job{}, localCreateRefusal(fmt.Errorf("invalid resolved route: role %q is not a worker route", routeCopy.Role))
		}
		route = &routeCopy
	}
	if route == nil && request.ModelProfile != "" && r.config.ModelProfile != "" && request.ModelProfile != r.config.ModelProfile {
		return Job{}, localCreateRefusal(fmt.Errorf("model profile %q is not configured for this worker (configured %q)", request.ModelProfile, r.config.ModelProfile))
	}
	model, modelProfile, wireAPI, reasoningEffort, baseURL := r.config.Model, r.config.ModelProfile, r.config.WireAPI, r.config.ReasoningEffort, r.config.OpenAIBaseURL
	secretName, secretKey := r.config.ModelSecretName, r.config.ModelSecretKey
	if route == nil && request.ModelProfile != "" {
		modelProfile = request.ModelProfile
	}
	if route != nil {
		model, modelProfile, wireAPI, reasoningEffort, baseURL = route.Model, route.Model, string(route.WireAPI), route.ReasoningEffort, route.BaseURL
		secretName, secretKey = route.SecretName, route.SecretKey
	}
	if err := r.validateProtocolLaunch(request); err != nil {
		return Job{}, localCreateRefusal(err)
	}
	if request.Protocol != nil && !validLabelValue(request.CreationOperationID) {
		return Job{}, localCreateRefusal(errors.New("durable create operation identity is required"))
	}
	name := jobName(request.TaskID, request.AttemptID)
	workspacePath := "/workspace/" + request.AttemptID
	if request.WorkspacePath != "" && request.WorkspacePath != workspacePath {
		return Job{}, localCreateRefusal(errors.New("workspace path must be the attempt-scoped /workspace path"))
	}
	labels := map[string]string{"task_id": request.TaskID, "attempt_id": request.AttemptID, "executor": executorName}
	if r.config.QueueName != "" {
		labels["kueue.x-k8s.io/queue-name"] = r.config.QueueName
	}
	// The complete route projection every later operation compares with:
	// no missing, extra or different route label is accepted.
	expectedRoute := map[string]string{}
	if route != nil {
		for key, value := range routeLabels(*route) {
			labels[key] = value
			expectedRoute[key] = value
		}
	}
	if request.Protocol != nil {
		digest, _ := request.Protocol.Spec.Digest()
		labels[controlSpecLabel] = controlDigestLabel(digest)
		labels[controlCreateLabel] = request.CreationOperationID
	}
	if !validLabelValue(request.TaskID) || !validLabelValue(request.AttemptID) {
		return Job{}, localCreateRefusal(errors.New("task_id and attempt_id must be valid Kubernetes label values of at most 63 characters"))
	}
	if request.NodeName != "" && !validLabelValue(request.NodeName) {
		return Job{}, localCreateRefusal(errors.New("node name must be a valid Kubernetes node label value"))
	}
	var existing kJob
	err := r.exchange(ctx, http.MethodGet, r.path("apis/batch/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/jobs/"+url.PathEscape(name)), nil, &existing, true)
	if err == nil {
		// An object at the deterministic name settles this creation only
		// when it is provably the Job this attempt owns: its name, a UID,
		// the ownership labels and the complete frozen route. Anything else
		// leaves the creation unresolved; nothing is submitted.
		if !r.jobEvidence(existing) || existing.Metadata.Name != name || existing.Metadata.UID == "" {
			return Job{ID: name, TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobUnknown}, fmt.Errorf("%w: the object at %q has no complete name and UID", ErrUnknown, name)
		}
		if !sameLabels(existing.Metadata.Labels, labels) || sameRoute(observedRouteLabels(existing.Metadata.Labels), expectedRoute) != nil {
			return Job{ID: name, TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobUnknown}, fmt.Errorf("%w: existing Kubernetes Job %q has mismatched labels", ErrUnknown, name)
		}
		return Job{ID: name, UID: existing.Metadata.UID, CreationOperationID: existing.Metadata.Labels[controlCreateLabel], SpecLabel: existing.Metadata.Labels[controlSpecLabel], TaskID: request.TaskID, AttemptID: request.AttemptID, State: jobState(existing.Status.Active, existing.Status.Succeeded, existing.Status.Failed)}, nil
	}
	if !isNotFound(err) {
		// The caller owns the exclusive create intent and nothing has been
		// submitted under it. A failed read leaves only the read's result
		// unknown, never the creation's, so ErrUnknown is not passed on.
		if errors.Is(err, ErrUnknown) {
			err = errors.New("request failed or was redirected")
		}
		return Job{}, localCreateRefusal(fmt.Errorf("read existing Kubernetes Job: %w", err))
	}
	requestJSON, _ := json.Marshal(map[string]string{"prompt": request.Prompt})
	env := []any{map[string]string{"name": "CODEX_ATTEMPT_ID", "value": request.AttemptID}, map[string]string{"name": "CODEX_HOME", "value": "/work/" + request.AttemptID}}
	if request.Protocol == nil {
		env = append(env, map[string]string{"name": "CODEX_AGENTD_REQUEST", "value": string(requestJSON)})
	} else {
		p := request.Protocol
		digest, _ := p.Spec.Digest()
		for _, entry := range [][2]string{{"CODEX_TASK_ID", p.Spec.TaskID}, {"CODEX_SPEC_SHA256", digest}, {"CODEX_AUTH_KEY_ID", p.KeyID}, {"CODEX_WORKER_VERIFIER", p.VerifierSHA256}, {"CODEX_CONTROL_ROOT", r.config.WorkerControlRoot}, {"CODEX_REPOSITORY_POLICY_FILE", r.config.WorkerPolicyPath}, {"CODEX_WORKSPACE", workspacePath}, {"CODEX_RESULT_AUTHOR_NAME", r.config.WorkerResultAuthorName}, {"CODEX_RESULT_AUTHOR_EMAIL", r.config.WorkerResultAuthorEmail}} {
			if entry[1] != "" {
				env = append(env, map[string]string{"name": entry[0], "value": entry[1]})
			}
		}
		env = append(env, map[string]any{"name": "CODEX_POD_UID", "valueFrom": map[string]any{"fieldRef": map[string]string{"fieldPath": "metadata.uid"}}})
	}
	if r.config.LegacyAgentdUnfreeze {
		env = append(env, map[string]string{"name": "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE", "value": "owner-break-glass-retained-line"})
	}
	if len(r.config.ToolchainPaths) > 0 {
		env = append(env, map[string]string{"name": "CODEX_TOOLCHAIN_PATHS", "value": strings.Join(r.config.ToolchainPaths, ":")})
	}
	if modelProfile != "" {
		env = append(env, map[string]string{"name": "CODEX_MODEL_PROFILE", "value": modelProfile})
	}
	if model != "" {
		env = append(env, map[string]string{"name": "CODEX_MODEL", "value": model})
	}
	if wireAPI != "" {
		env = append(env, map[string]string{"name": "CODEX_WIRE_API", "value": wireAPI})
	}
	if reasoningEffort != "" {
		env = append(env, map[string]string{"name": "CODEX_MODEL_REASONING_EFFORT", "value": reasoningEffort})
	}
	if baseURL != "" {
		env = append(env, map[string]string{"name": "CODEX_OPENAI_BASE_URL", "value": baseURL})
	}
	if request.Repository != "" && request.Protocol == nil {
		env = append(env, map[string]string{"name": "CODEX_REPOSITORY", "value": request.Repository})
	}
	if request.BaseRef != "" && request.Protocol == nil {
		env = append(env, map[string]string{"name": "CODEX_BASE_REF", "value": request.BaseRef})
	}
	if request.WorkspacePath != "" && request.Protocol == nil {
		env = append(env, map[string]string{"name": "CODEX_WORKSPACE", "value": request.WorkspacePath})
	}
	if len(request.ValidationCommand) != 0 && request.Protocol == nil {
		validationJSON, err := json.Marshal(request.ValidationCommand)
		if err != nil {
			return Job{}, errors.New("validation command is invalid")
		}
		env = append(env, map[string]string{"name": "CODEX_VALIDATION_COMMAND", "value": string(validationJSON)})
	}
	container := map[string]any{
		"name":    "worker",
		"image":   r.config.WorkerImage,
		"command": []string{"/bin/sh", "-c", workerCommandForRoute(r.config, route)},
		"env":     env,
		"volumeMounts": []any{map[string]string{
			"name":      "attempt-workspace",
			"mountPath": "/workspace",
		}},
	}
	if request.Protocol != nil {
		container["command"] = []string{"/usr/local/bin/codex-agentd", "--listen", "0.0.0.0:8080"}
		container["volumeMounts"] = append(container["volumeMounts"].([]any), map[string]any{"name": "worker-repository-policy", "mountPath": r.config.WorkerPolicyPath, "subPath": "policy.json", "readOnly": true})
	}
	if r.config.RepositoryHostPath != "" {
		container["volumeMounts"] = append(container["volumeMounts"].([]any), map[string]any{"name": "codex-repositories", "mountPath": "/opt/codex-repositories", "readOnly": true})
	}
	if r.config.ToolchainHostPath != "" {
		container["volumeMounts"] = append(container["volumeMounts"].([]any), map[string]any{"name": "codex-toolchains", "mountPath": "/opt/codex-toolchains", "readOnly": true})
	}
	resources := map[string]any{
		"requests": map[string]string{"cpu": r.config.CPURequest, "memory": r.config.MemoryRequest},
	}
	if r.config.CPULimit != "" || r.config.EphemeralStorageLimit != "" {
		limits := map[string]string{}
		if r.config.CPULimit != "" {
			limits["cpu"] = r.config.CPULimit
			limits["memory"] = r.config.MemoryLimit
		}
		if r.config.EphemeralStorageLimit != "" {
			limits["ephemeral-storage"] = r.config.EphemeralStorageLimit
		}
		resources["limits"] = limits
	}
	if r.config.QueueName != "" {
		container["resources"] = resources
	}
	if r.config.HardenedPodSecurity {
		container["securityContext"] = map[string]any{
			"allowPrivilegeEscalation": false,
			"capabilities":             map[string]any{"drop": []string{"ALL"}},
		}
	}
	emptyDir := map[string]any{}
	if r.config.EphemeralStorageLimit != "" {
		emptyDir["sizeLimit"] = r.config.EphemeralStorageLimit
	}
	podSpec := map[string]any{
		"hostPID":                      false,
		"shareProcessNamespace":        false,
		"restartPolicy":                "Never",
		"automountServiceAccountToken": false,
		"serviceAccountName":           r.config.ServiceAccount,
		"volumes": []any{map[string]any{
			"name":     "attempt-workspace",
			"emptyDir": emptyDir,
		}},
		"containers": []any{container},
	}
	if r.config.HardenedPodSecurity {
		podSpec["hostNetwork"] = false
		podSpec["hostIPC"] = false
		podSpec["securityContext"] = map[string]any{
			"seccompProfile": map[string]any{"type": "RuntimeDefault"},
		}
	}
	if r.config.RuntimeClassName != "" {
		podSpec["runtimeClassName"] = r.config.RuntimeClassName
	}
	if request.Protocol != nil {
		podSpec["volumes"] = append(podSpec["volumes"].([]any), map[string]any{"name": "worker-repository-policy", "secret": map[string]any{"secretName": r.config.WorkerPolicySecretName, "defaultMode": 0600, "items": []any{map[string]any{"key": r.config.WorkerPolicySecretKey, "path": "policy.json", "mode": 0600}}}})
	}
	if r.config.RepositoryHostPath != "" {
		podSpec["volumes"] = append(podSpec["volumes"].([]any), map[string]any{"name": "codex-repositories", "hostPath": map[string]any{"path": r.config.RepositoryHostPath, "type": "Directory"}})
	}
	if r.config.ToolchainHostPath != "" {
		podSpec["volumes"] = append(podSpec["volumes"].([]any), map[string]any{"name": "codex-toolchains", "hostPath": map[string]any{"path": r.config.ToolchainHostPath, "type": "Directory"}})
	}
	if request.NodeName != "" {
		podSpec["nodeName"] = request.NodeName
	} else if len(r.config.NodeSelector) > 0 {
		selector := make(map[string]string, len(r.config.NodeSelector))
		for k, v := range r.config.NodeSelector {
			selector[k] = v
		}
		podSpec["nodeSelector"] = selector
	}
	annotations := map[string]string{}
	if route != nil {
		encoded, _ := json.Marshal(*route)
		sum := sha256.Sum256(encoded)
		annotations[routeLabelPrefix+"fingerprint"] = hex.EncodeToString(sum[:])
	}
	jobSpec := map[string]any{
		"backoffLimit": 0,
		"template": map[string]any{
			"metadata": map[string]any{"labels": labels, "annotations": annotations},
			"spec":     podSpec,
		},
	}
	if r.config.ActiveDeadlineSeconds > 0 {
		jobSpec["activeDeadlineSeconds"] = r.config.ActiveDeadlineSeconds
	}
	body := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]any{"name": name, "labels": labels, "annotations": annotations},
		"spec":       jobSpec,
	}
	if secretName != "" {
		containerEnv := container["env"].([]any)
		if secretKey == "" {
			secretKey = "api-key"
		}
		containerEnv = append(containerEnv, map[string]any{
			"name":      "CODEX_API_KEY",
			"valueFrom": map[string]any{"secretKeyRef": map[string]string{"name": secretName, "key": secretKey}},
		})
		container["env"] = containerEnv
	}
	var created kJob
	if err := r.doJSON(ctx, http.MethodPost, r.path("apis/batch/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/jobs"), body, &created); err != nil {
		if errors.Is(err, ErrUnknown) {
			// The Job may exist under its deterministic name. Report that
			// identity with the unknown outcome so it is reconciled by
			// observing it, never by submitting the creation again.
			return Job{ID: name, TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobUnknown}, err
		}
		return Job{}, err
	}
	// The reply must identify the Job that was created: its name, a UID, the
	// ownership labels and the complete frozen route. Anything else (an empty
	// or null body, another object) does not prove this creation, which stays
	// unresolved until the deterministic Job is observed.
	if !r.jobEvidence(created) || created.Metadata.Name != name || created.Metadata.UID == "" || !sameLabels(created.Metadata.Labels, labels) || sameRoute(observedRouteLabels(created.Metadata.Labels), expectedRoute) != nil {
		return Job{ID: name, TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobUnknown}, fmt.Errorf("%w: the creation reply does not identify Job %q", ErrUnknown, name)
	}
	return Job{ID: name, UID: created.Metadata.UID, CreationOperationID: created.Metadata.Labels[controlCreateLabel], SpecLabel: created.Metadata.Labels[controlSpecLabel], TaskID: request.TaskID, AttemptID: request.AttemptID, State: JobPending}, nil
}

// isBatchJob reports whether a reply declares itself a batch/v1 Job. Only
// such an object is positive evidence about a Job; a reply of another kind or
// group, or one without its type identity, proves nothing about it (the same
// rule DELETE receipts follow for the deleted kind).
func (job kJob) isBatchJob() bool {
	return job.Kind == "Job" && job.APIVersion == "batch/v1"
}

// jobEvidence is isBatchJob for a Job in the configured namespace: a reply
// that explicitly names another namespace is not evidence about the Job the
// request addressed. An omitted namespace is accepted, as before: the request
// URL names the namespace and the API server answers for that resource.
func (r *KubernetesRuntime) jobEvidence(job kJob) bool {
	return job.isBatchJob() && sameNamespace(job.Metadata.Namespace, r.config.Namespace)
}

// sameNamespace rejects only an explicit contradiction: a non-empty namespace
// in a reply that differs from the expected one ("" for cluster-scoped kinds).
func sameNamespace(observed, expected string) bool {
	return observed == "" || observed == expected
}

const routeLabelPrefix = "codex-route-"

// routeLabels is the identity of a frozen route as carried by its Job. The
// fingerprint covers every frozen field, the other labels are readable
// projections of it.
func routeLabels(route modelrouter.ResolvedRoute) map[string]string {
	return map[string]string{
		routeLabelPrefix + "mode":        string(route.Mode),
		routeLabelPrefix + "generation":  strconv.FormatInt(route.Generation, 10),
		routeLabelPrefix + "model":       route.Model,
		routeLabelPrefix + "fingerprint": routeFingerprint(route),
	}
}

// observedRouteLabels returns the frozen-route labels a Job carries, nil when
// it carries none.
func observedRouteLabels(labels map[string]string) map[string]string {
	var observed map[string]string
	for key, value := range labels {
		if strings.HasPrefix(key, routeLabelPrefix) {
			if observed == nil {
				observed = map[string]string{}
			}
			observed[key] = value
		}
	}
	return observed
}

func routeFingerprint(route modelrouter.ResolvedRoute) string {
	encoded, _ := json.Marshal(route)
	sum := sha256.Sum256(encoded)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
}

// HTTP workers must reach authenticated admission before provider login, home
// creation, repository preparation or harness startup. Stdio is a separate path.
func workerCommand(_ KubernetesConfig) string {
	return "exec /usr/local/bin/codex-agentd --listen 0.0.0.0:8080"
}
func workerCommandForRoute(config KubernetesConfig, _ *modelrouter.ResolvedRoute) string {
	return workerCommand(config)
}

func (r *KubernetesRuntime) Observe(ctx context.Context, id, taskID, attemptID string) (Job, error) {
	if err := r.config.ValidateConfig(); err != nil {
		return Job{}, err
	}
	job, err := r.executionJob(ctx, id, taskID, attemptID)
	if errors.Is(err, ErrExecutionNotFound) {
		return Job{}, ErrUnknown
	}
	if err != nil {
		return Job{}, err
	}
	return Job{ID: id, UID: job.Metadata.UID, CreationOperationID: job.Metadata.Labels[controlCreateLabel], SpecLabel: job.Metadata.Labels[controlSpecLabel], TaskID: taskID, AttemptID: attemptID, State: jobState(job.Status.Active, job.Status.Succeeded, job.Status.Failed), RouteLabels: observedRouteLabels(job.Metadata.Labels)}, nil
}

// JobName is the deterministic identity of the Job created for an attempt.
func (r *KubernetesRuntime) JobName(taskID, attemptID string) string {
	return jobName(taskID, attemptID)
}

// Inspect observes a Job and reports whether it exists. A Job that is absent
// is the observable effect of a deletion; every other failure, including an
// identity mismatch, is an error and proves nothing.
func (r *KubernetesRuntime) Inspect(ctx context.Context, id, taskID, attemptID string) (Job, bool, error) {
	if err := r.config.ValidateConfig(); err != nil {
		return Job{}, false, err
	}
	job, err := r.executionJob(ctx, id, taskID, attemptID)
	if errors.Is(err, ErrExecutionNotFound) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return Job{ID: id, UID: job.Metadata.UID, CreationOperationID: job.Metadata.Labels[controlCreateLabel], SpecLabel: job.Metadata.Labels[controlSpecLabel], TaskID: taskID, AttemptID: attemptID, State: jobState(job.Status.Active, job.Status.Succeeded, job.Status.Failed), RouteLabels: observedRouteLabels(job.Metadata.Labels)}, true, nil
}

func (r *KubernetesRuntime) SendMessage(ctx context.Context, id, taskID, attemptID, message string) error {
	return r.sendMessage(ctx, id, taskID, attemptID, message, nil, false)
}

// SendMessageBound is SendMessage that also requires the Job it addresses to
// carry exactly the frozen route labels of the attempt.
func (r *KubernetesRuntime) SendMessageBound(ctx context.Context, id, taskID, attemptID, message string, route map[string]string) error {
	return r.sendMessage(ctx, id, taskID, attemptID, message, route, true)
}

func (r *KubernetesRuntime) sendMessage(ctx context.Context, id, taskID, attemptID, message string, route map[string]string, bound bool) error {
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	pod, err := r.workerPod(ctx, id, taskID, attemptID, route, bound)
	if errors.Is(err, ErrWorkerNotReady) && !errors.Is(err, ErrUnknown) {
		// No worker Pod is listed for the Job: the message POST has not been
		// issued. That proven non-submission is a definitive refusal.
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	if err != nil {
		return err
	}
	// The worker answers a delivered message with its result, whose contract
	// is {"thread_id": string, "events": []string}. A reply of any other type
	// or shape, an empty one or null does not establish what the worker did,
	// so the delivery stays unknown.
	var acknowledgment struct {
		ThreadID string          `json:"thread_id"`
		Events   json.RawMessage `json:"events"`
	}
	if err := r.doJSON(ctx, http.MethodPost, r.podProxyPath(pod, "messages"), map[string]string{"prompt": message}, &acknowledgment); err != nil {
		return err
	}
	if acknowledgment.ThreadID == "" || !validEvents(acknowledgment.Events) {
		return fmt.Errorf("%w: the worker's reply does not acknowledge the message", ErrUnknown)
	}
	return nil
}

// validEvents reports whether raw is a JSON array whose every element is a
// non-empty JSON string. Decoding into []string alone is not enough: it turns
// a null element into "" and the array still looks well formed.
func validEvents(raw json.RawMessage) bool {
	var elements []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &elements) != nil || elements == nil {
		return false
	}
	for _, element := range elements {
		var text string
		trimmed := bytes.TrimSpace(element)
		if len(trimmed) == 0 || trimmed[0] != '"' || json.Unmarshal(trimmed, &text) != nil || text == "" {
			return false
		}
	}
	return true
}

func (r *KubernetesRuntime) Cancel(ctx context.Context, id, taskID, attemptID string) error {
	return r.cancel(ctx, id, taskID, attemptID, nil, false)
}

// CancelBound is Cancel that deletes the Job only when its observed identity
// includes exactly the frozen route labels of the attempt. The UID it binds
// the DELETE to comes from that same observation.
func (r *KubernetesRuntime) CancelBound(ctx context.Context, id, taskID, attemptID string, route map[string]string) error {
	return r.cancel(ctx, id, taskID, attemptID, route, true)
}

func (r *KubernetesRuntime) cancel(ctx context.Context, id, taskID, attemptID string, route map[string]string, bound bool) error {
	if err := r.config.ValidateConfig(); err != nil {
		return err
	}
	job, err := r.executionJobBound(ctx, id, taskID, attemptID, route, bound)
	if err != nil {
		if errors.Is(err, ErrExecutionNotFound) {
			return nil
		}
		return err
	}
	err = r.deleteWithUID(ctx, r.path("apis/batch/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/jobs/"+url.PathEscape(id)), "Job", r.config.Namespace, id, job.Metadata.UID, "Foreground")
	if isNotFound(err) {
		return nil
	}
	return err
}

// objectReply is the part of a Kubernetes reply to a mutation that carries
// identity: the object itself, or the Status of a deletion.
type objectReply struct {
	Kind       string          `json:"kind"`
	APIVersion string          `json:"apiVersion"`
	Status     json.RawMessage `json:"status"`
	Metadata   struct {
		Name      string `json:"name"`
		UID       string `json:"uid"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Details struct {
		Name string `json:"name"`
		UID  string `json:"uid"`
	} `json:"details"`
	Spec struct {
		Unschedulable *bool `json:"unschedulable"`
	} `json:"spec"`
}

// kindAPIVersion is the only API version whose objects of kind this runtime
// accepts as evidence: core/v1 Pods and Nodes, batch/v1 Jobs.
func kindAPIVersion(kind string) string {
	switch kind {
	case "Pod", "Node":
		return "v1"
	case "Job":
		return "batch/v1"
	}
	return ""
}

// acknowledgesDeletion reports whether reply identifies the deletion of the
// object name of the given kind (and uid, when the request was bound to one):
// the deleted object itself, of exactly that kind and API version, or a
// successful v1 Status that names it. An object of another kind or version, or
// one that omits its version, proves nothing about this deletion.
func (reply objectReply) acknowledgesDeletion(kind, namespace, name, uid string) bool {
	if reply.Kind == "Status" {
		return reply.APIVersion == "v1" && string(reply.Status) == `"Success"` && reply.Details.Name == name && (uid == "" || reply.Details.UID == uid)
	}
	version := kindAPIVersion(kind)
	return version != "" && reply.Kind == kind && reply.APIVersion == version && sameNamespace(reply.Metadata.Namespace, namespace) && reply.Metadata.Name == name && (uid == "" || reply.Metadata.UID == uid)
}

// deleteWithUID deletes the object name, bound to uid, and succeeds only when
// the reply acknowledges that deletion. An empty, malformed or foreign reply
// is an unknown outcome.
func (r *KubernetesRuntime) deleteWithUID(ctx context.Context, resourcePath, kind, namespace, name, uid, propagationPolicy string) error {
	if uid == "" {
		return errors.New("Kubernetes delete requires a UID precondition")
	}
	options := map[string]any{
		"apiVersion": "v1",
		"kind":       "DeleteOptions",
		"preconditions": map[string]string{
			"uid": uid,
		},
	}
	if propagationPolicy != "" {
		options["propagationPolicy"] = propagationPolicy
	}
	return r.deleteAcknowledged(ctx, resourcePath, options, kind, namespace, name, uid)
}

func (r *KubernetesRuntime) deleteAcknowledged(ctx context.Context, resourcePath string, options any, kind, namespace, name, uid string) error {
	var reply objectReply
	if err := r.doJSON(ctx, http.MethodDelete, resourcePath, options, &reply); err != nil {
		return err
	}
	if !reply.acknowledgesDeletion(kind, namespace, name, uid) {
		return fmt.Errorf("%w: the reply does not acknowledge the deletion", ErrUnknown)
	}
	return nil
}

func (r *KubernetesRuntime) CollectResult(ctx context.Context, id, taskID, attemptID string) (Result, error) {
	return r.collectResult(ctx, id, taskID, attemptID, nil, false)
}

func (r *KubernetesRuntime) CollectResultBound(ctx context.Context, id, taskID, attemptID string, route map[string]string) (Result, error) {
	return r.collectResult(ctx, id, taskID, attemptID, route, true)
}

func (r *KubernetesRuntime) collectResult(ctx context.Context, id, taskID, attemptID string, route map[string]string, bound bool) (Result, error) {
	if err := r.config.ValidateConfig(); err != nil {
		return Result{}, err
	}
	pod, err := r.workerPod(ctx, id, taskID, attemptID, route, bound)
	if err != nil {
		return Result{}, err
	}
	// A successful result requires worker stdout to contain commit_sha; this adapter never fabricates it.
	data, err := r.read(ctx, http.MethodGet, r.podProxyPath(pod, "result"))
	if err != nil {
		// The worker's own 404 (no result yet) is not Kubernetes absence
		// evidence; it only reports that the result is not available.
		if httpStatus(err) == http.StatusNotFound {
			return Result{}, ErrWorkerNotReady
		}
		return Result{}, err
	}
	// The worker's result is {"thread_id": string, "events": []string,
	// "commit_sha": string}: one object, no repeated key, events an array of
	// strings. Anything else is not a result of this attempt.
	var response struct {
		ThreadID  string          `json:"thread_id"`
		Events    json.RawMessage `json:"events"`
		CommitSHA string          `json:"commit_sha"`
	}
	trimmed := bytes.TrimSpace(data)
	if jsonstrict.Check(trimmed) != nil || json.Unmarshal(trimmed, &response) != nil || response.ThreadID == "" || !validEvents(response.Events) {
		return Result{}, fmt.Errorf("%w: thread_id and events are required", ErrResultProtocol)
	}
	if len(response.CommitSHA) != 40 {
		return Result{}, fmt.Errorf("%w: commit_sha must be 40 hexadecimal characters", ErrResultProtocol)
	}
	if _, err := hex.DecodeString(response.CommitSHA); err != nil {
		return Result{}, fmt.Errorf("%w: commit_sha must be 40 hexadecimal characters", ErrResultProtocol)
	}
	return Result{Output: string(bytes.TrimSpace(data)), CommitSHA: response.CommitSHA}, nil
}

func (r *KubernetesRuntime) executionJob(ctx context.Context, id, taskID, attemptID string) (kJob, error) {
	return r.executionJobBound(ctx, id, taskID, attemptID, nil, false)
}

// executionJobBound observes the Job and checks its identity: name, UID and
// the ownership labels, and, when bound, exactly the attempt's frozen route
// labels. The observation is the one a mutation is then bound to.
func (r *KubernetesRuntime) executionJobBound(ctx context.Context, id, taskID, attemptID string, route map[string]string, bound bool) (kJob, error) {
	if taskID == "" || attemptID == "" {
		return kJob{}, errors.New("Kubernetes execution identity mismatch")
	}
	var job kJob
	err := r.exchange(ctx, http.MethodGet, r.path("apis/batch/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/jobs/"+url.PathEscape(id)), nil, &job, true)
	if isNotFound(err) {
		return kJob{}, ErrExecutionNotFound
	}
	if err != nil {
		return kJob{}, err
	}
	if !r.jobEvidence(job) || job.Metadata.Name != id || job.Metadata.UID == "" || !sameLabels(job.Metadata.Labels, map[string]string{"task_id": taskID, "attempt_id": attemptID, "executor": executorName}) {
		return kJob{}, errors.New("Kubernetes execution identity mismatch")
	}
	if bound {
		if err := sameRoute(observedRouteLabels(job.Metadata.Labels), route); err != nil {
			return kJob{}, fmt.Errorf("%w: %q", err, id)
		}
	}
	return job, nil
}

// sameRoute compares complete route label sets: no missing, extra or
// different label is accepted.
func sameRoute(observed, expected map[string]string) error {
	if len(observed) != len(expected) {
		return ErrRouteMismatch
	}
	for key, value := range expected {
		if observed[key] != value {
			return ErrRouteMismatch
		}
	}
	return nil
}

func (r *KubernetesRuntime) workerPod(ctx context.Context, id, taskID, attemptID string, route map[string]string, bound bool) (string, error) {
	job, err := r.executionJobBound(ctx, id, taskID, attemptID, route, bound)
	if errors.Is(err, ErrExecutionNotFound) {
		return "", ErrUnknown
	}
	if err != nil {
		return "", err
	}
	var pods kPodList
	selector := url.QueryEscape("job-name=" + id + ",task_id=" + taskID + ",attempt_id=" + attemptID)
	if err := r.exchange(ctx, http.MethodGet, r.path("api/v1/namespaces/"+url.PathEscape(r.config.Namespace)+"/pods?labelSelector="+selector), nil, &pods, true); err != nil {
		return "", err
	}
	if !pods.complete(pods.Items != nil) {
		return "", ErrUnknown
	}
	if len(pods.Items) == 0 {
		return "", ErrWorkerNotReady
	}
	for _, pod := range pods.Items {
		if pod.foreignType() || !sameNamespace(pod.Metadata.Namespace, r.config.Namespace) || !sameLabels(pod.Metadata.Labels, map[string]string{"task_id": taskID, "attempt_id": attemptID, "executor": executorName}) {
			return "", errors.New("Kubernetes worker Pod identity mismatch")
		}
		ownedByJob := false
		for _, owner := range pod.Metadata.OwnerReferences {
			if owner.Kind == "Job" && owner.Name == id && owner.UID == job.Metadata.UID {
				ownedByJob = true
				break
			}
		}
		if !ownedByJob {
			return "", errors.New("Kubernetes worker Pod owner mismatch")
		}
	}
	return pods.Items[0].Metadata.Name, nil
}

func (r *KubernetesRuntime) podProxyPath(pod, endpoint string) string {
	return r.path("api/v1/namespaces/" + url.PathEscape(r.config.Namespace) + "/pods/" + url.PathEscape(pod) + ":8080/proxy/v1/" + endpoint)
}

func (r *KubernetesRuntime) path(p string) string {
	return strings.TrimRight(r.config.BaseURL, "/") + "/" + strings.TrimLeft(p, "/")
}
func (r *KubernetesRuntime) read(ctx context.Context, method, endpoint string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, kubernetesRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, unknown(err)
	}
	if r.config.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.config.Token)
	}
	resp, err := r.config.HTTPClient.Do(req)
	if err != nil {
		return nil, unknown(err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMutationReplyBytes+1))
	if readErr != nil {
		return nil, unknown(readErr)
	}
	if ctx.Err() != nil {
		// A reply completed after the request's deadline is not evidence.
		return nil, unknown(ctx.Err())
	}
	if len(body) > maxMutationReplyBytes {
		return nil, fmt.Errorf("%w: Kubernetes read reply exceeds the bound", ErrUnknown)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%w: Kubernetes redirect refused", ErrUnknown)
	}
	if resp.StatusCode >= 400 {
		// A worker proxy reply is never Kubernetes absence evidence.
		return nil, &kubernetesHTTPError{code: resp.StatusCode}
	}
	return body, nil
}

// maxMutationReplyBytes bounds every Kubernetes reply, success or error: the
// replies that carry identity are a few kilobytes, and an oversized body
// proves nothing.
const maxMutationReplyBytes = 1 << 20

// kubernetesRequestTimeout bounds one Kubernetes API request including its
// reply body, whatever deadline the caller supplied (a shorter caller
// deadline still wins). Without it a stalled API server holds the caller,
// and every serial observation behind it, forever.
const kubernetesRequestTimeout = 30 * time.Second

func (r *KubernetesRuntime) doJSON(ctx context.Context, method, endpoint string, input any, output any) error {
	return r.exchange(ctx, method, endpoint, input, output, method != http.MethodGet)
}

// exchange performs one request. strict additionally requires that a success
// reply is bounded, is exactly one JSON value and carries no duplicate object
// key: a reply used as evidence of identity or of an effect must not be
// readable two ways. Mutations are always strict.
func (r *KubernetesRuntime) exchange(ctx context.Context, method, endpoint string, input any, output any, strict bool) error {
	return r.exchangeBounded(ctx, method, endpoint, input, output, strict, maxMutationReplyBytes)
}

// errReplyOversized reports a reply beyond its bound. No byte of it is used.
var errReplyOversized = errors.New("is oversized")

// exchangeBounded is exchange with the reply bound of one specific read.
func (r *KubernetesRuntime) exchangeBounded(ctx context.Context, method, endpoint string, input any, output any, strict bool, maxReplyBytes int64) error {
	ctx, cancel := context.WithTimeout(ctx, kubernetesRequestTimeout)
	defer cancel()
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return unknown(err)
	}
	if input != nil {
		contentType := "application/json"
		if method == http.MethodPatch {
			contentType = "application/strategic-merge-patch+json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	if r.config.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.config.Token)
	}
	resp, err := r.config.HTTPClient.Do(req)
	if err != nil {
		return unknown(err)
	}
	defer resp.Body.Close()
	mutation := method != http.MethodGet
	// Every reply is read through the bound, including error replies and
	// non-strict reads: the bound is checked before the status is used.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return unknown(err)
	}
	if ctx.Err() != nil {
		// A reply completed after the request's deadline is not evidence.
		return unknown(ctx.Err())
	}
	// Parser and decoder errors can contain upstream field names or values.
	// Return only fixed diagnostics, without retaining a raw cause to unwrap.
	unproven := func(reason string) error {
		if mutation {
			return fmt.Errorf("%w: Kubernetes %s reply %s", ErrUnknown, method, reason)
		}
		return fmt.Errorf("Kubernetes %s reply %s", method, reason)
	}
	if int64(len(data)) > maxReplyBytes {
		if !mutation {
			return fmt.Errorf("Kubernetes %s reply %w", method, errReplyOversized)
		}
		return unproven(errReplyOversized.Error())
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%w: Kubernetes redirect refused", ErrUnknown)
	}
	// A mutation whose response is a server error or an undecodable success
	// may have been applied: its outcome is unknown, not a rejection.
	if resp.StatusCode >= 400 {
		if mutation && resp.StatusCode >= 500 {
			return fmt.Errorf("%w: %w", ErrUnknown, r.statusError(resp.StatusCode, data, endpoint))
		}
		return r.statusError(resp.StatusCode, data, endpoint)
	}
	if strict && len(data) != 0 {
		if err := jsonstrict.Check(data); err != nil {
			return unproven("is malformed")
		}
	}
	if output != nil && len(data) != 0 {
		if err := json.Unmarshal(data, output); err != nil {
			return unproven("cannot be decoded")
		}
	}
	return nil
}
func unknown(err error) error { return fmt.Errorf("%w: transport failure", ErrUnknown) }

// kubernetesHTTPError records the transport's status. absent is set only for
// a 404 whose body is the API server's NotFound Status for exactly the
// resource the request named; no other text is retained.
type kubernetesHTTPError struct {
	code   int
	absent bool
}

func (err *kubernetesHTTPError) Error() string {
	return fmt.Sprintf("Kubernetes API returned HTTP %d", err.code)
}

func (r *KubernetesRuntime) statusError(code int, body []byte, endpoint string) error {
	return &kubernetesHTTPError{code: code, absent: code == http.StatusNotFound && r.notFoundStatusFor(endpoint, body)}
}

// namedResource maps a request URL built by path() to the single named object
// it addresses: its resource (plural, as a Status names it), API group and
// name. Lists, sub-resources and proxy paths name no single object.
func (r *KubernetesRuntime) namedResource(endpoint string) (resource, group, name string, ok bool) {
	prefix := strings.TrimRight(r.config.BaseURL, "/") + "/"
	if !strings.HasPrefix(endpoint, prefix) {
		return "", "", "", false
	}
	relative := strings.TrimPrefix(endpoint, prefix)
	if strings.ContainsAny(relative, "?#") {
		return "", "", "", false
	}
	parts := strings.Split(relative, "/")
	for i, part := range parts {
		unescaped, err := url.PathUnescape(part)
		if err != nil || unescaped == "" {
			return "", "", "", false
		}
		parts[i] = unescaped
	}
	switch {
	case len(parts) == 4 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "nodes":
		return "nodes", "", parts[3], true
	case len(parts) == 6 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "namespaces" && parts[4] == "pods":
		return "pods", "", parts[5], true
	case len(parts) == 7 && parts[0] == "apis" && parts[1] == "batch" && parts[2] == "v1" && parts[3] == "namespaces" && parts[5] == "jobs":
		return "jobs", "batch", parts[6], true
	}
	return "", "", "", false
}

// notFoundStatusFor reports whether body is the Kubernetes NotFound Status for
// the object endpoint names. A 404 from anything else (a proxy, an ingress,
// an empty or foreign body) is not evidence that the object is absent.
func (r *KubernetesRuntime) notFoundStatusFor(endpoint string, body []byte) bool {
	resource, group, name, ok := r.namedResource(endpoint)
	if !ok || len(body) == 0 || jsonstrict.Check(body) != nil {
		return false
	}
	var status struct {
		Kind       string `json:"kind"`
		APIVersion string `json:"apiVersion"`
		Status     string `json:"status"`
		Reason     string `json:"reason"`
		Code       int    `json:"code"`
		Details    struct {
			Name  string `json:"name"`
			Group string `json:"group"`
			Kind  string `json:"kind"`
		} `json:"details"`
	}
	if json.Unmarshal(body, &status) != nil {
		return false
	}
	return status.Kind == "Status" && status.APIVersion == "v1" && status.Status == "Failure" && status.Reason == "NotFound" && status.Code == http.StatusNotFound &&
		status.Details.Name == name && status.Details.Kind == resource && status.Details.Group == group
}

// isNotFound is absence evidence: a 404 that carried the NotFound Status for
// the requested object. A bare 404 is an ordinary refusal and proves nothing.
func isNotFound(err error) bool {
	var status *kubernetesHTTPError
	return errors.As(err, &status) && status.code == http.StatusNotFound && status.absent
}

// httpStatus is the HTTP status a runtime error carries, 0 when none.
func httpStatus(err error) int {
	var status *kubernetesHTTPError
	if errors.As(err, &status) {
		return status.code
	}
	return 0
}
func sameLabels(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}
func validLabelValue(value string) bool {
	return len(value) <= 63 && labelValuePattern.MatchString(value)
}

func validLabelKey(key string) bool {
	if key == "" {
		return false
	}
	prefix, name, hasSlash := strings.Cut(key, "/")
	if !hasSlash {
		return len(key) <= 63 && labelValuePattern.MatchString(key)
	}
	if prefix == "" || len(prefix) > 253 || !labelPrefixPattern.MatchString(prefix) {
		return false
	}
	return name != "" && len(name) <= 63 && labelValuePattern.MatchString(name)
}

func validateNodeSelector(selector map[string]string) error {
	for k, v := range selector {
		if !validLabelKey(k) {
			return fmt.Errorf("invalid Kubernetes nodeSelector key %q", k)
		}
		if !validLabelValue(v) {
			return fmt.Errorf("invalid Kubernetes nodeSelector value %q for key %q", v, k)
		}
	}
	return nil
}
func jobState(active, succeeded, failed int) JobState {
	if succeeded > 0 {
		return JobSucceeded
	}
	if failed > 0 {
		return JobFailed
	}
	if active > 0 {
		return JobRunning
	}
	return JobPending
}

// definitiveRefusal permits intent clearance only on an attributable client
// refusal. Arbitrary runtime errors cannot prove that a submission was refused.
func definitiveRefusal(err error) bool {
	var status *kubernetesHTTPError
	return !errors.Is(err, ErrUnknown) && (errors.Is(err, ErrRejected) || (errors.As(err, &status) && status.code >= http.StatusBadRequest && status.code < http.StatusInternalServerError))
}
