package filestore_test

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/memstore"
)

const interval = time.Minute

var errUnreachable = errors.New("store unreachable")

type read struct {
	name, ifVersion string
	downloaded      bool
}

// countingStore records every Read and fails reads or lists while told to. failListOf fails the
// List of one prefix only.
type countingStore struct {
	*memstore.Store
	failRead   atomic.Bool
	failList   atomic.Bool
	failListOf atomic.Pointer[string]

	mu    sync.Mutex
	reads []read
}

func newCountingStore() *countingStore {
	return &countingStore{Store: memstore.New()}
}

func (s *countingStore) Read(ctx context.Context, name, ifVersion string) (filestore.File, error) {
	if s.failRead.Load() {
		return filestore.File{}, errUnreachable
	}
	f, err := s.Store.Read(ctx, name, ifVersion)
	s.mu.Lock()
	s.reads = append(s.reads, read{name: name, ifVersion: ifVersion, downloaded: err == nil})
	s.mu.Unlock()
	return f, err
}

func (s *countingStore) List(ctx context.Context, prefix string) ([]string, error) {
	if s.failList.Load() {
		return nil, errUnreachable
	}
	if p := s.failListOf.Load(); p != nil && *p == prefix {
		return nil, errUnreachable
	}
	return s.Store.List(ctx, prefix)
}

func (s *countingStore) takeReads() []read {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reads
	s.reads = nil
	return r
}

// hook counts its calls and rejects content equal to reject.
type hook struct {
	reject string
	calls  atomic.Int64
}

func (h *hook) run(_ context.Context, f filestore.File) error {
	h.calls.Add(1)
	if h.reject != "" && string(f.Content) == h.reject {
		return errors.New("rejected content")
	}
	return nil
}

type harness struct {
	cache *filestore.Cache
	clock *clocktest.Manual
	rec   *logtest.Recorder
}

func newHarness(store filestore.Store, dir string) *harness {
	h := &harness{clock: clocktest.New(time.Unix(0, 0)), rec: logtest.New()}
	h.cache = filestore.New(store, filestore.Config{Interval: interval, Dir: dir},
		filestore.WithClock(h.clock),
		filestore.WithLogger(logging.Wrap(h.rec, logging.HandlerOptions{})))
	return h
}

func (h *harness) mustLoad(t *testing.T) {
	t.Helper()
	if err := h.cache.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

// run starts Run and returns once it sleeps; the test's cleanup stops it.
func (h *harness) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.cache.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	})
	h.waitSleep()
}

func (h *harness) waitSleep() {
	for h.clock.Pending() < 1 {
		runtime.Gosched()
	}
}

// tick runs one refresh round and returns once Run sleeps again.
func (h *harness) tick() {
	h.clock.Advance(interval)
	h.waitSleep()
}

func (h *harness) count(level slog.Level) int {
	n := 0
	for _, r := range h.rec.Records() {
		if r.Level == level {
			n++
		}
	}
	return n
}

func requireContent(t *testing.T, c *filestore.Cache, name, want string) {
	t.Helper()
	f, ok := c.Get(name)
	if !ok {
		t.Fatalf("Get(%q) served nothing, want %q", name, want)
	}
	if string(f.Content) != want {
		t.Fatalf("Get(%q) = %q, want %q", name, f.Content, want)
	}
}

func TestUnchangedFileIsReadConditionallyAndNotDownloaded(t *testing.T) {
	store := newCountingStore()
	store.Put("a", []byte("one"))
	h := newHarness(store, "")
	h.cache.Register("a", (&hook{}).run)
	h.mustLoad(t)
	loaded := store.takeReads()
	if len(loaded) != 1 || !loaded[0].downloaded {
		t.Fatalf("Load reads = %+v, want one download", loaded)
	}

	h.run(t)
	h.tick()
	h.tick()

	reads := store.takeReads()
	if len(reads) != 2 {
		t.Fatalf("reads = %+v, want one per round", reads)
	}
	for _, r := range reads {
		if r.downloaded || r.ifVersion != "1" {
			t.Fatalf("read = %+v, want a conditional read on version 1 that downloads nothing", r)
		}
	}
}

