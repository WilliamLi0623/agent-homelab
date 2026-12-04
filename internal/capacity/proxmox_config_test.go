package capacity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxmoxConfigValidateConfigRejectsEmptyBaseURL(t *testing.T) {
	err := (ProxmoxConfig{Node: "pve-node", Token: "token", Range: VMIDRange{Min: 3000, Max: 3899}}).ValidateConfig()
	if err == nil || !strings.Contains(err.Error(), "BaseURL") {
		t.Fatalf("ValidateConfig() error = %v, want BaseURL error", err)
	}
}

func TestProxmoxConfigValidateConfigRejectsEmptyNode(t *testing.T) {
	err := (ProxmoxConfig{BaseURL: "https://pve.example", Token: "token", Range: VMIDRange{Min: 3000, Max: 3899}}).ValidateConfig()
	if err == nil || !strings.Contains(err.Error(), "node") {
		t.Fatalf("ValidateConfig() error = %v, want node error", err)
	}
}

func TestProxmoxConfigValidateConfigRejectsEmptyToken(t *testing.T) {
	err := (ProxmoxConfig{BaseURL: "https://pve.example", Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}}).ValidateConfig()
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("ValidateConfig() error = %v, want token error", err)
	}
}

func TestProxmoxConfigValidateConfigRejectsInvalidRange(t *testing.T) {
	tests := []VMIDRange{
		{Min: 4000, Max: 3000},
		{Min: 3001, Max: 3899},
		{Min: 3000, Max: 3898},
		// Wider than the worker range: the runtime guard would admit VMIDs
		// that are not workers (audit P3).
		{Min: 100, Max: 99999},
		{Min: 2999, Max: 3899},
		{Min: 3000, Max: 3900},
		{Min: 0, Max: 0},
	}
	for _, dynamicRange := range tests {
		config := ProxmoxConfig{BaseURL: "https://pve.example", Node: "pve-node", Token: "token", Range: dynamicRange}
		if err := config.ValidateConfig(); err == nil || !strings.Contains(err.Error(), "range") {
			t.Errorf("ValidateConfig(%+v) error = %v, want range error", dynamicRange, err)
		}
	}
}

func TestProxmoxConfigValidateConfigAcceptsValidConfig(t *testing.T) {
	config := ProxmoxConfig{BaseURL: "https://pve.example/", Node: "pve-node", Token: "token", Range: VMIDRange{Min: 3000, Max: 3899}}
	if err := config.ValidateConfig(); err != nil {
		t.Fatalf("ValidateConfig() error = %v", err)
	}
}

// TestProxmoxRuntimeRefusesVMIDsOutsideWorkerRangeWhateverItsConfig is the
// defence-in-depth half of the audit P3 probe: even a runtime built from an
// unvalidated, wider range never submits a request for a non-worker VMID.
func TestProxmoxRuntimeRefusesVMIDsOutsideWorkerRangeWhateverItsConfig(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer server.Close()
	runtime := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "token", Range: VMIDRange{Min: 100, Max: 99999}, Client: server.Client()})
	ctx := context.Background()
	for _, vmid := range []int{101, 210, 2999, 3900, 3990, 4000} {
		if err := runtime.Destroy(ctx, vmid); !errors.Is(err, ErrVMIDOutsideRange) {
			t.Errorf("Destroy(%d) err=%v, want ErrVMIDOutsideRange", vmid, err)
		}
		if _, err := runtime.Observe(ctx, vmid); !errors.Is(err, ErrVMIDOutsideRange) {
			t.Errorf("Observe(%d) err=%v, want ErrVMIDOutsideRange", vmid, err)
		}
	}
	if hits != 0 {
		t.Fatalf("HTTP requests for non-worker VMIDs: %d", hits)
	}
	// Positive control: a worker VMID still reaches the server.
	if err := runtime.Destroy(ctx, 3000); errors.Is(err, ErrVMIDOutsideRange) || hits != 1 {
		t.Fatalf("Destroy(3000) err=%v hits=%d", err, hits)
	}
}
