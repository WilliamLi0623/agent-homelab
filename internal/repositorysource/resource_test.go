//go:build linux

package repositorysource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCheckoutAttributesRespectMaterializedBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attributes, payload, materialized string
		limit                                   int64
	}{
		{"crlf_overflow", "payload.txt text eol=crlf\n", strings.Repeat("x\n", 3000), strings.Repeat("x\r\n", 3000), 8192},
		{"lf_control", "payload.txt text eol=lf\n", strings.Repeat("x\n", 3000), strings.Repeat("x\n", 3000), 8192},
		{"crlf_control", "payload.txt text eol=crlf\n", strings.Repeat("x\n", 3000), strings.Repeat("x\r\n", 3000), 10000},
		{"nested_crlf_overflow", "payload.txt text eol=crlf\n", strings.Repeat("x\n", 3000), "", 8192},
		{"nested_lf_control", "payload.txt text eol=lf\n", strings.Repeat("x\n", 3000), strings.Repeat("x\n", 3000), 8192},
		{"ident_control", "payload.txt ident\n", "$Id$\n", "", 8192},
		{"encoding_control", "payload.txt working-tree-encoding=UTF-16LE\n", "xx", "x\x00x\x00", 8192},
		{"ident_overflow", "payload.txt ident\n", strings.Repeat("$Id$\n", 200), "", 8192},
		{"encoding_overflow", "payload.txt working-tree-encoding=UTF-16LE\n", strings.Repeat("x", 5000), "", 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, policy, repo, _ := setupSource(t)
			gitFixture(t, repo, "read-tree", "--empty")
			prefix := ""
			if strings.HasPrefix(tc.name, "nested_") {
				prefix = "nested/"
			}
			for _, file := range []struct{ name, data string }{{".gitattributes", tc.attributes}, {"payload.txt", tc.payload}} {
				path := filepath.Join(t.TempDir(), "blob")
				if err := os.WriteFile(path, []byte(file.data), 0600); err != nil {
					t.Fatal(err)
				}
				blob := gitFixture(t, repo, "hash-object", "-w", "--no-filters", path)
				gitFixture(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+prefix+file.name)
				if tc.name == "ident_control" && file.name == "payload.txt" {
					tc.materialized = "$Id: " + blob + " $\n"
				}
			}
			tree := gitFixture(t, repo, "write-tree")
			commit := gitFixture(t, repo, "commit-tree", tree, "-m", "checkout conversion fixture")
			gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
			policy.ScratchRoot = privateScratchRoot(t)
			policy.Limits.MaxCheckoutBytes = tc.limit
			resolver, err := New(policy)
			if err != nil {
				t.Fatal(err)
			}
			wantRefusal := strings.HasSuffix(tc.name, "overflow")
			pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
			if wantRefusal {
				if !errors.Is(err, errResource) || pin != (Pin{}) {
					t.Error("materialized overflow received a pre-capacity pin", err)
				}
			} else if err != nil {
				t.Fatal("bounded representation refused", err)
			}
			// Recheck a previously approved pin under the current resource policy.
			pin = Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: "sha1"}
			dest := filepath.Join(t.TempDir(), "checkout")
			err = resolver.Checkout(context.Background(), pin, dest)
			if wantRefusal {
				if !errors.Is(err, errResource) {
					t.Error("materialized overflow published a workspace", err)
				}
				if _, err := os.Lstat(dest); !os.IsNotExist(err) {
					t.Error("oversized checkout created a destination")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				payload, err := os.ReadFile(filepath.Join(dest, prefix, "payload.txt"))
				if err != nil || string(payload) != tc.materialized {
					t.Error("checkout did not preserve the bounded conversion")
				}
				attributes, err := os.ReadFile(filepath.Join(dest, prefix, ".gitattributes"))
				if err != nil || int64(len(payload)+len(attributes)) > tc.limit {
					t.Error("bounded checkout exceeded its materialized budget")
				}
			}
			assertNoSourceReservations(t, policy.ScratchRoot)
		})
	}
}

