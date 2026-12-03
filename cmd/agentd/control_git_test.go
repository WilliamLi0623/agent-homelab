//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func controlGit(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=Synthetic Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Synthetic Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	cmd.Stdin = strings.NewReader(input)
	out, e := cmd.Output()
	if e != nil {
		t.Fatal("synthetic Git fixture failed")
	}
	return strings.TrimSpace(string(out))
}
func controlObjects(t *testing.T, work string, formats ...string) (string, string) {
	t.Helper()
	if e := os.Mkdir(work, 0700); e != nil {
		t.Fatal(e)
	}
	format := "sha1"
	if len(formats) > 0 {
		format = formats[0]
	}
	controlGit(t, work, "", "init", "--template=", "--object-format="+format, ".")
	blob := controlGit(t, work, "base\n", "hash-object", "-w", "--stdin")
	tree := controlGit(t, work, "100644 blob "+blob+"\tmarker.txt\n", "mktree")
	base := controlGit(t, work, "base\n", "commit-tree", tree)
	blob = controlGit(t, work, "result\n", "hash-object", "-w", "--stdin")
	tree = controlGit(t, work, "100644 blob "+blob+"\tmarker.txt\n", "mktree")
	result := controlGit(t, work, "result\n", "commit-tree", tree, "-p", base)
	controlGit(t, work, "", "update-ref", "refs/heads/main", result)
	controlGit(t, work, "", "symbolic-ref", "HEAD", "refs/heads/main")
	return base, result
}
func (f *controlFixture) rebind(t *testing.T) {
	t.Helper()
	_ = f.server.Close()
	digest, e := f.request.Spec.Digest()
	if e != nil {
		t.Fatal(e)
	}
	f.cfg.identity.SpecSHA256 = digest
	f.request.Binding.SpecSHA256 = digest
	f.cfg.verifier, e = f.signer.Verifier(f.cfg.identity)
	if e != nil {
		t.Fatal(e)
	}
	f.server, e = newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = f.server.Close() })
}

func TestControlSealColdRestartServesFixedBundle(t *testing.T) {
	f := newControlFixture(t)
	base, result := controlObjects(t, f.cfg.workspace)
	f.cfg.gitBinary = "/usr/bin/git"
	f.request.Spec.BaseCommit = base
	f.backend.commit = result
	f.rebind(t)
	if r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil)); r.State != wp.Succeeded {
		t.Fatal("initial fixture failed")
	}
	seal := wp.SealRequest{Version: 1, Binding: f.request.Binding, Revision: 1, OperationID: "seal-one", TurnID: f.request.OperationID}
	w := f.call(t, "POST", "/v1/seal", seal, nil)
	var sealed wp.SealedResult
	if w.Code != 200 || wp.DecodeCanonical(w.Body.Bytes(), &sealed) != nil || sealed.ValidateFor(f.request.Spec, seal) != nil {
		t.Fatal("valid fixture did not seal")
	}
	bytes := f.call(t, "GET", "/v1/bundle/"+sealed.Artifact.SHA256, nil, nil)
	if bytes.Code != 200 || wp.Hash(bytes.Body.Bytes()) != sealed.Artifact.SHA256 {
		t.Fatal("sealed bytes invalid")
	}
	controlGit(t, f.cfg.workspace, "", "update-ref", "refs/heads/main", base)
	_ = f.server.Close()
	reopened, e := newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	f.server = reopened
	metadata := f.call(t, "GET", "/v1/seals/seal-one", nil, nil)
	if metadata.Body.String() != w.Body.String() {
		t.Fatal("restart changed sealed descriptor")
	}
	again := f.call(t, "GET", "/v1/bundle/"+sealed.Artifact.SHA256, nil, nil)
	if again.Code != 200 || again.Body.String() != bytes.Body.String() {
		t.Fatal("restart or workspace movement changed bundle")
	}
	if ranged := f.call(t, "GET", "/v1/bundle/"+sealed.Artifact.SHA256, nil, func(r *http.Request) { r.Header.Set("Range", "bytes=0-1") }); ranged.Code != 416 {
		t.Fatal("unapproved range request accepted")
	}
	r := httptest.NewRequest("GET", "/v1/bundle/"+sealed.Artifact.SHA256, nil)
	_ = f.signer.AuthorizeRequest(r, f.cfg.identity)
	r.Header.Set(headerPodUID, f.cfg.podUID)
	r.Header.Set(headerJobUID, f.request.Binding.JobUID)
	writer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	f.server.ServeHTTP(writer, r)
	if !writer.finite || !writer.reset {
		t.Fatal("bundle transfer did not install and clear a write deadline")
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	finite, reset bool
}

