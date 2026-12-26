package state

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// steps is the write path, one field per filesystem operation, in the order WriteFile performs
// them: Create, Write, CloseWritten, Open, Chmod, Sync, CloseSynced, Rename, SyncDir. Replace
// starts at Open. Open names the temporary file by path, so Chmod, Sync and CloseSynced act on
// the inode the path names when Replace is called, never on the handle Create returned. Open
// returns a handle with write access, because Windows flushes a file only through such a handle.
//
// With InheritOwner set and Geteuid returning 0, createOwned, which reads owners with OwnerOf, takes
// the place of Create, and Chown runs between Write and CloseWritten, on the handle createOwned returned.
type steps struct {
	InheritOwner bool
	Geteuid      func() int
	OwnerOf      func(info fs.FileInfo) (uid, gid int)
	Create       func(dir, pattern string) (*os.File, error)
	Write        func(f *os.File, data []byte) (int, error)
	Chown        func(f *os.File, uid, gid int) error
	CloseWritten func(f *os.File) error
	Open         func(name string) (*os.File, error)
	Chmod        func(f *os.File, mode os.FileMode) error
	Sync         func(f *os.File) error
	CloseSynced  func(f *os.File) error
	Rename       func(oldpath, newpath string) error
	SyncDir      func(dir string) error
}

// newSteps returns the write path that operates on the real filesystem.
func newSteps() steps {
	return steps{
		Geteuid:      os.Geteuid,
		OwnerOf:      ownerOf,
		Create:       os.CreateTemp,
		Write:        (*os.File).Write,
		Chown:        (*os.File).Chown,
		CloseWritten: (*os.File).Close,
		Open:         openForSync,
		Chmod:        (*os.File).Chmod,
		Sync:         (*os.File).Sync,
		CloseSynced:  (*os.File).Close,
		Rename:       os.Rename,
		SyncDir:      syncDirFor(runtime.GOOS),
	}
}

// openForSync opens name for reading and writing. Sync is FlushFileBuffers on Windows, which
// fails with ERROR_ACCESS_DENIED on a handle without write access.
func openForSync(name string) (*os.File, error) {
	return os.OpenFile(filepath.Clean(name), os.O_RDWR, 0)
}

// syncDirFor returns the directory sync for the operating system goos. Windows has no directory
// sync: a directory handle cannot be flushed, and NTFS journals the rename's metadata itself, so
// on "windows" it returns a function that does nothing. Every other goos gets syncDir.
func syncDirFor(goos string) func(dir string) error {
	if goos == "windows" {
		return func(string) error { return nil }
	}

	return syncDir
}

// Option changes how WriteFile and SaveJSON write a file.
type Option func(*steps)

// WithInheritedOwner makes a write by root keep the file usable by the account the state belongs
// to. On Unix, when the effective uid is 0, the new file gets the uid and gid of the file it
// replaces or, when there is none or root owns it, those of the directory. A symbolic link at the
// path is judged by its own owner, never its target's. When the owner cannot be read or given, the
// write fails and the path keeps its content. For any other account, and on other systems, the
// option does nothing.
//
// Without it a file root writes belongs to root, and at mode 0600 no other account can read it.
// The option hands the content to that account, so give it only for a file that account may read.
func WithInheritedOwner() Option {
	return func(s *steps) { s.InheritOwner = true }
}

// Replace moves tmp over final with the permission bits mode.
//
// It is called after every write to tmp has finished. The mode is applied then rather than when
// tmp is created because a writer may have replaced tmp with a new inode in the meantime: editors
// that save by writing a new file and renaming it over the old one (vim with backupcopy=no,
// VS Code) leave a file at the umask default. Replace therefore opens tmp by path when it is
// called and chmods and syncs that inode, so whatever tmp names at that moment is what lands at
// final, at mode. tmp must be readable and writable by its owner when Replace is called, since it
// is opened for both before it takes mode.
//
// tmp and final must be in the same directory, or at least on the same filesystem; a rename
// across filesystems fails and that failure is returned.
//
// On any failure before the rename, tmp is removed (best effort) and the error returned. Once
// the rename has succeeded tmp no longer exists, so a failure to sync the directory leaves
// final in place with the new content and is returned without removing anything.
func Replace(tmp, final string, mode os.FileMode) error {
	return newSteps().replace(tmp, final, mode)
}

