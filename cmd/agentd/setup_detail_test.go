//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func withDetailPeer(r *http.Request) { r.Header.Set(wp.HeaderReceiptDetail, wp.ReceiptDetailVersion) }

func (f *controlFixture) reopen(t *testing.T) {
	t.Helper()
	_ = f.server.Close()
	var e error
	f.server, e = newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = f.server.Close() })
}

func TestSetupFailureCarriesEnumeratedDetailOnlyToCapablePeers(t *testing.T) {
	f := newControlFixture(t)
	diagnostics := &lockedBuffer{}
	f.cfg.diagnostics = diagnostics
	f.cfg.factory = func(context.Context, wp.TurnRequest) (controlBackend, error) {
		f.setups.Add(1)
		return nil, &setupError{detail: "source.budget/tool_unsupported:git"}
	}
	f.reopen(t)
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, withDetailPeer))
	if r.State != wp.Failed || r.ErrorCode != "setup_failed" || r.ErrorDetail != "source.budget/tool_unsupported:git" {
		t.Fatalf("receipt = %+v", r)
	}
	if got := diagnostics.String(); got != "agentd: setup failed revision=1 detail=source.budget/tool_unsupported:git\n" {
		t.Fatalf("stderr line = %q", got)
	}
	// An older Controller (no capability header) must never see the field
	// its strict decoder would reject.
	old := f.call(t, "GET", "/v1/operations/start-one", nil, nil)
	if strings.Contains(old.Body.String(), "error_detail") {
		t.Fatal("detail sent to a peer that did not ask for it")
	}
	if r = receipt(t, old); r.State != wp.Failed || r.ErrorCode != "setup_failed" {
		t.Fatal("old peer lost the failure")
	}
	if r = receipt(t, f.call(t, "GET", "/v1/result", nil, withDetailPeer)); r.ErrorDetail != "source.budget/tool_unsupported:git" {
		t.Fatal("result endpoint lost detail")
	}
	// Duplicate start for the same operation replays the journaled receipt.
	if r = receipt(t, f.call(t, "POST", "/v1/start", f.request, nil)); r.ErrorDetail != "" || r.ErrorCode != "setup_failed" {
		t.Fatal("duplicate start to an old peer leaked or lost data")
	}
	f.reopen(t)
	if r = receipt(t, f.call(t, "GET", "/v1/operations/start-one", nil, withDetailPeer)); r.ErrorDetail != "source.budget/tool_unsupported:git" {
		t.Fatal("restart lost the journaled detail")
	}
	for _, bad := range []string{"0", "2", "1, 1"} {
		w := f.call(t, "GET", "/v1/operations/start-one", nil, func(r *http.Request) { r.Header.Set(wp.HeaderReceiptDetail, bad) })
		if strings.Contains(w.Body.String(), "error_detail") {
			t.Fatalf("unrecognized capability %q accepted", bad)
		}
	}
	if f.setups.Load() != 1 {
		t.Fatal("setup repeated")
	}
}

func TestSetupFailureWithoutClassificationIsInternal(t *testing.T) {
	f := newControlFixture(t)
	diagnostics := &lockedBuffer{}
	f.cfg.diagnostics = diagnostics
	f.cfg.factory = func(context.Context, wp.TurnRequest) (controlBackend, error) {
		return nil, errors.New("synthetic /secret/path https://example.invalid")
	}
	f.reopen(t)
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, withDetailPeer))
	if r.ErrorDetail != wp.InternalSetupDetail {
		t.Fatalf("detail = %q", r.ErrorDetail)
	}
	if strings.Contains(diagnostics.String(), "secret") || strings.Contains(diagnostics.String(), "example.invalid") {
		t.Fatal("free text reached stderr")
	}
}

