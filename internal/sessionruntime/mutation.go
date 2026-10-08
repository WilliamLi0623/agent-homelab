package sessionruntime

import "context"

// MutationRuntime separates one external submission from read-only task
// observation. Manager persists issuance before SubmitMutation, and UPID before
// ObserveMutationTask. Implementations must never poll or send a second mutation
// inside SubmitMutation, including implicit config or workspace attach requests.
type MutationRuntime interface {
	SubmitMutation(context.Context, MutationRequest) (MutationSubmission, error)
	ObserveMutationTask(context.Context, string) (MutationTaskObservation, error)
}

type MutationRequest struct {
	Kind                   string // clone, config, start, stop, destroy, move, attach
	VMID                   int
	Clone                  RuntimeRequest // clone/config parameters; Clone.VMID must match VMID
	SourceVMID, TargetVMID int            // move source and reserved target
	VolumeID               string         // move/attach exact pool volume
	DiscardWorkspace       string         // destroy's explicitly authorized workspace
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
	UPID, Node, Status, ExitStatus string
	TaskType, TaskID               string // explicit task record fields; adapter verifies the configured token principal
	Complete                       bool
}
