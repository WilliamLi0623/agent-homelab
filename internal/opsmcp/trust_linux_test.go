//go:build linux

package opsmcp

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

// These component tests need neither a trusted host / nor namespace privileges.
// LoadConfig tests separately enforce that production starts its traversal at /.
func TestTrustDirectoryWalker(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"private", "public-read", "world-write", "group-write", "sticky", "symlink", "deep-write", "root-write"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(root, "parent")
			leaf := filepath.Join(parent, "leaf")
			if err := os.MkdirAll(leaf, 0700); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0700)
			want := false
			switch kind {
			case "private":
				want = true
			case "public-read":
				mode, want = 0755, true
			case "world-write":
				mode = 0777
			case "group-write":
				mode = 0770
			case "sticky":
				mode, want = 0777|os.ModeSticky, true
			case "symlink":
				if err := os.Rename(parent, parent+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(parent+"-old", parent); err != nil {
					t.Fatal(err)
				}
			case "deep-write":
				if err := os.Chmod(leaf, 0777); err != nil {
					t.Fatal(err)
				}
			case "root-write":
				if err := os.Chmod(root, 0777); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(parent, mode); err != nil {
				t.Fatal(err)
			}
			fd, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			f, err := walkTrustDirectory(fd, []string{"parent", "leaf"})
			if f != nil {
				f.Close()
			}
			if (err == nil) != want {
				t.Fatalf("accept=%v want=%v", err == nil, want)
			}
		})
	}
	for _, uid := range []uint32{0, uint32(os.Geteuid()), uint32(os.Geteuid() + 1)} {
		for _, mode := range []uint32{0755, 0777, 01777, 02770} {
			st := syscall.Stat_t{Uid: uid, Mode: syscall.S_IFDIR | mode}
			want := (uid == 0 || uid == uint32(os.Geteuid())) && (mode == 0755 || mode == 01777)
			if trustedDirectoryStat(st) != want {
				t.Fatal("wrong owner/write/sticky policy")
			}
		}
	}
}

func TestTrustPinDetectsReplacement(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"unchanged", "same-bytes-inode", "different-bytes", "same-bytes-write", "hard-link", "mode", "owner-preserving-size", "truncate-and-rewrite"} {
		t.Run(mutation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input")
			data := []byte("synthetic-private-input")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			// Use explicit, widely separated mtimes. Same-byte writes need not
			// advance ctime on a filesystem with coarse timestamp resolution.
			originalTime := time.Unix(1700000000, 0)
			setTime := func(stamp time.Time) {
				t.Helper()
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			setTime(originalTime)
			read := func() trustInput {
				t.Helper()
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				_, pin, err := pinTrustHandle(f, path, "synthetic", false)
				if err != nil {
					t.Fatal(err)
				}
				return pin
			}
			before := read()
			if !before.info.ModTime().Equal(originalTime) {
				t.Fatal("initial timestamp was not set")
			}
			switch mutation {
			case "same-bytes-inode":
				// Create the replacement while the original inode still exists,
				// then atomically replace the name with identical bytes.
				if err := os.WriteFile(path+"-new", data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path+"-new", path); err != nil {
					t.Fatal(err)
				}
			case "different-bytes", "same-bytes-write":
				if mutation == "different-bytes" {
					data[0] = 'x'
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "hard-link":
				if err := os.Link(path, path+"-link"); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(path, 0640); err != nil {
					t.Fatal(err)
				}
			case "owner-preserving-size":
				if err := os.Truncate(path, int64(len(data)+1)); err != nil {
					t.Fatal(err)
				}
			case "truncate-and-rewrite":
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil || info.Size() != 0 {
					t.Fatal("file was not truncated")
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			wantTime := originalTime
			if mutation == "same-bytes-write" || mutation == "truncate-and-rewrite" {
				wantTime = originalTime.Add(time.Hour)
			}
			if mutation != "unchanged" {
				setTime(wantTime)
			}
			now := read()
			if !now.info.ModTime().Equal(wantTime) {
				t.Fatal("mutation timestamp was not set")
			}
			x := before.info.Sys().(*syscall.Stat_t)
			y := now.info.Sys().(*syscall.Stat_t)
			if x.Uid != y.Uid || x.Gid != y.Gid {
				t.Fatal("mutation changed ownership")
			}
			if os.SameFile(before.info, now.info) != (mutation != "same-bytes-inode") {
				t.Fatal("unexpected inode identity after mutation")
			}
			wantSameBytes := mutation != "different-bytes" && mutation != "owner-preserving-size"
			if (before.digest == now.digest) != wantSameBytes {
				t.Fatal("unexpected content after mutation")
			}
			switch mutation {
			case "hard-link":
				if y.Nlink != x.Nlink+1 {
					t.Fatal("hard link did not change link count")
				}
			case "mode":
				if now.info.Mode().Perm() != 0640 {
					t.Fatal("mode was not changed")
				}
			case "owner-preserving-size":
				if now.info.Size() != before.info.Size()+1 {
					t.Fatal("size was not changed")
				}
			}
			wantMatch := mutation == "unchanged"
			if before.matches(now) != wantMatch {
				t.Fatal("replacement was not distinguished")
			}
			// Also model a kernel returning the same ctime. Only these observed
			// stat copies change, not the filesystem or production pin checks.
			// The content/inode/link/mode/size cases already have equal mtimes;
			// same-byte rewrites must be caught by the explicitly changed mtime.
			y.Ctim = x.Ctim
			if before.matches(now) != wantMatch {
				t.Fatal("replacement detection depended on ctime advancing")
			}
			changedDigest := before
			changedDigest.digest = sha256.Sum256([]byte("different"))
			if before.matches(changedDigest) {
				t.Fatal("digest change accepted")
			}
		})
	}
}

func TestTrustLiteralPathsAndRootSeparation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/private/${LANG}", "/private/$LANG", "/private/~user", "/private/%h", "/private/%%", "/private/a b", "/private/\\name", "/private/\"name", "/private/name\n"} {
		if literalTrustPath(path) {
			t.Fatal("SSH expansion or list syntax accepted")
		}
	}
	if !literalTrustPath("/private/known_hosts") {
		t.Fatal("literal control refused")
	}
	for _, pair := range [][2]string{{"/", "/private/custody"}, {"/private", "/private/custody"}, {"/private/custody", "/private/custody"}} {
		if !overlapsPath(pair[0], pair[1]) || !overlapsPath(pair[1], pair[0]) {
			t.Fatal("overlap missed")
		}
	}
	if overlapsPath("/private/custody", "/private/custody-other") {
		t.Fatal("disjoint control refused")
	}
}

