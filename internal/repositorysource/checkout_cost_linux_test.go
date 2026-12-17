//go:build linux

package repositorysource

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fixtureFile struct{ name, mode, data string }

func gitFixtureInput(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v failed: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// adversarialFiles covers every attribute that can change Git's checkout
// representation (each of eol, ident and working-tree-encoding alone expands
// content here; crlf, text and filter alone cannot under the isolated
// configuration, and are kept in the prefilter conservatively)
// plus attributes that must not (export-subst only applies
// to archives), nested and overriding .gitattributes, macros, symlinks and
// hostile path spellings.
func adversarialFiles() []fixtureFile {
	lines := strings.Repeat("x\n", 50)
	return []fixtureFile{
		{".gitattributes", "100644", "*.crlf text eol=crlf\n*.id ident\n*.u16 working-tree-encoding=UTF-16LE\n*.subst export-subst\n*.flt filter=undefined-driver\n*.bin binary\n*.auto text=auto eol=crlf\n*.legacy crlf\n[attr]mymacro text eol=crlf\n*.mac mymacro\n*.lf text eol=lf\nlink* ident text eol=crlf\n*.eolonly eol=crlf\n*.textonly text\n*.crlfonly crlf\n"},
		{"a.crlf", "100644", lines},
		{"b.id", "100644", "$Id$\n$Id$\n"},
		{"c.u16", "100644", "hello\n"},
		{"d.subst", "100644", "$Format:%H$\n"},
		{"e.flt", "100644", lines},
		{"f.bin", "100644", lines},
		{"g.auto", "100644", lines},
		{"h.legacy", "100644", lines},
		{"i.mac", "100644", lines},
		{"j.lf", "100644", "a\r\nb\n"},
		{"k.eolonly", "100644", lines},
		{"l.textonly", "100644", lines},
		{"m.crlfonly", "100644", lines},
		{"plain.txt", "100644", lines},
		{"exec.sh", "100755", lines},
		{"empty", "100644", ""},
		{"link", "120000", "$Id$\n"},
		{"link-two", "120000", "../target"},
		{"nested/.gitattributes", "100644", "*.txt text eol=crlf\n*.crlf -text\n"},
		{"nested/inner.txt", "100644", lines},
		{"nested/a.crlf", "100644", lines},
		{"nested/deeper/.gitattributes", "100644", "plain ident\n"},
		{"nested/deeper/plain", "100644", "$Id$\n"},
		{"space name.crlf", "100644", lines},
		{"newline\nname.crlf", "100644", lines},
		{"-dash.txt", "100644", lines},
		{":colon.crlf", "100644", lines},
		{"back\\slash.crlf", "100644", lines},
		{"quote\"name.id", "100644", "$Id$\n"},
		{"tab\tname.crlf", "100644", lines},
		{"unicode-\u00e9.crlf", "100644", lines},
	}
}

func buildFixture(t *testing.T, repo string, files []fixtureFile) string {
	t.Helper()
	gitFixture(t, repo, "read-tree", "--empty")
	var index strings.Builder
	for _, file := range files {
		path := filepath.Join(t.TempDir(), "blob")
		if err := os.WriteFile(path, []byte(file.data), 0600); err != nil {
			t.Fatal(err)
		}
		blob := gitFixture(t, repo, "hash-object", "-w", "--no-filters", path)
		fmt.Fprintf(&index, "%s %s\t%s\x00", file.mode, blob, file.name)
	}
	gitFixtureInput(t, repo, index.String(), "update-index", "-z", "--index-info")
	tree := gitFixture(t, repo, "write-tree")
	commit := gitFixture(t, repo, "commit-tree", tree, "-m", "checkout cost fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
	return commit
}

// sizesBothWays fetches the pin into private scratch and returns the
// materialized size of every tree blob computed by the per-file reference
// and by the batched implementation, plus the spawn counts of each.
func sizesBothWays(t *testing.T, policy SourcePolicy, commit string) (perFile, batched []int64, perFileSpawns, batchedSpawns int64, perFileTime, batchedTime time.Duration) {
	t.Helper()
	counter := filepath.Join(t.TempDir(), "spawns")
	quoted := "'" + strings.ReplaceAll(policy.GitBinary, "'", "'\\''") + "'"
	policy.GitBinary = fakeBinary(t, "printf x >> '"+strings.ReplaceAll(counter, "'", "'\\''")+"'\nexec "+quoted+" \"$@\"")
	policy.ScratchRoot = privateScratchRoot(t)
	policy.Timeout = 2 * time.Minute
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: objectFormat(commit)}
	ctx := context.Background()
	scratch, err := resolver.scratch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.releaseScratch(scratch)
	source := policy.Repositories["example/repository"]
	repo, err := resolver.fetch(ctx, scratch, source, pin)
	if err != nil {
		t.Fatal(err)
	}
	listing := &checkoutBudget{limits: resolver.policy.Limits}
	if _, err := resolver.runTo(ctx, scratch, source, repo, listing, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", commit); err != nil {
		t.Fatal(err)
	}
	spawns := func() int64 { raw, _ := os.ReadFile(counter); return int64(len(raw)) }
	before, started := spawns(), time.Now()
	perFile, err = resolver.materializedSizes(ctx, scratch, source, repo, pin, listing.blobs, true)
	perFileTime = time.Since(started)
	if err != nil {
		t.Fatal("per-file reference failed", err)
	}
	perFileSpawns = spawns() - before
	before, started = spawns(), time.Now()
	batched, err = resolver.materializedSizes(ctx, scratch, source, repo, pin, listing.blobs, false)
	batchedTime = time.Since(started)
	if err != nil {
		t.Fatal("batched implementation failed", err)
	}
	batchedSpawns = spawns() - before
	return
}

// Ground truth: what a real attribute-pinned checkout writes for each path.
func checkoutSizes(t *testing.T, policy SourcePolicy, commit string, files []fixtureFile) []int64 {
	t.Helper()
	policy.ScratchRoot = privateScratchRoot(t)
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: objectFormat(commit)}
	dest := filepath.Join(t.TempDir(), "checkout")
	if err := resolver.Checkout(context.Background(), pin, dest); err != nil {
		t.Fatal(err)
	}
	sorted := gitFixture(t, dest, "ls-tree", "-r", "-z", "--name-only", "--full-tree", commit)
	var sizes []int64
	for _, name := range strings.Split(strings.TrimRight(sorted, "\x00"), "\x00") {
		info, err := os.Lstat(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, info.Size())
	}
	return sizes
}

