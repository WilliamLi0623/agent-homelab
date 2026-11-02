//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

const secretMarker = "synthetic-worker-credential-marker"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fakeSystem struct {
	execenv.NativeSystem
	uid, gid  int
	argv, env []string
	fd        int
}

func (s *fakeSystem) Getresuid() (int, int, int, error) { return s.uid, s.uid, s.uid, nil }
func (s *fakeSystem) Getresgid() (int, int, int, error) { return s.gid, s.gid, s.gid, nil }
func (*fakeSystem) NoNewPrivileges() error              { return nil }
func (*fakeSystem) Capabilities() ([3]uint64, error)    { return [3]uint64{}, nil }
func (s *fakeSystem) Execveat(fd int, argv, env []string) error {
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		panic("unverified exec descriptor")
	}
	s.fd, s.argv, s.env = fd, append([]string(nil), argv...), append([]string(nil), env...)
	return errors.New(secretMarker)
}

func fixture(t *testing.T) (config, dependencies, string, *fakeSystem) {
	t.Helper()
	cfg := productionConfig()
	cfg.ownerUID, cfg.ownerGID = uint32(os.Getuid()), uint32(os.Getgid())
	cfg.runUID, cfg.runGID = os.Getuid(), os.Getgid()
	if cfg.runUID == 0 {
		cfg.runUID, cfg.runGID = 123, 123
	}
	// No real identity or privilege operation is used in this fixture.
	cfg.credentialGID = cfg.ownerGID
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	for _, p := range append(append([]string(nil), cfg.paths...), cfg.lockPath, cfg.binaryPath) {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0755))
	}
	must(t, os.MkdirAll(filepath.Join(dir, cfg.inbox), 0755))
	must(t, os.WriteFile(filepath.Join(dir, cfg.lockPath), nil, 0600))
	system := &fakeSystem{uid: cfg.runUID, gid: cfg.runGID}
	d := productionDependencies()
	d.ids = func() (int, int) { return int(cfg.ownerUID), int(cfg.ownerUID) }
	d.prepare = func() error { return nil }
	d.subreaper = func() error { return nil }
	d.wait = func() (bool, error) { return true, nil }
	d.openRoot = func(uid uint32) (*execenv.Tree, error) {
		f, err := os.Open(dir)
		if err != nil {
			return nil, execenv.ErrFile
		}
		return execenv.NewTree(f, uid)
	}
	d.system = system
	return cfg, d, dir, system
}

func frame(kind string, data []byte) []byte {
	return append([]byte(fmt.Sprintf("HWT1 %s %d\n", kind, len(data))), data...)
}
func call(cfg config, d dependencies, args []string, data []byte) (int, string) {
	var out bytes.Buffer
	code := run(cfg, args, bytes.NewReader(data), &out, d)
	return code, out.String()
}

// Snapshot all names, content, identity and modes. Access times are excluded:
// ordinary read-only reads may update atime on the host filesystem.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	must(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(&out, "%s:%d:%d:%d:%d:%d:%d:%d\n", strings.TrimPrefix(p, dir), st.Mode, st.Uid, st.Gid, st.Nlink, st.Ino, st.Mtim.Sec, st.Mtim.Nsec)
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if os.IsPermission(err) {
				out.WriteString("<unreadable>\n")
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, "%x\n", b)
		}
		return nil
	}))
	return out.String()
}

func keyWire() []byte {
	var b bytes.Buffer
	for _, v := range [][]byte{[]byte("ssh-ed25519"), bytes.Repeat([]byte{17}, 32)} {
		binary.Write(&b, binary.BigEndian, uint32(len(v)))
		b.Write(v)
	}
	return b.Bytes()
}
func sshString(b *bytes.Buffer, v []byte) {
	binary.Write(b, binary.BigEndian, uint32(len(v)))
	b.Write(v)
}
func privateKey() []byte {
	return privateKeyWithComment(nil)
}

