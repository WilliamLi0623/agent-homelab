package sessionruntime

import (
	"context"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
	"net/url"
)

// MutationRuntime separates one external submission from read-only task
// observation. Manager persists issuance before SubmitMutation, and UPID before
// ObserveMutationTask. Implementations must never poll or send a second mutation
// inside SubmitMutation, including implicit config or workspace attach requests.
type MutationRuntime interface {
	PrepareMutation(context.Context, MutationRequest) (PreparedMutation, error)
	SubmitPreparedMutation(context.Context, PreparedMutation) (MutationSubmission, error)
	ObserveMutationTask(context.Context, string) (MutationTaskObservation, error)
}

type MutationRequest struct {
	SessionID, EpochID, Generation string
	Kind                           string // clone, config, start, stop, destroy, move, attach
	VMID                           int
	Clone                          RuntimeRequest // clone/config parameters; Clone.VMID must match VMID
	SourceVMID, TargetVMID         int            // move source and reserved target
	VolumeID                       string         // move/attach exact pool volume
	DiscardWorkspace               string         // destroy's explicitly authorized workspace
}

// PreparedMutation freezes read-only preflight facts before issuance is committed.
// The adapter's private leaf cannot be changed by callers. No token secret is stored.
type PreparedMutation struct {
	Request             MutationRequest
	Expectation         store.TaskExpectation
	issuer              *ProxmoxRuntime
	requestSnapshot     MutationRequest
	expectationSnapshot store.TaskExpectation
	method, path        string
	form                url.Values
	synchronous         bool
}

type MutationSubmissionKind uint8

const (
	MutationAmbiguous MutationSubmissionKind = iota
	MutationTaskAccepted
	MutationSynchronousSucceeded
	MutationSynchronousRejected
)

// Only a definite response from the mutation endpoint can produce synchronous
// evidence. Preflight/read errors remain ambiguous here, never mutation S0.
type MutationSubmission struct {
	Kind MutationSubmissionKind
	UPID string // required only for task acceptance
	Node string
}

// Complete requires a successful complete response for this exact recorded
// UPID on its node, stopped status and a nonempty exit result. Missing fields,
// another task, a running task or any read error do not establish S1.
type MutationTaskObservation struct {
	UPID, Node, Status, ExitStatus  string
	TaskType, TaskID, TaskPrincipal string // explicit task metadata; Manager verifies the persisted principal
	Complete                        bool
}
