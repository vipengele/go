package update

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// backupSuffix follows the executable's path to name the backup of the previous binary.
const backupSuffix = ".old"

// Windows error codes a remove of a running executable's file fails with. The values are those of
// the Windows API, written out because package syscall defines the names on Windows alone.
const (
	windowsAccessDenied     syscall.Errno = 5
	windowsSharingViolation syscall.Errno = 32
)

// errNoStaged reports a nil [*Staged] passed to [Config.Install] or [Config.CheckStaged].
var errNoStaged = errors.New("update: no staged binary to install")

// errStagedReplaced reports a file at the staged binary's path that is not the one extracted.
var errStagedReplaced = errors.New("another file took the staged binary's place")

// Install replaces the executable [Config.Target] names with the staged binary, keeping the
// previous binary as a backup until the returned [*Installed] settles it. Install owns staged: it
// settles it whether it succeeds or fails, and on every failure the staged file is removed, with an
// error removing it joined onto the error returned. A staged binary already settled is a failure.
//
// The steps run in this order, and each failure stops the ones after it:
//
//  1. The Config is resolved and the executable located as Target does. A symbolic link leading
//     nowhere, or a path that does not exist, returns the wrapped [filepath.EvalSymlinks] error.
//  2. The executable's owner, group and mode are read.
//  3. The staged file's directory, its symbolic links resolved, must be the executable's
//     directory, so that both renames stay in one directory on one filesystem. Extract it into the
//     directory of Target.
//  4. staged is closed for writing.
//  5. The staged file takes the executable's group, permission bits and owner, the group and the
//     owner on Unix alone and where they differ, so an account that could run the executable still
//     can after an update run as root, for which a refusal fails the install. Any other user keeps
//     the group alone, and only where the system lets them, and so does uid 0 of a user namespace
//     that does not map the ids. Where the group is not kept, the staged file's own group gets the
//     bits of everybody else. setuid, setgid and sticky are not copied. This happens before any
//     rename, so the binary never sits at the executable's path with the staged owner or mode.
//     Another file or a symbolic link in the staged file's place fails the install: it is removed,
//     and the owner and mode of the file it is or leads to are not changed. staged is then kept:
//     closed and left on disk.
//  6. [Config.BackupGuard], when set, is asked whether the backup is in use, with a background
//     context. A backup in use refuses the install with [ErrBackupInUse], and a guard that fails
//     refuses it with the guard's error, wrapped.
//  7. The executable is renamed to its backup, the executable's path followed by ".old". A backup
//     already there is replaced.
//  8. The staged file is renamed to the executable's path.
//
// Nothing at the executable's path or its backup changes before step 7. When step 8 fails, the backup is renamed
// back first; when that fails too, the error is a [*RestoreError] whose Backup names the file
// holding the previous binary. A failure the operating system reports as a lack of permission or a
// read-only file system, at any step that writes, is a [*PermissionError] carrying a hint for the user.
//
// The two renames are load-bearing: Windows lets a running executable be renamed but not
// overwritten or removed, so the old binary moves aside before the new one moves in, and a single
// rename over the executable, or a copy onto it, fails there. Install has one code path for every
// operating system; on Windows it is tested replacing the file of a running process, whose backup
// [Installed.Discard] and [Config.RemoveStaleBackup] then report locked until the process exits.
//
// Only the path the executable resolves to is replaced: a symbolic link to it keeps pointing at
// the new binary, but another hard link to the same file keeps the previous binary.
//
// The [*Installed] lives in memory alone. A backup left behind by a process that ended before
// settling it is invisible to this package, and the next Install replaces it unless
// [Config.BackupGuard] reports it in use; on Windows, where
// Discard cannot remove the backup of the running executable, [Config.RemoveStaleBackup] removes
// it once that process has exited, unless [Config.BackupGuard] reports it in use.
func (c Config) Install(staged *Staged) (*Installed, error) {
	return c.install(staged, defaultSteps())
}

// install is [Config.Install] through s.
func (c Config) install(staged *Staged, s fsSteps) (*Installed, error) {
	//nolint:forbidigo // Install takes no context: it is the entry point of the install
	return c.installWithin(context.Background(), staged, s)
}