func privateKeyWithComment(comment []byte) []byte {
	// Synthetic structurally valid unencrypted Ed25519 OpenSSH envelope. The
	// real key-pair/host binding is intentionally an S0-R / E5 acceptance item.
	var b bytes.Buffer
	b.WriteString("openssh-key-v1\x00")
	sshString(&b, []byte("none"))
	sshString(&b, []byte("none"))
	sshString(&b, nil)
	binary.Write(&b, binary.BigEndian, uint32(1))
	sshString(&b, keyWire())
	var priv bytes.Buffer
	binary.Write(&priv, binary.BigEndian, uint32(7))
	binary.Write(&priv, binary.BigEndian, uint32(7))
	sshString(&priv, []byte("ssh-ed25519"))
	sshString(&priv, bytes.Repeat([]byte{17}, 32))
	sshString(&priv, bytes.Repeat([]byte{17}, 64))
	sshString(&priv, comment)
	for pad := byte(1); priv.Len()%8 != 0; pad++ {
		priv.WriteByte(pad)
	}
	sshString(&b, priv.Bytes())
	return []byte("-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" + base64.StdEncoding.EncodeToString(b.Bytes()) + "\n-----END OPENSSH PRIVATE KEY-----\n")
}
func payload(kind string) []byte {
	switch kind {
	case "host-key":
		return privateKey()
	case "host-key-pub":
		return []byte("ssh-ed25519 " + base64.StdEncoding.EncodeToString(keyWire()) + "\n")
	case "authorized-key":
		return append([]byte("restrict "), payload("host-key-pub")...)
	case "run-agent-pins":
		return []byte("HOMELAB_RUN_AGENT_HOST=192.0.2.10\nHOMELAB_RUN_AGENT_WORKER_ID=3000\n")
	case "harness-credential":
		return []byte("OPENAI_API_KEY=" + secretMarker + "\n")
	case "workload-bundle":
		return []byte("# v2 git bundle\n\nsynthetic-pack")
	}
	panic("bad test kind")
}

var fileKinds = []string{"host-key", "host-key-pub", "authorized-key", "run-agent-pins", "harness-credential", "workload-bundle"}

func fileArgs(op, kind string) []string {
	args := []string{op, kind}
	if kind == "workload-bundle" {
		args = append(args, "--bundle-effect", "slot-P1")
	}
	return args
}

func filePath(cfg config, name string) string {
	if name == "workload-bundle" {
		return filepath.Join(cfg.inbox, "slot-P1.bundle")
	}
	k, _ := lookupKind(name)
	return cfg.paths[k.index]
}

func TestWorkloadBundleArgumentsBeforeIO(t *testing.T) {
	for _, op := range []string{"install", "check"} {
		for i, extra := range [][]string{
			nil, {"--bundle-effect"}, {"--effect", "slot-P1"},
			{"--bundle-effect", ".."}, {"--bundle-effect", "a/b"},
			{"--bundle-effect", ""}, {"--bundle-effect", strings.Repeat("a", 65)},
			{"--bundle-effect", "-a"}, {"--bundle-effect", "a.b"},
			{"--bundle-effect", "slot-P1", "extra"},
			{"--bundle-effect", "slot-P1", "--bundle-effect", "other"},
		} {
			t.Run(fmt.Sprintf("%s/%d", op, i), func(t *testing.T) {
				d := dependencies{subreaper: func() error { t.Fatal("side effect before argument refusal"); return nil }}
				code, out := call(config{}, d, append([]string{op, "workload-bundle"}, extra...), nil)
				if code != 2 || out != "refused arguments\n" {
					t.Fatalf("got %d %q", code, out)
				}
			})
		}
	}
	for _, kind := range append(append([]string(nil), fileKinds...), "sshd-activate", "objective") {
		for _, op := range []string{"install", "check", "prepare"} {
			if kind == "workload-bundle" && op != "prepare" {
				continue
			}
			d := dependencies{subreaper: func() error { t.Fatal("extra arguments reached side effects"); return nil }}
			code, out := call(config{}, d, []string{op, kind, "--bundle-effect", "slot-P1"}, nil)
			if code != 2 || out != "refused arguments\n" {
				t.Fatalf("%s %s accepted extra arguments: %d %q", op, kind, code, out)
			}
		}
	}
}

