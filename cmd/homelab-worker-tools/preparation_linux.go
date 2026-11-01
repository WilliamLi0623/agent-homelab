//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

const objectiveName = ".homelab-objective"
const repositoryName = "repository.git"
const worktreeName = "worktree"
const templateName = "empty-template"

// Before entering a worker-owned tree, walk the compiled path by descriptor.
// Root-owned ancestors and the run-owned final directory must be non-writable
// by group/other. Tests inject a root in an isolated temporary tree instead.
func openPreparationRoot(p string, uid uint32) (*os.File, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" {
		return nil, execenv.ErrFile
	}
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, execenv.ErrFile
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, part := range parts {
		next, e := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		syscall.Close(fd)
		if e != nil {
			return nil, execenv.ErrFile
		}
		fd = next
		var st syscall.Stat_t
		owner := uint32(0)
		if i == len(parts)-1 {
			owner = uid
		}
		if syscall.Fstat(fd, &st) != nil || st.Uid != owner || st.Mode&0022 != 0 || st.Mode&07000 != 0 {
			syscall.Close(fd)
			return nil, execenv.ErrFile
		}
	}
	return os.NewFile(uintptr(fd), "preparation-root"), nil
}
func preparationTree(root *os.File, uid uint32) (*execenv.Tree, error) {
	fd, err := syscall.Dup(int(root.Fd()))
	if err != nil {
		return nil, execenv.ErrFile
	}
	syscall.CloseOnExec(fd)
	return execenv.NewTree(os.NewFile(uintptr(fd), "preparation"), uid)
}
func runFile(root *os.File, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := syscall.Openat(int(root.Fd()), name, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, mode)
	if err != nil {
		return nil, execenv.ErrFile
	}
	return os.NewFile(uintptr(fd), "preparation-file"), nil
}
func gitEnvironment() []string {
	return []string{"PATH=/usr/bin:/bin", "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ATTR_NOSYSTEM=1"}
}
func gitCommand(cfg config, d dependencies, readOnly bool, files []*os.File, args ...string) ([]byte, error) {
	fixed := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "protocol.allow=never", "-c", "protocol.file.allow=always"}
	if readOnly {
		fixed = append(fixed, "--no-optional-locks")
	}
	return child(cfg, d, childCommand{path: cfg.gitPath, args: append(fixed, args...), env: gitEnvironment(), dir: cfg.roots, files: files, bound: 64 << 10})
}

// v2 always uses SHA-1; v3 defaults to SHA-1 unless its capability
// declares SHA-256. Git still verifies the full bundle after initialization.
func bundleFormatMatches(data []byte, expected string) bool {
	header, _, ok := bytes.Cut(data, []byte("\n\n"))
	if !ok {
		return false
	}
	lines := bytes.Split(header, []byte("\n"))
	if string(lines[0]) != "# v2 git bundle" && string(lines[0]) != "# v3 git bundle" {
		return false
	}
	format, declared := "sha1", false
	for _, line := range lines[1:] {
		if !bytes.HasPrefix(line, []byte("@object-format=")) {
			continue
		}
		if declared || string(lines[0]) != "# v3 git bundle" {
			return false
		}
		format = string(bytes.TrimPrefix(line, []byte("@object-format=")))
		if format != "sha1" && format != "sha256" {
			return false
		}
		declared = true
	}
	return format == expected
}

