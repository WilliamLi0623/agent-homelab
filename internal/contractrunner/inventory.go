package contractrunner

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const MaxProcesses = 6

// CIShards holds the measured tests/ci module partition. Every test*.py under
// tests/ci must appear exactly once.
var CIShards = [][]string{
	{"test_runner_bootstrap"},
	{"test_runner_drain"},
	{"test_runner_hardening"},
	{"test_runner_admission"},
	{"test_runner_identity"},
	{"test_runner_identity_mutations"},
	{"test_workflow_policy"},
	{"test_history_ranges"},
	{"test_runner_jit"},
	{"test_runner_revocation"},
	{"test_runner_update"},
	{"test_active_gates"},
	{"test_runner_identity_fix"},
	{"test_scope_decision"},
	{"test_runner_witness_liveness"},
	{"test_runner_scan_cost"},
	{"test_runner_scan_benchmark"},
	{"test_inert_paths"},
	{"test_runner_runnerfix"},
	{"test_runner_runnerfix_mixed"},
}

// CISlots reserves four executing workers for dedicated Pool-bearing modules
// and one slot for single-worker modules.
var CISlots = []int{1, 1, 4, 4, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}

// CIShardParts splits large single-module tests/ci shards into disjoint parts
// (1-based shard index -> total parts). Shard 3 (test_runner_hardening) stays
// unsplit so its single Pool(4) does not contend with a second Pool(4).
var CIShardParts = map[int]int{
	4: 3,
	7: 2,
}

// ProvisioningShards holds the measured tests/provisioning module partition.
var ProvisioningShards = [][]string{
	{"test_dual_site_cli"},
	{"test_worker_image"},
	{"test_preflight"},
	{"test_ansible_deploy"},
	{"test_s0l_firewall_window"},
	{"test_reproducible", "test_k3s_addons", "test_hermes_artifacts"},
}

// ProvisioningShardParts splits large tests/provisioning shards into disjoint parts.
var ProvisioningShardParts = map[int]int{
	1: 3,
}

// SuiteModules holds the remaining unsharded contract suites.
var SuiteModules = map[string][]string{
	"profiles":  {"test_ops_config", "test_templates"},
	"contracts": {"test_recovery_manifest", "test_verify_tree"},
}

// CIGroups partitions all contract tasks across the six hosted Verify matrix groups.
var CIGroups = [][]string{
	{
		"Test ci contracts (shard 4, part 1/3)",
		"Test ci contracts (shard 4, part 2/3)",
		"Test ci contracts (shard 4, part 3/3)",
		"Test ci contracts (shard 12)",
		"Test ci contracts (shard 13)",
		"Test ci contracts (shard 18)",
	},
	{
		"Test ci contracts (shard 7, part 1/2)",
		"Test ci contracts (shard 7, part 2/2)",
		"Test ci contracts (shard 9)",
		"Test ci contracts (shard 14)",
		"Test ci contracts (shard 15)",
		"Test ci contracts (shard 17)",
		"Test provisioning contracts (shard 5)",
	},
	{
		"Test ci contracts (shard 3)",
		"Test ci contracts (shard 10)",
		"Test ci contracts (shard 11)",
		"Test ci contracts (shard 16)",
		"Test provisioning contracts (shard 3)",
	},
	{
		"Test provisioning contracts (shard 1, part 1/3)",
		"Test provisioning contracts (shard 1, part 2/3)",
		"Test provisioning contracts (shard 1, part 3/3)",
		"Test ci contracts (shard 2)",
		"Offline synthetic site a",
	},
	{
		"Test provisioning contracts (shard 6)",
		"Test ci contracts (shard 1)",
		"Test ci contracts (shard 6)",
		"Test profiles contracts",
		"Offline synthetic site b",
	},
	{
		"Test ci contracts (shard 5)",
		"Test ci contracts (shard 19)",
		"Test ci contracts (shard 8)",
		"Test ci contracts (shard 20)",
		"Test provisioning contracts (shard 2)",
		"Test provisioning contracts (shard 4)",
		"Test recovery contracts",
	},
}

