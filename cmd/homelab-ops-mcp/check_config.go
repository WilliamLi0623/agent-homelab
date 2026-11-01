package main

import (
	"errors"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

func checkConfig() error {
	return checkConfigWithEnvironment(processEnvironment(), nil)
}

// afterLoad is a per-call test seam; production always passes nil.
func checkConfigWithEnvironment(env map[string]string, afterLoad func()) error {
	// LoadConfig includes X1's six trust inputs, their digests and custody
	// separation. All of these checks read existing files only.
	config, err := opsmcp.LoadConfig(env)
	if err != nil {
		return err
	}
	if afterLoad != nil {
		afterLoad()
	}
	if err := config.CheckProductionPins(); err != nil {
		return err
	}
	// CheckAdmission locks the existing witness inode without O_CREAT and
	// validates the journal without changing evidence. No adapters or audit
	// sink are constructed on this path.
	return opsmcp.NewServer(nil, nil, config, opsmcp.NullAudit()).CheckAdmission()
}

func checkConfigRefusal(err error) (string, int) {
	code := opsmcp.ExitCodeFor(err)
	if code == 0 {
		code = 1
	}
	var admission *opsmcp.AdmissionError
	if errors.As(err, &admission) {
		// Error supplies the existing closed category set, including its safe
		// fallback for an unknown Reason. Never print underlying diagnostics.
		return strings.TrimPrefix(admission.Error(), "admission_refused: "), code
	}
	var config *opsmcp.ConfigError
	if errors.As(err, &config) {
		return config.Input, code // ConfigError carries fixed input names only.
	}
	if errors.Is(err, opsmcp.ErrOutcomeUncertain) {
		return "outcome_uncertain", code
	}
	return "config", code
}
