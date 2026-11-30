package capacity

import (
	"context"
	"errors"
	"testing"
)

// A clone receipt names the clone operation and the source template the guest
// is cloned from. A completed task of another kind or another guest on the same
// node is not the evidence of this clone.
func TestProxmoxCloneReceiptMustNameTheCloneAndItsSource(t *testing.T) {
	cases := map[string]struct {
		upid    string
		unknown bool
	}{
		"destroy_task_of_the_target":   {"UPID:pve-node:00000001:00000002:00000003:vzdestroy:3010:root@pam:", true},
		"clone_of_another_template":    {"UPID:pve-node:00000001:00000002:00000003:vzclone:3901:root@pam:", true},
		"start_task_of_the_template":   {"UPID:pve-node:00000001:00000002:00000003:vzstart:3900:root@pam:", true},
		"clone_of_the_source_template": {"UPID:pve-node:00000001:00000002:00000003:vzclone:3900:root@pam:", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := newCountingProxmox(t, `{"data":"`+tc.upid+`"}`, taskOK)
			node, err := p.runtime.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900, Generation: "gen", TaskID: "task", Hostname: "codex-3010"})
			if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && (err != nil || node.State != NodeCreating)) {
				t.Fatalf("Create() with %s = (%+v, %v), want unknown=%t", name, node, err, tc.unknown)
			}
			if tc.unknown && node.State != NodeUnknown {
				t.Fatalf("node state = %s, want UNKNOWN", node.State)
			}
		})
	}
}