func TestBatchedCheckoutBudgetEqualsPerFileOnAdversarialFixtures(t *testing.T) {
	_, policy, repo, _ := setupSource(t)
	if !gitSupportsAttrSource(t, policy.GitBinary) {
		t.Skip("host Git is older than " + MinimumGitVersion + "; attribute-pinned checkout cannot run here")
	}
	files := adversarialFiles()
	commit := buildFixture(t, repo, files)
	perFile, batched, perFileSpawns, batchedSpawns, _, _ := sizesBothWays(t, policy, commit)
	// The prefilter must really have run on these hostile paths (a fallback
	// to per-file would make the comparison trivial).
	if batchedSpawns >= perFileSpawns {
		t.Fatalf("prefilter fell back: per-file spawns=%d batched spawns=%d", perFileSpawns, batchedSpawns)
	}
	if !reflect.DeepEqual(perFile, batched) {
		t.Fatalf("materialized sizes differ:\nper-file %v\nbatched  %v", perFile, batched)
	}
	if truth := checkoutSizes(t, policy, commit, files); !reflect.DeepEqual(truth, batched) {
		t.Fatalf("budget does not match the real checkout:\ncheckout %v\nbatched  %v", truth, batched)
	}
	// The fixture must actually exercise conversions in both directions.
	var raw, total int64
	for _, f := range files {
		raw += int64(len(f.data))
	}
	for _, s := range batched {
		total += s
	}
	if total <= raw {
		t.Fatal("fixture has no expanding conversion", total, raw)
	}
	// Same accept/reject decision at the exact boundary in both modes.
	for _, limit := range []int64{total, total - 1} {
		for _, perFileMode := range []bool{true, false} {
			p := policy
			p.ScratchRoot = privateScratchRoot(t)
			p.Limits.MaxCheckoutBytes = limit
			r, err := New(p)
			if err != nil {
				t.Fatal(err)
			}
			forcePerFileConversion.Store(perFileMode)
			_, err = r.Resolve(context.Background(), "example/repository", "main")
			forcePerFileConversion.Store(false)
			if (err == nil) != (limit == total) {
				t.Fatalf("limit=%d perFile=%v err=%v", limit, perFileMode, err)
			}
		}
	}
}

