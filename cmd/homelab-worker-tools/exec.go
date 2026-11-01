package main

import (
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

func execWorker(cfg config, d dependencies) string {
	uid, euid := d.ids()
	if cfg.runUID <= 0 || cfg.runGID <= 0 || uid != cfg.runUID || euid != cfg.runUID {
		return "refused identity"
	}
	r, e, s, err := d.system.Getresuid()
	if err != nil || r != cfg.runUID || e != cfg.runUID || s != cfg.runUID {
		return "refused identity"
	}
	r, e, s, err = d.system.Getresgid()
	if err != nil || r != cfg.runGID || e != cfg.runGID || s != cfg.runGID {
		return "refused identity"
	}
	tree, err := d.openRoot(cfg.ownerUID)
	if err != nil {
		return "refused destination"
	}
	defer tree.Close()
	read := func(index int, gid uint32) ([]byte, error) {
		k, _ := lookupKind([]string{"run-agent-pins", "harness-credential"}[index])
		f, b, err := tree.OpenFile(cfg.paths[k.index], execenv.FilePolicy{UID: cfg.ownerUID, GID: gid, Mode: k.mode, MaxBytes: k.bound})
		if err != nil {
			return nil, err
		}
		if f.Close() != nil {
			return nil, execenv.ErrFile
		}
		return b, nil
	}
	pins, err := read(0, cfg.ownerGID)
	if err != nil {
		return "refused destination"
	}
	values, err := parsePins(pins)
	if err != nil {
		return "refused input"
	}
	credential, err := read(1, cfg.credentialGID)
	if err != nil {
		return "refused destination"
	}
	selected, names, err := parseCredential(credential)
	if err != nil {
		return "refused input"
	}
	for name, value := range selected {
		values[name] = value
	}
	names = append([]string{hostPin, workerPin}, names...)
	env, err := execenv.BuildEnvironment(values, names, []string{"PATH=/usr/bin:/bin", "LANG=C", "HOMELAB_RUN_AGENT_STATE=" + statePath, "HOMELAB_RUN_AGENT_ROOTS=" + rootsPath, "HOMELAB_RUN_AGENT_TMUX=" + tmuxPath})
	if err != nil {
		return "refused input"
	}
	// SSH supplies the command as opaque data, never argv or shell source.
	// Preserve it byte-for-byte, including an empty command and shell syntax;
	// the run-agent independently parses its closed forced-command protocol.
	original := d.originalCommand()
	if strings.IndexByte(original, 0) >= 0 {
		return "refused input"
	}
	env = append(env, "SSH_ORIGINAL_COMMAND="+original)
	binary, _, err := tree.OpenFile(cfg.binaryPath, execenv.FilePolicy{UID: cfg.ownerUID, GID: cfg.ownerGID, Mode: 0755, MaxBytes: 64 << 20})
	if err != nil {
		return "refused destination"
	}
	defer binary.Close()
	if d.system.NoNewPrivileges() != nil {
		return "refused privilege"
	}
	caps, err := d.system.Capabilities()
	if err != nil || caps != [3]uint64{} {
		return "refused privilege"
	}
	if binary.Revalidate() != nil {
		return "refused destination"
	}
	// Successful exec never returns. Even a nil return from a broken adapter
	// cannot be reported as success.
	_ = d.system.Execveat(int(binary.Fd()), []string{"homelab-run-agent"}, env)
	return "refused exec"
}
