package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Cross the real Start -> tmux -> __worker -> supervisor -> harness boundary.
// The tmux substitute executes the exact received shell command in the received
// environment; only negative controls deliberately remove/change a trusted pin.
func TestW1LaunchCarriesDeploymentPins(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "run-agent")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = os.Environ()
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v: %s", err, b)
	}
	for _, tc := range []struct {
		name, harness, tamper string
	}{
		{"codex", "codex", ""},
		{"claude-code", "claude-code", ""},
		{"opencode", "opencode", ""},
		{"missing-host", "codex", "unset HOMELAB_RUN_AGENT_HOST\n"},
		{"wrong-host", "codex", "export HOMELAB_RUN_AGENT_HOST=pve-node\n"},
		{"missing-worker-id", "codex", "unset HOMELAB_RUN_AGENT_WORKER_ID\n"},
		{"wrong-worker-id", "codex", "export HOMELAB_RUN_AGENT_WORKER_ID=3001\n"},
		{"malformed-worker-id", "codex", "export HOMELAB_RUN_AGENT_WORKER_ID=invalid\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			c.Harness, c.Request.Harness = tc.harness, tc.harness
			dir := filepath.Dir(s.tmux)
			transportEnv := filepath.Join(dir, "transport-env")
			harnessEnv := filepath.Join(dir, "harness-env")
			promptPath := filepath.Join(dir, "prompt")
			launches := filepath.Join(dir, "launches")
			// No login shell, ambient profile or environment repair. Emulate
			// tmux's -c working directory and single shell-command argument.
			tmux := "#!/bin/sh\nset -eu\n" +
				"test \"$#\" -eq 9\ntest \"$3\" = new-session\ntest \"$7\" = -c\n" +
				"printf 'start\\n' >> " + shellQuote(launches) + "\n" +
				"env > " + shellQuote(transportEnv) + "\n" +
				tc.tamper + "cd \"$8\"\n"
			// Start's argv is -L socket new-session -d -s session -c cwd command.
			tmux += "exec /bin/sh -c \"$9\"\n"
			if err := os.WriteFile(s.tmux, []byte(tmux), 0700); err != nil {
				t.Fatal(err)
			}
			harness := "#!/bin/sh\nset -eu\nenv > " + shellQuote(harnessEnv) + "\n" +
				"for arg do :; done\nprintf '%s' \"$arg\" > " + shellQuote(promptPath) + "\n"
			if err := os.WriteFile(filepath.Join(dir, s.binaries[tc.harness]), []byte(harness), 0700); err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(c.Request)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			start := exec.CommandContext(ctx, binary)
			start.Env = []string{
				"PATH=" + dir + ":/usr/bin:/bin", "LANG=C", "TERM=dumb",
				"SSH_ORIGINAL_COMMAND=start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b),
				"HOMELAB_RUN_AGENT_STATE=" + s.root, "HOMELAB_RUN_AGENT_ROOTS=" + c.Worktree,
				"HOMELAB_RUN_AGENT_TMUX=" + s.tmux,
				"HOMELAB_RUN_AGENT_HOST=example.invalid", "HOMELAB_RUN_AGENT_WORKER_ID=3000",
				// All credentials and caller state below are synthetic.
				"OPENAI_API_KEY=synthetic-openai", "CODEX_API_KEY=synthetic-codex",
				"ANTHROPIC_API_KEY=synthetic-anthropic", "CLAUDE_CODE_OAUTH_TOKEN=synthetic-claude",
				"OPENCODE_SERVER_PASSWORD=synthetic-opencode",
				"HOMELAB_RUN_AGENT_EXTRA=synthetic-private", "UNRELATED_SECRET=synthetic-private",
				"HOME=/untrusted", "CODEX_HOME=/untrusted", "HOMELAB_RUN_TOKEN=synthetic-caller",
				"HOMELAB_RUN_PROOF=/untrusted",
			}
			start.WaitDelay = time.Second
			out, startErr := start.CombinedOutput()
			r, err := s.read(c.RunID)
			if err != nil {
				t.Fatal(err)
			}
			launchBytes, err := os.ReadFile(launches)
			if err != nil || string(launchBytes) != "start\n" {
				t.Fatal("expected exactly one tmux submission", err)
			}
			if tc.tamper != "" {
				exit, ok := startErr.(*exec.ExitError)
				if !ok || exit.ExitCode() != 3 || r.WorkerStarted || r.State != "outcome_uncertain" {
					t.Fatalf("untrusted worker pins accepted: err=%v started=%v state=%s", startErr, r.WorkerStarted, r.State)
				}
				if _, err := os.Stat(promptPath); !os.IsNotExist(err) {
					t.Fatal("invalid worker identity reached harness", err)
				}
				if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
					t.Fatal("uncertain launch lost its lease", err)
				}
				return
			}
			if startErr != nil || !r.WorkerStarted || r.State != "finished" || !r.Quiescent || r.LiveProcesses != 0 || r.ExitCode == nil || *r.ExitCode != 0 {
				t.Fatalf("valid native launch failed: err=%v started=%v state=%s (%d diagnostic bytes)", startErr, r.WorkerStarted, r.State, len(out))
			}
			prompt, err := os.ReadFile(promptPath)
			if err != nil || string(prompt) != "fixture\n" {
				t.Fatal("bound objective did not reach harness", err)
			}
			readEnv := func(path string) map[string]string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				env := map[string]string{}
				for _, line := range strings.Split(string(b), "\n") {
					if k, v, ok := strings.Cut(line, "="); ok {
						env[k] = v
					}
				}
				return env
			}
			transport, final := readEnv(transportEnv), readEnv(harnessEnv)
			for k, want := range map[string]string{
				"HOMELAB_RUN_AGENT_HOST": "example.invalid", "HOMELAB_RUN_AGENT_WORKER_ID": "3000",
				"HOMELAB_RUN_AGENT_STATE": s.root, "HOMELAB_RUN_AGENT_ROOTS": c.Worktree,
				"HOMELAB_RUN_AGENT_TMUX": s.tmux, "PATH": dir + ":/usr/bin:/bin", "LANG": "C", "TERM": "dumb",
			} {
				if transport[k] != want {
					t.Errorf("tmux lost configured %s", k)
				}
			}
			for _, env := range []map[string]string{transport, final} {
				for _, k := range []string{"SSH_ORIGINAL_COMMAND", "HOMELAB_RUN_AGENT_EXTRA", "UNRELATED_SECRET"} {
					if _, ok := env[k]; ok {
						t.Errorf("launch inherited unapproved %s", k)
					}
				}
				for k, selected := range map[string]bool{
					"OPENAI_API_KEY": tc.harness == "codex", "CODEX_API_KEY": tc.harness == "codex",
					"ANTHROPIC_API_KEY": tc.harness == "claude-code", "CLAUDE_CODE_OAUTH_TOKEN": tc.harness == "claude-code",
					"OPENCODE_SERVER_PASSWORD": tc.harness == "opencode",
				} {
					if _, present := env[k]; present != selected {
						t.Errorf("incorrect credential routing for %s", k)
					}
				}
			}
			for k, leaf := range map[string]string{"HOME": "home", "CODEX_HOME": "codex", "CLAUDE_CONFIG_DIR": "claude", "XDG_CONFIG_HOME": "config", "OPENCODE_CONFIG_DIR": "opencode"} {
				if _, ok := transport[k]; ok || final[k] != filepath.Join(s.runDir(c.RunID), leaf) {
					t.Errorf("caller state replaced private %s", k)
				}
			}
			if transport["HOMELAB_RUN_TOKEN"] != "" || transport["HOMELAB_RUN_PROOF"] != "" ||
				final["HOMELAB_RUN_TOKEN"] != r.Token || final["HOMELAB_RUN_PROOF"] != r.ProofPath || final["CODEX_WORKSPACE"] != c.Worktree {
				t.Fatal("run identity did not originate at the worker")
			}
		})
	}
}