func TestWorkloadBundleEffectPaths(t *testing.T) {
	cfg, d, dir, _ := fixture(t)
	for _, id := range []string{"a", "slot-P1_2", strings.Repeat("a", 64)} {
		data := append(payload("workload-bundle"), []byte(id)...)
		code, out := call(cfg, d, []string{"install", "workload-bundle", "--bundle-effect", id}, frame("workload-bundle", data))
		if code != 0 || out != fmt.Sprintf("ok %x\n", sha256.Sum256(data)) {
			t.Fatalf("install %s: %d %q", id, code, out)
		}
		stored, err := os.ReadFile(filepath.Join(dir, cfg.inbox, id+".bundle"))
		must(t, err)
		if !bytes.Equal(stored, data) {
			t.Fatal("effect bundle content differs")
		}
		before := snapshot(t, dir)
		code, out = call(cfg, d, []string{"check", "workload-bundle", "--bundle-effect", id}, frame("workload-bundle", nil))
		want := fmt.Sprintf("ok uid=%d gid=%d mode=0644 nlink=1 size=%d sha256=%x\n", cfg.ownerUID, cfg.ownerGID, len(data), sha256.Sum256(data))
		if code != 0 || out != want || before != snapshot(t, dir) {
			t.Fatalf("check %s: %d %q", id, code, out)
		}
	}
	before := snapshot(t, dir)
	code, out := call(cfg, d, []string{"check", "workload-bundle", "--bundle-effect", "absent"}, frame("workload-bundle", nil))
	if code != 1 || out != "refused destination\n" || before != snapshot(t, dir) {
		t.Fatalf("check used another effect's bundle: %d %q", code, out)
	}
}

func TestPrivateKeyBlockAlignedComment(t *testing.T) {
	cfg, d, _, _ := fixture(t)
	data := privateKeyWithComment([]byte("abcde"))
	code, out := call(cfg, d, []string{"install", "host-key"}, frame("host-key", data))
	if code != 0 || out != "ok stored\n" {
		t.Fatalf("valid aligned OpenSSH envelope: %d %q", code, out)
	}
}

func TestClassificationBeforeIO(t *testing.T) {
	for _, args := range [][]string{nil, {""}, {"/exec"}, {"exec", "x"}, {"check"}, {"install", ""}, {"install", "../host-key"}, {"install", "unknown"}, {"install", "host-key", "extra"}, {"prepare", "worktree"}} {
		cfg, d, _, _ := fixture(t)
		d.prepare = func() error { t.Fatal("prepare before classification"); return nil }
		d.subreaper = func() error { t.Fatal("subreaper before classification"); return nil }
		d.ids = func() (int, int) { t.Fatal("identity before classification"); return 0, 0 }
		code, out := call(cfg, d, args, nil)
		if code != 2 || out != "refused arguments\n" {
			t.Fatalf("args %q: %d %q", args, code, out)
		}
	}
}

func TestFrameRefusalsWriteNothing(t *testing.T) {
	for _, name := range []string{"host-key-pub", "workload-bundle"} {
		t.Run(name, func(t *testing.T) {
			k, _ := lookupKind(name)
			cases := []string{
				"BAD1 KIND 0\n", "HWT1 unknown 0\n", "HWT1 authorized-key 0\n", "HWT1 KIND +1\nx", "HWT1 KIND 01\nx", "HWT1 KIND -0\n", "HWT1 KIND 184467440737095516160\n", fmt.Sprintf("HWT1 KIND %d\n", k.bound+1), "HWT1 KIND 0\r\n", "HWT1\tKIND 0\n", "HWT1 KIND 0\x00\n", "HWT1 KIND 0", "HWT1 KIND 3\nab", "HWT1 KIND 0\nx", "HWT1  KIND 0\n", "HWT1 KIND  0\n", "HWT1 KIND " + strings.Repeat("1", 64) + "\n",
			}
			for i, input := range cases {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					assertFrameRefusalWritesNothing(t, name, []byte(strings.ReplaceAll(input, "KIND", name)))
				})
			}
			data := payload(name)
			complete := frame(name, data)
			for _, tc := range []struct {
				name  string
				input []byte
			}{
				// Valid payloads isolate framing from content validation.
				{"trailing-byte", append(bytes.Clone(complete), 'x')},
				{"truncated-payload", complete[:len(complete)-1]},
				{"wrong-kind", frame("authorized-key", data)},
				{"nonzero-control-kind", frame("sshd-activate", data)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					assertFrameRefusalWritesNothing(t, name, tc.input)
				})
			}
		})
	}
}

