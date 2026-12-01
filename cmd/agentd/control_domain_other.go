//go:build !linux

package main

import "context"

func quiesceWorkerDomain(context.Context, <-chan struct{}) error { return errControl }
