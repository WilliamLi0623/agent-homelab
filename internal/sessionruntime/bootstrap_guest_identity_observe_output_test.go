package sessionruntime

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

type guestIdentityObserverFixture struct {
	script   string
	env      []string
	markers  [10]string
	expected []byte
	binding  store.SessionRuntimeBinding
	key      string
	paths    map[string]string
	shimDir  string
}

// newGuestIdentityObserverFixture runs the production observer script against
// a synthetic guest tree whose tools print what the real tools print,
// including the trailing newline of ssh-keygen -y.
func newGuestIdentityObserverFixture(t *testing.T, sshdOutput func(paths map[string]string) string) guestIdentityObserverFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("observer execution fixture requires Linux shell semantics")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("observer execution fixture requires bash")
	}
	binding := store.SessionRuntimeBinding{ID: "binding-fixture", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-a", VMID: 4002}
	key := publicMaterialFixture(t)
	hostKey := publicMaterialFixture(t)
	markers, command, expected, err := makeBootstrapGuestIdentityObserveCommand(binding, key)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	paths := makeGuestIdentityFixturePaths(t, root)
	script := rewriteGuestIdentityFixturePaths(t, decodeGuestIdentityScript(t, command), paths)
	for production, fixture := range map[string]string{
		bootstrapGuestIdentityMarkerPath:         string(expected),
		bootstrapGuestIdentityHostPublicKeyPath:  hostKey + "\n",
		bootstrapGuestIdentityAuthorizedKeysPath: "existing-key-line\n" + key + "\n",
		bootstrapGuestIdentityAuthorizedKeysFile: key + "\n",
	} {
		if err := os.WriteFile(paths[production], []byte(fixture), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(paths[bootstrapGuestIdentityHostKeyPath], []byte("fixture-private\n"), 0600); err != nil {
		t.Fatal(err)
	}
	shimDir := filepath.Join(root, "bin")
	if err := os.Mkdir(shimDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeGuestIdentityShim(t, shimDir, "id", "printf '0\\n'\n")
	writeGuestIdentityShim(t, shimDir, "uname", "printf 'Linux\\n'\n")
	writeGuestIdentityShim(t, shimDir, "hostname", "printf '%s\\n' '"+sessionHostname(binding.SessionID, binding.EpochID, binding.Generation)+"'\n")
	writeGuestIdentityShim(t, shimDir, "ssh-keygen", "printf '%s\\n' '"+hostKey+"'\n")
	writeGuestIdentityShim(t, shimDir, "sshd", "case \"$*\" in *-t*) exit 0;; *-T*) cat <<'SSHD_EOF'\n"+sshdOutput(paths)+"\nSSHD_EOF\n;; *) exit 74;; esac\n")
	return guestIdentityObserverFixture{
		script: script, env: []string{"PATH=" + shimDir + ":/usr/bin:/bin", "LANG=C"},
		markers: markers, expected: expected, binding: binding, key: key, paths: paths, shimDir: shimDir,
	}
}

func (f guestIdentityObserverFixture) run(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", f.script)
	cmd.Env = f.env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func (f guestIdentityObserverFixture) parser() *bootstrapGuestIdentityObserveOutputParser {
	return &bootstrapGuestIdentityObserveOutputParser{
		markers: f.markers, expectedHost: sessionHostname(f.binding.SessionID, f.binding.EpochID, f.binding.Generation),
		clientPublicKey: f.key, expectedMarker: f.expected, binding: f.binding,
	}
}

// guestSSHDBaseOutput is the effective sshd configuration of an installed
// guest, with the production host key path the parser pins, before the
// authorization directives.
func guestSSHDBaseOutput() string {
	return "passwordauthentication no\nkbdinteractiveauthentication no\npubkeyauthentication yes\nhostkey " + bootstrapGuestIdentityHostKeyPath
}

// installedGuestSSHDOutput adds the dedicated authorization file as the only
// effective root authorization source.
func installedGuestSSHDOutput(map[string]string) string {
	return guestSSHDBaseOutput() + "\nauthorizedkeysfile " + bootstrapGuestIdentityAuthorizedKeysFile + "\nauthorizedkeyscommand none\ntrustedusercakeys none"
}

// Review finding 04-04: capture_bounded preserves the command's trailing
// newline and the observer printed a second one, so every real ssh-keygen -y
// output produced a blank line the strict parser rejected at state 11.
func TestGuestIdentityObserverScriptOutputIsAcceptedByProductionParser(t *testing.T) {
	f := newGuestIdentityObserverFixture(t, installedGuestSSHDOutput)
	output, err := f.run(t)
	if err != nil {
		t.Fatalf("observer fixture failed: %v; output=%q", err, output)
	}
	for _, terminal := range []string{"\n", "\r\r\n"} {
		parser := f.parser()
		if _, complete, err := parser.consume([]byte(strings.ReplaceAll(output, "\n", terminal))); err != nil || !complete {
			t.Fatalf("production parser rejected real observer output (line ending %q): state=%d complete=%v err=%v; output=%q", terminal, parser.state, complete, err, output)
		}
	}
}

func TestGuestIdentityObserverScriptRejectsOversizedCommandOutput(t *testing.T) {
	f := newGuestIdentityObserverFixture(t, installedGuestSSHDOutput)
	writeGuestIdentityShim(t, f.shimDir, "ssh-keygen", "head -c 5000 /dev/zero | tr '\\0' 'A'; printf '\\n'\n")
	output, err := f.run(t)
	if err == nil || strings.Contains(output, f.markers[9]) {
		t.Fatalf("observer accepted an oversized ssh-keygen output: err=%v output length=%d", err, len(output))
	}
}
