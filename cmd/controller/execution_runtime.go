package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

var errExecutionConfiguration = errors.New("invalid private Controller execution configuration")

// executionConfigError names the failed check of a refused execution
// configuration. The reason is a fixed phrase, never a path or a value; the
// error still matches errExecutionConfiguration.
type executionConfigError struct{ reason string }

func (e executionConfigError) Error() string {
	return errExecutionConfiguration.Error() + ": " + e.reason
}

func (e executionConfigError) Is(target error) bool { return target == errExecutionConfiguration }

func executionRefusal(reason string) error { return executionConfigError{reason: reason} }

type executionConfiguration struct {
	Version          int                      `json:"version"`
	MasterKeyFile    string                   `json:"master_key_file"`
	KeyID            string                   `json:"key_id"`
	SourcePolicyFile string                   `json:"source_policy_file"`
	CustodyRoot      string                   `json:"custody_root"`
	CustodyGitBinary string                   `json:"custody_git_binary"`
	CustodyLimits    controllercustody.Limits `json:"custody_limits"`
	Worker           workerDeployment         `json:"worker"`
}

type workerDeployment struct {
	ControlRoot      string `json:"control_root"`
	PolicyPath       string `json:"repository_policy_path"`
	PolicySecretName string `json:"repository_policy_secret_name"`
	PolicySecretKey  string `json:"repository_policy_secret_key"`
	AuthorName       string `json:"result_author_name"`
	AuthorEmail      string `json:"result_author_email"`
}

type preparedExecution struct {
	keyID             string
	signer            *workercontrol.Signer
	resolver          *repositorysource.Resolver
	objects           *controllercustody.Store
	workflowAllowlist *workflowcontract.Allowlist
	archivalForTest   bool // Only explicit in-process test dependencies set this.
}

type controllerAssemblyOptions struct {
	prepare          func(string, *environmentConfig) (*preparedExecution, error)
	allowUnavailable bool // Only the explicit archival test seam permits this.
	// observeCoordinator lets an in-process test inspect the assembled
	// worker coordinator. The production assembly leaves it nil.
	observeCoordinator func(*k3s.WorkerCoordinator)
	// stopping ends when the Controller begins to stop; from then on no
	// dispatch submits a new worker clone. nil means never.
	stopping context.Context
}

func productionControllerAssembly() controllerAssemblyOptions {
	return controllerAssemblyOptions{prepare: func(databasePath string, config *environmentConfig) (*preparedExecution, error) {
		return loadPreparedExecution(os.Getenv("CODEX_CONTROLLER_EXECUTION_CONFIG"), databasePath, config, 0)
	}}
}

