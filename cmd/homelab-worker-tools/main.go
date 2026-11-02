// homelab-worker-tools is the source-only W12 guest boundary.
package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

// Deployment policy is source-compiled, never flags, ldflags variables,
// environment overrides or configuration files. F1a installs nothing.
const (
	statePath = "/var/lib/homelab-worker/state"
	rootsPath = "/var/lib/homelab-worker/worktrees"
	tmuxPath  = "/usr/bin/tmux"
	runUID    = 4992
	runGID    = 4992
)

type kind struct {
	name                         string
	index                        int
	mode                         uint32
	bound                        int64
	secret, control, implemented bool
}

func lookupKind(name string) (kind, bool) {
	for _, k := range []kind{
		{"host-key", 0, 0600, 4 << 10, true, false, true},
		{"host-key-pub", 1, 0644, 1 << 10, false, false, true},
		{"authorized-key", 2, 0644, 1 << 10, false, false, true},
		{"run-agent-pins", 3, 0644, 4 << 10, false, false, true},
		{"harness-credential", 4, 0640, 16 << 10, true, false, true},
		{"workload-bundle", -1, 0644, 64 << 20, false, false, true},
		{"sshd-activate", -1, 0, 0, false, true, true},
		{"worktree", -1, 0, 0, false, true, true},
		{"objective", -1, 0600, 16 << 10, false, false, true},
	} {
		if k.name == name {
			return k, true
		}
	}
	return kind{}, false
}

type config struct {
	paths                                []string
	lockPath, binaryPath                 string
	ownerUID, ownerGID, credentialGID    uint32
	runUID, runGID                       int
	frameTimeout, reapTimeout            time.Duration
	systemctlPath, gitPath, roots, inbox string
}

func productionConfig() config {
	return config{
		paths:    []string{"/etc/ssh/ssh_host_ed25519_key", "/etc/ssh/ssh_host_ed25519_key.pub", "/etc/homelab-worker/authorized_keys", "/etc/homelab-worker/pins.env", "/etc/homelab-worker/credential.env"},
		lockPath: "/etc/homelab-worker/provisioner.lock", binaryPath: "/usr/local/libexec/homelab-run-agent",
		ownerUID: 0, ownerGID: 0, credentialGID: runGID, runUID: runUID, runGID: runGID,
		frameTimeout: 30 * time.Second, reapTimeout: 5 * time.Second,
		systemctlPath: "/usr/bin/systemctl", gitPath: "/usr/bin/git", roots: rootsPath,
		inbox: "/var/lib/homelab-worker/inbox",
	}
}

type dependencies struct {
	ids                 func() (int, int)
	prepare, subreaper  func() error
	openRoot            func(uint32) (*execenv.Tree, error)
	wait                func() (bool, error)
	now                 func() time.Time
	sleep               func(time.Duration)
	timer               func(time.Duration) (<-chan time.Time, func())
	originalCommand     func() string
	system              execenv.System
	child               func(childCommand) ([]byte, error)
	openPreparationRoot func(string, uint32) (*os.File, error)
}

func productionDependencies() dependencies {
	return dependencies{
		ids:       func() (int, int) { return os.Getuid(), os.Geteuid() },
		prepare:   func() error { runtime.LockOSThread(); return execenv.PrepareProcess() },
		subreaper: setSubreaper, openRoot: execenv.OpenRoot, wait: waitChild,
		now: time.Now, sleep: time.Sleep, timer: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		},
		originalCommand: func() string { return os.Getenv("SSH_ORIGINAL_COMMAND") }, system: execenv.NativeSystem{},
		child: nativeChild, openPreparationRoot: openPreparationRoot,
	}
}
func classify(args []string) (op string, k kind, ok bool) {
	if len(args) == 1 && args[0] == "exec" {
		return "exec", kind{}, true
	}
	if len(args) < 2 || (args[0] != "install" && args[0] != "check" && args[0] != "prepare") {
		return "", kind{}, false
	}
	k, ok = lookupKind(args[1])
	if !ok {
		return "", kind{}, false
	}
	if k.name == "worktree" {
		if args[0] == "install" || !validWorktreeArgs(args) {
			return "", kind{}, false
		}
	} else if k.name == "workload-bundle" {
		if args[0] == "prepare" || len(args) != 4 || args[2] != "--bundle-effect" || !effectPattern.MatchString(args[3]) {
			return "", kind{}, false
		}
	} else if len(args) != 2 || (args[0] == "prepare" && k.name != "objective") || (args[0] == "install" && k.name == "objective") {
		return "", kind{}, false
	}
	return args[0], k, ok
}

