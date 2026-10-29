package sessionruntime

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// newBootstrapAddressSSHConfigResolver bridges the ephemeral guest address
// observation into the existing generation-pinned SSH transport. It never
// stores the address; every resolution re-probes the exact owned guest.
func newBootstrapAddressSSHConfigResolver(runtime *ProxmoxRuntime, sshExecutable string) (bootstrapArtifactSSHConfigResolver, error) {
	if runtime == nil || !path.IsAbs(sshExecutable) || path.Clean(sshExecutable) != sshExecutable || strings.ContainsAny(sshExecutable, "\x00\r\n") {
		return nil, ErrBootstrapConfiguration
	}
	return func(ctx context.Context, binding store.SessionRuntimeBinding, material SSHMaterial) (codexsession.SSHAppServerConfig, error) {
		var empty codexsession.SSHAppServerConfig
		if ctx == nil || !validMaterialBinding(binding) {
			return empty, ErrBootstrapGuestAddress
		}
		probe, err := probeBootstrapGuestAddressUntilSettled(ctx, func(probeCtx context.Context) (BootstrapGuestIPv4ProbeResult, error) {
			return runtime.ProbeBootstrapGuestIPv4(probeCtx, binding)
		})
		if err != nil {
			return empty, err
		}
		home := bootstrapCodexHome(binding)
		if home == "" {
			return empty, ErrBootstrapGuestAddress
		}
		return codexsession.SSHAppServerConfig{
			SSHExecutable:  sshExecutable,
			Address:        probe.Address.String(),
			IdentityFile:   material.IdentityFile,
			KnownHostsFile: material.KnownHostsFile,
			HostKeyAlias:   material.Alias,
			CodexHome:      home,
		}, nil
	}, nil
}

func bootstrapCodexHome(binding store.SessionRuntimeBinding) string {
	if !validMaterialBinding(binding) {
		return ""
	}
	return "/root/.codex-p28/" + materialDigest([]byte(binding.ID+"\x00"+binding.SessionID+"\x00"+binding.EpochID+"\x00"+binding.Generation))
}

// bootstrapGuestAddressSettle bounds how long the resolver waits for the
// guest's DHCP lease; only a guest that answered without a lease is
// re-probed. Observed live: the stage after network_enabled probed
// ~3 s after the link was released, before any lease existed. The probe is
// read-only, so repeating it is safe.
var (
	bootstrapGuestAddressSettle        = 90 * time.Second
	bootstrapGuestAddressRetryInterval = 3 * time.Second
)

func bootstrapGuestAddressSettleForTest(settle, interval time.Duration) func() {
	previousSettle, previousInterval := bootstrapGuestAddressSettle, bootstrapGuestAddressRetryInterval
	bootstrapGuestAddressSettle, bootstrapGuestAddressRetryInterval = settle, interval
	return func() {
		bootstrapGuestAddressSettle, bootstrapGuestAddressRetryInterval = previousSettle, previousInterval
	}
}

func probeBootstrapGuestAddressUntilSettled(ctx context.Context, probe func(context.Context) (BootstrapGuestIPv4ProbeResult, error)) (BootstrapGuestIPv4ProbeResult, error) {
	if ctx == nil || probe == nil {
		return BootstrapGuestIPv4ProbeResult{}, ErrBootstrapGuestAddress
	}
	bounded, cancel := context.WithTimeout(ctx, bootstrapGuestAddressSettle)
	defer cancel()
	for {
		if err := bounded.Err(); err != nil {
			return BootstrapGuestIPv4ProbeResult{}, errors.Join(ErrBootstrapGuestAddress, err)
		}
		result, err := probe(bounded)
		if contextErr := bounded.Err(); contextErr != nil {
			return BootstrapGuestIPv4ProbeResult{}, errors.Join(ErrBootstrapGuestAddress, contextErr)
		}
		if err == nil {
			return result, nil
		}
		if !errors.Is(err, errBootstrapGuestAddressPending) {
			return BootstrapGuestIPv4ProbeResult{}, errors.Join(ErrBootstrapGuestAddress, err)
		}
		timer := time.NewTimer(bootstrapGuestAddressRetryInterval)
		select {
		case <-bounded.Done():
			timer.Stop()
			return BootstrapGuestIPv4ProbeResult{}, errors.Join(ErrBootstrapGuestAddress, bounded.Err())
		case <-timer.C:
		}
	}
}
