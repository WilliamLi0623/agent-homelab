package main

import (
	"testing"
	"time"
)

// The production worker Proxmox client has a finite exchange deadline that
// covers response headers and body, so a stalled clone reply cannot hold the
// clone gate indefinitely.
func TestProductionProxmoxClientHasFiniteDeadline(t *testing.T) {
	setControllerEnvironment(t)
	config, err := loadEnvironmentConfig()
	if err != nil {
		t.Fatal(err)
	}
	client := config.Proxmox.Client
	if client == nil || client.Timeout <= 0 || client.Timeout > 2*time.Minute {
		t.Fatalf("Proxmox client = %+v, want a finite timeout of at most two minutes", client)
	}
}