func (w *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	if deadline.IsZero() {
		w.reset = true
	} else if deadline.After(time.Now()) && deadline.Before(time.Now().Add(31*time.Second)) {
		w.finite = true
	}
	return nil
}

func TestProductionLoginDeferredAndKeyOnlyOnStdin(t *testing.T) {
	f := newControlFixture(t)
	source := filepath.Join(t.TempDir(), "source")
	_, tip := controlObjects(t, source)
	policy := repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateControlDir(t), Repositories: map[string]repositorysource.Source{"example/project": {Transport: "file", Location: source, AllowFile: true}}}
	resolver, e := repositorysource.New(policy)
	if e != nil {
		t.Fatal(e)
	}
	pin, e := resolver.Resolve(context.Background(), "example/project", "main")
	if e != nil {
		t.Fatal(e)
	}
	if pin.CommitSHA != tip {
		t.Fatal("source fixture mismatch")
	}
	f.request.Spec.BaseCommit = pin.CommitSHA
	f.request.Spec.RepositoryIdentity = pin.RepositoryIdentity
	home := filepath.Join(t.TempDir(), f.request.Binding.AttemptID)
	binary := filepath.Join(t.TempDir(), "synthetic-codex")
	script := `#!/bin/sh
if [ -n "${CODEX_API_KEY:-}" ] || [ -n "${OPENAI_API_KEY:-}" ] || [ -n "${PVE_SECRET_MARKER:-}" ]; then exit 7; fi
case "$1" in
login)
 printf 'login\n' >> "$CODEX_HOME/calls"
 printf '%s\n' "$@" > "$CODEX_HOME/login-args"
 sha256sum > "$CODEX_HOME/login-stdin-hash"
 printf 'synthetic-provider-secret\n'
 printf 'synthetic-provider-secret\n' >&2
 ;;
app-server)
 printf 'app-server\n' >> "$CODEX_HOME/calls"
 exit 1
 ;;
*) exit 8;;
esac
`
	if e = os.WriteFile(binary, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	const key = "synthetic-test-provider-key"
	env := []string{"CODEX_HOME=" + home, "CODEX_ATTEMPT_ID=" + f.request.Binding.AttemptID, "CODEX_WORKSPACE=" + f.cfg.workspace, "CODEX_MODEL=synthetic-model", "CODEX_WIRE_API=responses", "CODEX_OPENAI_BASE_URL=https://example.invalid/v1", "CODEX_API_KEY=" + key, "PVE_SECRET_MARKER=must-not-inherit"}
	f.cfg.factory = productionFactory(binary, env, policy)
	f.rebind(t)
	if _, e = os.Stat(home); !os.IsNotExist(e) {
		t.Fatal("idle startup created Codex config or credentials")
	}
	refused := f.call(t, "POST", "/v1/start", f.request, func(r *http.Request) { r.Header.Del("X-Homelab-Worker-Authorization") })
	if refused.Code != 401 {
		t.Fatal("unauthenticated start accepted")
	}
	if _, e = os.Stat(home); !os.IsNotExist(e) {
		t.Fatal("unauthorized start performed login")
	}
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	if r.State != wp.Unknown {
		t.Fatal("synthetic model transport loss must be UNKNOWN")
	}
	calls, e := os.ReadFile(filepath.Join(home, "calls"))
	if e != nil || string(calls) != "login\napp-server\n" {
		t.Fatal("deferred login/app-server order invalid")
	}
	args, e := os.ReadFile(filepath.Join(home, "login-args"))
	if e != nil || string(args) != "login\n--with-api-key\n" || strings.Contains(string(args), key) {
		t.Fatal("provider key reached argv")
	}
	hash, e := os.ReadFile(filepath.Join(home, "login-stdin-hash"))
	if e != nil || !strings.HasPrefix(string(hash), wp.Hash([]byte(key+"\n"))) {
		t.Fatal("provider key was not supplied through stdin")
	}
	duplicate := f.call(t, "POST", "/v1/start", f.request, nil)
	if strings.Contains(duplicate.Body.String(), key) || strings.Contains(duplicate.Body.String(), "synthetic-provider-secret") {
		t.Fatal("provider diagnostics escaped")
	}
	after, _ := os.ReadFile(filepath.Join(home, "calls"))
	if string(after) != string(calls) {
		t.Fatal("duplicate start repeated login or model setup")
	}
}

