package filestore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
)

// Hook is run on each new version of a file before the Cache serves it. An error refuses that
// version, and the copy served before it stays in force. Hook must not modify f.Content.
//
// A Hook validates versions; it is not a change feed. It can run for a version the Cache ends up
// not serving, such as a store version rejected at Load before the disk copy takes its place, and
// it never runs when a file stops being served by revocation. State derived from what a file
// holds is read through Cache.Get, which reports a revoked file absent.
type Hook func(ctx context.Context, f File) error

// An Option adjusts a Cache that New builds.
type Option func(*Cache)

// WithClock sets the clock Run waits on between rounds. The default is clock.System().
func WithClock(c clock.Clock) Option {
	return func(cache *Cache) { cache.clock = c }
}

// WithLogger sets the logger the Cache reports failed refreshes and rejected versions to. The
// default is logging.Default().
func WithLogger(l *logging.Logger) Option {
	return func(cache *Cache) { cache.logger = l }
}

// Cache serves the files of a Store from memory and refreshes them on an interval. It serves only
// content a Hook accepted, and keeps the last such copy of a file when a refresh fails, finds the
// file missing or brings a version the hook refuses. A file served through a prefix and not
// registered by name is revoked once the store lists every registered prefix covering it and none
// of those listings holds it: Get stops serving it and its disk copy is deleted. Revocation is
// signalled only by Get returning false; no hook is called.
//
// Register and RegisterPrefix are called before Load, and Run after Load returns; Load and Run
// are never called concurrently. Get is safe to call from any goroutine at any time.
type Cache struct {
	store  Store
	cfg    Config
	clock  clock.Clock
	logger *logging.Logger

	names    map[string]Hook
	prefixes []prefixHook

	// mu guards the files map only. A file's content is swapped through its entry's served
	// pointer, so no lock is held while a store is read or a hook runs.
	mu    sync.RWMutex
	files map[string]*entry
}

type prefixHook struct {
	prefix string
	hook   Hook
}

// entry is the state of one file. seen is the version last read from the store, whether the hook
// accepted it or not, and is what the next read is conditional on; only Load and Run touch it.
// served is the copy Get returns, nil until a hook accepts one.
type entry struct {
	name   string
	hook   Hook
	seen   string
	served atomic.Pointer[File]
}

