package sessionruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// The Controller may reach a Session's App Server only on a READY generation,
// and only through the generation's strict pinned-SSH material.
func TestAppServerConfigResolverRequiresReadyAndPinsMaterial(t *testing.T) {
	t.Parallel()
	registry, binding := materialRegistryFixture(t)
	if _, err := registry.Prepare(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if err := registry.Pin(binding, publicMaterialFixture(t)); err != nil {
		t.Fatal(err)
	}
	material, err := registry.Load(binding)
	if err != nil {
		t.Fatal(err)
	}
	probes := 0
	resolver := &AppServerConfigResolver{material: registry, resolve: func(context.Context, store.SessionRuntimeBinding, SSHMaterial) (codexsession.SSHAppServerConfig, error) {
		probes++
		return codexsession.SSHAppServerConfig{SSHExecutable: "/usr/bin/ssh", Address: "192.0.2.40", CodexHome: bootstrapCodexHome(binding)}, nil
	}}
	for _, state := range []struct{ state, pending string }{{"STARTING", ""}, {"UNKNOWN", "start"}, {"STOPPED", ""}, {"READY", "stop"}} {
		notReady := binding
		notReady.State, notReady.PendingOperation = state.state, state.pending
		if _, err := resolver.Resolve(context.Background(), notReady); !errors.Is(err, ErrRuntimeNotReady) {
			t.Fatalf("Resolve(%+v) = %v; want ErrRuntimeNotReady", state, err)
		}
	}
	if probes != 0 {
		t.Fatalf("a non-READY binding was probed %d times", probes)
	}
	ready := binding
	ready.State, ready.PendingOperation = "READY", ""
	config, err := resolver.Resolve(context.Background(), ready)
	if err != nil || config.IdentityFile != material.IdentityFile || config.KnownHostsFile != material.KnownHostsFile || config.HostKeyAlias != material.Alias || config.CodexHome != bootstrapCodexHome(binding) {
		t.Fatalf("Resolve(READY) = %+v, %v; want the generation's pinned material and isolated home", config, err)
	}
}