// loadPreparedExecution validates the deployment's new execution inputs before
// any lifetime lock, SQLite migration, Session reconciliation or observation loop.
// The executable always supplies ownerUID=0; an unexported function argument is
// available to tests of the same file/constructor behavior under their own UID.
func loadPreparedExecution(path, databasePath string, config *environmentConfig, ownerUID uint32) (*preparedExecution, error) {
	if config == nil {
		return nil, executionRefusal("runtime configuration unavailable")
	}
	if !canonicalExecutionPath(path) {
		return nil, executionRefusal("CODEX_CONTROLLER_EXECUTION_CONFIG must be an absolute clean path")
	}
	mode := modelrouter.ModeNormal
	if config.Routes.FixedWorkerMode != "" {
		mode = config.Routes.FixedWorkerMode
		if mode != modelrouter.ModeFixedGLM {
			return nil, executionRefusal("unsupported fixed worker mode")
		}
	}
	if _, err := modelrouter.Resolve(mode, modelrouter.RoleWorker, config.Routes); err != nil {
		return nil, executionRefusal("default worker route is not fully configured")
	}
	if config.Routes.StrongWorkerMode != "" {
		if _, err := modelrouter.Resolve(config.Routes.StrongWorkerMode, modelrouter.RoleWorker, config.Routes); err != nil {
			return nil, executionRefusal("strong worker route is not fully configured")
		}
	}
	var settings executionConfiguration
	if err := readExecutionJSON("execution config", path, ownerUID, &settings); err != nil {
		return nil, err
	}
	if settings.Version != 1 {
		return nil, executionRefusal("execution config: unsupported version")
	}
	if reason := workerDeploymentRefusal(settings.Worker); reason != "" {
		return nil, executionRefusal(reason)
	}
	for _, p := range []string{settings.MasterKeyFile, settings.SourcePolicyFile, settings.CustodyRoot, settings.CustodyGitBinary} {
		if !canonicalExecutionPath(p) {
			return nil, executionRefusal("execution config: master key, source policy, custody root and custody git paths must be absolute and clean")
		}
	}
	var source repositorysource.SourcePolicy
	if err := readExecutionJSON("source policy", settings.SourcePolicyFile, ownerUID, &source); err != nil {
		return nil, err
	}
	if len(source.Repositories) == 0 || !canonicalExecutionPath(source.ScratchRoot) {
		return nil, executionRefusal("source policy: no repositories or invalid scratch root")
	}
	database, err := physicalExecutionPath(databasePath)
	if err != nil {
		return nil, executionRefusal("database path is not a plain filesystem path")
	}
	if containsExecutionPath(settings.CustodyRoot, source.ScratchRoot) || containsExecutionPath(source.ScratchRoot, settings.CustodyRoot) {
		return nil, executionRefusal("custody root and source scratch root overlap")
	}
	for _, protected := range []string{database, path, settings.MasterKeyFile, settings.SourcePolicyFile} {
		if containsExecutionPath(settings.CustodyRoot, protected) || containsExecutionPath(source.ScratchRoot, protected) {
			return nil, executionRefusal("database or configuration file inside custody or scratch root")
		}
	}
	signer, err := workercontrol.LoadSigner(settings.MasterKeyFile, ownerUID, settings.KeyID)
	if err != nil {
		return nil, executionRefusal("worker control signer: master key file or key id refused")
	}
	objects, err := controllercustody.New(settings.CustodyRoot, settings.CustodyGitBinary, ownerUID, settings.CustodyLimits)
	if err != nil {
		return nil, executionRefusal("custody store: root, git binary or limits refused")
	}
	resolver, err := repositorysource.New(source)
	if err != nil {
		return nil, executionRefusal("source policy: refused by the repository source resolver")
	}
	config.Kubernetes.WorkerControlRoot = settings.Worker.ControlRoot
	config.Kubernetes.WorkerPolicyPath = settings.Worker.PolicyPath
	config.Kubernetes.WorkerPolicySecretName = settings.Worker.PolicySecretName
	config.Kubernetes.WorkerPolicySecretKey = settings.Worker.PolicySecretKey
	config.Kubernetes.WorkerResultAuthorName = settings.Worker.AuthorName
	config.Kubernetes.WorkerResultAuthorEmail = settings.Worker.AuthorEmail
	var workflowAllowlist *workflowcontract.Allowlist
	if allowlistPath := strings.TrimSpace(os.Getenv("CODEX_WORKFLOW_ALLOWLIST_FILE")); allowlistPath != "" {
		if !canonicalExecutionPath(allowlistPath) {
			return nil, executionRefusal("CODEX_WORKFLOW_ALLOWLIST_FILE must be an absolute clean path")
		}
		if containsExecutionPath(settings.CustodyRoot, allowlistPath) || containsExecutionPath(source.ScratchRoot, allowlistPath) {
			return nil, executionRefusal("workflow allowlist file inside custody or scratch root")
		}
		raw, readErr := workerartifact.ReadOwnedFile(allowlistPath, ownerUID, 64<<10)
		if readErr != nil {
			return nil, executionRefusal("workflow allowlist file: " + ownedFileRefusalReason(allowlistPath, ownerUID, 64<<10))
		}
		defer clear(raw)
		if jsonstrict.Check(raw) != nil {
			return nil, executionRefusal("workflow allowlist: not strict JSON")
		}
		parsed, parseErr := workflowcontract.ParseAllowlist(raw)
		if parseErr != nil {
			return nil, executionRefusal("workflow allowlist: invalid policy")
		}
		workflowAllowlist = &parsed
	}
	return &preparedExecution{keyID: settings.KeyID, signer: signer, objects: objects, resolver: resolver, workflowAllowlist: workflowAllowlist}, nil
}

