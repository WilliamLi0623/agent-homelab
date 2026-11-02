//go:build !linux

package main

import (
	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
	"os"
)

func openPreparationRoot(string, uint32) (*os.File, error) { return nil, execenv.ErrFile }
func prepareKind(config, dependencies, string, string, []string, []byte) (string, int) {
	return "refused process", 1
}
