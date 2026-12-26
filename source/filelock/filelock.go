package filelock

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// pollInterval is the wait between two attempts to take a lock another descriptor holds.
const pollInterval = 15 * time.Millisecond

// ErrUnsupported is wrapped by every Lock error on a platform the package has no lock for.
var ErrUnsupported = errors.New("file locking is not supported on this platform")

// ErrLocked is wrapped by the TryLock error of a lock another descriptor holds.
var ErrLocked = errors.New("file is locked")

// Locker takes an exclusive lock.
type Locker interface {
	// Lock blocks until it holds the lock or ctx is done, and returns the function that releases
	// the lock. Calling unlock more than once is safe; every call after the first does nothing.
	Lock(ctx context.Context) (unlock func(), err error)

	// TryLock makes one attempt at the lock and never waits. It returns the function that releases
	// the lock, with the same idempotence as Lock's, or an error wrapping ErrLocked when another
	// descriptor holds the lock.
	TryLock() (unlock func(), err error)
}

// lockCalls is the platform's part of a lock: the system calls on an open descriptor. Each
// platform file defines two package functions with these signatures, and newLocker wires them in:
//
//	func tryLock(f *os.File) (acquired bool, err error)
//	func unlockFile(f *os.File) error
//
// tryLock makes one attempt at an exclusive lock on f and never blocks. It returns true and a nil
// error when f now holds the lock, false and a nil error when another descriptor holds it, and a
// non-nil error for any other failure, which ends Lock. The error is returned unwrapped: Lock adds
// the "filelock: lock <path>:" context.
//
// unlockFile releases the lock f holds. Its error is discarded, because f is closed next and
// closing the descriptor releases the lock in any case.
//
// Opening, retrying, honouring the context and closing are the shared loop's, not the platform's.
type lockCalls struct {
	tryLock    func(f *os.File) (acquired bool, err error)
	unlockFile func(f *os.File) error
}

// Option configures the Locker New returns.
type Option func(*fileLocker)

// WithInheritedOwner makes the lock file root creates usable by the account the directory belongs
// to. On Unix, when the effective uid is 0, a lock file that Lock or TryLock creates in a directory
// of another account gets the directory's uid and gid. The file system must have hard links, which
// put the file in place with its owner already set. When any of it fails, the lock fails and no
// file is left. A lock file that exists keeps its owner.
//
// For root, a symbolic link at the path that is absolute or leaves the directory is an error. Every
// directory above the lock file's own must belong to root: the owner of one could put another
// directory in its place, and root would lock there. For any other account, and on other systems,
// the option does nothing.
func WithInheritedOwner() Option {
	return func(l *fileLocker) { l.inheritOwner = true }
}

// withLockCalls replaces the platform's system calls with tryLock and unlockFile.
func withLockCalls(tryLock func(f *os.File) (bool, error), unlockFile func(f *os.File) error) Option {
	return func(l *fileLocker) {
		l.calls = lockCalls{tryLock: tryLock, unlockFile: unlockFile}
	}
}

// fileLocker locks the file at path through calls.
type fileLocker struct {
	path         string
	calls        lockCalls
	inheritOwner bool

	// geteuid, ownerOf and chown are os.Geteuid, the package's ownerOf and (*os.File).Chown. Tests
	// replace them.
	geteuid func() int
	ownerOf func(info fs.FileInfo) (uid, gid int)
	chown   func(f *os.File, uid, gid int) error
}

// New returns a Locker on the file at path. New does not touch the file; Lock creates it when it
// is missing. The file it creates belongs to the account that locks, and is 0600, so no other
// account but root can lock it afterwards, unless WithInheritedOwner is given.
//
// Lock fails, without opening the file, when ctx is already done, even when the lock is free. A
// directory that does not exist is an error. Every error has the form
// "filelock: <op> <path>: <cause>" and wraps its cause: the context's error when ctx is done while
// waiting, ErrUnsupported on a platform without a lock. TryLock takes no context and makes a single
// attempt; its error wraps ErrLocked when the lock is held.
func New(path string, opts ...Option) Locker {
	return newLocker(path, opts...)
}

func newLocker(path string, opts ...Option) *fileLocker {
	l := &fileLocker{
		path:    path,
		calls:   lockCalls{tryLock: tryLock, unlockFile: unlockFile},
		geteuid: os.Geteuid,
		ownerOf: ownerOf,
		chown:   (*os.File).Chown,
	}

	for _, opt := range opts {
		opt(l)
	}

	return l
}

