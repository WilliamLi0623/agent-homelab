//go:build linux && amd64

package execenv

// execveat is absent from the frozen syscall table on amd64.
const execveatNumber = 322
