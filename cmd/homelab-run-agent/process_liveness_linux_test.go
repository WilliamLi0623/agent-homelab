package main

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func livenessStat(pid int, state byte) []byte {
	fields := strings.Fields("Z 1 42 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 123")
	fields[0] = string(state)
	return []byte(fmt.Sprintf("%d (fixture) %s\n", pid, strings.Join(fields, " ")))
}

type unreadableProc struct {
	fs.FS
	path string
}

func (p unreadableProc) Open(name string) (fs.File, error) {
	if name == p.path {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return p.FS.Open(name)
}

type changingTasks struct {
	fs.FS
	scans int
}

func (p *changingTasks) ReadDir(name string) ([]fs.DirEntry, error) {
	p.scans++
	entries, err := fs.ReadDir(p.FS, name)
	if p.scans > 1 {
		return entries[:1], err
	}
	return entries, err
}

func TestW3ThreadGroupEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		change           func(fstest.MapFS) fs.FS
		alive, uncertain bool
	}{
		{"all-terminal", nil, false, false},
		{"live-thread", func(m fstest.MapFS) fs.FS { m["42/task/43/stat"].Data = livenessStat(43, 'S'); return m }, true, false},
		{"dead-leader-live-thread", func(m fstest.MapFS) fs.FS {
			m["42/stat"].Data = livenessStat(42, 'X')
			m["42/task/43/stat"].Data = livenessStat(43, 'R')
			return m
		}, true, false},
		{"missing-process", func(m fstest.MapFS) fs.FS { delete(m, "42/stat"); return m }, false, false},
		{"unreadable-leader", func(m fstest.MapFS) fs.FS { return unreadableProc{m, "42/stat"} }, false, true},
		{"unreadable-task-directory", func(m fstest.MapFS) fs.FS { return unreadableProc{m, "42/task"} }, false, true},
		{"unreadable-thread", func(m fstest.MapFS) fs.FS { return unreadableProc{m, "42/task/43/stat"} }, false, true},
		{"missing-thread-stat", func(m fstest.MapFS) fs.FS { delete(m, "42/task/43/stat"); return m }, false, true},
		{"malformed-thread", func(m fstest.MapFS) fs.FS { m["42/task/43/stat"].Data = []byte("43 (short) Z"); return m }, false, true},
		{"unknown-thread-state", func(m fstest.MapFS) fs.FS { m["42/task/43/stat"].Data = livenessStat(43, '?'); return m }, false, true},
		{"missing-leader-task", func(m fstest.MapFS) fs.FS { delete(m, "42/task/42/stat"); return m }, false, true},
		{"empty-task-directory", func(m fstest.MapFS) fs.FS {
			delete(m, "42/task/42/stat")
			delete(m, "42/task/43/stat")
			delete(m, "42/task/43")
			return m
		}, false, true},
		{"changing-task-census", func(m fstest.MapFS) fs.FS { return &changingTasks{FS: m} }, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fstest.MapFS{
				"42/stat":         {Data: livenessStat(42, 'Z')},
				"42/task":         {Mode: fs.ModeDir | 0500},
				"42/task/42/stat": {Data: livenessStat(42, 'Z')},
				"42/task/43":      {Mode: fs.ModeDir | 0500},
				"42/task/43/stat": {Data: livenessStat(43, 'Z')},
			}
			var proc fs.FS = m
			if tc.change != nil {
				proc = tc.change(m)
			}
			alive, err := processAliveIn(proc, processIdentity{PID: 42, Start: "123"})
			if (err != nil) != tc.uncertain || alive != tc.alive {
				t.Fatalf("alive=%v err=%v; want alive=%v uncertain=%v", alive, err, tc.alive, tc.uncertain)
			}
		})
	}
}

func TestW3ThreadGroupReusedIdentity(t *testing.T) {
	t.Parallel()
	p, _, _, err := processInfo(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	p.Start += "0"
	if alive, err := processAlive(p); err != nil || alive {
		t.Fatal("reused identity was treated as the original live group", err)
	}
}
