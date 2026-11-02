// homelab-ops-launch is the static, no-argument privileged entry to ops.
package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

// These are build-time policy, never flags, ldflags variables, environment
// overrides or values selected by ops.env. Installation must provision exactly
// this dedicated identity and layout, or use a separately reviewed source build.
const (
	envPath      = "/etc/homelab-ops/ops.env"
	binaryPath   = "/usr/local/libexec/homelab-ops-mcp"
	tmpPath      = "/var/lib/homelab-ops/tmp"
	serviceUser  = "homelab-ops"
	serviceUID   = 4991
	serviceGID   = 4991
	expectedUID  = 0
	expectedGID  = 0
	launchUser   = "HOMELAB_OPS_LAUNCH_USER"
	launchBinary = "HOMELAB_OPS_LAUNCH_BINARY"
	launchTmp    = "HOMELAB_OPS_LAUNCH_TMPDIR"
	tokenName    = "HOMELAB_OPS_MCP_PVE_TOKEN"
)

// Mirrored from tests/profiles/ops_config.py INPUTS; the test reads that source
// and fails on drift. Adding an input also requires a secrecy-classification
// review before it may appear in the check summary's digest set.
var opsNames = []string{
	"HOMELAB_OPS_MCP_PVE_BASE_URL", "HOMELAB_OPS_MCP_PVE_NODE", tokenName,
	"HOMELAB_OPS_MCP_SSH_HOSTS", "HOMELAB_OPS_MCP_VM101_HOST", "HOMELAB_OPS_MCP_SSH_BINARY",
	"HOMELAB_OPS_MCP_WORKER_HOSTS_FILE", "HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE",
	"HOMELAB_OPS_MCP_SSH_IDENTITY_FILE", "HOMELAB_OPS_MCP_SSH_LOGIN_FILE", "HOMELAB_OPS_MCP_PVE_CA_FILE",
	"HOMELAB_OPS_MCP_CUSTODY_ROOT", "HOMELAB_OPS_MCP_STATE_PATH", "HOMELAB_OPS_MCP_CLIENT_GENERATION",
	"HOMELAB_OPS_MCP_AUDIT_PATH", "HOMELAB_OPS_MCP_MAX_WORKERS", "HOMELAB_OPS_MCP_MAX_LARGE",
	"HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS", "HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES",
}

type config struct {
	envPath, binaryPath, tmpPath, user string
	ownerUID, ownerGID                 uint32
	uid, gid                           int
}
type dependencies struct {
	ids            func() (int, int)
	prepare        func() error
	openRoot       func(uint32) (*execenv.Tree, error)
	system         execenv.System
	stdout, stderr io.Writer
}

func classify(args []string, uid, euid int) (check, ok bool) {
	if len(args) == 0 {
		return false, true
	}
	if len(args) == 1 && args[0] == "check" && uid == 0 && euid == 0 {
		return true, true
	}
	return false, false
}
func run(cfg config, args []string, d dependencies) int {
	uid, euid := d.ids()
	check, ok := classify(args, uid, euid)
	refuse := func(category string, code int) int { fmt.Fprintln(d.stderr, category); return code }
	if !ok {
		return refuse("arguments", 2)
	}
	if d.prepare() != nil {
		return refuse("process", 1)
	}
	if cfg.uid <= 0 || cfg.gid <= 0 || uint64(cfg.uid) >= 0xffffffff || uint64(cfg.gid) >= 0xffffffff {
		return refuse("identity", 1)
	}
	tree, err := d.openRoot(cfg.ownerUID)
	if err != nil {
		return refuse("file", 1)
	}
	// Close root before privilege drop; this defer also covers early refusals.
	defer tree.Close()
	input, data, err := tree.OpenFile(cfg.envPath, execenv.FilePolicy{UID: cfg.ownerUID, GID: cfg.ownerGID, Mode: 0600, MaxBytes: 64 << 10})
	if err != nil {
		return refuse("file", 1)
	}
	if input.Close() != nil {
		return refuse("file", 1)
	}
	names := append(append([]string(nil), opsNames...), launchUser, launchBinary, launchTmp)
	values, err := execenv.ParseEnv(data, names)
	if err != nil {
		return refuse("environment", 1)
	}
	if values[launchUser] != cfg.user || values[launchBinary] != cfg.binaryPath || values[launchTmp] != cfg.tmpPath {
		return refuse("launcher_keys", 1)
	}
	binary, _, err := tree.OpenFile(cfg.binaryPath, execenv.FilePolicy{UID: cfg.ownerUID, GID: cfg.ownerGID, Mode: 0755, MaxBytes: 64 << 20})
	if err != nil {
		return refuse("binary", 1)
	}
	defer binary.Close()
	if tree.CheckDirectory(cfg.tmpPath, uint32(cfg.uid), uint32(cfg.gid), 0700) != nil {
		return refuse("tmpdir", 1)
	}
	if tree.Close() != nil {
		return refuse("file", 1)
	}
	if check {
		if _, err := io.WriteString(d.stdout, checkSummary(values)); err != nil {
			return refuse("output", 1)
		}
		return 0
	}
	selected := make(map[string]string, len(opsNames))
	for _, name := range opsNames {
		selected[name] = values[name]
	}
	env, err := execenv.BuildEnvironment(selected, opsNames, []string{"HOMELAB_OPS_MCP_VM101_MAX_RUNS=0", "PATH=/usr/bin:/bin", "LANG=C", "TMPDIR=" + cfg.tmpPath})
	if err != nil {
		return refuse("environment", 1)
	}
	if binary.Revalidate() != nil {
		return refuse("binary", 1)
	}
	if execenv.DropAndExec(d.system, cfg.uid, cfg.gid, int(binary.Fd()), []string{"homelab-ops-mcp"}, env) == execenv.ErrPrivilege {
		return refuse("privilege", 1)
	}
	return refuse("exec", 1)
}
func checkSummary(values map[string]string) string {
	var out strings.Builder
	for _, name := range opsNames {
		if name == tokenName {
			fmt.Fprintf(&out, "%s present=true\n", name)
			continue
		}
		fmt.Fprintf(&out, "%s present=true sha256=%x\n", name, sha256.Sum256([]byte(values[name])))
	}
	for _, name := range []string{launchUser, launchBinary, launchTmp} {
		fmt.Fprintf(&out, "%s ok=true\n", name)
	}
	return out.String()
}
func main() {
	// The preparation callback locks only after argument classification. main
	// never unlocks or starts application goroutines; exec replaces the runtime.
	cfg := config{envPath: envPath, binaryPath: binaryPath, tmpPath: tmpPath, user: serviceUser, ownerUID: expectedUID, ownerGID: expectedGID, uid: serviceUID, gid: serviceGID}
	deps := dependencies{ids: func() (int, int) { return os.Getuid(), os.Geteuid() }, prepare: func() error {
		runtime.LockOSThread()
		return execenv.PrepareProcess()
	}, openRoot: execenv.OpenRoot, system: execenv.NativeSystem{}, stdout: os.Stdout, stderr: os.Stderr}
	os.Exit(run(cfg, os.Args[1:], deps))
}
