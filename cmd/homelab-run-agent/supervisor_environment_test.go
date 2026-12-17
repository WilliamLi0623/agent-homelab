package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestSelectedEnvironmentNeverNil(t *testing.T) {
	t.Parallel()
	for _, harness := range []string{"codex", "claude-code", "opencode"} {
		for _, includeRunState := range []bool{false, true} {
			for _, source := range [][]string{nil, {}, {"BUILD_TOKEN=synthetic-review-only"}} {
				env := selectedEnvironment(harness, source, includeRunState)
				if env == nil || len(env) != 0 {
					t.Fatal("empty or fully filtered environment must be non-nil and empty")
				}
			}
		}
	}
}

// Adopted from rv3p3's direct private-supervisor observation, now a rejection
// regression for every harness. Record names only; all credentials are synthetic.
// This entry is private and is not accepted by the SSH command parser.
func TestRV3P3DirectPrivateSupervisorEnvironment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		binary      string
		credentials []string
	}{
		{"codex", []string{"OPENAI_API_KEY", "CODEX_API_KEY"}},
		{"claude", []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"}},
		{"opencode", []string{"OPENCODE_SERVER_PASSWORD"}},
	} {
		t.Run(tc.binary, func(t *testing.T) {
			bin := t.TempDir()
			file := filepath.Join(bin, "names.jsonl")
			if err := os.WriteFile(filepath.Join(bin, tc.binary), []byte(environmentRecorder(file)), 0700); err != nil {
				t.Fatal(err)
			}
			proof := filepath.Join(bin, "proof")
			admitRead, admitWrite, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer admitRead.Close()
			defer admitWrite.Close()
			if _, err := admitWrite.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "__supervisor", tc.binary, strconv.FormatInt(time.Now().Add(time.Minute).UnixNano(), 10), "1048576")
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "LANG=C", "HOMELAB_RUN_PROOF=" + proof}
			cmd.ExtraFiles = []*os.File{admitRead}
			wanted := map[string]bool{"PATH": true, "LANG": true, "HOMELAB_RUN_PROOF": true}
			for _, name := range []string{
				"TERM", "HOMELAB_RUN_AGENT_STATE", "HOMELAB_RUN_AGENT_ROOTS", "HOMELAB_RUN_AGENT_TMUX",
				"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "OPENCODE_CONFIG_DIR",
				"CODEX_WORKSPACE", "HOMELAB_RUN_TOKEN",
			} {
				cmd.Env = append(cmd.Env, name+"="+bin)
				wanted[name] = true
			}
			for _, name := range tc.credentials {
				wanted[name] = true
			}
			blocked := append([]string{}, environmentProbeSecrets...)
			blocked = append(blocked, environmentProbeUnknownLocales...)
			blocked = append(blocked, "UNRELATED_SETTING", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_VALUE_0", "SSH_AUTH_SOCK", "LD_PRELOAD")
			for _, name := range blocked {
				cmd.Env = append(cmd.Env, name+"=synthetic-review-only")
			}
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			calls := readEnvironmentNames(t, file)
			if len(calls) != 1 {
				t.Fatal("expected one harness observation")
			}
			for name := range wanted {
				if !calls[0][name] {
					t.Errorf("harness lost approved name %s", name)
				}
			}
			for _, name := range blocked {
				if calls[0][name] && !wanted[name] {
					t.Errorf("harness inherited forbidden name %s", name)
				}
			}
			if data, err := os.ReadFile(proof); err != nil || len(data) == 0 {
				t.Fatal("supervisor did not write its quiescence proof")
			}
		})
	}
}
