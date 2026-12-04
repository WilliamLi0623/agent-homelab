package main

import (
	"bytes"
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
)

var errExecutionConfiguration = errors.New("invalid private Controller execution configuration")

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
	keyID           string
	signer          *workercontrol.Signer
	resolver        *repositorysource.Resolver
	objects         *controllercustody.Store
	archivalForTest bool // Only explicit in-process test dependencies set this.
}

type controllerAssemblyOptions struct {
	prepare          func(string, *environmentConfig) (*preparedExecution, error)
	allowUnavailable bool // Only the explicit archival test seam permits this.
	// observeCoordinator lets an in-process test inspect the assembled
	// worker coordinator. The production assembly leaves it nil.
	observeCoordinator func(*k3s.WorkerCoordinator)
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
	if config == nil || !canonicalExecutionPath(path) {
		return nil, errExecutionConfiguration
	}
	mode := modelrouter.ModeNormal
	if config.Routes.FixedWorkerMode != "" {
		mode = config.Routes.FixedWorkerMode
		if mode != modelrouter.ModeFixedGLM {
			return nil, errExecutionConfiguration
		}
	}
	if _, err := modelrouter.Resolve(mode, modelrouter.RoleWorker, config.Routes); err != nil {
		return nil, errExecutionConfiguration
	}
	var settings executionConfiguration
	if readExecutionJSON(path, ownerUID, &settings) != nil || settings.Version != 1 || !validWorkerDeployment(settings.Worker) {
		return nil, errExecutionConfiguration
	}
	for _, p := range []string{settings.MasterKeyFile, settings.SourcePolicyFile, settings.CustodyRoot, settings.CustodyGitBinary} {
		if !canonicalExecutionPath(p) {
			return nil, errExecutionConfiguration
		}
	}
	var source repositorysource.SourcePolicy
	if readExecutionJSON(settings.SourcePolicyFile, ownerUID, &source) != nil || len(source.Repositories) == 0 || !canonicalExecutionPath(source.ScratchRoot) {
		return nil, errExecutionConfiguration
	}
	database, err := physicalExecutionPath(databasePath)
	if err != nil || containsExecutionPath(settings.CustodyRoot, source.ScratchRoot) || containsExecutionPath(source.ScratchRoot, settings.CustodyRoot) {
		return nil, errExecutionConfiguration
	}
	for _, protected := range []string{database, path, settings.MasterKeyFile, settings.SourcePolicyFile} {
		if containsExecutionPath(settings.CustodyRoot, protected) || containsExecutionPath(source.ScratchRoot, protected) {
			return nil, errExecutionConfiguration
		}
	}
	signer, err := workercontrol.LoadSigner(settings.MasterKeyFile, ownerUID, settings.KeyID)
	if err != nil {
		return nil, errExecutionConfiguration
	}
	objects, err := controllercustody.New(settings.CustodyRoot, settings.CustodyGitBinary, ownerUID, settings.CustodyLimits)
	if err != nil {
		return nil, errExecutionConfiguration
	}
	resolver, err := repositorysource.New(source)
	if err != nil {
		return nil, errExecutionConfiguration
	}
	config.Kubernetes.WorkerControlRoot = settings.Worker.ControlRoot
	config.Kubernetes.WorkerPolicyPath = settings.Worker.PolicyPath
	config.Kubernetes.WorkerPolicySecretName = settings.Worker.PolicySecretName
	config.Kubernetes.WorkerPolicySecretKey = settings.Worker.PolicySecretKey
	config.Kubernetes.WorkerResultAuthorName = settings.Worker.AuthorName
	config.Kubernetes.WorkerResultAuthorEmail = settings.Worker.AuthorEmail
	return &preparedExecution{keyID: settings.KeyID, signer: signer, objects: objects, resolver: resolver}, nil
}

func readExecutionJSON(path string, ownerUID uint32, output any) error {
	data, err := workerartifact.ReadOwnedFile(path, ownerUID, 64<<10)
	if err != nil {
		return errExecutionConfiguration
	}
	defer clear(data)
	if jsonstrict.Check(data) != nil {
		return errExecutionConfiguration
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(output) != nil || decoder.Decode(new(any)) != io.EOF {
		return errExecutionConfiguration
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

func validWorkerDeployment(worker workerDeployment) bool {
	if !canonicalExecutionPath(worker.ControlRoot) || !canonicalExecutionPath(worker.PolicyPath) || containsExecutionPath("/workspace", worker.ControlRoot) || containsExecutionPath("/workspace", worker.PolicyPath) || containsExecutionPath(worker.ControlRoot, worker.PolicyPath) || len(worker.PolicySecretName) > 253 || !executionSecretKey.MatchString(worker.PolicySecretKey) || worker.PolicySecretKey == "." || worker.PolicySecretKey == ".." {
		return false
	}
	for _, label := range strings.Split(worker.PolicySecretName, ".") {
		if len(label) > 63 || !executionSecretLabel.MatchString(label) {
			return false
		}
	}
	if worker.AuthorName == "" || len(worker.AuthorName) > 128 || strings.TrimSpace(worker.AuthorName) != worker.AuthorName || strings.IndexFunc(worker.AuthorName+worker.AuthorEmail, unicode.IsControl) >= 0 {
		return false
	}
	address, err := mail.ParseAddress(worker.AuthorEmail)
	return err == nil && address.Address == worker.AuthorEmail && strings.HasSuffix(worker.AuthorEmail, "@users.noreply.github.com")
}
