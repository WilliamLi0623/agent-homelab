package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func fixedWorkerEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{"CODEX_OPENAI_ROUTE_BASE_URL", "CODEX_OPENAI_ROUTE_SECRET_NAME", "CODEX_OPENAI_ROUTE_SECRET_KEY", "CODEX_CCH_ROUTE_BASE_URL", "CODEX_CCH_ROUTE_SECRET_NAME", "CODEX_CCH_ROUTE_SECRET_KEY", "CODEX_CONTROLLER_WORKER_MODEL"} {
		t.Setenv(key, "")
	}
	t.Setenv("CODEX_CONTROLLER_WORKER_MODEL", "glm-5.3-flash")
	t.Setenv("CODEX_CCH_ROUTE_BASE_URL", "https://cch.example.invalid/v1")
	t.Setenv("CODEX_CCH_ROUTE_SECRET_NAME", "cch-model-gateway")
	t.Setenv("CODEX_CCH_ROUTE_SECRET_KEY", "api-key")
}

func TestFixedGLMWorkerRouteWithoutQuotaClaims(t *testing.T) {
	for _, quotaMode := range []string{"", "normal", "quota_fallback"} {
		t.Run("observed-"+quotaMode, func(t *testing.T) {
			fixedWorkerEnvironment(t)
			config, err := loadRouteConfig()
			if err != nil {
				t.Fatalf("explicit GLM configuration requires unrelated credentials: %v", err)
			}
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			db, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if quotaMode != "" {
				if err := db.SetRoutingState(ctx, store.RoutingState{Mode: quotaMode, ObservedAt: time.Now().UTC().Add(-24 * time.Hour), Generation: 7}); err != nil {
					t.Fatal(err)
				}
			}
			task, _, err := db.CreateTask(ctx, domain.NewTask("fixed-model-task", "owner/repo", "main", "test fixed worker", "fixed-model-intake"))
			if err != nil {
				t.Fatal(err)
			}
			server := api.NewServerWithRoutingStateAndRoutes(db, nil, nil, nil, nil, "", config, true)
			w := httptest.NewRecorder()
			// A legacy caller profile is a role marker, not a model override.
			server.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/attempts", bytes.NewBufferString(`{"model_profile":"openai-primary"}`)))
			if w.Code != http.StatusCreated {
				t.Fatalf("fixed worker start: status=%d body=%s", w.Code, w.Body.String())
			}
			var result struct{ Attempt struct{ ID string } }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			snapshot, err := db.GetAttemptRoute(ctx, task.ID, result.Attempt.ID)
			if err != nil || snapshot.Mode != "fixed_glm" || snapshot.Generation != 1 || snapshot.Role != "worker" || snapshot.Provider != "cch" || snapshot.Model != "glm-5.3-flash" || snapshot.WireAPI != "chat-completions" || snapshot.ReasoningEffort != "max" {
				t.Fatalf("explicit worker route was not preserved: %+v, %v", snapshot, err)
			}
			resolved := modelrouter.ResolvedRoute{Mode: modelrouter.Mode(snapshot.Mode), Generation: snapshot.Generation, Role: modelrouter.Role(snapshot.Role), Provider: snapshot.Provider, Model: snapshot.Model, WireAPI: modelrouter.WireAPI(snapshot.WireAPI), ReasoningEffort: snapshot.ReasoningEffort, BaseURL: snapshot.BaseURL, SecretName: snapshot.SecretName, SecretKey: snapshot.SecretKey}
			if err := modelrouter.ValidateResolvedRouteAgainstConfig(resolved, config); err != nil {
				t.Fatalf("persisted fixed route cannot cross the runtime boundary: %v", err)
			}
			if quotaMode == "" {
				if _, err := db.GetRoutingState(ctx); err != store.ErrRoutingStateNotFound {
					t.Fatalf("fixed configuration invented a quota observation: %v", err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if got, err := reopened.GetAttemptRoute(ctx, task.ID, result.Attempt.ID); err != nil || got != snapshot {
				t.Fatalf("fixed route changed across reopen: %+v, %v", got, err)
			}
		})
	}
}

func TestFixedGLMWorkerConfigurationRefusesInvalidSelection(t *testing.T) {
	for _, value := range []string{"unknown", "gpt-6-luna", " GLM", "glm-5.3-flash "} {
		t.Run(value, func(t *testing.T) {
			fixedWorkerEnvironment(t)
			t.Setenv("CODEX_OPENAI_ROUTE_BASE_URL", "https://openai.example.invalid/v1")
			t.Setenv("CODEX_OPENAI_ROUTE_SECRET_NAME", "openai-model-gateway")
			t.Setenv("CODEX_OPENAI_ROUTE_SECRET_KEY", "api-key")
			t.Setenv("CODEX_CONTROLLER_WORKER_MODEL", value)
			if _, err := loadRouteConfig(); err == nil {
				t.Fatal("invalid fixed model accepted")
			}
		})
	}
	for _, key := range []string{"CODEX_CCH_ROUTE_BASE_URL", "CODEX_CCH_ROUTE_SECRET_NAME", "CODEX_CCH_ROUTE_SECRET_KEY"} {
		t.Run(key, func(t *testing.T) {
			fixedWorkerEnvironment(t)
			t.Setenv(key, "")
			if _, err := loadRouteConfig(); err == nil {
				t.Fatal("incomplete fixed model configuration accepted")
			}
		})
	}
}