// run is the only policy core. The alternate config and dependencies are
// reachable only from main and the test executable, with no production knobs.
func run(cfg config, args []string, stdin io.Reader, stdout io.Writer, d dependencies) int {
	op, k, ok := classify(args)
	write := func(line string, code int) int {
		if _, err := io.WriteString(stdout, line+"\n"); err != nil {
			return 1
		}
		return code
	}
	if !ok {
		return write("refused arguments", 2)
	}
	if op == "exec" {
		if d.prepare() != nil {
			return write("refused process", 1)
		}
		return write(execWorker(cfg, d), 1)
	}
	// Rule G: the first action after pure argument classification, before
	// preparation, identity lookup, any input read or filesystem operation.
	if d.subreaper() != nil {
		return write("not-exhausted", 1)
	}
	finish := func(line string, code int) int {
		if !exhaustChildren(d, cfg.reapTimeout) {
			return write("not-exhausted", 1)
		}
		return write(line, code)
	}
	if d.prepare() != nil {
		return finish("refused process", 1)
	}
	data, err := readFrame(stdin, k, cfg.frameTimeout, d)
	if err != nil {
		return finish("refused input", 1)
	}
	if !k.implemented {
		return finish("refused kind", 1)
	}
	uid, euid := d.ids()
	if k.name == "worktree" || k.name == "objective" {
		if euid != cfg.runUID {
			return finish("refused identity", 1)
		}
		if (op == "check" && len(data) != 0) || (op == "prepare" && k.name == "objective" && !validatePayload(k.name, data)) {
			return finish("refused input", 1)
		}
		line, code := prepareKind(cfg, d, op, k.name, args, data)
		return finish(line, code)
	}
	if uid != int(cfg.ownerUID) || euid != int(cfg.ownerUID) {
		return finish("refused identity", 1)
	}
	if (op == "check" && !k.secret && len(data) != 0) || (op == "install" && !k.control && !validatePayload(k.name, data)) {
		return finish("refused input", 1)
	}
	tree, err := d.openRoot(cfg.ownerUID)
	if err != nil {
		return finish("refused destination", 1)
	}
	defer tree.Close()
	lock, err := tree.Lock(cfg.lockPath, cfg.ownerUID, cfg.ownerGID, op == "install")
	if err != nil {
		return finish("refused destination", 1)
	}
	defer lock.Close()
	if k.name == "sshd-activate" {
		line, code := sshdActivate(cfg, d, op)
		return finish(line, code)
	}
	policy := execenv.FilePolicy{UID: cfg.ownerUID, GID: cfg.ownerGID, Mode: k.mode, MaxBytes: k.bound}
	if k.name == "harness-credential" {
		policy.GID = cfg.credentialGID
	}
	var destination string
	if k.name == "workload-bundle" {
		destination = cfg.bundlePath(args[3])
	} else {
		destination = cfg.paths[k.index]
	}
	if op == "install" {
		// The provisioner lock serializes all effect IDs, so the per-kind
		// stage name cannot race another bundle publication.
		if tree.Publish(destination, ".stage-"+k.name, data, policy) != nil {
			return finish("refused destination", 1)
		}
		if k.secret {
			return finish("ok stored", 0)
		}
		return finish(fmt.Sprintf("ok %x", sha256.Sum256(data)), 0)
	}
	f, stored, err := tree.OpenFile(destination, policy)
	if err != nil {
		return finish("refused destination", 1)
	}
	defer f.Close()
	if k.secret {
		if bytes.Equal(data, stored) {
			return finish("match", 0)
		}
		return finish("mismatch", 1)
	}
	m := f.Metadata()
	return finish(fmt.Sprintf("ok uid=%d gid=%d mode=%04o nlink=%d size=%d sha256=%x", m.UID, m.GID, m.Mode, m.Nlink, m.Size, sha256.Sum256(stored)), 0)
}

func main() {
	os.Exit(run(productionConfig(), os.Args[1:], os.Stdin, os.Stdout, productionDependencies()))
}
