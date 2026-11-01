package execenv

import (
	"errors"
	"reflect"
	"testing"
)

type fakeSystem struct {
	events                   []string
	fail                     string
	mismatchUID, mismatchGID int
	groups                   []int
	caps                     [3]uint64
	fd                       int
	argv, env                []string
}

func (s *fakeSystem) call(n string) error {
	s.events = append(s.events, n)
	if s.fail == n {
		return errors.New("synthetic-sensitive-error")
	}
	return nil
}
func (s *fakeSystem) Setgroups(g []int) error {
	if len(g) != 0 {
		panic("groups not empty")
	}
	return s.call("groups")
}
func (s *fakeSystem) Setresgid(a, b, c int) error {
	if a != 123 || a != b || a != c {
		panic("gid")
	}
	return s.call("gid")
}
func (s *fakeSystem) Setresuid(a, b, c int) error {
	if a != 456 || a != b || a != c {
		panic("uid")
	}
	return s.call("uid")
}
func (s *fakeSystem) Getresgid() (int, int, int, error) {
	ids := [3]int{123, 123, 123}
	if s.mismatchGID != 0 {
		ids[s.mismatchGID-1] = 0
	}
	return ids[0], ids[1], ids[2], s.call("getgid")
}
func (s *fakeSystem) Getresuid() (int, int, int, error) {
	ids := [3]int{456, 456, 456}
	if s.mismatchUID != 0 {
		ids[s.mismatchUID-1] = 0
	}
	return ids[0], ids[1], ids[2], s.call("getuid")
}
func (s *fakeSystem) Getgroups() ([]int, error)        { return s.groups, s.call("getgroups") }
func (s *fakeSystem) NoNewPrivileges() error           { return s.call("nnp") }
func (s *fakeSystem) Capabilities() ([3]uint64, error) { return s.caps, s.call("caps") }
func (s *fakeSystem) Execveat(fd int, argv, env []string) error {
	s.fd = fd
	s.argv = argv
	s.env = env
	return s.call("exec")
}
func TestDropAndExecOrder(t *testing.T) {
	want := []string{"groups", "gid", "uid", "getgid", "getuid", "getgroups", "nnp", "caps", "exec"}
	s := &fakeSystem{}
	// Exec can only return on failure, including a fake returning nil.
	if err := DropAndExec(s, 456, 123, 9, []string{"child"}, []string{"KEY=synthetic"}); err != ErrExec {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.events, want) || s.fd != 9 || !reflect.DeepEqual(s.argv, []string{"child"}) || !reflect.DeepEqual(s.env, []string{"KEY=synthetic"}) {
		t.Fatal("wrong execution")
	}
	for i, step := range want[:len(want)-1] {
		t.Run(step, func(t *testing.T) {
			s := &fakeSystem{fail: step}
			if err := DropAndExec(s, 456, 123, 9, nil, nil); err != ErrPrivilege {
				t.Fatal("unfixed error")
			}
			if !reflect.DeepEqual(s.events, want[:i+1]) {
				t.Fatal("continued after refusal")
			}
		})
	}
	for i := 0; i < 3; i++ {
		s := &fakeSystem{}
		s.caps[i] = 1
		if DropAndExec(s, 456, 123, 9, nil, nil) != ErrPrivilege || s.events[len(s.events)-1] == "exec" {
			t.Fatal("capability accepted")
		}
	}
	for _, s := range []*fakeSystem{
		{mismatchUID: 1}, {mismatchUID: 2}, {mismatchUID: 3},
		{mismatchGID: 1}, {mismatchGID: 2}, {mismatchGID: 3}, {groups: []int{123}},
	} {
		if DropAndExec(s, 456, 123, 9, nil, nil) != ErrPrivilege || s.events[len(s.events)-1] == "exec" {
			t.Fatal("identity mismatch accepted")
		}
	}
	for _, id := range []int{0, -1} {
		if DropAndExec(&fakeSystem{}, id, 123, 9, nil, nil) != ErrPrivilege {
			t.Fatal("root/sentinel uid accepted")
		}
	}
}
