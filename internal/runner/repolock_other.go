//go:build !unix

package runner

import "context"

// flockFile has no advisory file lock to take on this platform: the repository
// lock is then the in-process one only, so two runner PROCESSES sharing one
// repository can still contend on git's own metadata locks here.
func flockFile(context.Context, string) (func(), error) { return func() {}, nil }