func TestTrustCARejectsSkippedBlocks(t *testing.T) {
	t.Parallel()
	env := testfixture.TrustFiles(t, "worker.example.invalid")
	valid, err := os.ReadFile(env["HOMELAB_OPS_MCP_PVE_CA_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{valid, append(append([]byte{}, valid...), valid...)} {
		if _, err := parseTrustCA(data); err != nil {
			t.Fatalf("valid CA control: %v", err)
		}
	}
	bad := "-----BEGIN CERTIFICATE-----\n!bad!\n-----END CERTIFICATE-----\n"
	for _, data := range []string{bad, bad + string(valid), string(valid) + bad, "-----BEGIN CERTIFICATE-----\n" + string(valid)} {
		_, err := parseTrustCA([]byte(data))
		requireTrustRefusal(t, err, nil)
	}
}

func TestTrustPrivateSnapshotEffectiveSSH(t *testing.T) {
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	env := testfixture.TrustFiles(t, "worker.example.invalid")
	known, err := os.ReadFile(env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	identity, err := os.ReadFile(env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce OpenSSH's actual environment expansion with the production
	// builder, then prove that the native literal policy excludes that spelling.
	expanding := filepath.Join(filepath.Dir(env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"]), "${LANG}")
	if err := os.WriteFile(expanding, known, 0600); err != nil {
		t.Fatal(err)
	}
	probe := pinnedSSHCommand(context.Background(), realSSH,
		sshTrust{knownHosts: expanding, identity: env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"], login: "worker"},
		"worker.example.invalid", "status")
	probe.Args = append(probe.Args[:1], append([]string{"-G"}, probe.Args[1:]...)...)
	probeOutput, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(probeOutput), "\nuserknownhostsfile "+filepath.Join(filepath.Dir(expanding), "C")+"\n") {
		t.Fatal("OpenSSH environment expansion probe did not reach the effective parser")
	}
	if literalTrustPath(expanding) {
		t.Fatal("native loader permits OpenSSH environment expansion")
	}
	path := filepath.Join(t.TempDir(), "private-copy")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := writeSSHSnapshot(d, path, sshTrust{login: "worker", knownBytes: known, identityBytes: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	// Replace source bytes after copying; OpenSSH must still select the copies.
	if err := os.WriteFile(env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"], []byte("synthetic-replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := pinnedSSHCommand(context.Background(), realSSH, s.trust, "worker.example.invalid", "status")
	cmd.Args = append(cmd.Args[:1], append([]string{"-G"}, cmd.Args[1:]...)...)
	t.Setenv("LANG", "synthetic-ambient-language")
	t.Setenv("SSH_AUTH_SOCK", "/synthetic/agent")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("OpenSSH effective configuration failed", err)
	}
	for option, want := range map[string]string{"userknownhostsfile": s.trust.knownHosts, "identityfile": s.trust.identity, "globalknownhostsfile": os.DevNull, "identityagent": "none", "user": "worker"} {
		if !strings.Contains(string(out), "\n"+option+" "+want+"\n") && !strings.HasPrefix(string(out), option+" "+want+"\n") {
			t.Fatalf("wrong effective %s", option)
		}
	}
	for _, pin := range s.pins.inputs {
		f, err := os.Open(pin.path)
		if err != nil {
			t.Fatal(err)
		}
		_, current, err := pinTrustHandle(f, pin.path, pin.input, pin.directory)
		f.Close()
		if err != nil || !pin.matches(current) {
			t.Fatal("snapshot changed")
		}
		if pin.info.Mode().Perm() != 0600 && !pin.directory {
			t.Fatal("non-private snapshot")
		}
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("snapshot not cleaned up")
	}
	if err := s.close(); err != nil {
		t.Fatal("close is not idempotent")
	}
}
