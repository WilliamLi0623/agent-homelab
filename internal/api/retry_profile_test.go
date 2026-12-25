package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

// A retry records the worker tier it was asked for, so the repository's
// allowed_profiles is checked against the tier whose route was frozen.
func TestRetryRecordsRequestedTierForProfilePolicy(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body, allowed, wantProfile, wantModel string
		wantDispatch                          int
	}{
		"strong retry, worker-only policy":  {`{"profile":"worker-strong"}`, "worker", "worker-strong", "muse-spark-1.3-contributor", http.StatusForbidden},
		"strong retry, strong-only policy":  {`{"profile":"worker-strong"}`, "worker-strong", "worker-strong", "muse-spark-1.3-contributor", http.StatusAccepted},
		"default retry, worker-only policy": {``, "worker", "worker", "glm-5.3-flash", http.StatusAccepted},
		"default retry, strong-only policy": {``, "worker-strong", "worker", "glm-5.3-flash", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			allowlist, err := workflowcontract.ParseAllowlist([]byte(`{"repositories":{"owner/repo":{"default_validation_command":["go","test"],"allowed_validation_commands":[["go","test"]],"allowed_profiles":["` + test.allowed + `"]}}}`))
			if err != nil {
				t.Fatal(err)
			}
			routes := testAPIroutes()
			routes.FixedWorkerMode, routes.StrongWorkerMode = modelrouter.ModeFixedGLM, modelrouter.ModeFixedSpark
			dispatcher := &fakePhaseDispatcher{}
			server := NewServerWithRoutingStateAndRoutes(database, dispatcher, nil, nil, nil, "", routes, true)
			server.EnableWorkflowContracts(nil, &allowlist, nil)
			task, _, err := database.CreateTask(ctx, domain.NewTask("task-retry-tier", "owner/repo", "main", "change", "idem-retry-tier"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.CancelTask(ctx, task.ID); err != nil {
				t.Fatal(err)
			}

			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/retry", bytes.NewBufferString(test.body)))
			if recorder.Code != http.StatusCreated {
				t.Fatalf("retry status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			var retried retryTaskResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &retried); err != nil {
				t.Fatal(err)
			}
			route, err := database.GetAttemptRoute(ctx, task.ID, retried.Attempt.ID)
			if err != nil {
				t.Fatal(err)
			}
			if route.Model != test.wantModel {
				t.Errorf("frozen model = %q, want %q", route.Model, test.wantModel)
			}
			if retried.Attempt.ModelProfile != test.wantProfile {
				t.Errorf("model_profile = %q, want %q", retried.Attempt.ModelProfile, test.wantProfile)
			}

			recorder = httptest.NewRecorder()
			server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/dispatch", bytes.NewBufferString(`{"attempt_id":"`+retried.Attempt.ID+`","prompt":"change"}`)))
			wantCalls := 0
			if test.wantDispatch == http.StatusAccepted {
				wantCalls = 1
			}
			if recorder.Code != test.wantDispatch || len(dispatcher.dispatched) != wantCalls {
				t.Errorf("dispatch status=%d calls=%d, want %d and %d; body=%s", recorder.Code, len(dispatcher.dispatched), test.wantDispatch, wantCalls, recorder.Body.String())
			}
		})
	}
}