// Lock opens the file and attempts the lock every pollInterval until it succeeds, an attempt
// fails, or ctx is done. The context is checked before every attempt, so a done ctx always wins
// over a free lock.
func (l *fileLocker) Lock(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, l.wrap("lock", err)
	}

	f, err := l.open()
	if err != nil {
		return nil, l.wrap("open", err)
	}

	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()

			return nil, l.wrap("lock", err)
		}

		acquired, err := l.calls.tryLock(f)
		if err != nil {
			_ = f.Close()

			return nil, l.wrap("lock", err)
		}

		if acquired {
			return l.release(f), nil
		}

		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}
	}
}

// TryLock opens the file and makes one attempt at the lock. It closes the file on every failure.
func (l *fileLocker) TryLock() (func(), error) {
	f, err := l.open()
	if err != nil {
		return nil, l.wrap("open", err)
	}

	acquired, err := l.calls.tryLock(f)
	if err != nil {
		_ = f.Close()

		return nil, l.wrap("lock", err)
	}

	if !acquired {
		_ = f.Close()

		return nil, l.wrap("lock", ErrLocked)
	}

	return l.release(f), nil
}

// open opens the lock file, creating it when it is missing.
func (l *fileLocker) open() (*os.File, error) {
	if l.inheritOwner && l.geteuid() == 0 {
		return l.openOwned()
	}

	return os.OpenFile(l.path, os.O_RDWR|os.O_CREATE, 0o600)
}

// openOwned opens the lock file as root, giving one it creates the owner of the directory.
//
// The account the directory belongs to can put a link at the path at any moment, and one that owns
// a parent can swap the directory itself. So the directory is opened once and every name is used
// inside it, which also refuses a link that leaves it. By path, that account could make root create
// or give away a file of its choosing.
func (l *fileLocker) openOwned() (f *os.File, err error) {
	root, err := os.OpenRoot(filepath.Dir(l.path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(".")
	if err == nil {
		uid, gid := l.ownerOf(info)
		f, err = l.openIn(root, filepath.Base(l.path), uid, gid)
	}

	return f, err
}

// openIn opens the lock file base in root, a directory of uid and gid, and creates it when there is
// none. In a directory root owns there is no owner to give, so a plain create is enough.
func (l *fileLocker) openIn(root *os.Root, base string, uid, gid int) (*os.File, error) {
	if uid == 0 {
		return root.OpenFile(base, os.O_RDWR|os.O_CREATE, 0o600)
	}

	f, err := root.OpenFile(base, os.O_RDWR, 0)
	if !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}

	if err := l.createOwned(root, base, uid, gid); err != nil {
		return nil, err
	}

	return root.OpenFile(base, os.O_RDWR, 0)
}

// createOwned creates the file base in root with the owner uid and gid, and leaves one that has
// appeared there alone. The file gets its owner under a temporary name and is then linked to base:
// the directory's owner never finds a lock file it cannot open, and a failure never removes one that
// another process holds. The owner changes only through the handle of the file created here.
func (l *fileLocker) createOwned(root *os.Root, base string, uid, gid int) error {
	tmp := "." + base + ".tmp-" + rand.Text()

	f, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()

	if err := errors.Join(l.chown(f, uid, gid), f.Close()); err != nil {
		return err
	}

	err = root.Link(tmp, base)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}

	return err
}

// release returns the unlock function for f: it releases the lock and closes f once, however many
// times it is called.
func (l *fileLocker) release(f *os.File) func() {
	var once sync.Once

	return func() {
		once.Do(func() {
			_ = l.calls.unlockFile(f)
			_ = f.Close()
		})
	}
}

func (l *fileLocker) wrap(op string, err error) error {
	return fmt.Errorf("filelock: %s %s: %w", op, l.path, err)
}

// noopLocker grants every Lock at once.
type noopLocker struct{}

// NewNoop returns a Locker whose Lock and TryLock take no lock and touch no file. They succeed
// immediately every time, repeatedly and concurrently, and its unlock does nothing. It honours ctx
// as New's Locker does: when ctx is already done, Lock fails with "filelock: lock: <cause>"
// wrapping the context's error.
func NewNoop() Locker {
	return noopLocker{}
}

func (noopLocker) Lock(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("filelock: lock: %w", err)
	}

	return func() {}, nil
}

func (noopLocker) TryLock() (func(), error) {
	return func() {}, nil
}
