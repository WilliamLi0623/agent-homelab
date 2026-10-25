//go:build !linux

package opsmcp

type sshSnapshot struct {
	trust sshTrust
	pins  trustBundle
}

func newSSHSnapshot(sshTrust) (*sshSnapshot, error) { return nil, &ConfigError{"ssh_snapshot"} }
func (*sshSnapshot) close() error                   { return nil }
