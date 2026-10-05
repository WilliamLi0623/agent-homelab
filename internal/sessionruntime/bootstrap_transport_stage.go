package sessionruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/codexsession"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var errBootstrapTransportStage = errors.New("pinned Codex App Server transport could not be verified")

type bootstrapTransportProcess interface {
	Initialize(context.Context) error
	Close(context.Context) error
}

type bootstrapTransportStage struct {
	material *SSHMaterialRegistry
	resolve  bootstrapArtifactSSHConfigResolver
	open     func(context.Context, codexsession.SSHAppServerConfig) (bootstrapTransportProcess, error)
}

type bootstrapSSHAppServerProcess struct {
	process *codexsession.AppServerProcess
}

func (p bootstrapSSHAppServerProcess) Initialize(ctx context.Context) error {
	if p.process == nil || p.process.Client == nil {
		return errBootstrapTransportStage
	}
	return p.process.Client.Initialize(ctx)
}

func (p bootstrapSSHAppServerProcess) Close(ctx context.Context) error {
	if p.process == nil {
		return errBootstrapTransportStage
	}
	return p.process.Close(ctx)
}

func newBootstrapTransportStage(material *SSHMaterialRegistry, resolve bootstrapArtifactSSHConfigResolver) (*bootstrapTransportStage, error) {
	if material == nil || resolve == nil {
		return nil, ErrBootstrapConfiguration
	}
	return &bootstrapTransportStage{
		material: material,
		resolve:  resolve,
		open: func(ctx context.Context, config codexsession.SSHAppServerConfig) (bootstrapTransportProcess, error) {
			process, err := codexsession.StartSSHAppServerProcess(ctx, config)
			if err != nil {
				return nil, errBootstrapTransportStage
			}
			return bootstrapSSHAppServerProcess{process: process}, nil
		},
	}, nil
}

func (s *bootstrapTransportStage) Apply(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionBootstrapEvidence, error) {
	return s.verify(ctx, binding)
}

func (s *bootstrapTransportStage) Observe(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionBootstrapEvidence, bool, error) {
	evidence, err := s.verify(ctx, binding)
	return evidence, err == nil, err
}

func (s *bootstrapTransportStage) verify(ctx context.Context, binding store.SessionRuntimeBinding) (store.SessionBootstrapEvidence, error) {
	var empty store.SessionBootstrapEvidence
	if s == nil || s.material == nil || s.resolve == nil || s.open == nil || ctx == nil || !validMaterialBinding(binding) {
		return empty, errBootstrapTransportStage
	}
	if err := ctx.Err(); err != nil {
		return empty, errBootstrapTransportStage
	}
	material, config, err := resolvePinnedAppServerConfig(ctx, s.material, s.resolve, binding)
	if err != nil {
		return empty, errBootstrapTransportStage
	}
	process, err := s.open(ctx, config)
	if err != nil || process == nil {
		return empty, errBootstrapTransportStage
	}
	initializeErr := process.Initialize(ctx)
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bootstrapTransportCloseTimeout)
	closeErr := process.Close(closeCtx)
	cancel()
	if initializeErr != nil || closeErr != nil {
		return empty, errBootstrapTransportStage
	}
	data, err := json.Marshal(struct {
		Binding      store.SessionRuntimeBinding `json:"binding"`
		HostKeyAlias string                      `json:"host_key_alias"`
		CodexHome    string                      `json:"codex_home"`
		Handshake    string                      `json:"handshake"`
	}{materialBinding(binding), material.Alias, config.CodexHome, "initialize-initialized"})
	if err != nil {
		return empty, errBootstrapTransportStage
	}
	digest := sha256.Sum256(data)
	return store.SessionBootstrapEvidence{SHA256: hex.EncodeToString(digest[:])}, nil
}

const bootstrapTransportCloseTimeout = 5 * time.Second

// resolvePinnedAppServerConfig loads the generation's SSH material, resolves the
// guest's current address and returns the strict pinned-SSH App Server
// configuration with the binding's isolated CODEX_HOME. It changes nothing.
func resolvePinnedAppServerConfig(ctx context.Context, registry *SSHMaterialRegistry, resolve bootstrapArtifactSSHConfigResolver, binding store.SessionRuntimeBinding) (SSHMaterial, codexsession.SSHAppServerConfig, error) {
	if ctx == nil || registry == nil || resolve == nil || !validMaterialBinding(binding) {
		return SSHMaterial{}, codexsession.SSHAppServerConfig{}, ErrBootstrapBinding
	}
	material, err := registry.Load(binding)
	if err != nil {
		return SSHMaterial{}, codexsession.SSHAppServerConfig{}, err
	}
	config, err := resolve(ctx, binding, material)
	if err != nil {
		return SSHMaterial{}, codexsession.SSHAppServerConfig{}, err
	}
	config.IdentityFile = material.IdentityFile
	config.KnownHostsFile = material.KnownHostsFile
	config.HostKeyAlias = material.Alias
	if expectedHome := bootstrapCodexHome(binding); expectedHome == "" || config.CodexHome != expectedHome {
		return SSHMaterial{}, codexsession.SSHAppServerConfig{}, ErrBootstrapBinding
	}
	if _, _, _, err := codexsession.BuildSSHAppServerCommand(config, nil); err != nil {
		return SSHMaterial{}, codexsession.SSHAppServerConfig{}, err
	}
	return material, config, nil
}

// AppServerConfigResolver gives the Controller the strict pinned-SSH App
// Server configuration of a READY Session runtime, using the same generation
// material and address resolution as bootstrap's transport_verified stage.
type AppServerConfigResolver struct {
	material *SSHMaterialRegistry
	resolve  bootstrapArtifactSSHConfigResolver
}

func NewAppServerConfigResolver(runtime *ProxmoxRuntime, materialRoot, sshKeygen, sshExecutable string) (*AppServerConfigResolver, error) {
	if runtime == nil || !validBootstrapPOSIXPath(materialRoot) || !validBootstrapPOSIXPath(sshKeygen) || !validBootstrapPOSIXPath(sshExecutable) {
		return nil, ErrBootstrapConfiguration
	}
	material, err := NewSSHMaterialRegistry(materialRoot, sshKeygen)
	if err != nil {
		return nil, ErrBootstrapConfiguration
	}
	resolve, err := newBootstrapAddressSSHConfigResolver(runtime, sshExecutable)
	if err != nil {
		return nil, ErrBootstrapConfiguration
	}
	return &AppServerConfigResolver{material: material, resolve: resolve}, nil
}

// Resolve refuses any binding that is not READY: an App Server must only be
// reached on a generation whose bootstrap readiness was proven.
func (r *AppServerConfigResolver) Resolve(ctx context.Context, binding store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error) {
	if r == nil || binding.State != "READY" || binding.PendingOperation != "" {
		return codexsession.SSHAppServerConfig{}, fmt.Errorf("Session runtime is not READY: %w", ErrRuntimeNotReady)
	}
	_, config, err := resolvePinnedAppServerConfig(ctx, r.material, r.resolve, binding)
	return config, err
}
