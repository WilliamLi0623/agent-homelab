package execenv

// System separates the irreversible syscall boundary from policy. Production
// uses NativeSystem only; tests record calls without changing their credentials.
type System interface {
	Setgroups([]int) error
	Setresgid(int, int, int) error
	Setresuid(int, int, int) error
	Getresgid() (int, int, int, error)
	Getresuid() (int, int, int, error)
	Getgroups() ([]int, error)
	NoNewPrivileges() error
	Capabilities() ([3]uint64, error) // effective, permitted, inheritable
	Execveat(int, []string, []string) error
}

// DropAndExec never retries. A returned exec (even nil from a faulty adapter)
// is a refusal, since successful exec replaces this process.
func DropAndExec(s System, uid, gid, fd int, argv, env []string) error {
	if uid <= 0 || gid <= 0 || uint64(uid) >= 0xffffffff || uint64(gid) >= 0xffffffff || fd < 3 {
		return ErrPrivilege
	}
	if s.Setgroups([]int{}) != nil {
		return ErrPrivilege
	}
	if s.Setresgid(gid, gid, gid) != nil {
		return ErrPrivilege
	}
	if s.Setresuid(uid, uid, uid) != nil {
		return ErrPrivilege
	}
	r, e, saved, err := s.Getresgid()
	if err != nil || r != gid || e != gid || saved != gid {
		return ErrPrivilege
	}
	r, e, saved, err = s.Getresuid()
	if err != nil || r != uid || e != uid || saved != uid {
		return ErrPrivilege
	}
	groups, err := s.Getgroups()
	if err != nil || len(groups) != 0 {
		return ErrPrivilege
	}
	if s.NoNewPrivileges() != nil {
		return ErrPrivilege
	}
	caps, err := s.Capabilities()
	if err != nil || caps != [3]uint64{} {
		return ErrPrivilege
	}
	_ = s.Execveat(fd, argv, env)
	return ErrExec
}
