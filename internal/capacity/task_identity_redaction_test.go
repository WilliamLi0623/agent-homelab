package capacity

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The task identity checks added with the process/principal comparison follow
// the same redaction rule as every other receipt diagnostic: the receipt text,
// which the Proxmox reply supplies, never reaches a returned or durable error.
func TestTaskIdentityDiagnosticsDoNotEchoTheReceipt(t *testing.T) {
	const marker = "synthetic-private-upstream-diagnostic"
	cases := []struct {
		name, receipt, status string
	}{
		{"malformed_process_field", "UPID:pve-node:" + marker + ":00A1B2C3:6553F100:vzdestroy:3010:root@pam:", taskOK},
		{"process_mismatch", "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzdestroy:3010:" + marker + "@pam:", stoppedOK(`"pid":2`)},
		{"principal_mismatch", "UPID:pve-node:0001E240:00A1B2C3:6553F100:vzdestroy:3010:" + marker + "@pam:", stoppedOK(`"user":"other@pam"`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newEvidenceProxmox(t, tc.receipt, tc.status)
			err := p.runtime.Destroy(context.Background(), 3010)
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Fatalf("Destroy = %v, want a refusal that does not echo the receipt", err)
			}
			for next := err; next != nil; next = errors.Unwrap(next) {
				if strings.Contains(next.Error(), marker) {
					t.Fatal("receipt text retained in the unwrap chain")
				}
			}
		})
	}
}
