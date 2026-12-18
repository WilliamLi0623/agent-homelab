package main

import (
	"bytes"
	"context"
	"database/sql"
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
	for _, value := range []string{"unknown", "gpt-6.3-astra", " GLM", "glm-5.3-flash "} {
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

func TestFixedRouteRequiresExplicitSelectionAtEveryAdmission(t *testing.T) {
	for _, endpoint := range []string{"attempts", "retry"} {
		for _, mode := range []string{"normal", "quota_fallback", "fixed_glm", "invalid", ""} {
			for _, explicit := range []bool{false, true} {
				name := endpoint + "/" + mode + "/quota"
				if explicit {
					name = endpoint + "/" + mode + "/explicit"
				}
				t.Run(name, func(t *testing.T) {
					fixedWorkerEnvironment(t)
					t.Setenv("CODEX_OPENAI_ROUTE_BASE_URL", "https://openai.example.invalid/v1")
					t.Setenv("CODEX_OPENAI_ROUTE_SECRET_NAME", "openai-model-gateway")
					t.Setenv("CODEX_OPENAI_ROUTE_SECRET_KEY", "api-key")
					if !explicit {
						t.Setenv("CODEX_CONTROLLER_WORKER_MODEL", "")
					}
					config, err := loadRouteConfig()
					if err != nil {
						t.Fatal(err)
					}
					ctx := context.Background()
					path := filepath.Join(t.TempDir(), "controller.sqlite")
					db, err := store.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					raw, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					defer raw.Close()
					observed := time.Now().UTC().Format(time.RFC3339Nano)
					if mode != "" {
						if _, err := raw.Exec("INSERT INTO routing_state(id, mode, observed_at, generation) VALUES(1, ?, ?, 7)", mode, observed); err != nil {
							t.Fatal(err)
						}
					}
					task, _, err := db.CreateTask(ctx, domain.NewTask("task-fixed", "owner/repo", "main", "change", "intake-fixed"))
					if err != nil {
						t.Fatal(err)
					}
					if endpoint == "retry" {
						if _, err := db.CancelTask(ctx, task.ID); err != nil {
							t.Fatal(err)
						}
					}
					server := api.NewServerWithRoutingStateAndRoutes(db, nil, nil, nil, nil, "", config, true)
					w := httptest.NewRecorder()
					server.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/"+endpoint, bytes.NewBufferString(`{"profile":"worker"}`)))
					valid := explicit || mode == "normal" || mode == "quota_fallback" || mode == ""
					wantStatus := http.StatusServiceUnavailable
					if valid {
						wantStatus = http.StatusCreated
					}
					if w.Code != wantStatus {
						t.Errorf("admission status=%d want %d", w.Code, wantStatus)
					}
					var count int
					if err := raw.QueryRow("SELECT COUNT(*) FROM task_attempts WHERE task_id = ?", task.ID).Scan(&count); err != nil {
						t.Fatal(err)
					}
					wantCount := 0
					if valid {
						wantCount = 1
					}
					if count != wantCount {
						t.Errorf("persisted attempts=%d want %d", count, wantCount)
					}
					if valid && w.Code == http.StatusCreated {
						var result struct{ Attempt struct{ ID string } }
						if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
							t.Fatal(err)
						}
						snapshot, err := db.GetAttemptRoute(ctx, task.ID, result.Attempt.ID)
						wantMode, generation := mode, int64(7)
						if mode == "" {
							wantMode, generation = "normal", 1
						}
						if explicit {
							wantMode, generation = "fixed_glm", 1
						}
						if err != nil || snapshot.Mode != wantMode || snapshot.Generation != generation {
							t.Fatalf("route=%+v err=%v", snapshot, err)
						}
						// A historical fixed snapshot remains valid after today's selector is unset.
						config.FixedWorkerMode = ""
						resolved := modelrouter.ResolvedRoute{Mode: modelrouter.Mode(snapshot.Mode), Generation: snapshot.Generation, Role: modelrouter.Role(snapshot.Role), Provider: snapshot.Provider, Model: snapshot.Model, WireAPI: modelrouter.WireAPI(snapshot.WireAPI), ReasoningEffort: snapshot.ReasoningEffort, BaseURL: snapshot.BaseURL, SecretName: snapshot.SecretName, SecretKey: snapshot.SecretKey}
						if err := modelrouter.ValidateResolvedRouteAgainstConfig(resolved, config); err != nil {
							t.Fatalf("historical route rejected: %v", err)
						}
					}
					// Neither fixed selection nor a refusal invents or modifies a quota observation.
					var storedMode, storedObserved string
					var storedGeneration int64
					err = raw.QueryRow("SELECT mode, observed_at, generation FROM routing_state WHERE id = 1").Scan(&storedMode, &storedObserved, &storedGeneration)
					if mode == "" {
						if err != sql.ErrNoRows {
							t.Fatalf("invented quota state: %v", err)
						}
					} else if err != nil || storedMode != mode || storedObserved != observed || storedGeneration != 7 {
						t.Fatal("quota state changed")
					}
				})
			}
		}
	}
}

func TestDualTierStrongWorkerRoutingAndToolchainConfig(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strong     string
		wantMode   string
		wantModel  string
		wantEffort string
		wantProv   string
		wantWire   string
	}{
		{"spark strong", "muse-spark-1.3-contributor", "fixed_spark", "muse-spark-1.3-contributor", "xhigh", "cch", "responses"},
		{"ember strong", "muse-ember-1.1", "fixed_ember", "muse-ember-1.1", "xhigh", "cch", "responses"},
		{"astra63 strong", "gpt-6.3-astra", "normal", "gpt-6.3-astra", "medium", "openai", "responses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixedWorkerEnvironment(t)
			t.Setenv("CODEX_CONTROLLER_STRONG_WORKER_MODEL", tc.strong)
			if tc.strong == "gpt-6.3-astra" {
				t.Setenv("CODEX_OPENAI_ROUTE_BASE_URL", "https://openai.example.invalid/v1")
				t.Setenv("CODEX_OPENAI_ROUTE_SECRET_NAME", "openai-model-gateway")
				t.Setenv("CODEX_OPENAI_ROUTE_SECRET_KEY", "api-key")
			}
			config, err := loadRouteConfig()
			if err != nil {
				t.Fatalf("loadRouteConfig() error = %v", err)
			}
			ctx := context.Background()
			db, err := store.Open(filepath.Join(t.TempDir(), "dual.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			task, _, err := db.CreateTask(ctx, domain.NewTask("dual-tier-task", "owner/repo", "main", "test dual tier", "dual-tier-key"))
			if err != nil {
				t.Fatal(err)
			}
			server := api.NewServerWithRoutingStateAndRoutes(db, nil, nil, nil, nil, "", config, true)

			wRoutine := httptest.NewRecorder()
			server.ServeHTTP(wRoutine, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/attempts", bytes.NewBufferString(`{"profile":"worker"}`)))
			if wRoutine.Code != http.StatusCreated {
				t.Fatalf("routine start status=%d body=%s", wRoutine.Code, wRoutine.Body.String())
			}
			var rBody struct{ Attempt struct{ ID string } }
			if err := json.Unmarshal(wRoutine.Body.Bytes(), &rBody); err != nil {
				t.Fatal(err)
			}
			rSnap, err := db.GetAttemptRoute(ctx, task.ID, rBody.Attempt.ID)
			if err != nil || rSnap.Mode != "fixed_glm" || rSnap.Model != "glm-5.3-flash" {
				t.Fatalf("routine route=%+v err=%v", rSnap, err)
			}

			wStrong := httptest.NewRecorder()
			taskStrong, _, err := db.CreateTask(ctx, domain.NewTask("dual-tier-strong-task", "owner/repo", "main", "test dual tier strong", "dual-tier-strong-key"))
			if err != nil {
				t.Fatal(err)
			}
			server.ServeHTTP(wStrong, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskStrong.ID+"/attempts", bytes.NewBufferString(`{"profile":"worker-strong"}`)))
			if wStrong.Code != http.StatusCreated {
				t.Fatalf("strong start status=%d body=%s", wStrong.Code, wStrong.Body.String())
			}
			var sBody struct{ Attempt struct{ ID string } }
			if err := json.Unmarshal(wStrong.Body.Bytes(), &sBody); err != nil {
				t.Fatal(err)
			}
			sSnap, err := db.GetAttemptRoute(ctx, taskStrong.ID, sBody.Attempt.ID)
			if err != nil || sSnap.Mode != tc.wantMode || sSnap.Model != tc.wantModel || sSnap.ReasoningEffort != tc.wantEffort || sSnap.Provider != tc.wantProv || sSnap.WireAPI != tc.wantWire {
				t.Fatalf("strong route=%+v err=%v; want mode=%q model=%q effort=%q", sSnap, err, tc.wantMode, tc.wantModel, tc.wantEffort)
			}
		})
	}

	fixedWorkerEnvironment(t)
	t.Setenv("CODEX_CONTROLLER_STRONG_WORKER_MODEL", "unsupported-model")
	if _, err := loadRouteConfig(); err == nil {
		t.Fatal("accepted unsupported CODEX_CONTROLLER_STRONG_WORKER_MODEL")
	}
}