func TestCheckoutBudgetCountsPathConversionsAndRawSymlinks(t *testing.T) {
	t.Parallel()
	_, base, repo, _ := setupSource(t)
	const attributes = "*.txt text eol=crlf\nlink ident text eol=crlf\n"
	const nested = "*.txt text eol=lf\n"
	const target = "$Id$\n"
	payload := strings.Repeat("x\n", 100)
	for _, file := range []struct{ name, mode, data string }{
		{".gitattributes", "100644", attributes},
		{"nested/.gitattributes", "100644", nested},
		{"a.txt", "100644", payload},
		{"nested/b.txt", "100755", payload},
		{"link", "120000", target},
	} {
		path := filepath.Join(t.TempDir(), "blob")
		if err := os.WriteFile(path, []byte(file.data), 0600); err != nil {
			t.Fatal(err)
		}
		blob := gitFixture(t, repo, "hash-object", "-w", "--no-filters", path)
		gitFixture(t, repo, "update-index", "--add", "--cacheinfo", file.mode+","+blob+","+file.name)
	}
	tree := gitFixture(t, repo, "write-tree")
	commit := gitFixture(t, repo, "commit-tree", tree, "-m", "path-specific conversion fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
	exact := int64(len(attributes) + len(nested) + len(target) + 500)
	for _, limit := range []int64{exact, exact - 1} {
		policy := base
		policy.ScratchRoot = privateScratchRoot(t)
		policy.Limits.MaxCheckoutBytes = limit
		resolver, err := New(policy)
		if err != nil {
			t.Fatal(err)
		}
		pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
		if limit < exact {
			if !errors.Is(err, errResource) || pin != (Pin{}) {
				t.Fatal("per-path expansion bypassed budget", err)
			}
			continue
		}
		if err != nil {
			t.Fatal("exact budget refused", err)
		}
		dest := filepath.Join(t.TempDir(), "checkout")
		if err := resolver.Checkout(context.Background(), pin, dest); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{"a.txt": strings.Repeat("x\r\n", 100), "nested/b.txt": payload} {
			got, err := os.ReadFile(filepath.Join(dest, path))
			if err != nil || string(got) != want {
				t.Fatal("wrong path conversion", path, err)
			}
		}
		if got, err := os.Readlink(filepath.Join(dest, "link")); err != nil || got != target {
			t.Fatal("symlink target was converted", err)
		}
		assertNoSourceReservations(t, policy.ScratchRoot)
	}
}

func TestCheckoutIgnoresInstalledTemplateAttributes(t *testing.T) {
	t.Parallel()
	_, policy, repo, _ := setupSource(t)
	payload := strings.Repeat("x\n", 3000)
	path := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	blob := gitFixture(t, repo, "hash-object", "-w", "--no-filters", path)
	gitFixture(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+",payload.txt")
	tree := gitFixture(t, repo, "write-tree")
	commit := gitFixture(t, repo, "commit-tree", tree, "-m", "template attribute fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
	template := t.TempDir()
	if err := os.Mkdir(filepath.Join(template, "info"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(template, "info", "attributes"), []byte("payload.txt text eol=crlf\n"), 0600); err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	policy.GitBinary = fakeBinary(t, "exec "+quote(policy.GitBinary)+" -c "+quote("init.templateDir="+template)+" \"$@\"")
	policy.ScratchRoot = privateScratchRoot(t)
	policy.Limits.MaxCheckoutBytes = 8192
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "checkout")
	if err := resolver.Checkout(context.Background(), pin, dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "payload.txt"))
	if err != nil || string(got) != payload || int64(len(got)) > policy.Limits.MaxCheckoutBytes {
		t.Error("installed templates changed the verified checkout representation")
	}
	if _, err := os.Lstat(filepath.Join(dest, ".git", "info", "attributes")); !os.IsNotExist(err) {
		t.Error("clone imported unverified template attributes")
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}

func resourcePayload(t *testing.T, compressible bool) SourcePolicy {
	t.Helper()
	_, policy, repo, _ := setupSource(t)
	data := make([]byte, 1<<20)
	var state uint32 = 139
	for i := range data {
		if compressible {
			data[i] = 'x'
		} else {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			data[i] = byte(state)
		}
	}
	path := filepath.Join(repo, "synthetic-payload")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	blob := gitFixture(t, repo, "hash-object", "-w", path)
	gitFixture(t, repo, "read-tree", "--empty")
	gitFixture(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+",payload.bin")
	tree := gitFixture(t, repo, "write-tree")
	commit := gitFixture(t, repo, "commit-tree", tree, "-m", "bounded resource fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
	policy.ScratchRoot = privateScratchRoot(t)
	return policy
}

func TestResourceRejectsPackAndExpandedObjectOverflow(t *testing.T) {
	t.Parallel()
	for _, compressible := range []bool{false, true} {
		policy := resourcePayload(t, compressible)
		if compressible {
			policy.Limits.MaxExpandedBytes = 32 << 10
		} else {
			policy.Limits.MaxPackBytes = 32 << 10
		}
		resolver, err := New(policy)
		if err != nil {
			t.Fatal(err)
		}
		if pin, err := resolver.Resolve(context.Background(), "example/repository", "main"); err == nil {
			t.Fatalf("resource overflow returned a pin: %+v", pin)
		}
	}
}

func TestResourcePermitsBoundedRealRepository(t *testing.T) {
	t.Parallel()
	policy := resourcePayload(t, false)
	policy.Limits = ResourceLimits{MaxPackBytes: 2 << 20, MaxExpandedBytes: 4 << 20, MaxCheckoutBytes: 2 << 20}
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "bounded-checkout")
	if err := resolver.Checkout(context.Background(), pin, destination); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(destination, "payload.bin")); err != nil || info.Size() != 1<<20 {
		t.Fatal("bounded checkout missing its fixture contents")
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}
func assertNoSourceReservations(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "repository-source-") {
			t.Fatal("confirmed terminated operation retained its reservation")
		}
	}
}

