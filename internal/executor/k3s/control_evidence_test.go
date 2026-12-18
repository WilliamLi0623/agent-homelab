package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func controlEvidenceRoute() modelrouter.ResolvedRoute {
	return modelrouter.ResolvedRoute{Mode: modelrouter.ModeNormal, Generation: 1, Role: modelrouter.RoleWorker, Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium", BaseURL: "https://openai.example.invalid/v1", SecretName: "model", SecretKey: "api-key"}
}

// A protocol launch that fails local validation is refused before the first
// request to the cluster: a typed refusal that clears the create intent, never
// an unknown outcome.
func TestProtocolLaunchValidationIsATypedRefusal(t *testing.T) {
	t.Parallel()
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()
	route := controlEvidenceRoute()
	p := controlLaunch(route)
	valid := JobRequest{TaskID: p.Spec.TaskID, AttemptID: p.Spec.AttemptID, Prompt: "private initial prompt", Repository: p.Spec.Repository, BaseRef: p.Spec.BaseCommit, WorkspacePath: "/workspace/" + p.Spec.AttemptID, ValidationCommand: p.Spec.ValidationCommand, Route: &route, Protocol: p, CreationOperationID: "fixture-create"}
	noProtocol := valid
	noProtocol.Protocol = nil
	mismatch := valid
	mismatch.Prompt = "another prompt"
	noOperation := valid
	noOperation.CreationOperationID = ""
	for name, request := range map[string]JobRequest{"production without protocol": noProtocol, "binding mismatch": mismatch, "no create operation": noOperation} {
		t.Run(name, func(t *testing.T) {
			requests = 0
			_, err := NewProductionKubernetesRuntime(controlTemplateConfig(upstream.URL)).CreateJob(context.Background(), request)
			if !errors.Is(err, ErrRejected) || errors.Is(err, ErrUnknown) || requests != 0 {
				t.Fatalf("local protocol validation: err=%v requests=%d, want a typed refusal before any request", err, requests)
			}
		})
	}
}

// A worker Pod reply that explicitly names another namespace is not the
// control target, for the initial list and for the pinned single read alike.
func TestWorkerPodNamingAnotherNamespaceIsNotTheControlTarget(t *testing.T) {
	t.Parallel()
	route := controlEvidenceRoute()
	p := controlLaunch(route)
	digest, err := p.Spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobName(p.Spec.TaskID, p.Spec.AttemptID)
	labels := map[string]any{"task_id": p.Spec.TaskID, "attempt_id": p.Spec.AttemptID, "executor": executorName, controlSpecLabel: controlDigestLabel(digest)}
	for key, value := range routeLabels(route) {
		labels[key] = value
	}
	in := store.ExecutionInput{Spec: p.Spec, Binding: wp.Binding{TaskID: p.Spec.TaskID, AttemptID: p.Spec.AttemptID, SpecSHA256: digest, KeyID: p.KeyID, JobUID: "job-uid", PodUID: "pod-uid"}, JobID: jobID, PodName: "pod-original"}
	for _, namespace := range []string{"neighbor", "test", ""} {
		for _, initial := range []bool{true, false} {
			name := namespace
			if name == "" {
				name = "omitted"
			}
			if initial {
				name += "/initial"
			} else {
				name += "/pinned"
			}
			t.Run(name, func(t *testing.T) {
				pod := map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": "pod-original", "uid": "pod-uid", "namespace": namespace, "labels": labels, "ownerReferences": []any{map[string]string{"kind": "Job", "name": jobID, "uid": "job-uid"}}}}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/"+jobID):
						_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": jobID, "uid": "job-uid", "namespace": "test", "labels": labels}})
					case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
						_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{pod}})
					case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/pod-original"):
						_ = json.NewEncoder(w).Encode(pod)
					default:
						writeNotFound(w, r)
					}
				}))
				defer upstream.Close()
				rt := NewProductionKubernetesRuntime(controlTemplateConfig(upstream.URL))
				target, err := rt.protocolTarget(context.Background(), in, routeLabels(route), initial)
				if namespace == "neighbor" {
					if !errors.Is(err, ErrWorkerControl) || target.PodUID != "" {
						t.Fatalf("Pod in another namespace accepted: target=%+v err=%v", target, err)
					}
					return
				}
				if err != nil || target.PodName != "pod-original" || target.PodUID != "pod-uid" || target.JobUID != "job-uid" {
					t.Fatalf("control target: %+v %v", target, err)
				}
			})
		}
	}
}
