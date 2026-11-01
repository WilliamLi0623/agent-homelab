//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

const marker = "synthetic-launch-secret-marker"

type recorder struct {
	calls        []string
	uid, gid     int
	argv, env    []string
	fd           int
	nonemptyCaps bool
}

func (r *recorder) Setgroups(g []int) error {
	r.calls = append(r.calls, "groups")
	if len(g) != 0 {
		panic("groups")
	}
	return nil
}
func (r *recorder) Setresgid(a, b, c int) error {
	r.calls = append(r.calls, "gid")
	if a != r.gid || a != b || a != c {
		panic("gid")
	}
	return nil
}
func (r *recorder) Setresuid(a, b, c int) error {
	r.calls = append(r.calls, "uid")
	if a != r.uid || a != b || a != c {
		panic("uid")
	}
	return nil
}
func (r *recorder) Getresgid() (int, int, int, error) {
	r.calls = append(r.calls, "getgid")
	return r.gid, r.gid, r.gid, nil
}
func (r *recorder) Getresuid() (int, int, int, error) {
	r.calls = append(r.calls, "getuid")
	return r.uid, r.uid, r.uid, nil
}
func (r *recorder) Getgroups() ([]int, error) {
	r.calls = append(r.calls, "getgroups")
	return nil, nil
}
func (r *recorder) NoNewPrivileges() error { r.calls = append(r.calls, "nnp"); return nil }
func (r *recorder) Capabilities() ([3]uint64, error) {
	r.calls = append(r.calls, "caps")
	if r.nonemptyCaps {
		return [3]uint64{1, 0, 0}, nil
	}
	return [3]uint64{}, nil
}
func (r *recorder) Execveat(fd int, a, e []string) error {
	r.calls = append(r.calls, "exec")
	r.fd = fd
	r.argv = append([]string(nil), a...)
	r.env = append([]string(nil), e...)
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		panic("invalid retained descriptor")
	}
	return errors.New(marker)
}
func launchFixture(t *testing.T) (config, dependencies, *recorder, *bytes.Buffer, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config{envPath: "/ops.env", binaryPath: "/ops-binary", tmpPath: "/tmp-private", user: "synthetic-user", ownerUID: uint32(os.Getuid()), ownerGID: uint32(os.Getgid()), uid: os.Getuid(), gid: os.Getgid()}
	// The real current user owns the fixture. No privileged syscall is made.
	if cfg.uid == 0 || cfg.gid == 0 {
		cfg.uid = 123
		cfg.gid = 123
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "ops-binary"), []byte("synthetic executable contents"), 0755))
	must(os.Chmod(filepath.Join(dir, "ops-binary"), 0755))
	must(os.Mkdir(filepath.Join(dir, "tmp-private"), 0700))
	if os.Getuid() == 0 {
		must(os.Chown(filepath.Join(dir, "tmp-private"), cfg.uid, cfg.gid))
	}
	must(os.WriteFile(filepath.Join(dir, "ops.env"), []byte(fixtureEnv(cfg)), 0600))
	r := &recorder{uid: cfg.uid, gid: cfg.gid}
	out, errout := &bytes.Buffer{}, &bytes.Buffer{}
	d := dependencies{ids: func() (int, int) { return 0, 0 }, prepare: func() error { return nil }, openRoot: func(uid uint32) (*execenv.Tree, error) {
		f, err := os.Open(dir)
		if err != nil {
			return nil, execenv.ErrFile
		}
		return execenv.NewTree(f, uid)
	}, system: r, stdout: out, stderr: errout}
	return cfg, d, r, out, errout, dir
}
func fixtureEnv(cfg config) string {
	var b strings.Builder
	for _, name := range opsNames {
		value := "synthetic-value"
		if name == tokenName {
			value = marker
		}
		fmt.Fprintf(&b, "%s=%s\n", name, value)
	}
	fmt.Fprintf(&b, "%s=%s\n%s=%s\n%s=%s\n", launchUser, cfg.user, launchBinary, cfg.binaryPath, launchTmp, cfg.tmpPath)
	return b.String()
}
func assertLaunch(t *testing.T, cfg config, d dependencies, r *recorder, out, errout *bytes.Buffer) {
	t.Helper()
	if code := run(cfg, nil, d); code != 1 {
		t.Fatal("fake exec return must refuse")
	}
	if !reflect.DeepEqual(r.argv, []string{"homelab-ops-mcp"}) || strings.Contains(strings.Join(r.argv, " "), marker) {
		t.Fatal("argv differs or leaks")
	}
	if out.Len() != 0 || errout.String() != "exec\n" {
		t.Fatal("output differs or leaks")
	}
	want := []string{"groups", "gid", "uid", "getgid", "getuid", "getgroups", "nnp", "caps", "exec"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatal("wrong privilege order")
	}
	env := map[string]string{}
	for _, entry := range r.env {
		k, v, _ := strings.Cut(entry, "=")
		if _, ok := env[k]; ok {
			t.Fatal("duplicate env")
		}
		env[k] = v
	}
	if len(env) != 23 || env[tokenName] != marker || env["PATH"] != "/usr/bin:/bin" || env["LANG"] != "C" || env["TMPDIR"] != cfg.tmpPath || env["HOMELAB_OPS_MCP_VM101_MAX_RUNS"] != "0" {
		t.Fatal("wrong envp")
	}
	for _, key := range []string{launchUser, launchBinary, launchTmp, "INHERITED_SYNTHETIC", "LD_PRELOAD", "GODEBUG", "HOME"} {
		if _, ok := env[key]; ok {
			t.Fatal("unapproved environment entry")
		}
	}
	for _, key := range opsNames {
		if _, ok := env[key]; !ok {
			t.Fatal("missing W8 name")
		}
	}
	wantEnv := make([]string, 0, 23)
	for _, key := range opsNames {
		value := "synthetic-value"
		if key == tokenName {
			value = marker
		}
		wantEnv = append(wantEnv, key+"="+value)
	}
	wantEnv = append(wantEnv, "HOMELAB_OPS_MCP_VM101_MAX_RUNS=0", "PATH=/usr/bin:/bin", "LANG=C", "TMPDIR="+cfg.tmpPath)
	if !reflect.DeepEqual(r.env, wantEnv) {
		t.Fatal("child envp differs")
	}
}
func TestWholeLaunch(t *testing.T) {
	cfg, d, r, out, errout, _ := launchFixture(t)
	t.Setenv("INHERITED_SYNTHETIC", marker)
	t.Setenv("LD_PRELOAD", "synthetic")
	t.Setenv("HOMELAB_OPS_MCP_VM101_MAX_RUNS", "99")
	assertLaunch(t, cfg, d, r, out, errout)
}
func TestWholeLaunchRefusals(t *testing.T) {
	for _, kind := range []string{"arguments", "prepare", "identity", "root", "parse", "user", "binary_key", "tmp_key", "binary_mode", "tmp_mode", "output", "caps"} {
		t.Run(kind, func(t *testing.T) {
			cfg, d, r, out, errout, dir := launchFixture(t)
			var args []string
			wantCode := 1
			want := map[string]string{"arguments": "arguments", "prepare": "process", "identity": "identity", "root": "file", "parse": "environment", "user": "launcher_keys", "binary_key": "launcher_keys", "tmp_key": "launcher_keys", "binary_mode": "binary", "tmp_mode": "tmpdir", "output": "output", "caps": "privilege"}[kind]
			switch kind {
			case "arguments":
				args, wantCode = []string{"unknown"}, 2
			case "prepare":
				d.prepare = func() error { return errors.New(marker) }
				d.openRoot = func(uint32) (*execenv.Tree, error) {
					t.Fatal("read attempted after process preparation refusal")
					return nil, execenv.ErrFile
				}
			case "identity":
				cfg.uid = 0
			case "root":
				d.openRoot = func(uint32) (*execenv.Tree, error) { return nil, errors.New(marker) }
			case "parse":
				if err := os.WriteFile(filepath.Join(dir, "ops.env"), []byte("UNKNOWN="+marker), 0600); err != nil {
					t.Fatal(err)
				}
			case "user":
				cfg.user = "other-user"
			case "binary_key":
				cfg.binaryPath = "/other-binary"
			case "tmp_key":
				cfg.tmpPath = "/other-tmp"
			case "binary_mode":
				if err := os.Chmod(filepath.Join(dir, "ops-binary"), 0775); err != nil {
					t.Fatal(err)
				}
			case "tmp_mode":
				if err := os.Chmod(filepath.Join(dir, "tmp-private"), 0755); err != nil {
					t.Fatal(err)
				}
			case "caps":
				r.nonemptyCaps = true
			case "output":
				args = []string{"check"}
				d.stdout = failingOutput{}
			}
			if run(cfg, args, d) != wantCode || r.argv != nil || out.Len() != 0 || errout.String() != want+"\n" {
				t.Fatal("unsafe refusal")
			}
			if kind != "caps" && len(r.calls) != 0 {
				t.Fatal("dropped before validation")
			}
		})
	}
}

