package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/WilliamLi0623/agent-homelab/internal/contractrunner"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("contract-runner", flag.ContinueOnError)
	pythonExe := fs.String("python", "python3", "Python interpreter for contract suites")
	rootFlag := fs.String("root", "", "Repository root (defaults to current working directory)")
	group := fs.Int("group", 0, "Hosted CI contract group (1-6)")
	ciShard := fs.Int("ci-shard", 0, "Run a single tests/ci shard")
	provShard := fs.Int("provisioning-shard", 0, "Run a single tests/provisioning shard")
	suite := fs.String("suite", "", "Run a single unsharded suite (profiles|contracts)")
	partFlag := fs.String("part", "", "Deterministic shard slice K/N (requires -ci-shard or -provisioning-shard)")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: unexpected arguments: %v\n", fs.Args())
		return 2
	}

	modes := 0
	if *group != 0 {
		modes++
	}
	if *ciShard != 0 {
		modes++
	}
	if *provShard != 0 {
		modes++
	}
	if *suite != "" {
		modes++
	}
	if modes > 1 {
		fmt.Fprintln(os.Stderr, "FAIL: contract runner: -group, -ci-shard, -provisioning-shard, and -suite are mutually exclusive")
		return 2
	}

	root := *rootFlag
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
			return 1
		}
		root = wd
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}

	if err := contractrunner.ValidatePartition(absRoot); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}

	part, err := contractrunner.ParsePart(*partFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}
	if part != nil && *ciShard == 0 && *provShard == 0 {
		fmt.Fprintln(os.Stderr, "FAIL: contract runner: -part requires -ci-shard or -provisioning-shard")
		return 1
	}

	if *ciShard != 0 {
		if *ciShard < 1 || *ciShard > len(contractrunner.CIShards) {
			fmt.Fprintf(os.Stderr, "FAIL: contract runner: invalid ci-shard: %d\n", *ciShard)
			return 1
		}
		return execDirect(*pythonExe, absRoot, "ci", *partFlag, contractrunner.CIShards[*ciShard-1])
	}
	if *provShard != 0 {
		if *provShard < 1 || *provShard > len(contractrunner.ProvisioningShards) {
			fmt.Fprintf(os.Stderr, "FAIL: contract runner: invalid provisioning-shard: %d\n", *provShard)
			return 1
		}
		return execDirect(*pythonExe, absRoot, "provisioning", *partFlag, contractrunner.ProvisioningShards[*provShard-1])
	}
	if *suite != "" {
		mods, ok := contractrunner.SuiteModules[*suite]
		if !ok {
			fmt.Fprintf(os.Stderr, "FAIL: contract runner: unknown suite: %s\n", *suite)
			return 1
		}
		return execDirect(*pythonExe, absRoot, *suite, "", mods)
	}

	tasks := contractrunner.ContractTasks(absRoot, *pythonExe)
	if err := contractrunner.ValidateGroups(tasks); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}
	if *group != 0 {
		tasks, err = contractrunner.GroupTasks(tasks, *group)
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
			return 1
		}
	}

	output, err := os.MkdirTemp("", "contract-runner-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}
	fmt.Printf("Contract logs: %s\n", output)
	code, err := contractrunner.RunTasks(tasks, absRoot, output, contractrunner.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}
	return code
}

func execDirect(pythonExe, root, directory, partSpec string, modules []string) int {
	argv := contractrunner.UnittestCommand(pythonExe, root, directory, partSpec, modules)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "FAIL: contract runner: %v\n", err)
		return 1
	}
	return 0
}
