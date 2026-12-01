//go:build unix

package controllerauth

import (
	"os"
	"syscall"
)

// openPrincipalsFile opens path for reading without ever blocking on, following
// or adopting it:
//   - O_NONBLOCK: opening a FIFO with no writer, or a device, returns at once, so
//     the caller's fstat can refuse it. The flag has no effect on reads from the
//     regular file that passes that check, which is the only file ever read.
//   - O_NOFOLLOW: the final path component must not be a symlink. A credential
//     file is referenced by its real path; a link could be repointed by whoever
//     owns its directory, and the mode check would then cover a file nobody
//     reviewed.
//   - O_NOCTTY: opening a terminal device must not make it the controlling
//     terminal of the Controller.
func openPrincipalsFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_NOCTTY, 0)
}