// readExecutionJSON reads one owned configuration file and decodes it
// strictly. label names the file in a refusal; the path never appears.
func readExecutionJSON(label, path string, ownerUID uint32, output any) error {
	data, err := workerartifact.ReadOwnedFile(path, ownerUID, 64<<10)
	if err != nil {
		return executionRefusal(label + " file: " + ownedFileRefusalReason(path, ownerUID, 64<<10))
	}
	defer clear(data)
	if jsonstrict.Check(data) != nil {
		return executionRefusal(label + ": not strict JSON (malformed, duplicate or case-folded key)")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(output) != nil || decoder.Decode(new(any)) != io.EOF {
		return executionRefusal(label + ": unknown field, wrong type or trailing data")
	}
	return nil
}

func canonicalExecutionPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" && !strings.ContainsAny(path, "\x00\r\n")
}

// Resolve existing components even when SQLite has not created the leaf yet.
// A dangling symlink is not a missing component: its destination is unproven.
func physicalExecutionPath(path string) (string, error) {
	// SQLite treats '?' as DSN syntax and resolves symlink/.. components
	// differently from lexical filepath cleaning. Accept filesystem names only.
	if path == "" || path == ":memory:" || strings.ContainsAny(path, "?\x00\r\n") || strings.HasPrefix(path, "file:") {
		return "", errExecutionConfiguration
	}
	for _, component := range strings.Split(filepath.ToSlash(path), "/") {
		if component == ".." {
			return "", errExecutionConfiguration
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", errExecutionConfiguration
	}
	var missing []string
	for {
		_, err := os.Lstat(path)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return "", errExecutionConfiguration
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) || filepath.Dir(path) == path {
			return "", errExecutionConfiguration
		}
		missing = append(missing, filepath.Base(path))
		path = filepath.Dir(path)
	}
}

func containsExecutionPath(parent, child string) bool {
	return parent == child || strings.HasPrefix(child, parent+string(filepath.Separator))
}

var executionSecretLabel = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)
var executionSecretKey = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)

// workerDeploymentRefusal returns the failed check, or "" when valid.
func workerDeploymentRefusal(worker workerDeployment) string {
	if !canonicalExecutionPath(worker.ControlRoot) || !canonicalExecutionPath(worker.PolicyPath) || containsExecutionPath("/workspace", worker.ControlRoot) || containsExecutionPath("/workspace", worker.PolicyPath) || containsExecutionPath(worker.ControlRoot, worker.PolicyPath) {
		return "worker control root or policy path"
	}
	if len(worker.PolicySecretName) > 253 || !executionSecretKey.MatchString(worker.PolicySecretKey) || worker.PolicySecretKey == "." || worker.PolicySecretKey == ".." {
		return "worker policy secret reference"
	}
	for _, label := range strings.Split(worker.PolicySecretName, ".") {
		if len(label) > 63 || !executionSecretLabel.MatchString(label) {
			return "worker policy secret reference"
		}
	}
	if worker.AuthorName == "" || len(worker.AuthorName) > 128 || strings.TrimSpace(worker.AuthorName) != worker.AuthorName || strings.IndexFunc(worker.AuthorName+worker.AuthorEmail, unicode.IsControl) >= 0 {
		return "worker result author"
	}
	if !noreplyResultAuthor(worker) {
		return "worker result author"
	}
	return ""
}

func noreplyResultAuthor(worker workerDeployment) bool {
	address, err := mail.ParseAddress(worker.AuthorEmail)
	return err == nil && address.Address == worker.AuthorEmail && strings.HasSuffix(worker.AuthorEmail, "@users.noreply.github.com")
}