func TestChangedFileReachesGetWithinOneInterval(t *testing.T) {
	store := memstore.New()
	store.Put("a", []byte("one"))
	h := newHarness(store, "")
	h.cache.Register("a", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.Put("a", []byte("two"))
	h.tick()

	requireContent(t, h.cache, "a", "two")
}

func TestRejectedVersionKeepsPreviousCopyAndRunsHookOnce(t *testing.T) {
	store := memstore.New()
	store.Put("a", []byte("good"))
	hk := &hook{reject: "bad"}
	h := newHarness(store, "")
	h.cache.Register("a", hk.run)
	h.mustLoad(t)
	h.run(t)

	store.Put("a", []byte("bad"))
	h.tick()
	h.tick()
	h.tick()

	requireContent(t, h.cache, "a", "good")
	if got := hk.calls.Load(); got != 2 {
		t.Fatalf("hook calls = %d, want 2 (load and the rejected version)", got)
	}
	if got := h.count(slog.LevelError); got != 1 {
		t.Fatalf("ERROR records = %d, want 1", got)
	}
	h.rec.RequireRecord(t, slog.LevelError, "filestore change hook rejected a version, keeping the last good copy",
		map[string]any{"name": "a"})

	store.Put("a", []byte("better"))
	h.tick()
	requireContent(t, h.cache, "a", "better")
	if got := hk.calls.Load(); got != 3 {
		t.Fatalf("hook calls = %d, want 3", got)
	}
}

func TestUnreachableStoreKeepsLastGoodCopy(t *testing.T) {
	store := newCountingStore()
	store.Put("a", []byte("one"))
	store.Put("p/1", []byte("x"))
	h := newHarness(store, "")
	h.cache.Register("a", (&hook{}).run)
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.failRead.Store(true)
	store.failList.Store(true)
	h.tick()

	requireContent(t, h.cache, "a", "one")
	requireContent(t, h.cache, "p/1", "x")
	h.rec.RequireRecord(t, slog.LevelWarn, "filestore refresh failed, keeping the last good copy",
		map[string]any{"name": "a"})
	h.rec.RequireRecord(t, slog.LevelWarn, "filestore list failed", map[string]any{"prefix": "p/"})
	h.rec.RequireNone(t, slog.LevelError)
}

func TestDeletedFileKeepsItsCopy(t *testing.T) {
	store := memstore.New()
	store.Put("a", []byte("one"))
	h := newHarness(store, "")
	h.cache.Register("a", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.Delete("a")
	h.tick()

	requireContent(t, h.cache, "a", "one")
	h.rec.RequireRecord(t, slog.LevelWarn, "filestore refresh failed, keeping the last good copy",
		map[string]any{"name": "a"})
}

func TestLoadWithNoGoodCopyNamesTheFile(t *testing.T) {
	store := memstore.New()
	store.Put("rejected", []byte("bad"))
	store.Put("fine", []byte("ok"))
	h := newHarness(store, t.TempDir())
	h.cache.Register("missing", (&hook{}).run)
	h.cache.Register("rejected", (&hook{reject: "bad"}).run)
	h.cache.Register("fine", (&hook{}).run)

	err := h.cache.Load(t.Context())
	if err == nil {
		t.Fatal("Load = nil, want an error")
	}
	for _, name := range []string{`"missing"`, `"rejected"`} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("Load = %v, want it to name %s", err, name)
		}
	}
	if strings.Contains(err.Error(), `"fine"`) {
		t.Fatalf("Load = %v, names a file it served", err)
	}
	if !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("Load = %v, want it to wrap ErrNotFound", err)
	}
	requireContent(t, h.cache, "fine", "ok")
	if _, ok := h.cache.Get("rejected"); ok {
		t.Fatal("Get served a rejected version")
	}
}

// seedDisk loads the store's files through a Cache writing to dir.
func seedDisk(t *testing.T, store filestore.Store, dir string, register func(*filestore.Cache)) {
	t.Helper()
	h := newHarness(store, dir)
	register(h.cache)
	h.mustLoad(t)
}

func TestDiskFallbackPassesTheHook(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("a", []byte("from disk"))
	seedDisk(t, store, dir, func(c *filestore.Cache) { c.Register("a", (&hook{}).run) })
	store.failRead.Store(true)

	hk := &hook{}
	h := newHarness(store, dir)
	h.cache.Register("a", hk.run)
	h.mustLoad(t)

	requireContent(t, h.cache, "a", "from disk")
	if got := hk.calls.Load(); got != 1 {
		t.Fatalf("hook calls = %d, want 1", got)
	}
	h.rec.RequireRecord(t, slog.LevelWarn, "filestore serving the disk copy", map[string]any{"name": "a", "version": "1"})

	rejecting := newHarness(store, dir)
	rejecting.cache.Register("a", (&hook{reject: "from disk"}).run)
	if err := rejecting.cache.Load(t.Context()); err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Fatalf("Load = %v, want an error naming a", err)
	}
	if _, ok := rejecting.cache.Get("a"); ok {
		t.Fatal("Get served a disk copy the hook rejected")
	}
}

