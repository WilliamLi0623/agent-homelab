//go:build linux

package execenv

import (
	"os"
	"path/filepath"
	"testing"
)

// prepareSwap creates a substitute directory beside dir and returns a function
// that puts it in place of dir with two renames. The parent keeps its link
// count, and the swap usually falls in the same kernel timestamp tick as the
// setup, so only the identity behind the literal name reveals it.
func prepareSwap(t *testing.T, dir string, populate func(string) error) func() {
	t.Helper()
	next := dir + "-new"
	if err := os.Mkdir(next, 0700); err != nil {
		t.Fatal(err)
	}
	if err := populate(next); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(dir, dir+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenFileRefusesReplacedAncestor(t *testing.T) {
	for i := 0; i < 50; i++ {
		tree, dir, p := fixture(t)
		swap := prepareSwap(t, filepath.Join(dir, "trusted"), func(next string) error {
			return os.WriteFile(filepath.Join(next, "input"), []byte("substitut"), 0600)
		})
		calls := 0
		tree.afterRead = func() { calls++; swap() }
		f, data, err := tree.OpenFile("/trusted/input", p)
		if f != nil {
			f.Close()
		}
		if err != ErrFile || data != nil || calls != 1 {
			t.Fatalf("iteration %d: replaced ancestor accepted", i)
		}
	}
}

func TestCheckDirectoryRefusesReplacement(t *testing.T) {
	for _, kind := range []string{"leaf", "ancestor"} {
		t.Run(kind, func(t *testing.T) {
			for i := 0; i < 50; i++ {
				tree, dir, p := fixture(t)
				trusted := filepath.Join(dir, "trusted")
				leaf := filepath.Join(trusted, "sub")
				if err := os.Mkdir(leaf, 0700); err != nil {
					t.Fatal(err)
				}
				var swap func()
				if kind == "leaf" {
					swap = prepareSwap(t, leaf, func(string) error { return nil })
				} else {
					swap = prepareSwap(t, trusted, func(next string) error {
						return os.Mkdir(filepath.Join(next, "sub"), 0700)
					})
				}
				calls := 0
				tree.afterRead = func() { calls++; swap() }
				if err := tree.CheckDirectory("/trusted/sub", p.UID, p.GID, 0700); err != ErrFile || calls != 1 {
					t.Fatalf("iteration %d: replaced directory accepted", i)
				}
			}
		})
	}
}