// One attribute file and many unattributed files, shaped like the S9 tree
// (1191 entries, attributes on a few paths). Records the measurement.
func TestCheckoutBudgetCostOnLargeTree(t *testing.T) {
	t.Parallel()
	_, policy, repo, _ := setupSource(t)
	if !gitSupportsAttrSource(t, policy.GitBinary) {
		t.Skip("host Git is older than " + MinimumGitVersion + "; attribute-pinned checkout cannot run here")
	}
	files := []fixtureFile{{".gitattributes", "100644", "*.sh text eol=lf\nschema/*.sql text eol=lf\n*.crlf text eol=crlf\n"}}
	for i := 0; i < 1200; i++ {
		name := fmt.Sprintf("pkg%02d/file%04d.go", i%40, i)
		switch {
		case i%100 == 0:
			name = fmt.Sprintf("scripts/run%04d.sh", i)
		case i%150 == 1:
			name = fmt.Sprintf("schema/s%04d.sql", i)
		case i%300 == 2:
			name = fmt.Sprintf("win/w%04d.crlf", i)
		}
		files = append(files, fixtureFile{name, "100644", fmt.Sprintf("package p\n// %d\n", i)})
	}
	commit := buildFixture(t, repo, files)
	perFile, batched, perFileSpawns, batchedSpawns, perFileTime, batchedTime := sizesBothWays(t, policy, commit)
	if !reflect.DeepEqual(perFile, batched) {
		t.Fatal("large-tree sizes differ")
	}
	t.Logf("files=%d per-file: %d spawns %s; batched: %d spawns %s", len(files), perFileSpawns, perFileTime, batchedSpawns, batchedTime)
	if perFileSpawns < int64(len(files)) || batchedSpawns > 64 {
		t.Fatalf("spawns per-file=%d batched=%d", perFileSpawns, batchedSpawns)
	}
}

// An unparseable or failed check-attr proves nothing: every blob is then
// measured per file, exactly as the reference does.
func TestCheckoutBudgetPrefilterFailureFallsBackToPerFile(t *testing.T) {
	t.Parallel()
	_, policy, repo, _ := setupSource(t)
	if !gitSupportsAttrSource(t, policy.GitBinary) {
		t.Skip("host Git is older than " + MinimumGitVersion + "; attribute-pinned checkout cannot run here")
	}
	commit := buildFixture(t, repo, adversarialFiles())
	quoted := "'" + strings.ReplaceAll(policy.GitBinary, "'", "'\\''") + "'"
	for _, body := range []string{
		`printf 'wrong\0text\0unspecified\0'; exit 0`,
		`exit 1`,
		`printf '%s' "$(head -c 10)"; exit 0`,
	} {
		p := policy
		p.GitBinary = fakeBinary(t, "for a in \"$@\"; do [ \"$a\" = check-attr ] && { "+body+"; }; done\nexec "+quoted+" \"$@\"")
		perFile, batched, perFileSpawns, batchedSpawns, _, _ := sizesBothWays(t, p, commit)
		if !reflect.DeepEqual(perFile, batched) || batchedSpawns != perFileSpawns+1 {
			t.Fatalf("%s: fallback not per-file: spawns %d vs %d", body, batchedSpawns, perFileSpawns)
		}
	}
}