func TestDiskFallbackIsReadConditionallyOnItsVersion(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("a", []byte("one"))
	seedDisk(t, store, dir, func(c *filestore.Cache) { c.Register("a", (&hook{}).run) })
	store.failRead.Store(true)

	h := newHarness(store, dir)
	h.cache.Register("a", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)
	store.takeReads()
	store.failRead.Store(false)
	h.tick()

	reads := store.takeReads()
	if len(reads) != 1 || reads[0].downloaded || reads[0].ifVersion != "1" {
		t.Fatalf("reads = %+v, want a conditional read on the disk copy's version", reads)
	}
}

func TestRejectingHookAtLoadFallsBackToDiskCopy(t *testing.T) {
	dir := t.TempDir()
	store := memstore.New()
	store.Put("a", []byte("good"))
	seedDisk(t, store, dir, func(c *filestore.Cache) { c.Register("a", (&hook{}).run) })
	store.Put("a", []byte("bad"))

	hk := &hook{reject: "bad"}
	h := newHarness(store, dir)
	h.cache.Register("a", hk.run)
	h.mustLoad(t)

	requireContent(t, h.cache, "a", "good")
	h.rec.RequireRecord(t, slog.LevelError, "filestore change hook rejected a version", map[string]any{"name": "a", "version": "2"})
	h.rec.RequireRecord(t, slog.LevelWarn, "filestore serving the disk copy", map[string]any{"name": "a", "version": "1"})

	// The rejected version is the one seen, so its hook does not run again.
	h.run(t)
	h.tick()
	if got := hk.calls.Load(); got != 2 {
		t.Fatalf("hook calls = %d, want 2", got)
	}
	requireContent(t, h.cache, "a", "good")
}

func TestListFailureAtLoadTakesNamesFromDisk(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("p/1", []byte("one"))
	store.Put("p/2", []byte("two"))
	store.Put("q/1", []byte("other"))
	seedDisk(t, store, dir, func(c *filestore.Cache) {
		c.RegisterPrefix("p/", (&hook{}).run)
		c.RegisterPrefix("q/", (&hook{}).run)
	})
	store.failList.Store(true)

	h := newHarness(store, dir)
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)

	requireContent(t, h.cache, "p/1", "one")
	requireContent(t, h.cache, "p/2", "two")
	if _, ok := h.cache.Get("q/1"); ok {
		t.Fatal("Get served a file under no registered prefix")
	}
}

func TestListFailureAtLoadWithNoDiskCopyFails(t *testing.T) {
	for name, dir := range map[string]string{"no dir": "", "empty dir": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			store := newCountingStore()
			store.failList.Store(true)
			h := newHarness(store, dir)
			h.cache.RegisterPrefix("callers/", (&hook{}).run)

			err := h.cache.Load(t.Context())
			if err == nil || !strings.Contains(err.Error(), `"callers/"`) {
				t.Fatalf("Load error = %v, want one naming the prefix", err)
			}
			if !errors.Is(err, errUnreachable) {
				t.Fatalf("Load error = %v, want it to wrap the List error", err)
			}
		})
	}
}

func TestPrefixWithNoFilesLoads(t *testing.T) {
	h := newHarness(memstore.New(), "")
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)
}

func TestPrefixPicksUpNewFile(t *testing.T) {
	store := memstore.New()
	store.Put("p/1", []byte("one"))
	store.Put("p/own", []byte("own"))
	prefixHook, ownHook := &hook{}, &hook{}
	h := newHarness(store, "")
	h.cache.RegisterPrefix("p/", prefixHook.run)
	h.cache.Register("p/own", ownHook.run)
	h.mustLoad(t)
	h.run(t)

	if _, ok := h.cache.Get("p/2"); ok {
		t.Fatal("Get served a file before it existed")
	}
	store.Put("p/2", []byte("two"))
	h.tick()

	requireContent(t, h.cache, "p/1", "one")
	requireContent(t, h.cache, "p/2", "two")
	requireContent(t, h.cache, "p/own", "own")
	if got := prefixHook.calls.Load(); got != 2 {
		t.Fatalf("prefix hook calls = %d, want 2", got)
	}
	if got := ownHook.calls.Load(); got != 1 {
		t.Fatalf("own hook calls = %d, want 1", got)
	}
}

// requireNotServed fails t when c serves name.
func requireNotServed(t *testing.T, c *filestore.Cache, name string) {
	t.Helper()
	if f, ok := c.Get(name); ok {
		t.Fatalf("Get(%q) = %q, want nothing served", name, f.Content)
	}
}