// UnittestShardScript runs one Python unittest module list with strict
// inventory checking and optional deterministic K/N test-case partitioning.
const UnittestShardScript = `from collections import Counter
from pathlib import Path
import sys
import unittest

root = Path(sys.argv[1]).resolve()
directory = sys.argv[2]
part_spec = sys.argv[3]
modules = sys.argv[4:]
path = root / 'tests' / directory
sys.path.insert(0, str(path))

def test_key(test):
    module = sys.modules[type(test).__module__]
    return str(Path(module.__file__).resolve()), test.id()

def test_cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from test_cases(test)
        else:
            yield test

class InventoryResult(unittest.TextTestResult):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.executed = Counter()

    def startTest(self, test):
        self.executed[test_key(test)] += 1
        super().startTest(test)

suite = unittest.TestSuite()
expected_files = {str((path / (name.replace('.', '/') + '.py')).resolve()) for name in modules}
for module in modules:
    tests = unittest.defaultTestLoader.loadTestsFromName(module)
    if tests.countTestCases() == 0:
        print('FAIL: empty contract test module: ' + module, file=sys.stderr)
        sys.exit(1)
    suite.addTest(tests)

selected = Counter(test_key(test) for test in test_cases(suite))
if (len(modules) != len(set(modules)) or {key[0] for key in selected} != expected_files
        or any(count != 1 for count in selected.values())):
    print('FAIL: selected test inventory contains missing, foreign or duplicate tests', file=sys.stderr)
    sys.exit(1)

if part_spec:
    idx_s, tot_s = part_spec.split('/')
    index, total = int(idx_s), int(tot_s)
    ordered = sorted(test_cases(suite), key=test_key)
    chosen = [test for i, test in enumerate(ordered) if i % total == index - 1]
    if not chosen:
        print(f'FAIL: empty shard part {index}/{total}', file=sys.stderr)
        sys.exit(1)
    suite = unittest.TestSuite(chosen)
    selected = Counter(test_key(test) for test in chosen)

result = unittest.TextTestRunner(verbosity=2, resultclass=InventoryResult).run(suite)
if result.executed != selected:
    print('FAIL: executed test inventory differs from selected tests', file=sys.stderr)
    sys.exit(1)
print(f'Inventory {directory}: {len(modules)} modules, {result.testsRun} tests', flush=True)
sys.exit(int(not result.wasSuccessful()))
`

// Part represents a 1-based K/N shard slice.
type Part struct {
	Index int
	Total int
}

// ParsePart validates a "K/N" string where N >= 2 and 1 <= K <= N.
func ParsePart(value string) (*Part, error) {
	if value == "" {
		return nil, nil
	}
	pieces := strings.Split(value, "/")
	if len(pieces) != 2 {
		return nil, fmt.Errorf("invalid shard part: %s", value)
	}
	index, err1 := strconv.Atoi(pieces[0])
	total, err2 := strconv.Atoi(pieces[1])
	if err1 != nil || err2 != nil || total < 2 || index < 1 || index > total {
		return nil, fmt.Errorf("invalid shard part bounds: %s", value)
	}
	return &Part{Index: index, Total: total}, nil
}

// Task describes one bounded executable contract task.
type Task struct {
	Name    string
	Command []string
	Slots   int
}

// ValidatePartition checks that CIShards, ProvisioningShards, and SuiteModules
// cover every discovered test*.py under tests/{ci,provisioning,profiles,contracts}
// exactly once, with valid slot and part definitions.
func ValidatePartition(root string) error {
	if len(CIShards) == 0 {
		return fmt.Errorf("CI partition must contain nonempty shards")
	}
	for _, g := range CIShards {
		if len(g) == 0 {
			return fmt.Errorf("CI partition must contain nonempty shards")
		}
	}
	if len(ProvisioningShards) == 0 {
		return fmt.Errorf("provisioning partition must contain nonempty shards")
	}
	for _, g := range ProvisioningShards {
		if len(g) == 0 {
			return fmt.Errorf("provisioning partition must contain nonempty shards")
		}
	}
	if len(CIShards) != len(CISlots) {
		return fmt.Errorf("CI shard slot inventory is invalid")
	}
	for _, s := range CISlots {
		if s != 1 && s != 2 && s != 4 {
			return fmt.Errorf("CI shard slot inventory is invalid")
		}
	}
	for idx, total := range CIShardParts {
		if idx < 1 || idx > len(CIShards) || total < 2 {
			return fmt.Errorf("CI shard part inventory is invalid")
		}
	}
	for idx, total := range ProvisioningShardParts {
		if idx < 1 || idx > len(ProvisioningShards) || total < 2 {
			return fmt.Errorf("provisioning shard part inventory is invalid")
		}
	}

	inventories := map[string][]string{
		"ci":           flatten(CIShards),
		"provisioning": flatten(ProvisioningShards),
	}
	for suite, mods := range SuiteModules {
		inventories[suite] = append([]string(nil), mods...)
	}
	if len(inventories) != 4 {
		return fmt.Errorf("contract suite inventory is incomplete")
	}
	for _, requiredSuite := range []string{"ci", "profiles", "provisioning", "contracts"} {
		names, ok := inventories[requiredSuite]
		if !ok {
			return fmt.Errorf("contract suite inventory is incomplete")
		}
		dir := filepath.Join(root, "tests", requiredSuite)
		discovered, err := discoverTestFiles(dir)
		if err != nil {
			return fmt.Errorf("cannot scan %s: %w", requiredSuite, err)
		}
		if len(discovered) == 0 {
			return fmt.Errorf("%s inventory must cover every test module exactly once", requiredSuite)
		}
		counts := map[string]int{}
		for _, name := range names {
			rel := strings.ReplaceAll(name, ".", "/") + ".py"
			counts[rel]++
		}
		if len(counts) != len(discovered) {
			return fmt.Errorf("%s inventory must cover every test module exactly once", requiredSuite)
		}
		for rel, c := range counts {
			if c != 1 || !discovered[rel] {
				return fmt.Errorf("%s inventory must cover every test module exactly once", requiredSuite)
			}
		}
	}
	return nil
}

