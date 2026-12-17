package sessionruntime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewMuseTaskRecordMustMatchUPIDAndToken(t *testing.T) {
	t.Parallel()
	const upid = "UPID:pve-node:001:002:003:vzstart:4001:test@pve!unit:"
	for _, field := range []string{"valid", "upid", "node", "type", "id", "user", "tokenid", "missing_type", "missing_id", "missing_user", "missing_tokenid", "rotated_controller_token", "legacy_combined_user", "null_data"} {
		t.Run(field, func(t *testing.T) {
			data := map[string]string{"upid": upid, "node": "pve-node", "type": "vzstart", "id": "4001", "user": "test@pve", "tokenid": "unit", "status": "stopped", "exitstatus": "OK"}
			token := "test@pve!unit=" + "fixture-secret"
			switch field {
			case "valid":
			case "legacy_combined_user":
				data["user"] = "test@pve!unit"
				delete(data, "tokenid")
			case "null_data":
				data = nil
			case "rotated_controller_token":
				token = "test@pve!rotated=" + "fixture-secret"
			case "missing_type", "missing_id", "missing_user", "missing_tokenid":
				delete(data, field[len("missing_"):])
			default:
				data[field] = "different-fixture-value"
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("task observation sent %s", r.Method)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			}))
			defer s.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: s.URL, Node: "pve-node", Token: token})
			if err != nil {
				t.Fatal(err)
			}
			observation, err := runtime.ObserveMutationTask(context.Background(), upid)
			if field == "valid" || field == "legacy_combined_user" || field == "rotated_controller_token" {
				if err != nil || !observation.Complete {
					t.Fatalf("valid task rejected: %+v %v", observation, err)
				}
			} else if !errors.Is(err, ErrTaskIdentityMismatch) || observation.Complete {
				t.Fatalf("%s mismatch did not fail closed: %+v %v", field, observation, err)
			}
			if err != nil && (strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "test@pve")) {
				t.Fatal("task identity error disclosed token material")
			}
		})
	}
}

func TestReviewMuseWrongTaskCannotSettleBindingOrReplacement(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		for _, wrong := range []string{"type", "id", "record_type", "record_id", "source_template_id"} {
			t.Run(fmt.Sprintf("replacement=%t/%s", replacement, wrong), func(t *testing.T) {
				ctx := context.Background()
				path := filepath.Join(t.TempDir(), "task-identity.sqlite")
				runtime := &fakeRuntime{available: true}
				db, manager := setupManagerAt(t, path, runtime)
				if replacement {
					createReadyRuntime(t, manager)
					if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
						t.Fatal(err)
					}
				}
				before := len(runtime.mutationCalls)
				runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
					if request.Kind != "clone" {
						return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
					}
					kind, vmid := "vzclone", request.Clone.TemplateVMID
					if wrong == "type" {
						kind = "vzstop"
					} else if wrong == "id" {
						vmid++
					} else if wrong == "source_template_id" {
						vmid = 3902
					}
					return MutationSubmission{Kind: MutationTaskAccepted, UPID: fmt.Sprintf("UPID:pve-node:001:002:003:%s:%d:root@pam!unit:", kind, vmid), Node: "pve-node"}, nil
				}
				if strings.HasPrefix(wrong, "record_") {
					runtime.onMutationObserve = func(upid string) (MutationTaskObservation, error) {
						observation := completeTestTaskObservation(upid)
						if wrong == "record_type" {
							observation.TaskType = "vzstop"
						} else {
							observation.TaskID = "4009"
						}
						return observation, nil
					}
				}
				var err error
				if replacement {
					_, err = manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
				} else {
					_, err = manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
				}
				if !errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("wrong task was not retained as unknown: %v", err)
				}
				if len(runtime.mutationCalls) != before+1 {
					t.Fatalf("wrong task allowed successor submissions: %+v", runtime.mutationCalls[before:])
				}
				binding, err := db.ReadBindingTuple(ctx, "binding-a")
				if err != nil {
					t.Fatal(err)
				}
				var opID string
				if replacement {
					tuple, err := db.ReadReplacementTuple(ctx, binding.ID, "gen-2")
					if err != nil || tuple.OpID == "" || tuple.TaskUPID == "" {
						t.Fatalf("replacement issuance lost: %+v %v", tuple, err)
					}
					opID = tuple.OpID
				} else {
					if binding.OpID == "" || binding.TaskUPID == "" {
						t.Fatalf("binding issuance lost: %+v", binding)
					}
					opID = binding.OpID
				}
				fixture, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer fixture.Close()
				var settled int
				if err := fixture.QueryRow(`SELECT COUNT(*) FROM session_op_settlements WHERE op_id=?`, opID).Scan(&settled); err != nil || settled != 0 {
					t.Fatalf("wrong task settled: %d %v", settled, err)
				}
				for attempt := 0; attempt < 2; attempt++ {
					if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
						t.Fatalf("recovery accepted mismatched task: %v", err)
					}
				}
				var events int
				if err := fixture.QueryRow(`SELECT COUNT(*) FROM session_events WHERE event_type='session.invariant_violation' AND json_extract(payload_json,'$.reason')='task_identity_mismatch'`).Scan(&events); err != nil || events != 1 {
					t.Fatalf("identity event not deduplicated: %d %v", events, err)
				}
				if len(runtime.mutationCalls) != before+1 {
					t.Fatal("recovery replayed mismatched issuance")
				}
			})
		}
	}
}

func TestReviewMuseTaskSettlementControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, worker, id, exit string
		complete                     bool
		want                         error
		outcome                      string
	}{
		{"success", "start", "vzstart", "4001", "OK", true, nil, "succeeded"},
		{"failed_task", "stop", "vzstop", "4001", "task failed", true, nil, "failed"},
		{"running", "start", "vzstart", "4001", "OK", false, ErrOutcomeUnknown, ""},
		{"cross_container_move", "move", "move_volume", "4001-unused0>4002-mp0", "OK", true, nil, "succeeded"},
		{"unmapped_async_config", "config", "config", "4001", "OK", true, ErrTaskIdentityMismatch, ""},
		{"unmapped_async_attach", "attach", "config", "4001", "OK", true, ErrTaskIdentityMismatch, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upid := fmt.Sprintf("UPID:pve-node:001:002:003:%s:%s:test@pve!unit:", tc.worker, tc.id)
			observation := completeTestTaskObservation(upid)
			observation.ExitStatus, observation.Complete = tc.exit, tc.complete
			expected := store.TaskExpectation{Version: 1, Node: "pve-node", Principal: "test@pve!unit", TaskType: issuanceTaskType(tc.kind), TaskID: "4001"}
			if tc.kind == "move" {
				expected.TaskID = "4001-unused0>4002-mp0"
			}
			evidence, err := taskObservationEvidence(upid, expected, observation)
			if tc.want == nil {
				if err != nil || evidence.Outcome != tc.outcome {
					t.Fatalf("%+v %v", evidence, err)
				}
			} else if !errors.Is(err, tc.want) || evidence.Kind != "" {
				t.Fatalf("unverified task became evidence: %+v %v", evidence, err)
			}
		})
	}
}
