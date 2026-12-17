package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
)

func TestProductionCancellationNeverFallsBackToDirectStore(t *testing.T) {
	t.Parallel()
	base := newTestServer(t)
	id := createTestTask(t, base)
	server := NewServerWithRoutingStateAndRoutes(base.store, nil, nil, nil, nil, "", modelrouter.RouteConfig{}, true)
	for _, suffix := range []string{"cancel", "cancellations"} {
		w := httptest.NewRecorder()
		server.ServeHTTP(w, httptest.NewRequest("POST", "/v1/tasks/"+id+"/"+suffix, strings.NewReader(`{"expected_attempt_id":"old-attempt","idempotency_key":"retry-one"}`)))
		if w.Code != 503 {
			t.Errorf("%s returned %d: missing cancellation coordinator must fail closed", suffix, w.Code)
		}
	}
}
