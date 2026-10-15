package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "__worker" {
		if len(os.Args) != 5 {
			os.Exit(2)
		}
		store := configuredStore()
		if err := store.Worker(os.Args[2], os.Args[3], os.Args[4]); err != nil {
			os.Exit(1)
		}
		return
	}
	c, err := ParseCommand(os.Getenv("SSH_ORIGINAL_COMMAND"))
	if err != nil {
		fmt.Fprintln(os.Stderr, diagnostic("invalid_command"))
		os.Exit(2)
	}
	out, err := configuredStore().Execute(c)
	if err != nil {
		if errors.Is(err, ErrOutcomeUncertain) {
			fmt.Print(out)
			fmt.Fprintln(os.Stderr, diagnostic("outcome_uncertain"))
			os.Exit(3)
		}
		fmt.Fprintln(os.Stderr, diagnostic("operation_failed"))
		os.Exit(1)
	}
	fmt.Print(out)
}

func configuredStore() *Store {
	root := os.Getenv("HOMELAB_RUN_AGENT_STATE")
	if root == "" {
		root = filepath.Join(os.TempDir(), "homelab-run-agent")
	}
	roots := strings.Split(os.Getenv("HOMELAB_RUN_AGENT_ROOTS"), string(os.PathListSeparator))
	if len(roots) == 1 && roots[0] == "" {
		roots = nil
	}
	return NewStore(root, roots, os.Getenv("HOMELAB_RUN_AGENT_TMUX"), "")
}