// installWithin is [Config.Install] through s, asking [Config.BackupGuard] with ctx.
func (c Config) installWithin(ctx context.Context, staged *Staged, s fsSteps) (*Installed, error) {
	if staged == nil {
		return nil, errNoStaged
	}

	name := staged.Name()

	// abandon settles staged and removes its file by path, joining both errors onto err. Keep
	// does nothing once staged is already kept.
	abandon := func(err error) error {
		closeErr := staged.Keep()

		var removeErr error
		if rmErr := s.remove(name); rmErr != nil {
			removeErr = fmt.Errorf("update: removing staged binary: %w", rmErr)
		}

		return errors.Join(err, closeErr, removeErr)
	}

	r, err := c.resolve()
	if err != nil {
		return nil, abandon(err)
	}

	target, err := r.resolveTarget(s)
	if err != nil {
		return nil, abandon(err)
	}

	info, err := s.stat(target)
	if err != nil {
		return nil, abandon(fsError("stat", target, err))
	}

	if err := checkStagedDir(name, target, s); err != nil {
		return nil, abandon(err)
	}

	if err := staged.pinFile(); err != nil {
		return nil, abandon(err)
	}

	if err := errors.Join(takeAttributes(staged, info, s), staged.Keep()); err != nil {
		return nil, abandon(err)
	}

	backup := target + backupSuffix

	if err := r.checkBackupGuard(ctx); err != nil {
		return nil, abandon(err)
	}

	if err := s.rename(target, backup); err != nil {
		return nil, abandon(fsError("rename", target, err))
	}

	if err := s.rename(name, target); err != nil {
		installErr := fsError("rename", name, err)

		if restoreErr := s.rename(backup, target); restoreErr != nil {
			return nil, abandon(&RestoreError{
				Path:       target,
				Backup:     backup,
				Err:        installErr,
				RestoreErr: fsError("rename", backup, restoreErr),
			})
		}

		return nil, abandon(installErr)
	}

	return &Installed{path: target, backup: backup, goos: r.GOOS, steps: s}, nil
}

// takeAttributes gives the pinned staged binary the owner, group and permission bits of the executable
// exe describes. An account that can write to the directory can put another file or a link at the
// staged binary's path at any moment, and by path it could make root change a file of its choosing.
// So both change through the pinned handle, and another file at the path fails the install.
func takeAttributes(staged *Staged, exe fs.FileInfo, s fsSteps) error {
	name := staged.Name()

	info, err := s.lstat(name)
	if err == nil {
		err = staged.checkPinned(info)
	}

	if err != nil {
		return fsError("stat", name, err)
	}

	return giveAttributes(staged.pin, info, exe, s)
}

// giveAttributes gives the staged file f, which info describes, the group, the permission bits and
// the owner of the executable exe describes, the first and the last where they differ. The owner
// comes last, since changing the mode of another account's file takes a right of its own
// (CAP_FOWNER on Linux). Only root can give a file to another account, so any other user leaves the
// owner alone.
//
// Where the group cannot be kept, the one f has gets no more than everybody else: the group bits
// were meant for the executable's group.
func giveAttributes(f *os.File, info, exe fs.FileInfo, s fsSteps) error {
	uid, gid := s.ownerIDs(exe)
	stagedUID, stagedGID := s.ownerIDs(info)
	mode := exe.Mode().Perm()

	if gid != stagedGID {
		kept, err := changeOwner(f, stagedUID, gid, s)
		if err != nil {
			return err
		}

		if !kept {
			gid = stagedGID
			mode = mode&^0o070 | mode&0o007<<3
		}
	}

	if err := s.chmod(f, mode); err != nil {
		return fsError("chmod", f.Name(), err)
	}

	if uid == stagedUID || s.geteuid() != 0 {
		return nil
	}

	_, err := changeOwner(f, uid, gid, s)

	return err
}

// changeOwner gives f to uid and gid and reports whether the system allowed it. A refusal is an
// error for root alone, and not where it is EINVAL: a user namespace that does not map the id
// answers that, and uid 0 there is an ordinary user outside it.
func changeOwner(f *os.File, uid, gid int, s fsSteps) (bool, error) {
	err := s.chown(f, uid, gid)

	switch {
	case err == nil:
		return true, nil
	case s.geteuid() != 0 || errors.Is(err, syscall.EINVAL):
		return false, nil
	case errors.Is(err, fs.ErrPermission):
		return false, &PermissionError{Path: f.Name(), Op: "chown", Hint: ownerHint, Err: err} // [lydite:exclude_from_mutation][the caller reads no answer beside an error]
	default:
		return false, fsError("chown", f.Name(), err) // [lydite:exclude_from_mutation][the caller reads no answer beside an error]
	}
}

