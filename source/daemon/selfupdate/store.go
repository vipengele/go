package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.vipengele.org/cli/state"
	"go.vipengele.org/filelock"
)

// Store keeps a Record across processes. The steps of an update can run in different processes,
// so every change goes through Update, which reads, changes and writes the record under a lock.
type Store interface {
	// Load returns the stored Record. Nothing stored is the zero Record, which is idle, with a nil
	// error. A record that cannot be read or does not decode is an error, never idle.
	Load(ctx context.Context) (Record, error)

	// Update loads the Record, passes it to fn and stores what fn returns, holding a lock that
	// excludes every other Update on the same store from the load to the store. When the load
	// fails, fn is not called. When fn returns an error, nothing is stored and Update returns that
	// error.
	Update(ctx context.Context, fn func(Record) (Record, error)) error
}

// FileStore is a Store over one JSON file, written through go.vipengele.org/cli/state so that a
// reader sees the old record or the new one, never a partial write.
//
// Update locks the file <path>.lock with go.vipengele.org/filelock, which serialises Updates
// across processes and across FileStores on the same path within one process. Load takes no lock.
//
// The command that installs an update may run as root and the service that judges it as an
// unprivileged account, over one path. On Unix, a record root writes and a lock file root creates
// therefore get the owner of the directory. The service's account must own the directory: in one of
// root's, a record or lock that root creates stays root's, whatever the group may do there. A lock
// file that exists keeps its owner: one that root owns, such as a file restored from a backup, has
// to be given to the service's account by hand, and Boot fails until it is.
//
// A record that exists keeps its owner until root next writes it, and keeps the paths its account
// put in it even then. When the service moves to root, settle a pending update and stop the service,
// give root the directory, and delete the record and the lock file. A rollback by root would move
// the files an old record names, and the old account can hold a lock file it has open, which blocks
// every Update.
//
// Every directory above must belong to root, or its owner could make root write the record
// elsewhere. Its file system must let root change owners and make hard links, or every Update by
// root in another account's directory fails. A record holds paths and versions, no secret.
//
// Reading and writing the record is all this gives the service. A rollback at boot also moves files
// in the directory of the binary, so an account that cannot write there cannot restore the backup:
// Boot then returns the error and stores RestoreNeeded, and the update command root runs, or its
// update-rollback, restores it (daemoncmd.NewUpdate). Starting the service as root to do it would
// move whatever files a record of the service's names. Confirm removes the backup there too, so it
// stores the confirmation and returns a *BackupRemovalError; the update command removes the backup
// while it waits for the confirmation, and otherwise it stays until the next update replaces it.
//
// The store creates no directory: the directory of path must exist. A symbolic link at path that leads
// out of it is an error. A missing file is idle. A file that does not decode, an empty one and one whose
// record does not end within 1 MiB included, is an error that matches state.ErrCorrupt, and it stays an
// error until an operator deletes the file, which returns the store to idle. A corrupt record never
// reads as idle, because a pending update read as idle is never rolled back. An Update keeps the first
// 4 KiB of the Reason.
//
// The file I/O has no cancellation of its own, so it runs on a goroutine and Load and Update
// return ctx.Err() when ctx is done first. An abandoned read or write finishes on its own, and
// Update's lock is held until it does, so no other Update reads past a write still in flight.
type FileStore struct {
	path string
	lock filelock.Locker

	// readFile and writeFile are the blocking I/O of Load and Update; nil means [FileStore.read]
	// and [FileStore.write]. Tests set them to stall the I/O.
	readFile  func() (Record, error)
	writeFile func(Record) error
}

var _ Store = (*FileStore)(nil)

// NewFileStore returns a FileStore over the file at path. It touches nothing: the lock file
// <path>.lock is created by the first Update.
func NewFileStore(path string) *FileStore {
	return &FileStore{path: path, lock: filelock.New(path+".lock", filelock.WithInheritedOwner())}
}

