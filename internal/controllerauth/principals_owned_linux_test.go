//go:build linux

package controllerauth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// privateFixtureDir resolves the temporary directory so a symlinked TMPDIR
// does not look like the symlinked parent the owned-file walk refuses.
func privateFixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func ownedFixture(t *testing.T, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(privateFixtureDir(t), "principals.json")
	if err := os.WriteFile(p, encode(t, []any{validEntry()}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadOwnedPrincipalsFileAcceptsPrivateFile(t *testing.T) {
	auth, err := LoadOwnedPrincipalsFile(ownedFixture(t, 0o600), uint32(os.Geteuid()))
	if err != nil || !auth.Valid() {
		t.Fatalf("owned 0600 principals file refused: %v", err)
	}
}

// The principals file must meet the execution configuration's standard:
// expected owner, mode exactly 0600, one link, no symlink anywhere on the path.
func TestLoadOwnedPrincipalsFileRefusesUntrustedFiles(t *testing.T) {
	uid := uint32(os.Geteuid())
	for name, setup := range map[string]func(t *testing.T) (string, uint32){
		"wrong-owner":    func(t *testing.T) (string, uint32) { return ownedFixture(t, 0o600), uid + 1 },
		"group-readable": func(t *testing.T) (string, uint32) { return ownedFixture(t, 0o640), uid },
		"group-writable": func(t *testing.T) (string, uint32) { return ownedFixture(t, 0o620), uid },
		"world-readable": func(t *testing.T) (string, uint32) { return ownedFixture(t, 0o604), uid },
		"second-link": func(t *testing.T) (string, uint32) {
			p := ownedFixture(t, 0o600)
			if err := os.Link(p, p+".second"); err != nil {
				t.Fatal(err)
			}
			return p, uid
		},
		"final-symlink": func(t *testing.T) (string, uint32) {
			p := ownedFixture(t, 0o600)
			link := filepath.Join(filepath.Dir(p), "link.json")
			if err := os.Symlink(p, link); err != nil {
				t.Fatal(err)
			}
			return link, uid
		},
		"parent-symlink": func(t *testing.T) (string, uint32) {
			p := ownedFixture(t, 0o600)
			alias := filepath.Join(privateFixtureDir(t), "alias")
			if err := os.Symlink(filepath.Dir(p), alias); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(alias, filepath.Base(p)), uid
		},
		"relative":  func(t *testing.T) (string, uint32) { return "principals.json", uid },
		"directory": func(t *testing.T) (string, uint32) { return privateFixtureDir(t), uid },
		"missing": func(t *testing.T) (string, uint32) {
			return filepath.Join(privateFixtureDir(t), "missing.json"), uid
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, owner := setup(t)
			_, err := LoadOwnedPrincipalsFile(path, owner)
			if !errors.Is(err, ErrPrincipalsFileUntrusted) {
				t.Fatalf("untrusted principals file: err=%v, want ErrPrincipalsFileUntrusted", err)
			}
			if strings.Contains(err.Error(), path) {
				t.Fatal("refusal exposed the path")
			}
		})
	}
}

func TestLoadOwnedPrincipalsFileStillValidatesContent(t *testing.T) {
	p := filepath.Join(privateFixtureDir(t), "principals.json")
	if err := os.WriteFile(p, []byte(`[{"name":"x","token":"private-value"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOwnedPrincipalsFile(p, uint32(os.Geteuid()))
	if err == nil || errors.Is(err, ErrPrincipalsFileUntrusted) || strings.Contains(err.Error(), "private-value") {
		t.Fatalf("invalid content: %v", err)
	}
}
