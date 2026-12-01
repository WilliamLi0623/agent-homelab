//go:build !unix

package controllerauth

import (
	"errors"
	"os"
)

// Production is Unix. Refuse platforms without the safe open flags rather
// than silently following links or blocking on a special file.
func openPrincipalsFile(string) (*os.File, error) {
	return nil, errors.New("safe principals file opening requires Unix")
}
