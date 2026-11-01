//go:build !linux || (!amd64 && !arm64)

package execenv

// Unsupported platforms build but always refuse; there is no path-based exec
// or privilege-drop fallback.
type NativeSystem struct{}

func (NativeSystem) Setgroups([]int) error                  { return ErrPrivilege }
func (NativeSystem) Setresgid(int, int, int) error          { return ErrPrivilege }
func (NativeSystem) Setresuid(int, int, int) error          { return ErrPrivilege }
func (NativeSystem) Getresgid() (int, int, int, error)      { return 0, 0, 0, ErrPrivilege }
func (NativeSystem) Getresuid() (int, int, int, error)      { return 0, 0, 0, ErrPrivilege }
func (NativeSystem) Getgroups() ([]int, error)              { return nil, ErrPrivilege }
func (NativeSystem) NoNewPrivileges() error                 { return ErrPrivilege }
func (NativeSystem) Capabilities() ([3]uint64, error)       { return [3]uint64{}, ErrPrivilege }
func (NativeSystem) Execveat(int, []string, []string) error { return ErrExec }
func PrepareProcess() error                                 { return ErrProcess }