type failingOutput struct{}

func (failingOutput) Write([]byte) (int, error) { return 0, errors.New(marker) }
func TestCheckMode(t *testing.T) {
	cfg, d, r, out, errout, _ := launchFixture(t)
	if run(cfg, []string{"check"}, d) != 0 || len(r.calls) != 0 || errout.Len() != 0 {
		t.Fatal("check mutated process identity")
	}
	if strings.Contains(out.String(), marker) || strings.Contains(out.String(), fmt.Sprintf("%x", sha256.Sum256([]byte(marker)))) {
		t.Fatal("token or its digest leaked")
	}
	for _, name := range opsNames {
		if !strings.Contains(out.String(), name+" present=true") {
			t.Fatal("name missing")
		}
	}
	for _, value := range []string{cfg.binaryPath, cfg.tmpPath, cfg.user, "synthetic-value"} {
		if strings.Contains(out.String(), value) {
			t.Fatal("value leaked")
		}
	}
	for _, key := range []string{launchUser, launchBinary, launchTmp} {
		if !strings.Contains(out.String(), key+" ok=true") {
			t.Fatal("launcher check missing")
		}
	}
}

// Only the Go test binary has this harness. Production gains no mode, flag,
// environment input or alternate privileged implementation.
func TestLaunchSubprocess(t *testing.T) {
	if os.Getenv("OPS_LAUNCH_TEST_CHILD") == "1" {
		cfg, d, r, out, errout, _ := launchFixture(t)
		assertLaunch(t, cfg, d, r, out, errout)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestLaunchSubprocess$")
	cmd.Env = append(os.Environ(), "OPS_LAUNCH_TEST_CHILD=1", "INHERITED_SYNTHETIC="+marker)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal("subprocess failed")
	}
	if strings.Contains(string(output), marker) || strings.Contains(strings.Join(cmd.Args, " "), marker) {
		t.Fatal("subprocess leaked")
	}
}