func assertFrameRefusalWritesNothing(t *testing.T, name string, input []byte) {
	t.Helper()
	cfg, d, dir, _ := fixture(t)
	before := snapshot(t, dir)
	code, out := call(cfg, d, fileArgs("install", name), input)
	// Compare the whole tree, including the destination, stage and lock,
	// even if an unexpected success would also fail the result assertion.
	unchanged := before == snapshot(t, dir)
	if code != 1 || out != "refused input\n" || !unchanged {
		t.Fatalf("got %d %q; tree unchanged=%t", code, out, unchanged)
	}
}

func TestFrameClosedKinds(t *testing.T) {
	for _, name := range []string{"sshd-activate", "worktree", "objective"} {
		for _, op := range []string{"install", "check"} {
			cfg, d, dir, _ := fixture(t)
			d.ids = func() (int, int) { return cfg.runUID + 1, cfg.runUID + 1 }
			args := []string{op, name}
			if name == "worktree" {
				if op == "install" {
					args = worktreeArgs("prepare")
				} else {
					args = worktreeArgs(op)
				}
			}
			if name == "objective" && op == "install" {
				args[0] = "prepare"
			}
			data := []byte(nil)
			if args[0] == "prepare" && name == "objective" {
				data = []byte("synthetic-objective")
			}
			before := snapshot(t, dir)
			code, out := call(cfg, d, args, frame(name, data))
			if code == 0 || out != "refused identity\n" {
				t.Fatalf("%s %s: %d %q", op, name, code, out)
			}
			if before != snapshot(t, dir) {
				t.Fatal("identity refusal wrote")
			}
		}
	}
	for _, name := range []string{"sshd-activate", "worktree"} {
		cfg, d, _, _ := fixture(t)
		args := []string{"install", name}
		if name == "worktree" {
			args = worktreeArgs("prepare")
		}
		code, out := call(cfg, d, args, frame(name, []byte("x")))
		if code == 0 || out != "refused input\n" {
			t.Fatal("nonzero control frame accepted")
		}
	}
}

type clockReader struct {
	r   io.Reader
	now *time.Time
}

func (r clockReader) Read(p []byte) (int, error) {
	*r.now = r.now.Add(31 * time.Second)
	return r.r.Read(p)
}
func TestFrameDeadline(t *testing.T) {
	cfg, d, dir, _ := fixture(t)
	start := time.Unix(1, 0)
	d.now = func() time.Time { return start }
	before := snapshot(t, dir)
	var out bytes.Buffer
	code := run(cfg, []string{"install", "host-key-pub"}, clockReader{bytes.NewReader(frame("host-key-pub", payload("host-key-pub"))), &start}, &out, d)
	if code == 0 || out.String() != "refused input\n" || before != snapshot(t, dir) {
		t.Fatal("deadline did not refuse before publication")
	}
}

func TestFrameBlockedProducerDeadline(t *testing.T) {
	cfg, d, dir, _ := fixture(t)
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	tick := make(chan time.Time, 1)
	d.timer = func(time.Duration) (<-chan time.Time, func()) { tick <- time.Now(); return tick, func() {} }
	before := snapshot(t, dir)
	var out bytes.Buffer
	code := run(cfg, []string{"install", "host-key"}, r, &out, d)
	if code == 0 || out.String() != "refused input\n" || before != snapshot(t, dir) {
		t.Fatal("blocked producer did not time out")
	}
}

