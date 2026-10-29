//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

// A caller implements context.Context without knowing any private key type.
type x5SuppliedContext struct {
	context.Context
	proof any
}

func (c x5SuppliedContext) Value(any) any { return c.proof }

func TestX5ForgedContextRealRunner(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	for _, action := range []string{"start", "collect"} {
		t.Run(action, func(t *testing.T) {
			f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
			f.prepare(f.create(1), 1)
			ssh := x5Production(t, f)
			before := w9Read(t, f.cfg.StatePath)
			if action == "start" {
				r := f.req
				r.CardID, r.IdempotencyKey = "uncreated", "uncreated:attempt:1:start"
				for _, proof := range []any{r, opsmcp.RunIdentity(r), f.server} {
					if _, err := f.server.StartRun(x5SuppliedContext{context.Background(), proof}, r); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
						t.Fatalf("forged request bypassed server creation check: %v", err)
					}
				}
				_, err := ssh.StartRun(x5SuppliedContext{context.Background(), r}, r)
				if !errors.Is(err, opsmcp.ErrUnsupportedRunContract) {
					t.Errorf("forged creation accepted: %v", err)
				}
			} else {
				f.call("start_run", w9StartArgs(f.req), "")
				before = w9Read(t, f.cfg.StatePath)
				rec, err := f.server.GetRun(context.Background(), opsmcp.RunIdentity(f.req))
				if err != nil {
					t.Fatal(err)
				}
				_, err = ssh.CollectCustody(x5SuppliedContext{context.Background(), rec.RunID}, f.req, rec)
				if !errors.Is(err, opsmcp.ErrUnsupportedRunContract) {
					t.Errorf("forged retention accepted: %v", err)
				}
			}
			if calls := x5Count(t, f, action); calls != 0 {
				t.Errorf("unjournaled native %s submissions = %d, want 0", action, calls)
			}
			if !bytes.Equal(before, w9Read(t, f.cfg.StatePath)) {
				t.Fatal("direct call changed journal")
			}
		})
	}
}