// loadDuringOutage loads a Cache over dir whose store can neither list nor read, registering
// prefix, and returns it.
func loadDuringOutage(t *testing.T, store *countingStore, dir, prefix string) *harness {
	t.Helper()
	store.failList.Store(true)
	store.failRead.Store(true)
	t.Cleanup(func() {
		store.failList.Store(false)
		store.failRead.Store(false)
	})
	h := newHarness(store, dir)
	h.cache.RegisterPrefix(prefix, (&hook{}).run)
	h.mustLoad(t)
	return h
}

func TestLoadPrunesDiskCopiesItsPrefixNoLongerLists(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("callers/billing", []byte("billing"))
	store.Put("callers/web", []byte("web"))
	seedDisk(t, store, dir, func(c *filestore.Cache) { c.RegisterPrefix("callers/", (&hook{}).run) })
	store.Delete("callers/billing")

	h := newHarness(store, dir)
	h.cache.RegisterPrefix("callers/", (&hook{}).run)
	h.mustLoad(t)
	requireNotServed(t, h.cache, "callers/billing")
	h.rec.RequireRecord(t, slog.LevelInfo, "filestore dropping a file its prefix no longer lists",
		map[string]any{"name": "callers/billing"})

	outage := loadDuringOutage(t, store, dir, "callers/")
	requireNotServed(t, outage.cache, "callers/billing")
	requireContent(t, outage.cache, "callers/web", "web")
}

func TestPrefixFileTheListingOmitsIsRevoked(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("callers/billing", []byte("billing"))
	store.Put("callers/web", []byte("web"))
	h := newHarness(store, dir)
	h.cache.RegisterPrefix("callers/", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.Delete("callers/billing")
	h.tick()

	requireNotServed(t, h.cache, "callers/billing")
	requireContent(t, h.cache, "callers/web", "web")
	h.rec.RequireRecord(t, slog.LevelInfo, "filestore dropping a file its prefix no longer lists",
		map[string]any{"name": "callers/billing"})

	// Returning, the file is picked up again like any new one.
	store.Put("callers/billing", []byte("again"))
	h.tick()
	requireContent(t, h.cache, "callers/billing", "again")
	store.Delete("callers/billing")
	h.tick()

	outage := loadDuringOutage(t, store, dir, "callers/")
	requireNotServed(t, outage.cache, "callers/billing")
	requireContent(t, outage.cache, "callers/web", "web")
}

func TestEmptyListingRevokesEveryFileUnderThePrefix(t *testing.T) {
	store := memstore.New()
	store.Put("p/1", []byte("one"))
	store.Put("p/2", []byte("two"))
	h := newHarness(store, "")
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.Delete("p/1")
	store.Delete("p/2")
	h.tick()

	requireNotServed(t, h.cache, "p/1")
	requireNotServed(t, h.cache, "p/2")
}

func TestRegisteredNameUnderPrefixKeepsItsCopyWhenUnlisted(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("p/own", []byte("own"))
	h := newHarness(store, dir)
	h.cache.Register("p/own", (&hook{}).run)
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	store.Delete("p/own")
	h.tick()
	requireContent(t, h.cache, "p/own", "own")

	fresh := newHarness(store, dir)
	fresh.cache.Register("p/own", (&hook{}).run)
	fresh.cache.RegisterPrefix("p/", (&hook{}).run)
	fresh.mustLoad(t)
	requireContent(t, fresh.cache, "p/own", "own")
}

func TestNameUnderTwoPrefixesStaysWhileOneCannotList(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("p/x/1", []byte("one"))
	h := newHarness(store, dir)
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.cache.RegisterPrefix("p/x/", (&hook{}).run)
	h.mustLoad(t)
	h.run(t)

	failing := "p/x/"
	store.failListOf.Store(&failing)
	store.Delete("p/x/1")
	h.tick()
	requireContent(t, h.cache, "p/x/1", "one")

	// At Load too, the disk copy stays and is served while one covering prefix cannot list.
	fresh := newHarness(store, dir)
	fresh.cache.RegisterPrefix("p/", (&hook{}).run)
	fresh.cache.RegisterPrefix("p/x/", (&hook{}).run)
	fresh.mustLoad(t)
	requireContent(t, fresh.cache, "p/x/1", "one")

	store.failListOf.Store(nil)
	h.tick()
	requireNotServed(t, h.cache, "p/x/1")
}

func TestDiskCopyFollowsAcceptedVersions(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("a", []byte("one"))
	h := newHarness(store, dir)
	h.cache.Register("a", (&hook{reject: "bad"}).run)
	h.mustLoad(t)
	h.run(t)
	store.Put("a", []byte("two"))
	h.tick()
	store.Put("a", []byte("bad"))
	h.tick()

	store.failRead.Store(true)
	fresh := newHarness(store, dir)
	fresh.cache.Register("a", (&hook{}).run)
	fresh.mustLoad(t)
	requireContent(t, fresh.cache, "a", "two")
}

func TestGetDuringRounds(t *testing.T) {
	store := memstore.New()
	store.Put("a", []byte("v0"))
	h := newHarness(store, t.TempDir())
	h.cache.Register("a", (&hook{reject: "bad"}).run)
	h.mustLoad(t)
	h.run(t)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, ok := h.cache.Get("a")
				if !ok || !strings.HasPrefix(string(f.Content), "v") {
					t.Errorf("Get = %q, %v", f.Content, ok)
					return
				}
			}
		})
	}
	for i := range 20 {
		if i%3 == 0 {
			store.Put("a", []byte("bad"))
		} else {
			store.Put("a", []byte("v"+string(rune('a'+i))))
		}
		h.tick()
	}
	close(stop)
	wg.Wait()
}

