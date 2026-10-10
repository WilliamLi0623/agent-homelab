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

// Review finding 04-02: the installer appended the generation key to the
// inherited root authorization and the observer counted only that key, so a
// second key (or authorized_keys2, AuthorizedKeysCommand, a trusted user CA)
// inherited from the template kept root access. The tests below model the
// effective sshd authorization sources, not file contents alone.

// effectiveSSHDShim prints what `sshd -T` prints for the authorization
// directives, derived from the installed drop-in like sshd's first-wins
// configuration, or the stock defaults when the drop-in does not set them.
const effectiveSSHDShim = `case "$*" in
*-t*) exit 0;;
*-T*)
  printf 'passwordauthentication no\nkbdinteractiveauthentication no\npubkeyauthentication yes\nhostkey @HOSTKEY@\n'
  akf='.ssh/authorized_keys .ssh/authorized_keys2'; akc=none; tuc=none
  while read -r k v; do
    case "$k" in
    AuthorizedKeysFile) akf=$v;;
    AuthorizedKeysCommand) akc=$v;;
    TrustedUserCAKeys) tuc=$v;;
    esac
  done < @DROPIN@
@OVERRIDE@  printf 'authorizedkeysfile %s\nauthorizedkeyscommand %s\ntrustedusercakeys %s\n' "$akf" "$akc" "$tuc";;
*) exit 74;;
esac
`

type guestIdentityInstallRun struct {
	output  string
	err     error
	markers [6]string
	paths   map[string]string
	shimDir string
	key     string
	env     []string
}

