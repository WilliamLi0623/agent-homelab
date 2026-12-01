package capacity

import (
	"context"
	"errors"
	"testing"
)

type verifyingRuntime struct {
	fakeRuntime
	verifyErr   error
	verifyCalls []Node
}

func (v *verifyingRuntime) VerifyIdentity(_ context.Context, node Node) error {
	v.verifyCalls = append(v.verifyCalls, node)
	return v.verifyErr
}

func TestManagerVerifyReady(t *testing.T) {
	hostname, err := DynamicHostname(3001, "gen-1")
	if err != nil {
		t.Fatal(err)
	}
	reserved := Node{VMID: 3001, Generation: "gen-1", TaskID: "task-1", KubeNode: hostname}
	running := Node{VMID: 3001, KubeNode: hostname, State: NodeRunning}
	verifierFailure := errors.New("identity read failed")
	observeFailure := errors.New("observation failed")
	for _, tc := range []struct {
		name       string
		node       Node
		runtime    Runtime
		want       error
		wantVerify bool
	}{
		{"valid_readiness", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}}, nil, true},
		{"outside_range", Node{VMID: 220, Generation: "gen-1", TaskID: "task-1", KubeNode: hostname}, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}}, ErrVMIDOutsideRange, false},
		{"missing_generation", Node{VMID: 3001, TaskID: "task-1", KubeNode: hostname}, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}}, ErrIdentityInvalid, false},
		{"missing_task", Node{VMID: 3001, Generation: "gen-1", KubeNode: hostname}, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}}, ErrIdentityInvalid, false},
		{"hostname_mismatch", Node{VMID: 3001, Generation: "gen-1", TaskID: "task-1", KubeNode: "codex-lxc-3001-other"}, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}}, ErrIdentityInvalid, false},
		{"absent_verifier", reserved, &fakeRuntime{observeNode: running}, ErrIdentityInvalid, false},
		{"observation_unknown", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeErr: ErrUnknown}}, ErrUnknown, false},
		{"observation_failure", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeErr: observeFailure}}, observeFailure, false},
		{"observed_other_vmid", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: Node{VMID: 3002, KubeNode: hostname, State: NodeRunning}}}, ErrIdentityInvalid, false},
		{"observed_other_name", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: Node{VMID: 3001, KubeNode: "codex-lxc-3001-other", State: NodeRunning}}}, ErrIdentityInvalid, false},
		{"stopped", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: Node{VMID: 3001, KubeNode: hostname, State: NodeStopped}}}, ErrLifecycleNotReady, false},
		{"unknown_state", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: Node{VMID: 3001, KubeNode: hostname, State: NodeUnknown}}}, ErrLifecycleNotReady, false},
		{"identity_mismatch", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}, verifyErr: ErrIdentityInvalid}, ErrIdentityInvalid, true},
		{"identity_read_failure", reserved, &verifyingRuntime{fakeRuntime: fakeRuntime{observeNode: running}, verifyErr: verifierFailure}, verifierFailure, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newTestManager(tc.runtime).VerifyReady(context.Background(), tc.node)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("VerifyReady = %v, want %v", err, tc.want)
			}
			verifier, ok := tc.runtime.(*verifyingRuntime)
			if ok && (len(verifier.verifyCalls) == 1) != tc.wantVerify {
				t.Fatalf("VerifyIdentity calls = %v, want called=%t", verifier.verifyCalls, tc.wantVerify)
			}
			if ok && tc.wantVerify && verifier.verifyCalls[0] != tc.node {
				t.Fatalf("VerifyIdentity node = %+v, want %+v", verifier.verifyCalls[0], tc.node)
			}
			var fake *fakeRuntime
			if ok {
				fake = &verifier.fakeRuntime
			} else {
				fake = tc.runtime.(*fakeRuntime)
			}
			if len(fake.startCalls)+len(fake.stopCalls)+len(fake.destroyCalls)+len(fake.joinCalls) != 0 {
				t.Fatalf("VerifyReady mutated the runtime")
			}
		})
	}
}