func TestConfigValidate(t *testing.T) {
	if err := (filestore.Config{}).Validate(); err != nil {
		t.Fatalf("zero Config: %v", err)
	}
	if err := (filestore.Config{Interval: -time.Second}).Validate(); err == nil {
		t.Fatal("negative interval: want an error")
	}
	c := filestore.New(memstore.New(), filestore.Config{Interval: -time.Second})
	if err := c.Run(t.Context()); err == nil {
		t.Fatal("Run with a negative interval: want an error")
	}
}

func TestRegisterRejectsEmptyName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Register with an empty name did not panic")
		}
	}()
	filestore.New(memstore.New(), filestore.Config{}).Register("", (&hook{}).run)
}

func TestLongestPrefixTakesItsHookWhateverTheRegistrationOrder(t *testing.T) {
	store := memstore.New()
	store.Put("p/x/1", []byte("one"))
	for _, order := range [][]string{{"p/", "p/x/"}, {"p/x/", "p/"}} {
		hooks := map[string]*hook{"p/": {}, "p/x/": {}}
		h := newHarness(store, "")
		for _, prefix := range order {
			h.cache.RegisterPrefix(prefix, hooks[prefix].run)
		}
		h.mustLoad(t)
		if got := hooks["p/x/"].calls.Load(); got != 1 {
			t.Fatalf("order %v: longest prefix hook calls = %d, want 1", order, got)
		}
		if got := hooks["p/"].calls.Load(); got != 0 {
			t.Fatalf("order %v: shorter prefix hook calls = %d, want 0", order, got)
		}
	}
}

func TestRepeatedPrefixTakesTheHookRegisteredFirst(t *testing.T) {
	store := memstore.New()
	store.Put("p/1", []byte("one"))
	first, second := &hook{}, &hook{}
	h := newHarness(store, "")
	h.cache.RegisterPrefix("p/", first.run)
	h.cache.RegisterPrefix("p/", second.run)
	h.mustLoad(t)
	if first.calls.Load() != 1 || second.calls.Load() != 0 {
		t.Fatalf("hook calls = %d, %d, want 1, 0", first.calls.Load(), second.calls.Load())
	}
}

func TestRevocationDropsEachNameOnceAndDeletesItsDiskCopyCleanly(t *testing.T) {
	dir := t.TempDir()
	store := newCountingStore()
	store.Put("p/1", []byte("one"))
	store.Put("p/2", []byte("two"))
	h := newHarness(store, dir)
	h.cache.RegisterPrefix("p/", (&hook{}).run)
	h.mustLoad(t)

	// A second Load revokes names that are both tracked and on disk.
	store.Delete("p/1")
	store.Delete("p/2")
	h.mustLoad(t)

	requireNotServed(t, h.cache, "p/1")
	requireNotServed(t, h.cache, "p/2")
	if got := h.count(slog.LevelInfo); got != 2 {
		t.Fatalf("info records = %d, want one drop per name: %+v", got, h.rec.Records())
	}
	if got := h.count(slog.LevelWarn); got != 0 {
		t.Fatalf("warn records = %d, want none: %+v", got, h.rec.Records())
	}
}

func TestServingWithADiskCopyLogsNoWarning(t *testing.T) {
	store := memstore.New()
	store.Put("a", []byte("one"))
	h := newHarness(store, t.TempDir())
	h.cache.Register("a", (&hook{}).run)
	h.mustLoad(t)
	if got := h.count(slog.LevelWarn); got != 0 {
		t.Fatalf("warn records = %d, want none: %+v", got, h.rec.Records())
	}
}