// runGuestIdentityInstaller executes the production installer script in the
// fixture. seed may prepare inherited state; override is shell run inside the
// sshd -T shim before it prints (to model sources the drop-in cannot win over).
func runGuestIdentityInstaller(t *testing.T, seed func(paths map[string]string), override string) guestIdentityInstallRun {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("safe command execution fixture requires Linux shell semantics")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("safe command execution fixture requires sh")
	}
	binding := store.SessionRuntimeBinding{ID: "binding-fixture", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-a", VMID: 4002}
	key := publicMaterialFixture(t)
	markers, command, err := makeBootstrapGuestIdentityCommand(binding, key)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	paths := makeGuestIdentityFixturePaths(t, root)
	if seed != nil {
		seed(paths)
	}
	script := rewriteGuestIdentityFixturePaths(t, decodeGuestIdentityScript(t, command), paths)
	shimDir := filepath.Join(root, "bin")
	if err := os.Mkdir(shimDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeGuestIdentityShim(t, shimDir, "id", "printf '0\\n'\n")
	writeGuestIdentityShim(t, shimDir, "uname", "printf 'Linux\\n'\n")
	writeGuestIdentityShim(t, shimDir, "hostname", "printf '%s\\n' '"+sessionHostname(binding.SessionID, binding.EpochID, binding.Generation)+"'\n")
	writeGuestIdentityShim(t, shimDir, "findmnt", "printf '/\\n'\n")
	writeGuestIdentityShim(t, shimDir, "stat", "if [ \"$1\" = -c ] && [ \"$2\" = %u ]; then printf '0\\n'; elif [ \"$1\" = -c ] && [ \"$2\" = '%u %h' ]; then links=$(/usr/bin/stat -c %h -- \"$4\") || exit 1; printf '0 %s\\n' \"$links\"; else exec /usr/bin/stat \"$@\"; fi\n")
	hostKey := publicMaterialFixture(t)
	writeGuestIdentityShim(t, shimDir, "ssh-keygen", "#!/bin/sh\nif [ \"$1\" = -y ]; then printf '%s\\n' '"+hostKey+"'; exit 0; fi\n[ \"$1\" = -q ] || exit 71\nshift 5\n[ \"$1\" = -f ] || exit 72\nkey=$2\n[ ! -e \"$key\" ] && [ ! -e \"$key.pub\" ] || exit 73\nprintf 'fixture-private\\n' > \"$key\"\nprintf '%s\\n' '"+hostKey+"' > \"$key.pub\"\n")
	sshd := strings.NewReplacer("@HOSTKEY@", paths[bootstrapGuestIdentityHostKeyPath], "@DROPIN@", paths[bootstrapGuestIdentityDropinPath], "@OVERRIDE@", override).Replace(effectiveSSHDShim)
	writeGuestIdentityShim(t, shimDir, "sshd", sshd)
	writeGuestIdentityShim(t, shimDir, "systemctl", "exit 0\n")
	env := []string{"PATH=" + shimDir + ":/usr/bin:/bin", "LANG=C"}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = env
	output, runErr := cmd.CombinedOutput()
	return guestIdentityInstallRun{output: string(output), err: runErr, markers: markers, paths: paths, shimDir: shimDir, key: key, env: env}
}

func (r guestIdentityInstallRun) completed() bool {
	return r.err == nil && strings.Contains(r.output, r.markers[5])
}

// effectiveRootKeys resolves, from the shim's `sshd -T`, every authorization
// source sshd would consult for root and returns the keys they hold. It
// reports a non-"none" command or CA as an error string.
func (r guestIdentityInstallRun) effectiveRootKeys(t *testing.T) (keys []string, other string) {
	t.Helper()
	out, err := exec.Command("sh", filepath.Join(r.shimDir, "sshd"), "-T").Output()
	if err != nil {
		t.Fatalf("sshd -T shim: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "authorizedkeyscommand", "trustedusercakeys":
			if fields[1] != "none" {
				other += line + ";"
			}
		case "authorizedkeysfile":
			for _, file := range fields[1:] {
				if !filepath.IsAbs(file) {
					file = filepath.Join(r.paths["/root"], file)
				}
				data, err := os.ReadFile(file)
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range strings.Split(string(data), "\n") {
					if strings.TrimSpace(entry) != "" {
						keys = append(keys, entry)
					}
				}
			}
		}
	}
	return keys, other
}

func TestBootstrapGuestIdentityInstallLeavesOnlyTheGenerationKeyAuthorizingRoot(t *testing.T) {
	inherited := publicMaterialFixture(t)
	run := runGuestIdentityInstaller(t, func(paths map[string]string) {
		if err := os.WriteFile(paths[bootstrapGuestIdentityAuthorizedKeysPath], []byte(inherited+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(filepath.Dir(paths[bootstrapGuestIdentityAuthorizedKeysPath]), "authorized_keys2")
		if err := os.WriteFile(legacy, []byte(inherited+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}, "")
	if !run.completed() {
		t.Fatalf("installer did not complete: %v; output=%q", run.err, run.output)
	}
	keys, other := run.effectiveRootKeys(t)
	if other != "" {
		t.Fatalf("an additional effective authorization source remains: %s", other)
	}
	if len(keys) != 1 || keys[0] != run.key {
		t.Fatalf("effective root authorizations = %d entries; want exactly the generation key (inherited key still authorizes root: %t)", len(keys), strings.Contains(strings.Join(keys, "\n"), inherited))
	}
	got, err := os.ReadFile(run.paths[bootstrapGuestIdentityAuthorizedKeysFile])
	if err != nil || string(got) != run.key+"\n" {
		t.Fatalf("dedicated authorization file = %q, err=%v; want only the generation key", got, err)
	}
	if info, err := os.Lstat(run.paths[bootstrapGuestIdentityAuthorizedKeysFile]); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("dedicated authorization file = %v, err=%v; want mode 0600", info, err)
	}
	dropin, err := os.ReadFile(run.paths[bootstrapGuestIdentityDropinPath])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AuthorizedKeysFile " + run.paths[bootstrapGuestIdentityAuthorizedKeysFile], "AuthorizedKeysCommand none", "TrustedUserCAKeys none"} {
		if !strings.Contains(string(dropin), want+"\n") {
			t.Errorf("sshd drop-in lacks %q: %q", want, dropin)
		}
	}
	// The inherited file is preserved, as before; it is simply no longer a
	// source sshd consults.
	if got, err := os.ReadFile(run.paths[bootstrapGuestIdentityAuthorizedKeysPath]); err != nil || string(got) != inherited+"\n"+run.key+"\n" {
		t.Fatalf("root authorized_keys = %q, err=%v", got, err)
	}
}

func TestBootstrapGuestIdentityInstallFailsClosedWhenAnotherAuthorizationSourceIsEffective(t *testing.T) {
	for name, override := range map[string]string{
		"inherited authorized_keys files still effective": "  akf='.ssh/authorized_keys .ssh/authorized_keys2'\n",
		"authorized keys command":                         "  akc=/usr/local/bin/lookup-keys\n",
		"trusted user CA":                                 "  tuc=/etc/ssh/ca.pub\n",
	} {
		t.Run(name, func(t *testing.T) {
			run := runGuestIdentityInstaller(t, nil, override)
			if run.completed() {
				t.Fatalf("installer completed although another root authorization source is effective: %q", run.output)
			}
			if run.err == nil {
				t.Fatalf("installer exited successfully without completion marker: %q", run.output)
			}
			// The refusal must come from the effective-configuration readback,
			// after the drop-in was written, and before the binding marker.
			if _, err := os.Stat(run.paths[bootstrapGuestIdentityDropinPath]); err != nil {
				t.Fatalf("installer stopped before the effective sshd readback: %v", err)
			}
			if _, err := os.Stat(run.paths[bootstrapGuestIdentityMarkerPath]); !os.IsNotExist(err) {
				t.Fatalf("binding marker written despite the refusal: %v", err)
			}
		})
	}
}

func TestBootstrapGuestIdentityInstallRefusesExistingDedicatedAuthorizationFile(t *testing.T) {
	inherited := publicMaterialFixture(t)
	run := runGuestIdentityInstaller(t, func(paths map[string]string) {
		if err := os.WriteFile(paths[bootstrapGuestIdentityAuthorizedKeysFile], []byte(inherited+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}, "")
	if run.completed() || run.err == nil {
		t.Fatalf("installer reused a pre-existing dedicated authorization file: %q", run.output)
	}
	if got, err := os.ReadFile(run.paths[bootstrapGuestIdentityAuthorizedKeysFile]); err != nil || string(got) != inherited+"\n" {
		t.Fatalf("pre-existing dedicated authorization file changed: %q, err=%v", got, err)
	}
	if _, err := os.Stat(run.paths[bootstrapGuestIdentityHostKeyPath]); !os.IsNotExist(err) {
		t.Fatalf("host key was generated before the refusal: %v", err)
	}
}

// sshdAuthorizationOutput is the effective authorization part of the
// observer's sshd -T output with the production paths the parser pins.
func sshdAuthorizationOutput(file, command, ca string) string {
	var out []string
	if file != "" {
		out = append(out, "authorizedkeysfile "+file)
	}
	if command != "" {
		out = append(out, "authorizedkeyscommand "+command)
	}
	if ca != "" {
		out = append(out, "trustedusercakeys "+ca)
	}
	return strings.Join(out, "\n")
}

func TestGuestIdentityObserverRequiresDedicatedAuthorizationAsTheOnlyEffectiveSource(t *testing.T) {
	good := installedGuestSSHDOutput(nil)
	inherited := publicMaterialFixture(t)
	for _, tc := range []struct {
		name      string
		sshd      string
		dedicated func(key string) string
		accept    bool
	}{
		{name: "only generation key effective", sshd: good, dedicated: func(key string) string { return key + "\n" }, accept: true},
		{name: "dedicated file also holds an inherited key", sshd: good, dedicated: func(key string) string { return inherited + "\n" + key + "\n" }},
		{name: "dedicated file lacks the generation key", sshd: good, dedicated: func(string) string { return inherited + "\n" }},
		{name: "default authorized_keys files effective", sshd: guestSSHDBaseOutput() + "\n" + sshdAuthorizationOutput(".ssh/authorized_keys .ssh/authorized_keys2", "none", "none"), dedicated: func(key string) string { return key + "\n" }},
		{name: "another key file effective", sshd: guestSSHDBaseOutput() + "\n" + sshdAuthorizationOutput(bootstrapGuestIdentityAuthorizedKeysFile+" /root/.ssh/authorized_keys", "none", "none"), dedicated: func(key string) string { return key + "\n" }},
		{name: "authorized keys command effective", sshd: guestSSHDBaseOutput() + "\n" + sshdAuthorizationOutput(bootstrapGuestIdentityAuthorizedKeysFile, "/usr/local/bin/lookup-keys", "none"), dedicated: func(key string) string { return key + "\n" }},
		{name: "trusted user CA effective", sshd: guestSSHDBaseOutput() + "\n" + sshdAuthorizationOutput(bootstrapGuestIdentityAuthorizedKeysFile, "none", "/etc/ssh/ca.pub"), dedicated: func(key string) string { return key + "\n" }},
		{name: "authorization directives not reported", sshd: guestSSHDBaseOutput(), dedicated: func(key string) string { return key + "\n" }},
		{name: "authorized keys command not reported", sshd: guestSSHDBaseOutput() + "\n" + sshdAuthorizationOutput(bootstrapGuestIdentityAuthorizedKeysFile, "", "none"), dedicated: func(key string) string { return key + "\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuestIdentityObserverFixture(t, func(map[string]string) string { return tc.sshd })
			if err := os.WriteFile(f.paths[bootstrapGuestIdentityAuthorizedKeysFile], []byte(tc.dedicated(f.key)), 0600); err != nil {
				t.Fatal(err)
			}
			output, err := f.run(t)
			if err != nil {
				if tc.accept {
					t.Fatalf("observer fixture failed: %v; output=%q", err, output)
				}
				return
			}
			parser := f.parser()
			_, complete, parseErr := parser.consume([]byte(output))
			if tc.accept && (parseErr != nil || !complete) {
				t.Fatalf("observer rejected the exact installed state: state=%d err=%v", parser.state, parseErr)
			}
			if !tc.accept && parseErr == nil && complete {
				t.Fatalf("observer accepted an installed state in which root authorization is not exactly the generation key: %q", output)
			}
		})
	}
}
