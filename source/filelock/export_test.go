package filelock

import (
	"io/fs"
	"os"
)

// PollInterval exposes pollInterval to the external tests.
const PollInterval = pollInterval

// WithLockCalls exposes withLockCalls, so a test can drive Lock's shared loop with fake system
// calls.
func WithLockCalls(tryLock func(f *os.File) (bool, error), unlockFile func(f *os.File) error) Option {
	return withLockCalls(tryLock, unlockFile)
}

// NewWith returns New's Locker on path, configured by opts.
func NewWith(path string, opts ...Option) Locker {
	return newLocker(path, opts...)
}

// WithEffectiveUID replaces the effective uid alone.
func WithEffectiveUID(uid int) Option {
	return func(l *fileLocker) { l.geteuid = func() int { return uid } }
}

// WithRootCalls replaces the effective uid, the owner read from the directory and the change of
// owner, so a test can take the path of root's as any account.
func WithRootCalls(geteuid func() int, ownerOf func(fs.FileInfo) (uid, gid int), chown func(f *os.File, uid, gid int) error) Option {
	return func(l *fileLocker) { l.geteuid, l.ownerOf, l.chown = geteuid, ownerOf, chown }
}