// checkBackupGuard returns nil when c has no [Config.BackupGuard] or the guard reports the backup
// not in use, an error wrapping [ErrBackupInUse] when it reports it in use, and the guard's own
// error, wrapped, when it fails.
func (c Config) checkBackupGuard(ctx context.Context) error {
	if c.BackupGuard == nil {
		return nil
	}

	inUse, err := c.BackupGuard.BackupInUse(ctx)
	if err != nil {
		return fmt.Errorf("update: check whether the backup is in use: %w", err)
	}

	if inUse {
		return fmt.Errorf("%w: settle the pending update before installing another", ErrBackupInUse)
	}

	return nil
}

// checkStagedDir returns nil when the directory of the staged file name, its symbolic links
// resolved and made absolute, is the directory of target, which is already resolved.
func checkStagedDir(name, target string, s fsSteps) error {
	dir := filepath.Dir(name)

	resolved, err := s.evalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("update: resolving the staged binary's directory %q: %w", dir, err)
	}

	abs, err := s.abs(resolved)
	if err != nil {
		return fmt.Errorf("update: resolving the staged binary's directory %q: %w", dir, err)
	}

	if want := filepath.Dir(target); abs != want {
		return fmt.Errorf("update: staged binary %q is not in the executable's directory %q", name, want)
	}

	return nil
}

// Installed is a binary [Config.Install] has moved into place, with the previous binary kept as a
// backup beside it. Exactly one of [Installed.Discard] and [Installed.Rollback] settles it;
// whichever is called first decides, and every later call of either does nothing and returns nil.
// Leaving it unsettled leaves the backup on disk.
//
// Installed is held in memory alone: a backup orphaned by a process that ended before settling it
// is invisible to this package, and the next Install replaces it.
//
// An Installed is safe for concurrent use.
type Installed struct {
	path   string
	backup string
	// goos is the resolved GOOS of the Config, which decides how a failed removal of the backup
	// is read.
	goos  string
	steps fsSteps

	mu      sync.Mutex
	settled bool
}

// Path is the path the new binary was installed at: the executable with its symbolic links
// resolved. A [PostUpdate] hook receives it.
func (i *Installed) Path() string {
	return i.path
}

// Backup is the path of the file holding the previous binary, Path followed by ".old".
func (i *Installed) Backup() string {
	return i.backup
}

// Discard removes the backup, keeping the new binary. When the backup cannot be removed because a
// process holds it open, as Windows does for the file of a running executable such as the process
// that ran the update, the error is a [*BackupLockedError]: the update has succeeded, the caller
// may ignore it, and the next Install replaces the backup. Any other failure is a
// [*PermissionError] for a lack of permission or a read-only file system, and a wrapped error
// otherwise. Once Discard or Rollback has been called, Discard does nothing and returns nil.
func (i *Installed) Discard() error {
	if !i.settle() {
		return nil
	}

	err := i.steps.remove(i.backup)
	if err == nil {
		return nil
	}

	if backupLocked(i.goos, err) {
		return &BackupLockedError{Path: i.backup, Err: err}
	}

	return fsError("remove", i.backup, err)
}

// Rollback renames the backup back over Path, putting the previous binary in place and removing
// the new one. A failure is a [*PermissionError] for a lack of permission or a read-only file
// system, and a wrapped error otherwise; the backup then stays where Backup names it. Once Discard
// or Rollback has been called, Rollback does nothing and returns nil.
func (i *Installed) Rollback() error {
	if !i.settle() {
		return nil
	}

	if err := i.steps.rename(i.backup, i.path); err != nil {
		return fsError("rename", i.backup, err)
	}

	return nil
}

// settle marks i settled and reports whether this call is the one that did.
func (i *Installed) settle() bool {
	i.mu.Lock()
	defer i.mu.Unlock()

	if i.settled {
		return false
	}

	i.settled = true

	return true
}

// backupLocked reports whether err, from removing the backup on goos, is the failure of a file
// another process holds open: on Windows a sharing violation, or the access denial a removal of a
// running executable's file returns. No other operating system refuses to remove an open file.
func backupLocked(goos string, err error) bool {
	if goos != "windows" {
		return false
	}

	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}

	return errno == windowsSharingViolation || errno == windowsAccessDenied
}