func TestResourceCheckoutCountsRepeatedBlobsAndEveryEntry(t *testing.T) {
	t.Parallel()
	for _, entryLimit := range []bool{false, true} {
		policy := resourcePayload(t, true)
		repo := policy.Repositories["example/repository"].Location
		blob := gitFixture(t, repo, "hash-object", "-w", filepath.Join(repo, "synthetic-payload"))
		gitFixture(t, repo, "read-tree", "--empty")
		for i := 0; i < 12; i++ {
			gitFixture(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+",copy-"+strconv.Itoa(i))
		}
		tree := gitFixture(t, repo, "write-tree")
		commit := gitFixture(t, repo, "commit-tree", tree, "-m", "repeated blob paths")
		gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
		if entryLimit {
			policy.Limits.MaxObjects = 8
		} else {
			policy.Limits.MaxCheckoutBytes = 2 << 20
		}
		resolver, err := New(policy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resolver.Resolve(context.Background(), "example/repository", "main"); err == nil {
			t.Fatal("checkout amplification received a pre-capacity pin")
		}
		// A previously approved pin must also be rechecked when materializing it.
		pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: "sha1"}
		dest := filepath.Join(t.TempDir(), "oversized-checkout")
		if err := resolver.Checkout(context.Background(), pin, dest); err == nil {
			t.Fatal("repeated blob paths bypassed checkout budget")
		}
		if _, err := os.Lstat(dest); !os.IsNotExist(err) {
			t.Fatal("oversized checkout created a workspace")
		}
		assertNoSourceReservations(t, policy.ScratchRoot)
	}
}
func TestResourceObjectCountLimit(t *testing.T) {
	t.Parallel()
	policy := resourcePayload(t, true)
	policy.Limits.MaxObjects = 1
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), "example/repository", "main"); err == nil {
		t.Fatal("object count limit bypassed")
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}

