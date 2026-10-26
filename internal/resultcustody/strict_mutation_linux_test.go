//go:build linux

package resultcustody

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Remove the strict object check in a compiler overlay, never in the source
// tree. The hostile cases must fail individually; an unrelated build/test error
// is not evidence that this mutation was caught.
func TestX5StrictObjectMutationGuard(t *testing.T) {
	source, err := filepath.Abs("storage.go")
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	check := "\t\t{\"fsck\", \"--full\", \"--strict\", \"--no-reflogs\", r.Base, r.Result},\n"
	if strings.Count(string(original), check) != 1 {
		t.Fatal("strict-object mutation target changed")
	}
	dir := t.TempDir()
	mutant := filepath.Join(dir, "storage.go")
	if err := os.WriteFile(mutant, []byte(strings.Replace(string(original), check, "", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{source: mutant}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-overlay="+overlay, ".", "-run", "^(TestX5HostileBundles|TestX5DescendantGitObjects)$", "-count=1", "-v")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("strict object check removal survived hostile bundle regressions")
	}
	for _, name := range []string{"TestX5HostileBundles/git-config-object", "TestX5HostileBundles/git-hook-object", "TestX5DescendantGitObjects/config", "TestX5DescendantGitObjects/hooks"} {
		if !strings.Contains(string(output), "--- FAIL: "+name+" ") {
			t.Fatalf("mutation not detected by %s:\n%s", name, output)
		}
	}
	if !strings.Contains(string(output), "--- PASS: TestX5DescendantGitObjects/benign ") {
		t.Fatalf("benign descendant control failed:\n%s", output)
	}
	t.Log("removing strict fsck was caught by all four descendant hostile-object cases; benign control passed")
}