func prepareKind(cfg config, d dependencies, op, name string, args []string, data []byte) (string, int) {
	root, err := d.openPreparationRoot(cfg.roots, uint32(cfg.runUID))
	if err != nil {
		return "refused destination", 1
	}
	defer root.Close()
	tree, err := preparationTree(root, uint32(cfg.runUID))
	if err != nil {
		return "refused destination", 1
	}
	defer tree.Close()
	var bundle *execenv.File
	objectFormat := "sha1"
	if name == "worktree" && op == "prepare" {
		inbox, err := d.openRoot(cfg.ownerUID)
		if err != nil {
			return "refused destination", 1
		}
		defer inbox.Close()
		var contents []byte
		bundle, contents, err = inbox.OpenFile(cfg.inbox+"/"+args[3]+".bundle", execenv.FilePolicy{UID: cfg.ownerUID, GID: cfg.ownerGID, Mode: 0644, MaxBytes: 64 << 20})
		if err != nil {
			return "refused bundle", 1
		}
		defer bundle.Close()
		if len(args[5]) == 64 {
			objectFormat = "sha256"
		}
		if !bundleFormatMatches(contents, objectFormat) {
			return "refused bundle", 1
		}
	}
	// Preparation cannot open root's 0600 provisioner lock. Its separate lock
	// is run-owned in the compiled roots and never requires root traversal.
	// P3 requires P2's existing lock, so it cannot create or repair anything
	// before validating the worktree it is about to use.
	lock, err := tree.Lock("/.prepare.lock", uint32(cfg.runUID), uint32(cfg.runGID), op == "prepare" && name == "worktree")
	if err != nil {
		return "refused destination", 1
	}
	defer lock.Close()
	if name == "worktree" && op == "prepare" {
		// O_EXCL directory creation: failed/partial preparation is retained. No
		// invocation retries, overwrites or cleans up an uncertain repository.
		for _, dir := range []string{repositoryName, templateName, worktreeName} {
			if syscall.Mkdirat(int(root.Fd()), dir, 0700) != nil {
				return "refused destination", 1
			}
		}
		repoDir, err := runFile(root, repositoryName, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			return "refused destination", 1
		}
		err = syscall.Mkdirat(int(repoDir.Fd()), "info", 0700)
		repoDir.Close()
		if err != nil {
			return "refused destination", 1
		}
		fd, err := syscall.Dup(int(bundle.Fd()))
		if err != nil {
			return "refused bundle", 1
		}
		syscall.CloseOnExec(fd)
		input := os.NewFile(uintptr(fd), "bundle")
		defer input.Close()
		repo := filepath.Join(cfg.roots, repositoryName)
		for _, argv := range [][]string{
			{"init", "--bare", "--object-format=" + objectFormat, "--template=" + filepath.Join(cfg.roots, templateName), repo},
			{"--git-dir=" + repo, "bundle", "verify", "/proc/self/fd/3"},
			{"--git-dir=" + repo, "fetch", "--no-tags", "--no-write-fetch-head", "/proc/self/fd/3", args[5]},
			{"--git-dir=" + repo, "worktree", "add", "-b", strings.TrimPrefix(args[7], "refs/heads/"), "--", filepath.Join(cfg.roots, worktreeName), args[5]},
		} {
			if _, err := gitCommand(cfg, d, false, []*os.File{input}, argv...); err != nil {
				return childFailure(err)
			}
			if bundle.Revalidate() != nil {
				return "refused bundle", 1
			}
		}
	}
	if err := tree.CheckDirectory("/"+worktreeName, uint32(cfg.runUID), uint32(cfg.runGID), 0700); err != nil {
		return "refused destination", 1
	}
	if !safeRepository(cfg) {
		return "refused repository", 1
	}
	if name == "worktree" {
		return checkWorktree(cfg, d, args[5], args[7])
	}
	return objective(cfg, d, tree, root, op, data)
}

func safeRepository(cfg config) bool {
	// No templates, hooks or alternate object database may be supplied by a
	// worker or bundle. Reject symlinks in every Git-owned path we inspect.
	for _, rel := range []string{repositoryName, templateName, repositoryName + "/objects", repositoryName + "/objects/info", repositoryName + "/info"} {
		st, err := os.Lstat(filepath.Join(cfg.roots, rel))
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	for _, rel := range []string{templateName, repositoryName + "/hooks"} {
		p := filepath.Join(cfg.roots, rel)
		if st, err := os.Lstat(p); err == nil && !st.IsDir() {
			return false
		} else if err != nil && !os.IsNotExist(err) {
			return false
		}
		entries, err := os.ReadDir(p)
		if (err != nil && !os.IsNotExist(err)) || len(entries) != 0 {
			return false
		}
	}
	for _, rel := range []string{repositoryName + "/objects/info/alternates", repositoryName + "/objects/info/http-alternates"} {
		if _, err := os.Lstat(filepath.Join(cfg.roots, rel)); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

// These small linkage files must be regular, bounded and never symlinks.
// Only the fresh linked-worktree layout created above is accepted.
func gitLinkEquals(path, expected string) bool {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), "git-link")
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != int64(len(expected)) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
	return err == nil && string(data) == expected
}

var errWorktree = errors.New("worktree")

type worktreeLocation struct {
	path, gitdir string
}

func (w worktreeLocation) argv(args ...string) []string {
	return append([]string{"-C", w.path, "--git-dir=" + w.gitdir, "--work-tree=" + w.path}, args...)
}

func worktreeFailure(err error) (string, int) {
	if errors.Is(err, errWorktree) {
		return "refused worktree", 1
	}
	return childFailure(err)
}

// Both P2 readback and P3 must establish this boundary before inspecting Git
// state or touching the objective. Return only the validated policy location.
func validateWorktree(cfg config, d dependencies) (worktreeLocation, error) {
	wt := filepath.Join(cfg.roots, worktreeName)
	repo := filepath.Join(cfg.roots, repositoryName)
	gitdir := filepath.Join(repo, "worktrees", worktreeName)
	for _, dir := range []string{filepath.Dir(gitdir), gitdir} {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return worktreeLocation{}, errWorktree
		}
	}
	if !gitLinkEquals(filepath.Join(wt, ".git"), "gitdir: "+gitdir+"\n") ||
		!gitLinkEquals(filepath.Join(gitdir, "commondir"), "../..\n") ||
		!gitLinkEquals(filepath.Join(gitdir, "gitdir"), filepath.Join(wt, ".git")+"\n") {
		return worktreeLocation{}, errWorktree
	}
	// Pin the linked gitdir even for location/config probes; never rely on -C
	// discovery alone. Leave the worktree unset here to check Git's own view.
	for _, probe := range []struct {
		args     []string
		expected string
	}{
		{[]string{"rev-parse", "--show-toplevel"}, wt + "\n"},
		{[]string{"rev-parse", "--absolute-git-dir"}, gitdir + "\n"},
		{[]string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, repo + "\n"},
	} {
		out, err := gitCommand(cfg, d, true, nil, append([]string{"-C", wt, "--git-dir=" + gitdir}, probe.args...)...)
		if err != nil {
			return worktreeLocation{}, err
		}
		if string(out) != probe.expected {
			return worktreeLocation{}, errWorktree
		}
	}
	out, err := gitCommand(cfg, d, true, nil, "-C", wt, "--git-dir="+gitdir, "config", "--get", "--default", "", "core.worktree")
	if err != nil {
		return worktreeLocation{}, err
	}
	if string(out) != "\n" && string(out) != wt+"\n" {
		return worktreeLocation{}, errWorktree
	}
	return worktreeLocation{path: wt, gitdir: gitdir}, nil
}

