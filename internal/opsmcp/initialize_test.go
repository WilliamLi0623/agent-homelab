package opsmcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestX2InitializeLibraryRefusesUnsafeDirectory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"symlink", "ancestor", "mode"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := dir
			if name == "mode" {
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				target = t.TempDir()
				if err := os.Chmod(target, 0700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(dir, "link")
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				dir = link
				if name == "ancestor" {
					if err := os.Mkdir(filepath.Join(target, "child"), 0700); err != nil {
						t.Fatal(err)
					}
					target = filepath.Join(target, "child")
					dir = filepath.Join(dir, "child")
				}
			}
			if err := InitializeJournal(filepath.Join(dir, "journal.json")); err == nil {
				t.Fatal("unsafe journal directory admitted")
			}
			entries, err := os.ReadDir(target)
			if err != nil || len(entries) != 0 {
				t.Fatal("refusal left initialization evidence", err)
			}
		})
	}
}
