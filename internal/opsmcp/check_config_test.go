//go:build linux

package opsmcp

import (
	"errors"
	"os"
	"testing"
)

func TestCheckProductionPins(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ready", "missing-bundle", "partial-bundle", "duplicate-input", "unknown-input", "missing-ca", "binding-mismatch", "known-hosts-mismatch", "identity-mismatch", "custody-mismatch", "source-digest", "source-replacement"} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadConfig(trustEnv(t))
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing-bundle":
				cfg.trust = nil
			case "partial-bundle":
				cfg.trust.inputs = cfg.trust.inputs[:5]
			case "duplicate-input":
				// Retain six valid pins so only the duplicate-category guard refuses.
				cfg.trust.inputs[5] = cfg.trust.inputs[0]
			case "unknown-input":
				cfg.trust.inputs[5].input = "synthetic-unknown-input"
			case "missing-ca":
				cfg.PVERootCAs = nil
			case "binding-mismatch":
				host := cfg.WorkerHosts[3000]
				host.HostKey = "SHA256:synthetic-check-mismatched-fingerprint"
				cfg.WorkerHosts[3000] = host
			case "known-hosts-mismatch":
				cfg.sshTrust.knownHosts += "-synthetic-mismatch"
			case "identity-mismatch":
				cfg.sshTrust.identity += "-synthetic-mismatch"
			case "custody-mismatch":
				cfg.CustodyRoot += "-synthetic-mismatch"
			case "source-digest":
				err = os.WriteFile(cfg.sshTrust.identity, []byte("synthetic-check-changed-identity"), 0600)
			case "source-replacement":
				var data []byte
				data, err = os.ReadFile(cfg.sshTrust.identity)
				if err == nil {
					err = os.WriteFile(cfg.sshTrust.identity+"-replacement", data, 0600)
				}
				if err == nil {
					err = os.Rename(cfg.sshTrust.identity+"-replacement", cfg.sshTrust.identity)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			err = cfg.CheckProductionPins()
			if name == "ready" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var refusal *ConfigError
			if !errors.As(err, &refusal) || refusal.Input != "production_pins" || !errors.Is(err, ErrInvalidArguments) {
				t.Error("production mismatch did not give a typed value-free refusal", err)
			}
			// The existing production path keeps its original refusal contract.
			if !errors.Is((&ForcedSSH{config: cfg}).productionPins(), ErrUnsupportedRunContract) {
				t.Fatal("serving production-pin refusal changed")
			}
		})
	}
}