func checkWorktree(cfg config, d dependencies, base, branch string) (string, int) {
	w, err := validateWorktree(cfg, d)
	if err != nil {
		return worktreeFailure(err)
	}
	for _, probe := range []struct {
		args     []string
		expected string
	}{
		{[]string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, filepath.Join(cfg.roots, repositoryName) + "\n"},
		{[]string{"symbolic-ref", "--quiet", "HEAD"}, branch + "\n"},
		{[]string{"rev-parse", "HEAD"}, base + "\n"},
		{[]string{"status", "--porcelain"}, ""},
	} {
		out, err := gitCommand(cfg, d, true, nil, w.argv(probe.args...)...)
		if err != nil {
			return childFailure(err)
		}
		if string(out) != probe.expected {
			return "refused worktree", 1
		}
	}
	return "ok canonical=true head_match=true branch_match=true clean=true hooks_absent=true", 0
}
func objective(cfg config, d dependencies, tree *execenv.Tree, root *os.File, op string, data []byte) (string, int) {
	w, err := validateWorktree(cfg, d)
	if err != nil {
		return worktreeFailure(err)
	}
	wt, err := runFile(root, worktreeName, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return "refused destination", 1
	}
	defer wt.Close()
	if op == "prepare" {
		f, err := runFile(wt, objectiveName, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL, 0600)
		if err != nil {
			return "refused destination", 1
		}
		err = f.Chmod(0600)
		if err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil || closeErr != nil || wt.Sync() != nil {
			return "refused destination", 1
		}
		// This is the repository's private info/exclude, never a tracked file.
		// Only one preparation is allowed: do not overwrite an existing exclude.
		info, err := runFile(root, repositoryName, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			return "refused destination", 1
		}
		defer info.Close()
		infoDir, err := runFile(info, "info", syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			return "refused destination", 1
		}
		defer infoDir.Close()
		exclude, err := runFile(infoDir, "exclude", syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL, 0600)
		if err != nil {
			return "refused destination", 1
		}
		_, err = io.WriteString(exclude, "/"+objectiveName+"\n")
		if err == nil {
			err = exclude.Sync()
		}
		closeErr = exclude.Close()
		if err != nil || closeErr != nil || infoDir.Sync() != nil {
			return "refused destination", 1
		}
	}
	f, stored, err := tree.OpenFile("/"+worktreeName+"/"+objectiveName, execenv.FilePolicy{UID: uint32(cfg.runUID), GID: uint32(cfg.runGID), Mode: 0600, MaxBytes: 16 << 10})
	if err != nil {
		return "refused destination", 1
	}
	defer f.Close()
	if !validatePayload("objective", stored) || (op == "prepare" && !bytes.Equal(stored, data)) {
		return "refused objective", 1
	}
	// --no-index proves ignore policy even if a tracked file has the same name;
	// ls-files separately proves the objective is not tracked.
	for _, probe := range []struct {
		args     []string
		expected string
	}{
		{[]string{"check-ignore", "--no-index", "--", objectiveName}, objectiveName + "\n"},
		{[]string{"ls-files", "--", objectiveName}, ""},
		{[]string{"status", "--porcelain"}, ""},
	} {
		out, err := gitCommand(cfg, d, true, nil, w.argv(probe.args...)...)
		if err != nil {
			return childFailure(err)
		}
		if string(out) != probe.expected {
			return "refused objective", 1
		}
	}
	if f.Revalidate() != nil {
		return "refused destination", 1
	}
	return fmt.Sprintf("ok sha256=%x length=%d untracked=true excluded=true clean=true", sha256.Sum256(stored), len(stored)), 0
}
