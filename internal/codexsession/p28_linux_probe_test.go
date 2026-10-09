package codexsession

// P28-T2 residual Linux feasibility regressions: child reaping on Close,
// Close idempotence, App Server home validation, and identity-claim edges
// (legacy user_id fallback, padded-claim rejection) not covered by the
// existing process/auth_identity tests.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// p28BlockChildMain parks a helper child that ignores stdin EOF so the
// parent can exercise the Close-timeout kill path.
func p28BlockChildMain() bool {
	if os.Getenv("CODEX_SESSION_P28_BLOCK") != "1" {
		return false
	}
	time.Sleep(60 * time.Second)
	return true
}

func startP28BlockChild(t *testing.T, pattern string) *AppServerProcess {
	t.Helper()
	ctx := context.Background()
	env := []string{"CODEX_SESSION_P28_BLOCK=1"}
	process, err := startAppServerCommand(ctx, os.Args[0], []string{"-test.run=^" + pattern + "$"}, env)
	if err != nil {
		t.Fatal(err)
	}
	return process
}

func TestP28CloseKillsUnresponsiveChildOnContextTimeout(t *testing.T) {
	if p28BlockChildMain() {
		return
	}
	process := startP28BlockChild(t, "TestP28CloseKillsUnresponsiveChildOnContextTimeout")
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := process.Close(closeCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close() = %v; want context.DeadlineExceeded", err)
	}
	select {
	case <-process.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("unresponsive child was not reaped after Close timeout")
	}
	// Wait returned (ProcessState is set) and Done is closed, so the
	// killed child was reaped; its exit status is "signal: killed".
	if state := process.cmd.ProcessState; state == nil {
		t.Fatal("child wait never returned; the killed child was not reaped")
	}
}

func TestP28CloseIsIdempotentAndFreezesTheFirstError(t *testing.T) {
	if p28BlockChildMain() {
		return
	}
	process := startP28BlockChild(t, "TestP28CloseIsIdempotentAndFreezesTheFirstError")
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first := process.Close(closeCtx)
	if !errors.Is(first, context.DeadlineExceeded) {
		t.Fatalf("first Close() = %v; want context.DeadlineExceeded", first)
	}
	// A second Close with a fresh context must return the frozen first
	// error, not hang or reap a different outcome.
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer secondCancel()
	if second := process.Close(secondCtx); !errors.Is(second, context.DeadlineExceeded) {
		t.Fatalf("second Close() = %v; want the frozen first error", second)
	}
}

func TestP28StartAppServerRejectsMissingHome(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "no-such-home")
	if _, err := StartAppServerProcess(ctx, os.Args[0], missing); err == nil {
		t.Fatal("StartAppServerProcess() accepted a missing CODEX_HOME")
	}
}

func p28LegacyClaimsFixture(t *testing.T, accountID, userID string, useLegacyUser bool) []byte {
	t.Helper()
	auth := map[string]string{"chatgpt_account_id": accountID}
	if useLegacyUser {
		auth["user_id"] = userID
	} else {
		auth["chatgpt_user_id"] = userID
	}
	payload, err := json.Marshal(map[string]any{"https://api.openai.com/auth": auth})
	if err != nil {
		t.Fatal(err)
	}
	jwt := "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".fixture-signature"
	document, err := json.Marshal(map[string]any{"tokens": map[string]string{"id_token": jwt}})
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func TestP28AuthIdentityAcceptsLegacyUserIDFallback(t *testing.T) {
	expected := p28LegacyClaimsFixture(t, "workspace-a", "user-a", true)
	matching := p28LegacyClaimsFixture(t, "workspace-a", "user-a", true)
	different := p28LegacyClaimsFixture(t, "workspace-a", "user-b", true)
	if got, err := CodexAuthIdentityMatches(expected, matching); err != nil || !got {
		t.Fatalf("CodexAuthIdentityMatches(legacy fallback) = %v, %v; want true, nil", got, err)
	}
	if got, err := CodexAuthIdentityMatches(expected, different); err != nil || got {
		t.Fatalf("CodexAuthIdentityMatches(legacy mismatch) = %v, %v; want false, nil", got, err)
	}
}

func TestP28AuthIdentityRejectsPaddedClaims(t *testing.T) {
	baseline := identityFixture(t, "workspace-a", "user-a")
	padded := identityFixture(t, " workspace-a ", "user-a")
	if _, err := CodexAuthIdentityMatches(baseline, padded); err == nil {
		t.Fatal("CodexAuthIdentityMatches() accepted a padded workspace claim")
	}
	paddedUser := identityFixture(t, "workspace-a", "user-a ")
	if _, err := CodexAuthIdentityMatches(baseline, paddedUser); err == nil {
		t.Fatal("CodexAuthIdentityMatches() accepted a padded user claim")
	}
}
