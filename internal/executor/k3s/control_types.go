package k3s

import (
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"path/filepath"
	"strings"
)

// ProtocolLaunch contains only immutable public identity and a one-way verifier.
// No Controller master or usable worker bearer belongs in a Pod manifest.
type ProtocolLaunch struct {
	Spec           workerprotocol.Spec
	VerifierSHA256 string
	KeyID          string
}
type ProtocolTarget struct{ JobID, JobUID, PodName, PodUID string }

const controlSpecLabel = "codex-execution-spec"
const controlCreateLabel = "codex-create-operation"

func controlDigestLabel(digest string) string {
	b, err := hex.DecodeString(digest)
	if err != nil || len(b) != 32 {
		return ""
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}
func (r *KubernetesRuntime) validateProtocolLaunch(request JobRequest) error {
	p := request.Protocol
	if p == nil {
		if r.requireControl {
			return errors.New("worker control identity is required")
		}
		return nil
	}
	if p.Spec.Validate() != nil || !workerprotocol.ValidID(p.KeyID) || !workerprotocol.ValidDigest(p.VerifierSHA256) || request.Route == nil {
		return errors.New("worker control identity is invalid")
	}
	raw, _ := json.Marshal(request.Route)
	if p.Spec.TaskID != request.TaskID || p.Spec.AttemptID != request.AttemptID || p.Spec.Repository != request.Repository || p.Spec.BaseCommit != request.BaseRef || p.Spec.RouteSHA256 != workerprotocol.Hash(raw) || p.Spec.InitialPromptSHA256 != workerprotocol.Hash([]byte(request.Prompt)) || len(p.Spec.ValidationCommand) != len(request.ValidationCommand) {
		return errors.New("worker control binding mismatch")
	}
	for i := range p.Spec.ValidationCommand {
		if p.Spec.ValidationCommand[i] != request.ValidationCommand[i] {
			return errors.New("worker control binding mismatch")
		}
	}
	if !privateContainerPath(r.config.WorkerControlRoot) || !privateContainerPath(r.config.WorkerPolicyPath) || r.config.WorkerPolicySecretName == "" || !secretNameValid(r.config.WorkerPolicySecretName) || !secretKeyValid(r.config.WorkerPolicySecretKey) {
		return errors.New("worker private configuration is required")
	}
	return nil
}
func privateContainerPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" && !strings.ContainsAny(path, "\x00\r\n")
}
func secretNameValid(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
func secretKeyValid(key string) bool {
	if len(key) == 0 || len(key) > 253 || key == "." || key == ".." {
		return false
	}
	for _, c := range key {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