// New returns a Cache over store. A zero cfg.Interval is DefaultInterval.
func New(store Store, cfg Config, opts ...Option) *Cache {
	c := &Cache{
		store:  store,
		cfg:    cfg.withDefaults(),
		clock:  clock.System(),
		logger: logging.Default(),
		names:  map[string]Hook{},
		files:  map[string]*entry{},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Register serves the file name, run through h. It panics when name is empty.
func (c *Cache) Register(name string, h Hook) {
	if name == "" {
		panic("filestore: Register with an empty name")
	}
	c.names[name] = h
}

// RegisterPrefix serves every file whose name begins with prefix, each run through h, including
// files that appear under it while Run refreshes. A name registered with Register takes its own
// hook, and a name under several prefixes takes the hook of the longest. A file revoked under
// prefix is signalled only by Get returning false; h is not called for it.
func (c *Cache) RegisterPrefix(prefix string, h Hook) {
	c.prefixes = append(c.prefixes, prefixHook{prefix: prefix, hook: h})
}

// Get returns the copy of name the Cache serves, and false when it serves none. The Content is
// shared with every other caller: the Cache never modifies it, and the caller must not.
func (c *Cache) Get(name string) (File, bool) {
	c.mu.RLock()
	e := c.files[name]
	c.mu.RUnlock()
	if e == nil {
		return File{}, false
	}
	f := e.served.Load()
	if f == nil {
		return File{}, false
	}
	return *f, true
}

// Load reads each registered file, and each file the store lists under a registered prefix, runs
// it through its hook and serves it. When the store cannot be read, or the hook rejects the store's
// version, the disk copy takes its place once the hook accepts it. When the store cannot list a
// prefix, the names under it come from the disk copies. A disk copy under a prefix the store lists
// that the listing omits is revoked and deleted, as Cache describes. Load returns an error naming
// every prefix the store cannot list with no disk copy under it, and every file left with no good
// copy; a prefix the store lists as empty is not an error.
func (c *Cache) Load(ctx context.Context) error {
	if err := c.cfg.Validate(); err != nil {
		return err
	}
	errs := c.discover(ctx, true)
	for _, e := range c.entries() {
		if err := c.load(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Run refreshes the files every Interval until ctx ends, and returns ctx's error. Each round lists
// the registered prefixes, picking up files new under them and revoking the files their listings
// omit, as Cache describes, and reads every file conditionally on the version last seen. A file changes in Get only once its hook accepts the new version; files
// under one prefix change one at a time, not together.
func (c *Cache) Run(ctx context.Context) error {
	if err := c.cfg.Validate(); err != nil {
		return err
	}
	for {
		if err := c.clock.Sleep(ctx, c.cfg.Interval); err != nil {
			return err
		}
		c.discover(ctx, false)
		for _, e := range c.entries() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.refresh(ctx, e)
		}
	}
}

// discover tracks every registered name and every name listed under a registered prefix, then
// revokes the names the listings omit. A prefix the store cannot list takes its names from the disk
// copies when fromDisk is set, and is returned as an error when none is under it; otherwise the
// names already tracked under it stay as they are. fromDisk also extends revocation to the disk
// copies no entry is tracked for.
func (c *Cache) discover(ctx context.Context, fromDisk bool) []error {
	var errs []error
	for name := range c.names {
		c.track(name)
	}
	listed, failed := map[string]bool{}, map[string]bool{}
	for _, p := range c.prefixes {
		names, err := c.store.List(ctx, p.prefix)
		if err != nil {
			failed[p.prefix] = true
			c.logger.WarnContext(ctx, "filestore list failed", "prefix", p.prefix, "err", err)
			if !fromDisk {
				continue
			}
			if c.cfg.Dir != "" {
				names = diskNames(c.cfg.Dir, p.prefix)
			}
			if len(names) == 0 {
				errs = append(errs, fmt.Errorf("filestore: could not list %q and no disk copy is under it: %w", p.prefix, err))
				continue
			}
		}
		for _, name := range names {
			// An empty name cannot be stored on disk, and no prefix is registered for one.
			if name != "" && strings.HasPrefix(name, p.prefix) {
				c.track(name)
				if err == nil {
					listed[name] = true
				}
			}
		}
	}
	c.revoke(ctx, listed, failed, fromDisk)
	return errs
}

// revoke drops every tracked name, and with withDisk every name with a disk copy, that revoked
// reports, deleting its disk copy when Dir is set. A failed removal is logged and the next name is
// still revoked. Load and Run, the only callers, never run a refresh concurrently with it, so no
// read of a dropped entry can serve or write it again; a Get that found the entry just before it
// was dropped returns that copy once.
func (c *Cache) revoke(ctx context.Context, listed, failed map[string]bool, withDisk bool) {
	var names []string
	for _, e := range c.entries() {
		names = append(names, e.name)
	}
	if withDisk && c.cfg.Dir != "" {
		names = append(names, diskNames(c.cfg.Dir, "")...)
		slices.Sort(names)
		names = slices.Compact(names)
	}
	for _, name := range names {
		if !c.revoked(name, listed, failed) {
			continue
		}
		c.mu.Lock()
		delete(c.files, name)
		c.mu.Unlock()
		c.logger.InfoContext(ctx, "filestore dropping a file its prefix no longer lists", "name", name)
		if c.cfg.Dir == "" {
			continue
		}
		if err := removeDisk(c.cfg.Dir, name); err != nil {
			c.logger.WarnContext(ctx, "filestore could not remove the disk copy", "name", name, "err", err)
		}
	}
}

// revoked reports whether name is served only through prefixes that the store listed this round
// and that all omit it: it is not registered by name, at least one registered prefix covers it,
// none of those failed to list, and no listing held it.
func (c *Cache) revoked(name string, listed, failed map[string]bool) bool {
	if _, ok := c.names[name]; ok || listed[name] {
		return false
	}
	covered := false
	for _, p := range c.prefixes {
		if !strings.HasPrefix(name, p.prefix) {
			continue
		}
		if failed[p.prefix] {
			return false
		}
		covered = true
	}
	return covered
}

// track adds an entry for name, with the hook that applies to it, unless one exists.
func (c *Cache) track(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.files[name]; ok {
		return
	}
	c.files[name] = &entry{name: name, hook: c.hookFor(name)}
}

// hookFor returns the hook of name's own registration, or else of the longest registered prefix
// name begins with.
func (c *Cache) hookFor(name string) Hook {
	if h, ok := c.names[name]; ok {
		return h
	}
	var best *prefixHook
	for i, p := range c.prefixes {
		if strings.HasPrefix(name, p.prefix) && (best == nil || len(p.prefix) > len(best.prefix)) {
			best = &c.prefixes[i]
		}
	}
	return best.hook
}

// entries returns the tracked entries sorted by name.
func (c *Cache) entries() []*entry {
	c.mu.RLock()
	es := make([]*entry, 0, len(c.files))
	for _, e := range c.files {
		es = append(es, e)
	}
	c.mu.RUnlock()
	slices.SortFunc(es, func(a, b *entry) int { return cmp.Compare(a.name, b.name) })
	return es
}

// load serves e from the store, or from its disk copy when the store cannot be read or its version
// is rejected, and returns an error naming e when neither passes the hook.
func (c *Cache) load(ctx context.Context, e *entry) error {
	f, err := c.store.Read(ctx, e.name, "")
	if err == nil {
		e.seen = f.Version
		hookErr := e.hook(ctx, f)
		if hookErr == nil {
			c.serve(ctx, e, f)
			return nil
		}
		c.logger.ErrorContext(ctx, "filestore change hook rejected a version",
			"name", e.name, "version", f.Version, "err", hookErr)
		err = fmt.Errorf("version %s rejected: %w", f.Version, hookErr)
	}

	if c.cfg.Dir == "" {
		return fmt.Errorf("filestore: no good copy of %q: %w", e.name, err)
	}
	content, version, ok := readDisk(c.cfg.Dir, e.name)
	if !ok {
		return fmt.Errorf("filestore: no good copy of %q: %w", e.name, err)
	}
	disk := File{Name: e.name, Content: content, Version: version}
	if hookErr := e.hook(ctx, disk); hookErr != nil {
		return fmt.Errorf("filestore: no good copy of %q: %w",
			e.name, errors.Join(err, fmt.Errorf("disk copy rejected: %w", hookErr)))
	}
	if e.seen == "" {
		// The store gave no version, so the next read is conditional on the one served.
		e.seen = version
	}
	e.served.Store(&disk)
	c.logger.WarnContext(ctx, "filestore serving the disk copy", "name", e.name, "version", version, "err", err)
	return nil
}

// refresh reads e conditionally on the version last seen and serves a new version its hook
// accepts. A failed read, a missing file and a rejected version keep the copy already served.
func (c *Cache) refresh(ctx context.Context, e *entry) {
	f, err := c.store.Read(ctx, e.name, e.seen)
	switch {
	case errors.Is(err, ErrNotModified):
		return
	case err != nil:
		c.logger.WarnContext(ctx, "filestore refresh failed, keeping the last good copy", "name", e.name, "err", err)
		return
	case e.seen != "" && f.Version == e.seen:
		// A store that ignores the condition still runs the hook once per version.
		return
	}
	e.seen = f.Version
	if err := e.hook(ctx, f); err != nil {
		c.logger.ErrorContext(ctx, "filestore change hook rejected a version, keeping the last good copy",
			"name", e.name, "version", f.Version, "err", err)
		return
	}
	c.serve(ctx, e, f)
}

// serve makes f the copy Get returns for e and writes it to the disk copy when Dir is set. A
// failed write is logged and leaves f served.
func (c *Cache) serve(ctx context.Context, e *entry, f File) {
	e.served.Store(&f)
	if c.cfg.Dir == "" {
		return
	}
	if err := writeDisk(c.cfg.Dir, e.name, f.Content, f.Version); err != nil {
		c.logger.WarnContext(ctx, "filestore could not write the disk copy", "name", e.name, "err", err)
	}
}