func TestResourceSharedQuotaAndPolicyBinding(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.ScratchRoot = privateScratchRoot(t)
	limits, err := normalizeResources(ResourceLimits{})
	if err != nil {
		t.Fatal(err)
	}
	limits.QuotaBytes = resourceReservation(limits)
	policy.Limits = limits
	first, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := first.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Resolve(context.Background(), "example/repository", "main"); err == nil {
		t.Fatal("second resolver bypassed root quota")
	}
	changed := policy
	changed.Limits.QuotaBytes *= 2
	if _, err := New(changed); err == nil {
		t.Fatal("same root silently adopted a weaker resource policy")
	}
	first.releaseScratch(scratch)
	if _, err := second.Resolve(context.Background(), "example/repository", "main"); err != nil {
		t.Fatal("confirmed cleanup did not release quota", err)
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}

func TestResourceQuotaSubprocess(t *testing.T) {
	t.Parallel()
	mode := os.Getenv("REPOSITORY_RESOURCE_HELPER")
	if mode == "" {
		return
	}
	var policy SourcePolicy
	if json.NewDecoder(os.Stdin).Decode(&policy) != nil {
		t.Fatal("invalid synthetic helper policy")
	}
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "crash-reservation" {
		if _, err := resolver.scratch(context.Background()); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	if mode == "setup-failure" {
		failScratchSetupOnce(t, resolver)
		return
	}
	_, err = resolver.Resolve(context.Background(), "example/repository", "main")
	if mode == "blocked" && err == nil {
		t.Fatal("cross-process quota bypassed")
	}
	if mode == "allowed" && err != nil {
		t.Fatal(err)
	}
}

// failScratchSetupOnce makes the first file write of a reservation fail with
// EFBIG. The limit is process-wide, so this runs only in the helper process.
func failScratchSetupOnce(t *testing.T, resolver *Resolver) {
	t.Helper()
	signal.Ignore(unix.SIGXFSZ)
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 0, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	_, failed := resolver.scratch(context.Background())
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(failed, errResource) {
		t.Fatal("reservation succeeded without its record", failed)
	}
	// The same resolver succeeds once writes work again, so the write was what
	// failed and the failed attempt no longer uses quota.
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal("failed scratch setup kept its quota", err)
	}
	resolver.releaseScratch(scratch)
}
func quotaProcess(t *testing.T, policy SourcePolicy, mode string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestResourceQuotaSubprocess$", "-test.count=1")
	command.Stdin = bytes.NewReader(data)
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "REPOSITORY_RESOURCE_HELPER=" + mode}
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("synthetic quota subprocess failed: %v %s", err, out)
	}
}
func TestResourceQuotaPersistsAcrossProcessesAndCrash(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.ScratchRoot = privateScratchRoot(t)
	limits, _ := normalizeResources(ResourceLimits{})
	limits.QuotaBytes = resourceReservation(limits)
	policy.Limits = limits
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	quotaProcess(t, policy, "blocked")
	resolver.releaseScratch(scratch)
	quotaProcess(t, policy, "allowed")
	quotaProcess(t, policy, "crash-reservation")
	quotaProcess(t, policy, "blocked")
	restarted, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Resolve(context.Background(), "example/repository", "main"); err == nil {
		t.Fatal("restart reclaimed an unverified crash reservation")
	}
	entries, err := os.ReadDir(policy.ScratchRoot)
	if err != nil || len(entries) != 2 {
		t.Fatal("crash evidence was deleted or another reservation created")
	}
}