func TestProductionLoginFailureIsFixedAndBounded(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "synthetic-codex")
	if e := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'synthetic-secret' >&2\nsleep 10\n"), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	e := loginCodex(ctx, binary, []string{"PATH=/usr/bin:/bin"}, "synthetic-key")
	if e != errControl || time.Since(start) > 3*time.Second {
		t.Fatal("login failure was not bounded and redacted")
	}
}

func TestControlWireResponsesAreCanonical(t *testing.T) {
	f := newControlFixture(t)
	w := f.call(t, "POST", "/v1/start", f.request, nil)
	var r wp.TurnReceipt
	if json.Unmarshal(w.Body.Bytes(), &r) != nil || string(encodeControl(r)) != w.Body.String() {
		t.Fatal("HTTP receipt is not exact canonical JSON")
	}
}

func TestControlledCommitRequiresValidationAndIgnoresCommitFileFallback(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "work")
			base, result := controlObjects(t, work, format)
			controlGit(t, work, "", "checkout", "--detach", result, "--")
			fallback := filepath.Join(t.TempDir(), "untrusted-sha")
			if e := os.WriteFile(fallback, []byte(strings.Repeat("f", len(result))), 0600); e != nil {
				t.Fatal(e)
			}
			env := map[string]string{"CODEX_COMMIT_SHA_FILE": fallback}
			spec := wp.Spec{BaseCommit: base, ObjectFormat: format, ValidationCommand: []string{"/bin/sh", "-c", "printf synthetic-validation-secret >&2; exit 3"}}
			if oid, e := commitControlled(context.Background(), work, "/usr/bin/git", spec, env); e != errValidation || oid != "" {
				t.Fatal("failed validation manufactured successful commit")
			}
			if head := controlGit(t, work, "", "rev-parse", "HEAD"); head != result {
				t.Fatal("failed validation changed HEAD")
			}
			spec.ValidationCommand = []string{"/usr/bin/true"}
			if oid, e := commitControlled(context.Background(), work, "/usr/bin/git", spec, env); e != nil || oid != result {
				t.Fatal("successful validation did not report current verified commit")
			}
		})
	}
}

func TestControlBundleWriteDeadlineStopsSlowLocalReader(t *testing.T) {
	f := newControlFixture(t)
	data := bytes.Repeat([]byte("x"), 8<<20)
	digest := wp.Hash(data)
	if e := os.WriteFile(filepath.Join(f.cfg.root, "bundle-"+digest+".bundle"), data, 0600); e != nil {
		t.Fatal(e)
	}
	f.server.sealed = &wp.SealedResult{Artifact: wp.Artifact{SHA256: digest, Size: int64(len(data))}}
	done := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.server.ServeHTTP(shortDeadlineWriter{w}, r)
		done <- struct{}{}
	}))
	defer server.Close()
	r, e := http.NewRequest("GET", server.URL+"/v1/bundle/"+digest, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.signer.AuthorizeRequest(r, f.cfg.identity); e != nil {
		t.Fatal(e)
	}
	r.Header.Set(headerPodUID, f.cfg.podUID)
	r.Header.Set(headerJobUID, f.request.Binding.JobUID)
	conn, e := net.Dial("tcp", r.URL.Host)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	if e = r.Write(conn); e != nil {
		t.Fatal(e)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("slow local reader retained an unbounded bundle handler")
	}
}

// Shorten the installed production deadline only in the test's real HTTP
// ResponseWriter, so the test exercises socket timeout behavior promptly.
type shortDeadlineWriter struct{ http.ResponseWriter }

func (w shortDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		deadline = time.Now().Add(30 * time.Millisecond)
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}
