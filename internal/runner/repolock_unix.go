//go:build unix

package runner

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// lockPollEvery paces the wait for a repository lock another process holds.
const lockPollEvery = 15 * time.Millisecond

// flockFile takes an exclusive advisory lock on the file at path (created if
// missing) and returns its release. It polls instead of blocking so ctx can end
// the wait, and the kernel drops the lock if the holder dies, so a crashed
// runner never leaves the repository locked.
func flockFile(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockPollEvery):
		}
	}
}