func TestResourceFailedScratchSetupReleasesOnlyItsOwnReservation(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.ScratchRoot = privateScratchRoot(t)
	limits, _ := normalizeResources(ResourceLimits{})
	limits.QuotaBytes = 2 * resourceReservation(limits)
	policy.Limits = limits
	// The helper needs an existing policy file: it cannot write one itself.
	if _, err := New(policy); err != nil {
		t.Fatal(err)
	}
	quotaProcess(t, policy, "crash-reservation")
	remnant, err := filepath.Glob(filepath.Join(policy.ScratchRoot, "repository-source-*"))
	if err != nil || len(remnant) != 1 {
		t.Fatal("crash fixture did not leave one reservation", remnant, err)
	}
	// One slot is left. A failed setup must give it back and must not collect
	// the crash remnant.
	quotaProcess(t, policy, "setup-failure")
	left, err := filepath.Glob(filepath.Join(policy.ScratchRoot, "repository-source-*"))
	if err != nil || len(left) != 1 || left[0] != remnant[0] {
		t.Fatal("scratch directories after a failed setup", left, err)
	}
	quotaProcess(t, policy, "allowed")
}

func TestResourceHardFileAddressSpaceAndCPULimits(t *testing.T) {
	t.Parallel()
	_, base, _, _ := setupSource(t)
	makeResolver := func(body string, limits ResourceLimits) *Resolver {
		policy := base
		policy.ScratchRoot = privateScratchRoot(t)
		policy.GitBinary = fakeBinary(t, body)
		policy.Limits = limits
		policy.Timeout = 4 * time.Second
		resolver, err := New(policy)
		if err != nil {
			t.Fatal(err)
		}
		return resolver
	}
	resolver := makeResolver("/usr/bin/head -c 131072 /dev/zero > oversized.bin", ResourceLimits{MaxPackBytes: 32 << 10})
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.run(context.Background(), scratch, Source{Transport: "file"}, scratch, "--version"); err == nil {
		t.Fatal("hard file limit did not stop writer")
	}
	info, err := os.Stat(filepath.Join(scratch, "oversized.bin"))
	if err != nil || info.Size() > 32<<10 {
		t.Fatal("file exceeded inherited hard limit")
	}
	resolver.releaseScratch(scratch)
	resolver = makeResolver("exec /usr/bin/python3 -c 'import sys\ntry:\n x=bytearray(128*1024*1024)\nexcept MemoryError:\n print(\"bounded\")\n sys.exit(0)\nsys.exit(1)'", ResourceLimits{AddressSpaceBytes: 64 << 20})
	scratch, err = resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out, err := resolver.run(context.Background(), scratch, Source{Transport: "file"}, scratch, "--version")
	resolver.releaseScratch(scratch)
	if err != nil || strings.TrimSpace(out) != "bounded" {
		t.Fatal("hard address-space limit not inherited", err)
	}
	resolver = makeResolver("while :; do :; done", ResourceLimits{CPUSeconds: 1})
	started := time.Now()
	if _, err := resolver.Resolve(context.Background(), "example/repository", "main"); err == nil || time.Since(started) > 5*time.Second {
		t.Fatal("CPU/process-group budget failed")
	}
	assertNoSourceReservations(t, resolver.policy.ScratchRoot)
}

func TestResourceScratchDoesNotDiscoverAncestorGitConfig(t *testing.T) {
	t.Parallel()
	_, policy, source, sha := setupSource(t)
	_, _, foreign, _ := setupSource(t)
	tree := gitFixture(t, foreign, "mktree")
	other := gitFixture(t, foreign, "commit-tree", tree, "-m", "foreign repository tip")
	gitFixture(t, foreign, "update-ref", "refs/heads/main", other)
	ancestor := t.TempDir()
	gitFixture(t, ancestor, "init", "--template=", "--initial-branch=main")
	gitFixture(t, ancestor, "config", "url."+foreign+".insteadOf", source)
	policy.ScratchRoot = filepath.Join(ancestor, "private-scratch")
	if err := os.Mkdir(policy.ScratchRoot, 0700); err != nil {
		t.Fatal(err)
	}
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil || pin.CommitSHA != sha {
		t.Fatalf("ancestor config rewrote the approved repository: pin=%s err=%v", pin.CommitSHA, err)
	}
}