// WriteFile writes data to path with the permission bits mode, atomically: it writes a
// temporary file in path's directory and moves it over path with Replace. The temporary file
// never remains after WriteFile returns, whether it succeeds or fails. The directory must
// exist. The file belongs to the account that writes it, whoever owned the file it replaces,
// unless WithInheritedOwner is given.
func WriteFile(path string, data []byte, mode os.FileMode, opts ...Option) error {
	s := newSteps()
	for _, opt := range opts {
		opt(&s)
	}

	return s.writeFile(path, data, mode)
}

func (s steps) writeFile(path string, data []byte, mode os.FileMode) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}

	inherit := s.InheritOwner && s.Geteuid() == 0

	var (
		f        *os.File
		uid, gid int
		err      error
	)

	if inherit {
		f, uid, gid, err = s.createOwned(dir, base)
	} else {
		f, err = s.Create(dir, "."+base+".tmp-*")
	}

	if err != nil {
		return fmt.Errorf("state: create temp for %s: %w", path, err)
	}

	tmp := f.Name()

	_, writeErr := s.Write(f, data)
	if writeErr == nil && inherit {
		writeErr = s.Chown(f, uid, gid)
	}

	if err := errors.Join(writeErr, s.CloseWritten(f)); err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("state: write %s: %w", tmp, err)
	}

	return s.replace(tmp, path, mode)
}

// createOwned creates the temporary file for base in dir and returns the owner to give it: that of
// the file base names, a symbolic link not followed, or that of dir when there is none or root owns
// it.
//
// It opens dir once and works inside it. An account that owns a parent of dir can put another
// directory in its place at any moment; with the path resolved twice, a file created in a directory
// of root's could be given to the owner of the other one.
func (s steps) createOwned(dir, base string) (f *os.File, uid, gid int, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(base)
	if err == nil {
		uid, gid = s.OwnerOf(info)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, 0, err
	}

	if uid == 0 {
		info, err = root.Stat(".")
		if err != nil {
			return nil, 0, 0, err
		}

		uid, gid = s.OwnerOf(info)
	}

	f, err = root.OpenFile("."+base+".tmp-"+rand.Text(), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)

	return f, uid, gid, err
}

func (s steps) replace(tmp, final string, mode os.FileMode) error {
	if err := s.prepare(tmp, mode); err != nil {
		_ = os.Remove(tmp)

		return err
	}

	if err := s.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("state: rename %s to %s: %w", tmp, final, err)
	}

	return s.SyncDir(filepath.Dir(final))
}

// prepare opens tmp by path for reading and writing, sets its mode and syncs its content. Opening
// before chmod means a mode without read or write permission for the owner, 0o400 or 0o000,
// cannot prevent the open, and the sync goes through the handle already open. tmp must therefore
// be readable and writable by the owner when Replace is called; the temporary file WriteFile
// creates is, at 0o600.
func (s steps) prepare(tmp string, mode os.FileMode) error {
	f, err := s.Open(tmp)
	if err != nil {
		return fmt.Errorf("state: open %s: %w", tmp, err)
	}

	if err := s.Chmod(f, mode); err != nil {
		_ = f.Close()

		return fmt.Errorf("state: chmod %s: %w", tmp, err)
	}

	if err := s.Sync(f); err != nil {
		_ = f.Close()

		return fmt.Errorf("state: sync %s: %w", tmp, err)
	}

	if err := s.CloseSynced(f); err != nil {
		return fmt.Errorf("state: close %s: %w", tmp, err)
	}

	return nil
}

// syncDir makes a rename into dir durable. Some filesystems cannot sync a directory and answer
// EINVAL or ENOTSUP; on those the rename is as durable as the filesystem allows and the file is
// already in place, so reporting the replace as failed would be wrong and the error is ignored.
// Any other error is returned.
func syncDir(dir string) error {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return fmt.Errorf("state: open directory %s: %w", dir, err)
	}

	syncErr := d.Sync()
	closeErr := d.Close()

	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOTSUP) {
		return fmt.Errorf("state: sync directory %s: %w", dir, syncErr)
	}

	if closeErr != nil {
		return fmt.Errorf("state: close directory %s: %w", dir, closeErr)
	}

	return nil
}