// Signal the injected deadline only when the parser asks for EOF after the
// complete declared frame. A parser that returns early never arms the tick,
// so it cannot accidentally pass by racing an already-expired timer.
type eofDeadlineReader struct {
	r         io.Reader
	remaining int
	tick      chan<- time.Time
}

func (r *eofDeadlineReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		r.tick <- time.Unix(1, 0)
	}
	n, err := r.r.Read(p)
	r.remaining -= n
	return n, err
}

func TestWorkloadBundleMissingEOFWritesNothing(t *testing.T) {
	cfg, d, dir, _ := fixture(t)
	input := frame("workload-bundle", payload("workload-bundle"))
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	written := make(chan error, 1)
	go func() {
		_, err := w.Write(input)
		written <- err
		// Leave the writer open until run returns: payload completion is
		// not EOF, and no real-time sleep or timeout drives this test.
	}()
	tick := make(chan time.Time, 1)
	d.now = func() time.Time { return time.Unix(1, 0) }
	d.timer = func(time.Duration) (<-chan time.Time, func()) { return tick, func() {} }
	before := snapshot(t, dir)
	var out bytes.Buffer
	code := run(cfg, fileArgs("install", "workload-bundle"), &eofDeadlineReader{r, len(input), tick}, &out, d)
	must(t, <-written)
	unchanged := before == snapshot(t, dir)
	if code != 1 || out.String() != "refused input\n" || !unchanged {
		t.Fatalf("got %d %q; tree unchanged=%t", code, out.String(), unchanged)
	}
}

func TestInstallAndCheckFileKinds(t *testing.T) {
	for _, kind := range fileKinds {
		t.Run(kind, func(t *testing.T) {
			cfg, d, dir, _ := fixture(t)
			data := payload(kind)
			code, out := call(cfg, d, fileArgs("install", kind), frame(kind, data))
			k, _ := lookupKind(kind)
			want := fmt.Sprintf("ok %x\n", sha256.Sum256(data))
			if k.secret {
				want = "ok stored\n"
			}
			if code != 0 || out != want {
				t.Fatalf("install got %d %q", code, out)
			}
			p := filepath.Join(dir, filePath(cfg, kind))
			stored, err := os.ReadFile(p)
			must(t, err)
			info, err := os.Stat(p)
			must(t, err)
			st := info.Sys().(*syscall.Stat_t)
			gid := cfg.ownerGID
			if k.secret && kind == "harness-credential" {
				gid = cfg.credentialGID
			}
			if !bytes.Equal(stored, data) || st.Mode&07777 != k.mode || st.Uid != cfg.ownerUID || st.Gid != gid || st.Nlink != 1 {
				t.Fatal("publication metadata/content differ")
			}
			before := snapshot(t, dir)
			code, out = call(cfg, d, fileArgs("install", kind), frame(kind, data))
			if code == 0 || out != "refused destination\n" || before != snapshot(t, dir) {
				t.Fatal("existing destination replaced or stage left")
			}
			expected := []byte(nil)
			if k.secret {
				expected = data
			}
			code, out = call(cfg, d, fileArgs("check", kind), frame(kind, expected))
			if k.secret {
				want = "match\n"
			} else {
				want = fmt.Sprintf("ok uid=%d gid=%d mode=%04o nlink=1 size=%d sha256=%x\n", cfg.ownerUID, gid, k.mode, len(data), sha256.Sum256(data))
			}
			if code != 0 || out != want {
				t.Fatalf("check got %d %q", code, out)
			}
			if before != snapshot(t, dir) {
				t.Fatal("check changed tree")
			}
			if k.secret {
				wrong := bytes.Clone(data)
				wrong[len(wrong)/2] ^= 1
				code, out = call(cfg, d, fileArgs("check", kind), frame(kind, wrong))
				if code == 0 || out != "mismatch\n" {
					t.Fatalf("same-length wrong secret: %d %q", code, out)
				}
				assertSecretOutput(t, out, data)
				code, out = call(cfg, d, fileArgs("check", kind), frame(kind, data)[:len(frame(kind, data))-1])
				if code == 0 || out != "refused input\n" {
					t.Fatal("truncated expectation accepted")
				}
			} else {
				code, out = call(cfg, d, fileArgs("check", kind), frame(kind, data))
				if code == 0 || out != "refused input\n" {
					t.Fatal("nonempty nonsecret check frame accepted")
				}
			}
			if before != snapshot(t, dir) {
				t.Fatal("refused check changed tree")
			}
		})
	}
}