func TestResourceUncertainCleanupRemainsCharged(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.ScratchRoot = privateScratchRoot(t)
	limits, _ := normalizeResources(ResourceLimits{})
	limits.QuotaBytes = resourceReservation(limits)
	policy.Limits = limits
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The in-memory fence must retain the reservation even if writing the on-disk
	// diagnostic marker failed; it is not permission to collect a running group.
	resolver.uncertainScratch.Store(scratch, struct{}{})
	resolver.releaseScratch(scratch)
	restarted, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Resolve(context.Background(), "example/repository", "main"); err == nil {
		t.Fatal("uncertain process cleanup was reclaimed")
	}
}
func TestResourceReservationRemainsAnchoredAcrossRootRename(t *testing.T) {
	t.Parallel()
	resolver, policy, _, _ := setupSource(t)
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	held := policy.ScratchRoot + ".held"
	if err := os.Rename(policy.ScratchRoot, held); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(policy.ScratchRoot, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(policy.ScratchRoot, "sentinel")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(sentinel)
		_ = os.Remove(policy.ScratchRoot)
		_ = os.Rename(held, policy.ScratchRoot)
	}()
	if _, err := resolver.run(context.Background(), scratch, Source{Transport: "file"}, scratch, "--version"); err != nil {
		t.Fatal("anchored scratch lost its original inode", err)
	}
	resolver.releaseScratch(scratch)
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "untouched" {
		t.Fatal("cleanup followed the replacement root")
	}
	if _, err := resolver.Resolve(context.Background(), "example/repository", "main"); err == nil {
		t.Fatal("resolver accepted replacement root inode")
	}
}
func TestResourceConcurrentReservationHasOneWinner(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.ScratchRoot = privateScratchRoot(t)
	limits, _ := normalizeResources(ResourceLimits{})
	limits.QuotaBytes = resourceReservation(limits)
	policy.Limits = limits
	first, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		resolver *Resolver
		path     string
		err      error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for _, resolver := range []*Resolver{first, second} {
		go func(r *Resolver) {
			<-start
			path, err := r.scratch(context.Background())
			results <- result{r, path, err}
		}(resolver)
	}
	close(start)
	winners := 0
	var held []result
	for i := 0; i < 2; i++ {
		result := <-results
		if result.err == nil {
			winners++
			held = append(held, result)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent reservation winners=%d", winners)
	}
	for _, result := range held {
		result.resolver.releaseScratch(result.path)
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}

func TestValidateDurablePinDoesNotInvokeGitOrResolveCurrentRef(t *testing.T) {
	t.Parallel()
	_, policy, _, sha := setupSource(t)
	marker := filepath.Join(t.TempDir(), "unexpected-git")
	quoted := "'" + strings.ReplaceAll(marker, "'", "'\\''") + "'"
	policy.GitBinary = fakeBinary(t, "printf contacted > "+quoted+"\nexit 1")
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: sha, ObjectFormat: "sha1"}
	if err := resolver.ValidatePin(pin); err != nil {
		t.Fatal("approved durable pin rejected", err)
	}
	for _, change := range []func(*Pin){
		func(p *Pin) { p.Repository = "foreign/repository" },
		func(p *Pin) { p.RepositoryIdentity = "sha256:" + strings.Repeat("0", 64) },
		func(p *Pin) { p.CommitSHA = "main" },
		func(p *Pin) { p.ObjectFormat = "sha256" },
		func(p *Pin) { p.CanonicalRef = "main" },
		func(p *Pin) { p.CanonicalRef = strings.Repeat("1", 40) },
	} {
		bad := pin
		change(&bad)
		if err := resolver.ValidatePin(bad); err == nil {
			t.Fatal("foreign or malformed durable pin accepted")
		}
	}
	var absent *Resolver
	if err := absent.ValidatePin(pin); err == nil {
		t.Fatal("unconfigured resolver accepted durable pin")
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("pin preflight invoked Git")
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}
