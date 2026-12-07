//go:build !unix

package main

import "os"

func fileOwner(os.FileInfo) (uint32, bool) { return 0, false }