func assertSecretOutput(t *testing.T, out string, data []byte) {
	t.Helper()
	for _, value := range []string{string(data), secretMarker, fmt.Sprintf("%x", sha256.Sum256(data)), fmt.Sprint(len(data))} {
		if strings.Contains(out, value) {
			t.Fatal("secret, digest or length in output")
		}
	}
}

func TestInstallValidationRefusals(t *testing.T) {
	cases := []struct {
		kind string
		data []byte
	}{
		{"host-key", []byte("bad armour")},
		{"host-key", bytes.Replace(privateKey(), []byte("OPENSSH"), []byte("RSA"), 1)},
		{"host-key-pub", append(bytes.TrimSuffix(payload("host-key-pub"), []byte("\n")), []byte(" comment\n")...)},
		{"host-key-pub", []byte("ssh-ed25519 YQ==\n")},
		{"authorized-key", payload("host-key-pub")},
		{"authorized-key", append([]byte("command=x "), payload("authorized-key")...)},
		{"run-agent-pins", []byte("OTHER=bad\n")},
		{"run-agent-pins", append(payload("run-agent-pins"), payload("run-agent-pins")...)},
		{"run-agent-pins", []byte("HOMELAB_RUN_AGENT_HOST=-bad\nHOMELAB_RUN_AGENT_WORKER_ID=3000\n")},
		{"run-agent-pins", []byte("HOMELAB_RUN_AGENT_HOST=example.invalid\nHOMELAB_RUN_AGENT_WORKER_ID=3990\n")},
		{"harness-credential", []byte("PATH=bad\n")},
		{"harness-credential", []byte("ANTHROPIC_API_KEY=synthetic\n")},
		{"harness-credential", append(payload("harness-credential"), payload("harness-credential")...)},
		{"harness-credential", []byte("OPENAI_API_KEY=$synthetic\n")},
		{"workload-bundle", []byte("# v1 git bundle\n")},
	}
	// Encrypted envelopes are refused before considering their private blob.
	raw, err := base64.StdEncoding.DecodeString(strings.Split(string(privateKey()), "\n")[1])
	must(t, err)
	raw = bytes.Replace(raw, []byte("none"), []byte("aesx"), 1)
	cases = append(cases, struct {
		kind string
		data []byte
	}{"host-key", []byte("-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" + base64.StdEncoding.EncodeToString(raw) + "\n-----END OPENSSH PRIVATE KEY-----\n")})
	for i, c := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			cfg, d, dir, _ := fixture(t)
			before := snapshot(t, dir)
			code, out := call(cfg, d, fileArgs("install", c.kind), frame(c.kind, c.data))
			if code == 0 || out != "refused input\n" || before != snapshot(t, dir) {
				t.Fatalf("validation got %d %q", code, out)
			}
		})
	}
}

