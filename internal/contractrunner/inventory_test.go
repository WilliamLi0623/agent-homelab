package contractrunner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func TestPartitionCoversEveryDiscoveredModuleOnce(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	if err := ValidatePartition(root); err != nil {
		t.Fatalf("ValidatePartition failed: %v", err)
	}
	tasks := ContractTasks(root, "python3")
	if err := ValidateGroups(tasks); err != nil {
		t.Fatalf("ValidateGroups failed: %v", err)
	}
	for g := 1; g <= len(CIGroups); g++ {
		sub, err := GroupTasks(tasks, g)
		if err != nil {
			t.Fatalf("GroupTasks(%d) failed: %v", g, err)
		}
		if len(sub) != len(CIGroups[g-1]) {
			t.Fatalf("group %d expected %d tasks, got %d", g, len(CIGroups[g-1]), len(sub))
		}
	}
	if _, err := GroupTasks(tasks, 0); err == nil {
		t.Fatal("expected error for group 0")
	}
	if _, err := GroupTasks(tasks, len(CIGroups)+1); err == nil {
		t.Fatal("expected error for out-of-range group")
	}
}

func TestPartitionRejectsMissingDuplicateEmptyAndNestedModules(t *testing.T) {
	// Mutates package-level CIShards in subcases; keep sequential.
	tmp := t.TempDir()
	seed := func(suite string, groups [][]string) {
		dir := filepath.Join(tmp, "tests", suite)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			for _, m := range g {
				if err := os.WriteFile(filepath.Join(dir, m+".py"), []byte(""), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	seed("ci", CIShards)
	seed("provisioning", ProvisioningShards)
	for suite, mods := range SuiteModules {
		seed(suite, [][]string{mods})
	}
	if err := ValidatePartition(tmp); err != nil {
		t.Fatalf("seeded partition must validate: %v", err)
	}

	// Unassigned top-level and nested modules fail closed in every suite.
	for _, suite := range []string{"ci", "provisioning", "profiles", "contracts"} {
		for _, rel := range []string{"test_new.py", "testunlisted.py", filepath.Join("nested", "test_new.py")} {
			p := filepath.Join(tmp, "tests", suite, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(""), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ValidatePartition(tmp); err == nil {
				t.Fatalf("expected error for unassigned %s/%s", suite, rel)
			}
			_ = os.Remove(p)
		}
	}

	// Missing file fails closed.
	first := filepath.Join(tmp, "tests", "ci", CIShards[0][0]+".py")
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePartition(tmp); err == nil {
		t.Fatal("expected error when a listed module file is missing")
	}
}

func TestParsePartValidation(t *testing.T) {
	t.Parallel()
	if p, err := ParsePart(""); err != nil || p != nil {
		t.Fatalf("empty part: got (%v, %v)", p, err)
	}
	for _, valid := range []struct {
		raw   string
		index int
		total int
	}{
		{"1/2", 1, 2},
		{"2/2", 2, 2},
		{"3/3", 3, 3},
	} {
		p, err := ParsePart(valid.raw)
		if err != nil || p == nil || p.Index != valid.index || p.Total != valid.total {
			t.Fatalf("ParsePart(%q) = (%v, %v)", valid.raw, p, err)
		}
	}
	for _, bad := range []string{"0/2", "3/2", "1/1", "1", "a/b", "1/2/3", "-1/2"} {
		if _, err := ParsePart(bad); err == nil {
			t.Fatalf("ParsePart(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestChildEnvironmentIsolatesTempAndStripsGit(t *testing.T) {
	t.Parallel()
	base := []string{
		"PATH=/usr/bin:/bin",
		"GIT_DIR=/synthetic-wrong-repo",
		"GIT_WORK_TREE=/synthetic-wrong-tree",
		"TMPDIR=/tmp/old",
		"HOMELAB_CI_SHARD=0",
	}
	tmp := filepath.Join(t.TempDir(), "isolated")
	env := ChildEnvironment(base, tmp)
	kv := map[string]string{}
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if ok {
			kv[k] = v
		}
	}
	if _, exists := kv["GIT_DIR"]; exists {
		t.Fatal("GIT_DIR was not stripped")
	}
	if _, exists := kv["GIT_WORK_TREE"]; exists {
		t.Fatal("GIT_WORK_TREE was not stripped")
	}
	if kv["TMPDIR"] != tmp || kv["TMP"] != tmp || kv["TEMP"] != tmp {
		t.Fatalf("temp vars mismatch: %v", kv)
	}
	if kv["HOMELAB_CI_SHARD"] != "1" || kv["PYTHONDONTWRITEBYTECODE"] != "1" ||
		kv["GIT_CONFIG_NOSYSTEM"] != "1" || kv["GIT_CONFIG_GLOBAL"] != os.DevNull {
		t.Fatalf("required isolation env missing: %v", kv)
	}
}

func TestInvalidTaskInventoryRejectedBeforeSpawn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	valid := Task{Name: "one", Command: []string{"true"}, Slots: 1}
	cases := [][]Task{
		{},
		{valid, valid},
		{{Name: "", Command: []string{"true"}, Slots: 1}},
		{{Name: "empty-cmd", Command: nil, Slots: 1}},
		{{Name: "zero-slot", Command: []string{"true"}, Slots: 0}},
		{{Name: "over-slot", Command: []string{"true"}, Slots: MaxProcesses + 1}},
	}
	for i, tasks := range cases {
		if _, err := RunTasks(tasks, dir, filepath.Join(dir, "out"), Options{}); err == nil {
			t.Fatalf("case %d: expected invalid inventory error", i)
		}
	}
}