// result is what an I/O goroutine hands back.
type result[T any] struct {
	val T
	err error
}

// Load implements Store. A done ctx returns ctx.Err() without reading, and a ctx done during the
// read returns ctx.Err() while the read finishes unobserved.
func (s *FileStore) Load(ctx context.Context) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}

	read := s.reader()
	ch := make(chan result[Record], 1)

	go func() {
		rec, err := read()
		ch <- result[Record]{val: rec, err: err}
	}()

	select {
	case r := <-ch:
		return r.val, r.err
	case <-ctx.Done():
		return Record{}, ctx.Err()
	}
}

// Update implements Store. It writes StartedAt and UpdatedAt in UTC. A done ctx returns an error matching ctx.Err() without taking the lock.
// fn runs on the caller's goroutine. A ctx done before the write starts writes nothing; a ctx done
// during the write returns ctx.Err() while the write finishes or fails on its own.
func (s *FileStore) Update(ctx context.Context, fn func(Record) (Record, error)) error {
	unlock, err := s.lock.Lock(ctx)
	if err != nil {
		return fmt.Errorf("selfupdate: lock %s: %w", s.path, err)
	}

	read, write := s.reader(), s.writer()

	// The goroutine owns the lock from here on and releases it once its last I/O is over. It
	// writes the record sent on next, and writes nothing when next carries nil.
	loaded := make(chan result[Record], 1)
	next := make(chan *Record, 1)
	written := make(chan error, 1)

	go func() {
		defer unlock()

		rec, err := read()
		loaded <- result[Record]{val: rec, err: err}

		if err != nil {
			return
		}

		if r := <-next; r != nil {
			written <- write(*r)
		}
	}()

	// Exactly one value goes on next, whichever way Update returns, a panic in fn included, so
	// the goroutine never waits on it with the lock held.
	sent := false
	send := func(rec *Record) {
		if !sent {
			sent = true
			next <- rec
		}
	}
	defer send(nil)

	var r result[Record]

	select {
	case r = <-loaded:
	case <-ctx.Done():
		return ctx.Err()
	}

	if r.err != nil {
		return r.err
	}

	rec, err := fn(r.val)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	send(&rec)

	select {
	case err := <-written:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *FileStore) reader() func() (Record, error) {
	if s.readFile != nil {
		return s.readFile
	}

	return s.read
}

func (s *FileStore) writer() func(Record) error {
	if s.writeFile != nil {
		return s.writeFile
	}

	return s.write
}

const (
	// maxRecordBytes is how much of the file a read takes. A longer one does not decode.
	maxRecordBytes = 1 << 20
	// maxReasonBytes is how much of a Reason, which a caller may give any length, a write keeps, so that
	// a read takes the whole record.
	maxReasonBytes = 4 << 10
)

// read reads the record. The file belongs to the service's account, which could put a link or a file
// that never ends in its place for a command root runs, so a link out of the directory is refused and
// the size is limited.
func (s *FileStore) read() (Record, error) {
	f, err := os.OpenInRoot(filepath.Dir(s.path), filepath.Base(s.path))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, nil
	}

	if err != nil {
		return Record{}, fmt.Errorf("selfupdate: load record: %w", err)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes))
	if err := errors.Join(err, f.Close()); err != nil {
		return Record{}, fmt.Errorf("selfupdate: load record: %w", err)
	}

	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return Record{}, fmt.Errorf("selfupdate: load record: %w: %s: %w", state.ErrCorrupt, s.path, err)
	}

	return rec, nil
}

func (s *FileStore) write(rec Record) error {
	rec.StartedAt = rec.StartedAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	// The cut may fall within a character, whose bytes are then dropped.
	rec.Reason = strings.ToValidUTF8(rec.Reason[:min(len(rec.Reason), maxReasonBytes)], "")

	if err := state.SaveJSON(s.path, rec, state.WithInheritedOwner()); err != nil {
		return fmt.Errorf("selfupdate: save record: %w", err)
	}

	return nil
}