func TestCheckDestinationRefusals(t *testing.T) {
	for _, kind := range fileKinds {
		for _, problem := range []string{"missing", "mode", "owner", "group", "nlink", "symlink", "directory", "fifo", "inaccessible"} {
			t.Run(kind+"/"+problem, func(t *testing.T) {
				cfg, d, dir, _ := fixture(t)
				k, _ := lookupKind(kind)
				p := filepath.Join(dir, filePath(cfg, kind))
				if problem != "missing" {
					code, out := call(cfg, d, fileArgs("install", kind), frame(kind, payload(kind)))
					if code != 0 {
						t.Fatal(out)
					}
				}
				switch problem {
				case "mode":
					must(t, os.Chmod(p, 0666))
				case "owner":
					cfg.ownerUID++
					d.ids = func() (int, int) { return int(cfg.ownerUID), int(cfg.ownerUID) }
				case "group":
					cfg.ownerGID++
					cfg.credentialGID++
				case "nlink":
					must(t, os.Link(p, p+"-link"))
				case "symlink":
					must(t, os.Rename(p, p+"-real"))
					must(t, os.Symlink(p+"-real", p))
				case "directory":
					must(t, os.Remove(p))
					must(t, os.Mkdir(p, 0700))
				case "fifo":
					must(t, os.Remove(p))
					must(t, syscall.Mkfifo(p, 0600))
				case "inaccessible":
					must(t, os.Chmod(p, 0000))
				}
				before := snapshot(t, dir)
				data := []byte(nil)
				if k.secret {
					data = payload(kind)
				}
				code, out := call(cfg, d, fileArgs("check", kind), frame(kind, data))
				if code == 0 || out != "refused destination\n" {
					t.Fatalf("got %d %q", code, out)
				}
				if before != snapshot(t, dir) {
					t.Fatal("failed check wrote")
				}
			})
		}
	}
}

func TestSubreaperFirstAndExhaustionBeforeOutput(t *testing.T) {
	for _, op := range []string{"install", "check"} {
		cfg, d, _, _ := fixture(t)
		var events []string
		d.subreaper = func() error { events = append(events, "subreaper"); return nil }
		d.prepare = func() error { events = append(events, "prepare"); return nil }
		waits := []bool{true, false, true, true}
		d.wait = func() (bool, error) { events = append(events, "wait"); v := waits[0]; waits = waits[1:]; return v, nil }
		out := eventWriter{write: func() { events = append(events, "output") }}
		run(cfg, []string{op, "host-key-pub"}, bytes.NewReader(frame("host-key-pub", nil)), out, d)
		if !reflect.DeepEqual(events, []string{"subreaper", "prepare", "wait", "wait", "wait", "wait", "output"}) {
			t.Fatal(events)
		}
	}
}

type eventWriter struct{ write func() }

func (w eventWriter) Write(p []byte) (int, error) { w.write(); return len(p), nil }

func TestSubreaperFailureAndNotExhausted(t *testing.T) {
	for _, problem := range []string{"subreaper", "live", "error", "eintr"} {
		cfg, d, dir, _ := fixture(t)
		now := time.Unix(1, 0)
		d.now = func() time.Time { return now }
		d.sleep = func(v time.Duration) { now = now.Add(v) }
		want := "not-exhausted\n"
		if problem == "subreaper" {
			d.subreaper = func() error { return errors.New(secretMarker) }
			d.prepare = func() error { t.Fatal("prepare after failed subreaper"); return nil }
			want = "not-exhausted\n"
		} else {
			d.wait = func() (bool, error) {
				if problem == "error" {
					return false, errors.New(secretMarker)
				}
				if problem == "eintr" {
					return false, syscall.EINTR
				}
				return false, nil
			}
		}
		before := snapshot(t, dir)
		code, out := call(cfg, d, []string{"check", "host-key"}, frame("host-key", payload("host-key")))
		if code == 0 || out != want || before != snapshot(t, dir) {
			t.Fatalf("%s: %d %q", problem, code, out)
		}
	}
}

