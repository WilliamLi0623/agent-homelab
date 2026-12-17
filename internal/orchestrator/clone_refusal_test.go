package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestUnprovenCloneDiagnosticsPreserveReservationAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, code := range []int{301, 302, 307, 308, 500, 502, 503, 504} {
		for _, diagnostic := range []string{"", "CT is locked (disk)", "CT 3000 already exists", "VMID 3000 already exists"} {
			t.Run(fmt.Sprintf("%d/%s", code, diagnostic), func(t *testing.T) {
				db, path, task, attempt := p18Fixture(t)
				var clones, arrivals atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/redirected" {
						arrivals.Add(1)
						w.WriteHeader(403)
						return
					}
					if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/cluster/resources") {
						fmt.Fprint(w, `{"data":[]}`)
						return
					}
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/clone") {
						clones.Add(1)
						w.Header().Set("Location", "/redirected")
						w.WriteHeader(code)
						fmt.Fprint(w, diagnostic)
						return
					}
					w.WriteHeader(500)
				}))
				defer server.Close()
				create := func() error {
					runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()})
					adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1})
					_, err := adapter.Create(context.Background(), ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
					return err
				}
				first := create()
				before, err := db.GetCapacityClaim(context.Background(), task.ID, attempt.ID)
				if first == nil || err != nil || before.VMID != 3000 || before.State != store.CapacityUnknown || clones.Load() != 1 {
					t.Fatalf("unproven clone lost original intent: first=%v claim=%+v err=%v clones=%d", first, before, err, clones.Load())
				}
				db = p18Reopen(t, db, path)
				second := create()
				after, err := db.GetCapacityClaim(context.Background(), task.ID, attempt.ID)
				if second == nil || err != nil || after != before || clones.Load() != 1 || arrivals.Load() != 0 {
					t.Fatalf("reopen replayed clone: second=%v claim=%+v err=%v clones=%d arrivals=%d", second, after, err, clones.Load(), arrivals.Load())
				}
			})
		}
	}
}
