//go:build !linux

package repositorysource

import "context"

const supportsResourceLimits = false

func (r *Resolver) initResourceRoot() error                        { return errResource }
func (r *Resolver) reserveScratch(context.Context) (string, error) { return "", errResource }
func (r *Resolver) releaseScratch(string)                          {}
func confirmResourceCleanup(int) bool                              { return false }
func resourceRegular(string) bool                                  { return false }