func TestExecEnvironmentAndDescriptor(t *testing.T) {
	cfg, d, dir, s := fixture(t)
	for _, kind := range []string{"run-agent-pins", "harness-credential"} {
		code, out := call(cfg, d, []string{"install", kind}, frame(kind, payload(kind)))
		if code != 0 {
			t.Fatal(out)
		}
	}
	must(t, os.WriteFile(filepath.Join(dir, cfg.binaryPath), []byte("synthetic executable"), 0755))
	must(t, os.Chmod(filepath.Join(dir, cfg.binaryPath), 0755))
	d.ids = func() (int, int) { return cfg.runUID, cfg.runUID }
	d.originalCommand = func() string { return "homelab-run-agent status synthetic" }
	d.subreaper = func() error { t.Fatal("exec called subreaper"); return nil }
	t.Setenv("INHERITED_SYNTHETIC", secretMarker)
	t.Setenv("LD_PRELOAD", "synthetic")
	t.Setenv("HOMELAB_RUN_AGENT_STATE", "/bad")
	code, out := call(cfg, d, []string{"exec"}, nil)
	if code == 0 || out != "refused exec\n" {
		t.Fatalf("fake exec returned %d %q", code, out)
	}
	want := []string{"PATH=/usr/bin:/bin", "LANG=C", "HOMELAB_RUN_AGENT_STATE=" + statePath, "HOMELAB_RUN_AGENT_ROOTS=" + rootsPath, "HOMELAB_RUN_AGENT_TMUX=" + tmuxPath, "HOMELAB_RUN_AGENT_HOST=192.0.2.10", "HOMELAB_RUN_AGENT_WORKER_ID=3000", "OPENAI_API_KEY=" + secretMarker, "SSH_ORIGINAL_COMMAND=homelab-run-agent status synthetic"}
	sort.Strings(want)
	sort.Strings(s.env)
	if !reflect.DeepEqual(s.env, want) || !reflect.DeepEqual(s.argv, []string{"homelab-run-agent"}) || s.fd < 3 {
		t.Fatal("exec environment/argv/descriptor differs")
	}
	assertSecretOutput(t, out, payload("harness-credential"))
}

func TestCheckDoesNotCreateMissingLock(t *testing.T) {
	cfg, d, dir, _ := fixture(t)
	must(t, os.Remove(filepath.Join(dir, cfg.lockPath)))
	before := snapshot(t, dir)
	code, out := call(cfg, d, []string{"check", "harness-credential"}, frame("harness-credential", payload("harness-credential")))
	if code == 0 || out != "refused destination\n" || before != snapshot(t, dir) {
		t.Fatal("check created missing lock")
	}
}

func TestExecRefusesChangedPolicyInputs(t *testing.T) {
	for _, problem := range []string{"identity", "pins-mode", "pins-env", "credential-name", "binary-mode", "binary-nlink", "command-nul"} {
		t.Run(problem, func(t *testing.T) {
			cfg, d, dir, system := fixture(t)
			for _, kind := range []string{"run-agent-pins", "harness-credential"} {
				code, out := call(cfg, d, []string{"install", kind}, frame(kind, payload(kind)))
				if code != 0 {
					t.Fatal(out)
				}
			}
			binary := filepath.Join(dir, cfg.binaryPath)
			must(t, os.WriteFile(binary, []byte("synthetic executable"), 0755))
			must(t, os.Chmod(binary, 0755))
			d.ids = func() (int, int) { return cfg.runUID, cfg.runUID }
			d.originalCommand = func() string { return "" }
			want := "refused destination\n"
			switch problem {
			case "identity":
				system.uid++
				want = "refused identity\n"
			case "pins-mode":
				must(t, os.Chmod(filepath.Join(dir, cfg.paths[3]), 0666))
			case "pins-env":
				must(t, os.WriteFile(filepath.Join(dir, cfg.paths[3]), []byte("UNKNOWN=x\n"), 0644))
				want = "refused input\n"
			case "credential-name":
				must(t, os.WriteFile(filepath.Join(dir, cfg.paths[4]), []byte("LD_PRELOAD=synthetic\n"), 0640))
				want = "refused input\n"
			case "binary-mode":
				must(t, os.Chmod(binary, 0777))
			case "binary-nlink":
				must(t, os.Link(binary, binary+"-link"))
			case "command-nul":
				d.originalCommand = func() string { return "synthetic\x00command" }
				want = "refused input\n"
			}
			before := snapshot(t, dir)
			code, out := call(cfg, d, []string{"exec"}, nil)
			if code == 0 || out != want || system.argv != nil || before != snapshot(t, dir) {
				t.Fatalf("got %d %q", code, out)
			}
		})
	}
}