func TestToolPreflightFailureRefusesTurnsWithTypedReceipt(t *testing.T) {
	f := newControlFixture(t)
	diagnostics := &lockedBuffer{}
	f.cfg.diagnostics = diagnostics
	checks := 0
	f.cfg.toolCheck = func(context.Context) error {
		checks++
		return repositorysource.CheckTools(context.Background(), repositorysource.SourcePolicy{GitBinary: filepath.Join(t.TempDir(), "absent-git")})
	}
	f.reopen(t)
	if checks != 1 || !strings.Contains(diagnostics.String(), "agentd: tool preflight failed detail=tools/tool_unsupported:git\n") {
		t.Fatalf("preflight not reported at start: %d %q", checks, diagnostics.String())
	}
	// Health stays available so the Controller can submit and durably record
	// the refusal; a crash would leave only pod logs, which release destroys.
	if w := f.call(t, "GET", "/v1/healthz", nil, nil); w.Code != 200 {
		t.Fatal("health unavailable after a tool preflight failure")
	}
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, withDetailPeer))
	if r.State != wp.Failed || r.ErrorCode != "setup_failed" || r.ErrorDetail != "tools/tool_unsupported:git" {
		t.Fatalf("receipt = %+v", r)
	}
	if f.setups.Load() != 0 {
		t.Fatal("factory ran although the tools were unsupported")
	}
}

func TestToolPreflightSuccessLeavesTurnsUnchanged(t *testing.T) {
	f := newControlFixture(t)
	f.cfg.toolCheck = func(context.Context) error { return nil }
	f.reopen(t)
	if r := receipt(t, f.call(t, "POST", "/v1/start", f.request, withDetailPeer)); r.State != wp.Succeeded || r.ErrorDetail != "" {
		t.Fatalf("receipt = %+v", r)
	}
}

// End to end through productionFactory with a Git that lacks --attr-source,
// on a tree with .gitattributes: the S9 incident, now classified.
func TestProductionFactoryClassifiesOldGitMidSetup(t *testing.T) {
	f := newControlFixture(t)
	source := filepath.Join(t.TempDir(), "source")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	controlGit(t, source, "", "init", "--template=", ".")
	attrs := controlGit(t, source, "*.sh text eol=lf\n", "hash-object", "-w", "--stdin")
	script := controlGit(t, source, "echo\n", "hash-object", "-w", "--stdin")
	tree := controlGit(t, source, "100644 blob "+attrs+"\t.gitattributes\n100644 blob "+script+"\ta.sh\n", "mktree")
	commit := controlGit(t, source, "fixture\n", "commit-tree", tree)
	controlGit(t, source, "", "update-ref", "refs/heads/main", commit)
	controlGit(t, source, "", "symbolic-ref", "HEAD", "refs/heads/main")
	old := filepath.Join(t.TempDir(), "old-git")
	if e := os.WriteFile(old, []byte("#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --attr-source=*) echo \"unknown option: $a\" >&2; exit 129;; esac; done\nexec /usr/bin/git \"$@\"\n"), 0700); e != nil {
		t.Fatal(e)
	}
	policy := repositorysource.SourcePolicy{GitBinary: old, ScratchRoot: privateControlDir(t), Repositories: map[string]repositorysource.Source{"example/project": {Transport: "file", Location: source, AllowFile: true}}}
	resolver, e := repositorysource.New(repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateControlDir(t), Repositories: policy.Repositories})
	if e != nil {
		t.Fatal(e)
	}
	pin, e := resolver.Resolve(context.Background(), "example/project", "main")
	if e != nil {
		t.Fatal(e)
	}
	f.request.Spec.BaseCommit = pin.CommitSHA
	f.request.Spec.RepositoryIdentity = pin.RepositoryIdentity
	env := []string{"CODEX_HOME=" + filepath.Join(t.TempDir(), "home"), "CODEX_ATTEMPT_ID=" + f.request.Binding.AttemptID, "CODEX_WORKSPACE=" + f.cfg.workspace, "CODEX_MODEL=synthetic-model"}
	diagnostics := &lockedBuffer{}
	f.cfg.diagnostics = diagnostics
	f.cfg.factory = productionFactory(filepath.Join(t.TempDir(), "absent-codex"), env, policy)
	f.rebind(t)
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, withDetailPeer))
	if r.State != wp.Failed || r.ErrorCode != "setup_failed" || r.ErrorDetail != "source.budget/tool_unsupported:git" {
		t.Fatalf("receipt = %+v", r)
	}
	if !strings.HasSuffix(diagnostics.String(), "detail=source.budget/tool_unsupported:git\n") || strings.Contains(diagnostics.String(), "unknown option") {
		t.Fatalf("stderr = %q", diagnostics.String())
	}
}