func TestBuiltLauncherArgumentBoundary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "launcher")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("static test build failed: %s", output)
	}
	for _, args := range [][]string{{"unknown"}, {"check", "extra"}, {""}, {"check "}} {
		cmd := exec.Command(binary, args...)
		output, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 2 || string(output) != "arguments\n" {
			t.Fatal("built launcher argument boundary failed")
		}
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		cmd := exec.Command(binary, "check")
		output, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 2 || string(output) != "arguments\n" {
			t.Fatal("built launcher accepted non-root check")
		}
	}
}

func TestBuiltHostileEnvironment(t *testing.T) {
	production := filepath.Join(t.TempDir(), "launcher")
	fixture := filepath.Join(t.TempDir(), "launcher-fixture.test")
	for _, args := range [][]string{{"build", "-o", production, "."}, {"test", "-c", "-o", fixture, "."}} {
		build := exec.Command("go", args...)
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("static test build failed: %s", output)
		}
	}
	base := []string{"PATH=/usr/bin:/bin", "LANG=C", "TMPDIR=" + os.TempDir()}
	hostile := []string{
		"GODEBUG=asyncpreemptoff=1,panicnil=1", "GOGC=1", "GOTRACEBACK=crash",
		"GOMEMLIMIT=64MiB", "GOMAXPROCS=2", "LD_PRELOAD=/synthetic-missing.so",
		"LD_LIBRARY_PATH=/synthetic-missing", "LD_AUDIT=/synthetic-missing.so", "LD_DEBUG=all",
		"INHERITED_SYNTHETIC=" + marker, tokenName + "=synthetic-wrong-token",
		"HOMELAB_OPS_MCP_VM101_MAX_RUNS=99", launchBinary + "=/synthetic-wrong-binary",
	}
	for _, noisy := range []bool{false, true} {
		t.Run(map[bool]string{false: "quiet-runtime", true: "pre-main-diagnostics-limitation"}[noisy], func(t *testing.T) {
			env := append(append([]string(nil), base...), hostile...)
			if noisy {
				env = append(env, "GODEBUG=inittrace=1") // exec.Cmd keeps the last value.
			}
			for _, path := range []string{production, fixture} {
				args, wantCode, wantOut, wantErr := []string{"unknown"}, 2, "", "arguments\n"
				if path == fixture {
					// The test executable exercises the real policy/file/parser path,
					// every refusal category, and exact child envp with fake drop/exec.
					args = []string{"-test.run=^(TestWholeLaunch|TestWholeLaunchRefusals)$"}
					wantCode, wantOut, wantErr = 0, "PASS\n", ""
				}
				cmd := exec.Command(path, args...)
				cmd.Env = env
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				code := 0
				if err != nil {
					exit, ok := err.(*exec.ExitError)
					if !ok {
						t.Fatal("built executable did not run")
					}
					code = exit.ExitCode()
				}
				if code != wantCode || stdout.String() != wantOut || strings.Contains(stderr.String(), marker) {
					t.Fatal("hostile environment changed application behavior")
				}
				if noisy {
					if !strings.HasPrefix(stderr.String(), "init ") || !strings.HasSuffix(stderr.String(), wantErr) || stderr.Len() <= len(wantErr) {
						t.Fatal("expected pre-main runtime diagnostics limitation was not observed")
					}
					diagnostics := strings.TrimSuffix(stderr.String(), wantErr)
					for _, line := range strings.Split(strings.TrimSuffix(diagnostics, "\n"), "\n") {
						if !strings.HasPrefix(line, "init ") {
							t.Fatal("stderr contained more than pre-main diagnostics and the fixed refusal")
						}
					}
					t.Log("pre-main Go diagnostics observed; this is not sudo environment acceptance")
				} else if stderr.String() != wantErr {
					t.Fatal("hostile environment changed refusal text")
				}
			}
		})
	}
}
