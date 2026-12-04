package workerprotocol

import (
	"strings"
	"testing"
)

func TestStopReservesOneRevisionBeyondTheLastExecutableTurn(t *testing.T) {
	q := StopRequest{Version: Version, Binding: Binding{TaskID: "task", AttemptID: "attempt", SpecSHA256: strings.Repeat("a", 64), KeyID: "key", JobUID: "job-original", PodUID: "pod-original"}, OperationID: "cancel-last-turn", PreviousRevision: MaxTurnRevision, Revision: MaxTurnRevision + 1}
	if err := q.Validate(); err != nil {
		t.Fatalf("last executable turn cannot be stopped: %v", err)
	}
	q.PreviousRevision++
	q.Revision++
	if q.Validate() == nil {
		t.Fatal("stop accepted a revision that could never execute")
	}
}