// ValidateGroups checks that CIGroups lists every contract task exactly once.
func ValidateGroups(tasks []Task) error {
	if len(CIGroups) == 0 {
		return fmt.Errorf("CI task groups must list every contract task exactly once")
	}
	taskNames := make([]string, 0, len(tasks))
	for _, t := range tasks {
		taskNames = append(taskNames, t.Name)
	}
	var grouped []string
	seen := map[string]bool{}
	for _, g := range CIGroups {
		if len(g) == 0 {
			return fmt.Errorf("CI task groups must list every contract task exactly once")
		}
		for _, name := range g {
			if seen[name] {
				return fmt.Errorf("CI task groups must list every contract task exactly once")
			}
			seen[name] = true
			grouped = append(grouped, name)
		}
	}
	sort.Strings(taskNames)
	sort.Strings(grouped)
	if len(taskNames) != len(grouped) {
		return fmt.Errorf("CI task groups must list every contract task exactly once")
	}
	for i := range taskNames {
		if taskNames[i] != grouped[i] {
			return fmt.Errorf("CI task groups must list every contract task exactly once")
		}
	}
	return nil
}

// UnittestCommand builds the argv to execute one Python unittest shard/part.
func UnittestCommand(pythonExe, root, directory, partSpec string, modules []string) []string {
	cmd := []string{pythonExe, "-B", "-c", UnittestShardScript, root, directory, partSpec}
	return append(cmd, modules...)
}

// ContractTasks builds the full ordered task inventory.
func ContractTasks(root, pythonExe string) []Task {
	var tasks []Task
	for i, slots := range CISlots {
		parts := CIShardParts[i+1]
		if parts <= 1 {
			tasks = append(tasks, Task{
				Name:    fmt.Sprintf("Test ci contracts (shard %d)", i+1),
				Command: UnittestCommand(pythonExe, root, "ci", "", CIShards[i]),
				Slots:   slots,
			})
		} else {
			partSlots := 1
			if slots == 4 {
				partSlots = 2
			}
			for p := 1; p <= parts; p++ {
				spec := fmt.Sprintf("%d/%d", p, parts)
				tasks = append(tasks, Task{
					Name:    fmt.Sprintf("Test ci contracts (shard %d, part %s)", i+1, spec),
					Command: UnittestCommand(pythonExe, root, "ci", spec, CIShards[i]),
					Slots:   partSlots,
				})
			}
		}
	}
	for i := range ProvisioningShards {
		parts := ProvisioningShardParts[i+1]
		if parts <= 1 {
			tasks = append(tasks, Task{
				Name:    fmt.Sprintf("Test provisioning contracts (shard %d)", i+1),
				Command: UnittestCommand(pythonExe, root, "provisioning", "", ProvisioningShards[i]),
				Slots:   1,
			})
		} else {
			for p := 1; p <= parts; p++ {
				spec := fmt.Sprintf("%d/%d", p, parts)
				tasks = append(tasks, Task{
					Name:    fmt.Sprintf("Test provisioning contracts (shard %d, part %s)", i+1, spec),
					Command: UnittestCommand(pythonExe, root, "provisioning", spec, ProvisioningShards[i]),
					Slots:   1,
				})
			}
		}
	}
	for _, spec := range []struct{ label, dir string }{
		{"profiles", "profiles"},
		{"recovery", "contracts"},
	} {
		tasks = append(tasks, Task{
			Name:    fmt.Sprintf("Test %s contracts", spec.label),
			Command: UnittestCommand(pythonExe, root, spec.dir, "", SuiteModules[spec.dir]),
			Slots:   1,
		})
	}
	for _, site := range []string{"a", "b"} {
		tasks = append(tasks, Task{
			Name: fmt.Sprintf("Offline synthetic site %s", site),
			Command: []string{
				pythonExe, "-B", "tools/provisioning/preflight.py",
				"--offline",
				"--manifest", fmt.Sprintf("tests/provisioning/fixtures/site-%s.json", site),
				"--artifact-dir", fmt.Sprintf("tests/provisioning/fixtures/artifacts-%s", site),
			},
			Slots: 1,
		})
	}
	return tasks
}

// GroupTasks filters tasks to the 1-based CI group number.
func GroupTasks(tasks []Task, group int) ([]Task, error) {
	if group < 1 || group > len(CIGroups) {
		return nil, fmt.Errorf("invalid contract group: %d", group)
	}
	allowed := map[string]bool{}
	for _, name := range CIGroups[group-1] {
		allowed[name] = true
	}
	var filtered []Task
	for _, t := range tasks {
		if allowed[t.Name] {
			filtered = append(filtered, t)
		}
	}
	return filtered, nil
}

func flatten(groups [][]string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func discoverTestFiles(dir string) (map[string]bool, error) {
	found := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "test") && strings.HasSuffix(name, ".py") {
			rel, relErr := filepath.Rel(dir, path)
			if relErr != nil {
				return relErr
			}
			found[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	return found, err
}
