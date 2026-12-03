package main

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/agentd"
	"strings"
)

// The legacy session fake is retained for archival-session refusal regressions.
type httpFakeRunner struct {
	calls          []string
	err            error
	block, started chan struct{}
}

func (f *httpFakeRunner) StartNewTurn(context.Context, string) (string, []agentd.Event, error) {
	f.calls = append(f.calls, "start")
	if f.started != nil {
		close(f.started)
		f.started = nil
	}
	if f.block != nil {
		<-f.block
	}
	return "thread-1", []agentd.Event{{Method: "turn/completed"}}, f.err
}
func (f *httpFakeRunner) ResumeThread(context.Context, string) error {
	f.calls = append(f.calls, "resume")
	return f.err
}
func (f *httpFakeRunner) StartTurn(context.Context, string, string) (string, error) {
	f.calls = append(f.calls, "turn")
	return "", f.err
}
func (f *httpFakeRunner) CollectTurnEvents(context.Context) ([]agentd.Event, error) {
	f.calls = append(f.calls, "collect")
	return nil, f.err
}
func (f *httpFakeRunner) callsString() string { return strings.Join(f.calls, ",") }
