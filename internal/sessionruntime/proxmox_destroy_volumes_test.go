package sessionruntime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// extraDestroyVolumes are storage-backed guest volumes that destroying the
// guest would delete with it (PVE destroys every mp*/unused* volume) although
// they are not the workspace named for discard. Review finding 04-01: only
// "pool:" references were checked, so a volume on any other storage slipped
// through destroy admission.
var extraDestroyVolumes = map[string]map[string]any{
	"mp on local storage":      {"mp1": "local:4002/vm-4002-disk-2.raw,mp=/important"},
	"mp on another storage":    {"mp1": "tank:subvol-4002-disk-2,mp=/important,backup=1"},
	"unused on local storage":  {"unused0": "local:4002/vm-4002-disk-3.raw"},
	"mp with volume= option":   {"mp1": "mp=/important,volume=local:4002/vm-4002-disk-2.raw"},
	"unused on pool (control)": {"unused0": "pool:subvol-4002-disk-9"},
}

func destroyGuestConfig(extra map[string]any) map[int]map[string]any {
	config := map[string]any{
		"digest": "fixture-digest",
		"rootfs": "local:4002/vm-4002-disk-0.raw",
		"mp0":    "pool:subvol-4002-disk-0,mp=/workspace,backup=1",
	}
	for key, value := range extra {
		config[key] = value
	}
	return map[int]map[string]any{4002: config}
}

func TestProxmoxDestroyPreparationRefusesAttachedVolumesOutsideExplicitDiscard(t *testing.T) {
	for name, extra := range extraDestroyVolumes {
		t.Run(name, func(t *testing.T) {
			fake := &fakePVEGuests{t: t, configs: destroyGuestConfig(extra)}
			server := httptest.NewServer(http.HandlerFunc(fake.handler))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "test@pve!review=synthetic", Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = runtime.PrepareMutation(context.Background(), MutationRequest{Kind: "destroy", VMID: 4002, DiscardWorkspace: "pool:subvol-4002-disk-0", SessionID: "session", EpochID: "epoch", Generation: "generation"})
			if !errors.Is(err, ErrWorkspaceStillReferenced) {
				t.Fatalf("PrepareMutation(destroy) error = %v, want ErrWorkspaceStillReferenced", err)
			}
			if len(fake.deletes) != 0 {
				t.Fatalf("destroy issued despite an attached volume outside explicit discard: %v", fake.deletes)
			}
		})
	}
}

func TestProxmoxDeleteRefusesAttachedVolumesOutsideExplicitDiscard(t *testing.T) {
	for name, extra := range extraDestroyVolumes {
		t.Run(name, func(t *testing.T) {
			fake, runtime := newFakePVEGuests(t, destroyGuestConfig(extra))
			if err := runtime.Delete(context.Background(), 4002, "pool:subvol-4002-disk-0"); !errors.Is(err, ErrWorkspaceStillReferenced) || len(fake.deletes) != 0 {
				t.Fatalf("Delete() error = %v deletes=%d; want refusal without destroy", err, len(fake.deletes))
			}
		})
	}
}

func TestProxmoxDestroyStillAcceptsOnlyTheNamedWorkspace(t *testing.T) {
	fake := &fakePVEGuests{t: t, configs: destroyGuestConfig(nil)}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "test@pve!review=synthetic", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.PrepareMutation(context.Background(), MutationRequest{Kind: "destroy", VMID: 4002, DiscardWorkspace: "pool:subvol-4002-disk-0", SessionID: "session", EpochID: "epoch", Generation: "generation"}); err != nil {
		t.Fatalf("PrepareMutation(destroy) of a guest holding only the named workspace error = %v", err)
	}
}
