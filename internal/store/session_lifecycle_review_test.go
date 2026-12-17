package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
)

func TestReviewObservationFailureWritesNothing(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		complete  bool
		listError string
	}{{false, ""}, {false, "timeout"}, {true, "transport failure"}} {
		for count := 0; count <= 2; count++ {
			t.Run(fmt.Sprintf("case_%d_count_%d", i, count), func(t *testing.T) {
				s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-review-list")
				threads := []ObservedSessionThread{}
				for n := 0; n < count; n++ {
					threads = append(threads, ObservedSessionThread{ID: fmt.Sprintf("thread-%d", n), CWD: "/cwd", Pin: SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}})
				}
				// JSON lets this regression execute against the old API, which silently
				// ignored completion/error metadata, instead of failing to compile.
				data, err := json.Marshal(map[string]any{"Expect": before, "ExpectedCWD": "/cwd", "Threads": threads, "Complete": tc.complete, "ListError": tc.listError})
				if err != nil {
					t.Fatal(err)
				}
				var in SessionEpochThreadObservationInput
				if err := json.Unmarshal(data, &in); err != nil {
					t.Fatal(err)
				}
				var eventsBefore int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_events`).Scan(&eventsBefore); err != nil {
					t.Fatal(err)
				}
				got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
				if err == nil {
					t.Error("failed/incomplete observation was accepted")
				}
				after, readErr := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
				if readErr != nil {
					t.Fatal(readErr)
				}
				var eventsAfter int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_events`).Scan(&eventsAfter); err != nil {
					t.Fatal(err)
				}
				if after != before || eventsAfter != eventsBefore || got.Changed || got.EventEmitted {
					t.Fatalf("failed observation changed tuple or events: changed=%v emitted=%v events=%d -> %d", got.Changed, got.EventEmitted, eventsBefore, eventsAfter)
				}
			})
		}
	}
}

func TestReviewTupleCannotProveSenderRevocation(t *testing.T) {
	t.Parallel()
	for _, kind := range []sessionadmission.SenderRevocationKind{sessionadmission.SenderRevocationSameProcessSlot, sessionadmission.SenderRevocationInstanceLock} {
		t.Run(string(kind), func(t *testing.T) {
			s, before := lifecycleEpochUnknownWithIntentFixture(t, "s-review-proof")
			stopRev := before.Epoch.ThreadStartBindingRevision + 1
			if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET stopped_revision=?, revision=revision+1 WHERE id=?`, stopRev, before.Binding.ID); err != nil {
				t.Fatal(err)
			}
			fresh, err := s.ReadLifecycleTuple(context.Background(), before.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			proof, proofErr := sessionadmission.NewSenderRevocationProof(kind, fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, stopRev)
			if proofErr == nil || proof.Valid() || proof.Matches(fresh.Session.ID, fresh.Epoch.ID, fresh.Binding.ID, stopRev) {
				t.Error("tuple-readable values minted sender revocation authority without a slot/lock")
			}
			data, err := json.Marshal(map[string]any{"Expect": fresh, "ExpectedCWD": "/cwd", "Complete": true, "Now": time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			var in SessionEpochThreadObservationInput
			if err := json.Unmarshal(data, &in); err != nil {
				t.Fatal(err)
			}
			in.SenderRevocation = proof
			got, err := s.ReconcileSessionEpochThreadObservation(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Changed || got.Tuple != fresh || !got.Unfenced {
				t.Fatalf("forged proof cleared intent or enabled another send: %+v", got)
			}
		})
	}
}
