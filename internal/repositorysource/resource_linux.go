//go:build linux

package repositorysource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const supportsResourceLimits = true
const resourcePolicyFile = "resource-policy.json"

func openResourceRoot(path string) (*os.File, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errResource
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return nil, errResource
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), "source-quota-root")
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&07777 != 0700 || st.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errResource
	}
	return f, nil
}
func resourceLock(ctx context.Context, f *os.File) error {
	for {
		if ctx.Err() != nil {
			return errResource
		}
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if err != unix.EWOULDBLOCK {
			return errResource
		}
		select {
		case <-ctx.Done():
			return errResource
		case <-time.After(10 * time.Millisecond):
		}
	}
}
func resourceMember(root *os.File, name string, create bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if create {
		flags = unix.O_RDWR | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, err := unix.Openat(int(root.Fd()), name, flags, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errResource
	}
	return f, nil
}
func (r *Resolver) initResourceRoot() error {
	root, err := openResourceRoot(r.policy.ScratchRoot)
	if err != nil {
		return errResource
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(context.Background(), r.policy.Timeout)
	defer cancel()
	if resourceLock(ctx, root) != nil {
		return errResource
	}
	canonical, _ := json.Marshal(r.policy.Limits)
	file, err := resourceMember(root, resourcePolicyFile, false)
	if errors.Is(err, unix.ENOENT) {
		entries, e := root.ReadDir(-1)
		if e != nil || len(entries) != 0 {
			return errResource
		}
		file, e = resourceMember(root, resourcePolicyFile+".pending", true)
		if e != nil {
			return errResource
		}
		_, e = file.Write(canonical)
		if e == nil {
			e = file.Sync()
		}
		ce := file.Close()
		if e != nil || ce != nil {
			return errResource
		}
		if unix.Renameat2(int(root.Fd()), resourcePolicyFile+".pending", int(root.Fd()), resourcePolicyFile, unix.RENAME_NOREPLACE) != nil || root.Sync() != nil {
			return errResource
		}
	} else {
		if err != nil {
			return errResource
		}
		data, e := io.ReadAll(io.LimitReader(file, 4097))
		file.Close()
		if e != nil || !bytes.Equal(data, canonical) {
			return errResource
		}
	}
	info, err := root.Stat()
	if err != nil {
		return errResource
	}
	r.rootIdentity = info
	return nil
}
func (r *Resolver) reserveScratch(ctx context.Context) (string, error) {
	root, err := openResourceRoot(r.policy.ScratchRoot)
	if err != nil {
		return "", errResource
	}
	keep := false
	defer func() {
		if !keep {
			root.Close()
		}
	}()
	info, err := root.Stat()
	if err != nil || !os.SameFile(info, r.rootIdentity) || resourceLock(ctx, root) != nil {
		return "", errResource
	}
	defer unix.Flock(int(root.Fd()), unix.LOCK_UN)
	file, err := resourceMember(root, resourcePolicyFile, false)
	if err != nil {
		return "", errResource
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	file.Close()
	canonical, _ := json.Marshal(r.policy.Limits)
	if err != nil || !bytes.Equal(data, canonical) {
		return "", errResource
	}
	entries, err := root.ReadDir(-1)
	if err != nil {
		return "", errResource
	}
	count := int64(0)
	for _, entry := range entries {
		if entry.Name() == resourcePolicyFile {
			continue
		}
		if !strings.HasPrefix(entry.Name(), "repository-source-") || !entry.IsDir() {
			return "", errResource
		}
		count++
	}
	if count+1 > r.policy.Limits.QuotaBytes/resourceReservation(r.policy.Limits) {
		return "", errResource
	}
	// The parent descriptor stays open for the operation. Children resolve this
	// parent-PID path, never a mutable deployment pathname or their remapped FDs.
	anchored := "/proc/" + strconv.Itoa(os.Getpid()) + "/fd/" + strconv.FormatUint(uint64(root.Fd()), 10)
	scratch, err := os.MkdirTemp(anchored, "repository-source-")
	if err != nil {
		return "", errResource
	}
	// Setup has started no process, so nothing can still use this directory if a
	// later step fails: remove it while the root is locked. If removal fails, the
	// directory stays and is charged; if only the sync fails, a crash may bring it
	// back, and then it is charged as a crash remnant.
	defer func() {
		if !keep && os.RemoveAll(scratch) == nil {
			_ = root.Sync()
		}
	}()
	if root.Sync() != nil {
		return "", errResource
	}
	reservation, err := os.OpenFile(filepath.Join(scratch, "reservation.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", errResource
	}
	record, _ := json.Marshal(struct {
		Bytes int64
		PID   int
	}{resourceReservation(r.policy.Limits), os.Getpid()})
	_, err = reservation.Write(record)
	if err == nil {
		err = reservation.Sync()
	}
	ce := reservation.Close()
	if err != nil || ce != nil {
		return "", errResource
	}
	if err := os.Mkdir(filepath.Join(scratch, "home"), 0700); err != nil {
		return "", errResource
	}
	dir, err := os.Open(scratch)
	if err != nil {
		return "", errResource
	}
	err = dir.Sync()
	dir.Close()
	if err != nil {
		return "", errResource
	}
	r.scratchRoots.Store(scratch, root)
	keep = true
	return scratch, nil
}
func (r *Resolver) releaseScratch(path string) {
	value, ok := r.scratchRoots.LoadAndDelete(path)
	if !ok {
		return
	}
	root := value.(*os.File)
	defer root.Close()
	if _, uncertain := r.uncertainScratch.LoadAndDelete(path); uncertain {
		return
	}
	if _, err := os.Lstat(filepath.Join(path, "process-cleanup-unknown")); !errors.Is(err, os.ErrNotExist) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if resourceLock(ctx, root) != nil {
		return
	}
	// Only this operation's anchored private directory is removed. Crash remnants
	// and uncertain descendant cleanup remain charged and are never auto-collected.
	if os.RemoveAll(path) == nil {
		_ = root.Sync()
	}
}
func resourceGroupStopped(pgid int) bool {
	return resourceGroupStoppedIn(os.DirFS("/proc"), pgid)
}

type resourceProcess struct {
	pid, group, threads int
	start               uint64
	state               string
}

func readResourceProcess(proc fs.FS, path string, pid int) (resourceProcess, error) {
	data, err := fs.ReadFile(proc, path+"/stat")
	if err != nil {
		return resourceProcess{}, err
	}
	begin, end := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if begin < 1 || end < begin || string(data[:begin]) != strconv.Itoa(pid)+" " {
		return resourceProcess{}, errResource
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 || len(fields[0]) != 1 {
		return resourceProcess{}, errResource
	}
	group, ge := strconv.Atoi(fields[2])
	threads, te := strconv.Atoi(fields[17])
	start, se := strconv.ParseUint(fields[19], 10, 64)
	if ge != nil || group < 0 || te != nil || threads < 1 || se != nil {
		return resourceProcess{}, errResource
	}
	return resourceProcess{pid, group, threads, start, fields[0]}, nil
}

func (p resourceProcess) terminal() bool {
	return p.state == "Z" || p.state == "X" || p.state == "x"
}

// Two complete snapshots bind terminal tasks to their process identities. A
// zombie leader alone proves nothing about its siblings. Missing, malformed or
// changing evidence is uncertainty; confirmResourceCleanup may only read again.
func resourceGroupStoppedIn(proc fs.FS, pgid int) bool {
	if pgid <= 0 {
		return false
	}
	first, ok := resourceGroupSnapshot(proc, pgid)
	if !ok {
		return false
	}
	again, ok := resourceGroupSnapshot(proc, pgid)
	if !ok || len(first) != len(again) {
		return false
	}
	for path, process := range first {
		if current, ok := again[path]; !ok || current != process {
			return false
		}
	}
	return true
}

func resourceGroupSnapshot(proc fs.FS, pgid int) (map[string]resourceProcess, bool) {
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return nil, false
	}
	snapshot := make(map[string]resourceProcess)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if pid <= 0 || strconv.Itoa(pid) != entry.Name() || !entry.IsDir() {
			return nil, false
		}
		leader, err := readResourceProcess(proc, entry.Name(), pid)
		if errors.Is(err, os.ErrNotExist) {
			// A missing stat only proves absence after the directory disappears.
			// A still-listed process without its identity remains uncertain.
			if _, err := fs.Stat(proc, entry.Name()); !errors.Is(err, os.ErrNotExist) {
				return nil, false
			}
			continue
		}
		if err != nil {
			return nil, false
		}
		if leader.group != pgid {
			continue
		}
		if !leader.terminal() {
			return nil, false
		}
		snapshot[entry.Name()] = leader
		taskDir := entry.Name() + "/task"
		tasks, err := fs.ReadDir(proc, taskDir)
		if err != nil || len(tasks) != leader.threads {
			return nil, false
		}
		leaderSeen := false
		for _, task := range tasks {
			tid, err := strconv.Atoi(task.Name())
			if err != nil || tid <= 0 || strconv.Itoa(tid) != task.Name() || !task.IsDir() {
				return nil, false
			}
			path := taskDir + "/" + task.Name()
			thread, err := readResourceProcess(proc, path, tid)
			if err != nil || thread.group != pgid || thread.threads != leader.threads || !thread.terminal() {
				return nil, false
			}
			if tid == pid {
				if thread != leader {
					return nil, false
				}
				leaderSeen = true
			}
			snapshot[path] = thread
		}
		if !leaderSeen {
			return nil, false
		}
		again, err := fs.ReadDir(proc, taskDir)
		if err != nil || len(again) != len(tasks) {
			return nil, false
		}
		for i := range tasks {
			if tasks[i].Name() != again[i].Name() || !again[i].IsDir() {
				return nil, false
			}
		}
		current, err := readResourceProcess(proc, entry.Name(), pid)
		if err != nil || current != leader {
			return nil, false
		}
	}
	return snapshot, true
}
func confirmResourceCleanup(pgid int) bool {
	if pgid <= 0 {
		return true
	}
	_ = unix.Kill(-pgid, unix.SIGKILL)
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		if resourceGroupStopped(pgid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func resourceRegular(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*unix.Stat_t)
	if ok {
		return stat.Nlink == 1
	}
	var st unix.Stat_t
	return unix.Lstat(path, &st) == nil && st.Nlink == 1
}
