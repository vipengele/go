package resilience_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

// bulkheadFixture is a bulkhead of 2 places and a queue of 2 callers that wait up to 5 seconds,
// on a manual clock with a recorder of its events.
type bulkheadFixture struct {
	t      *testing.T
	clock  *clocktest.Manual
	events *recorder
	bh     *resilience.Bulkhead
}

func newBulkhead(t *testing.T, mutate ...func(*resilience.BulkheadConfig)) *bulkheadFixture {
	t.Helper()

	cfg := resilience.BulkheadConfig{MaxConcurrent: 2, MaxQueue: 2, MaxWait: 5 * time.Second}
	for _, m := range mutate {
		m(&cfg)
	}

	f := &bulkheadFixture{t: t, clock: newManual(), events: &recorder{}}
	bh, err := resilience.NewBulkhead("bulkhead", cfg,
		resilience.WithClock(f.clock), resilience.WithListener(f.events.listen))
	if err != nil {
		t.Fatalf("NewBulkhead: %v", err)
	}
	f.bh = bh
	return f
}

// hold runs a call that keeps its place until the returned release function is called, and
// returns once the call holds the place.
func (f *bulkheadFixture) hold() (release func(), result <-chan error) {
	f.t.Helper()

	gate := make(chan struct{})
	result = startDo(f.t, context.Background(), f.bh, func(context.Context) error {
		<-gate
		return nil
	})
	return func() { close(gate) }, result
}

// queue starts a call that waits for a place and returns once it is queued, with the order it
// ran in recorded in order.
func (f *bulkheadFixture) queue(ctx context.Context, id int, order *orderLog, wantPending int) <-chan error {
	f.t.Helper()

	result := goDo(ctx, f.bh, func(context.Context) error {
		order.add(id)
		return nil
	})
	waitPending(f.t, f.clock, wantPending)
	return result
}

type orderLog struct {
	mu  sync.Mutex
	ids []int
}

func (o *orderLog) add(id int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ids = append(o.ids, id)
}

func (o *orderLog) get() []int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]int(nil), o.ids...)
}

func wantBulkheadRefusal(t *testing.T, err error, reason resilience.Reason, permits int) {
	t.Helper()

	var re *resilience.RefusalError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want a *RefusalError", err)
	}
	if re.Policy != "bulkhead" || re.Reason != reason || re.Permits != permits {
		t.Errorf("refusal = %+v, want policy bulkhead, reason %q, %d permits", re, reason, permits)
	}
}

func wantAvailable(t *testing.T, bh *resilience.Bulkhead, want int) {
	t.Helper()

	if got := bh.Available(); got != want {
		t.Errorf("Available = %d, want %d", got, want)
	}
}

func TestBulkheadTakesAPlaceUntilTheOperationReturns(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	wantAvailable(t, f.bh, 2)

	release1, res1 := f.hold()
	wantAvailable(t, f.bh, 1)
	release2, res2 := f.hold()
	wantAvailable(t, f.bh, 0)

	release1()
	if err := <-res1; err != nil {
		t.Fatalf("Do = %v", err)
	}
	wantAvailable(t, f.bh, 1)
	release2()
	if err := <-res2; err != nil {
		t.Fatalf("Do = %v", err)
	}
	wantAvailable(t, f.bh, 2)
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestBulkheadName(t *testing.T) {
	t.Parallel()

	if got := newBulkhead(t).bh.Name(); got != "bulkhead" {
		t.Errorf("Name = %q, want bulkhead", got)
	}
}

func TestBulkheadReturnsTheErrorOfTheOperationUnchanged(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	want := errors.New("boom")
	if err := f.bh.Do(context.Background(), func(context.Context) error { return want }); err != want {
		t.Errorf("Do = %v, want the operation's error", err)
	}
	wantAvailable(t, f.bh, 2)
}

func TestBulkheadReleasesThePlaceWhenTheOperationPanics(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Do did not propagate the panic")
			}
		}()
		_ = f.bh.Do(context.Background(), func(context.Context) error { panic("boom") })
	}()
	wantAvailable(t, f.bh, 2)
}

func TestBulkheadServesTheQueueInOrder(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1; c.MaxQueue = 3 })
	release, held := f.hold()

	order := &orderLog{}
	results := []<-chan error{
		f.queue(context.Background(), 1, order, 1),
		f.queue(context.Background(), 2, order, 2),
		f.queue(context.Background(), 3, order, 3),
	}
	wantAvailable(t, f.bh, 0)

	release()
	if err := <-held; err != nil {
		t.Fatalf("Do = %v", err)
	}
	for i, r := range results {
		if err := <-r; err != nil {
			t.Fatalf("queued Do %d = %v", i+1, err)
		}
	}
	if got := order.get(); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Errorf("order = %v, want [1 2 3]", got)
	}
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}
	wantAvailable(t, f.bh, 1)
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestBulkheadRefusesACallThatFindsNoPlaceAndNoQueueRoom(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxQueue = 1 })
	releaseA, heldA := f.hold()
	releaseB, heldB := f.hold()
	order := &orderLog{}
	queued := f.queue(context.Background(), 1, order, 1)

	called := false
	err := f.bh.Do(context.Background(), func(context.Context) error { called = true; return nil })
	wantBulkheadRefusal(t, err, resilience.ReasonBulkheadFull, 2)
	if called {
		t.Error("the operation ran although the call was refused")
	}
	if got := f.events.all(); len(got) != 1 || got[0].Kind != resilience.EventRefused || got[0].Err != err ||
		got[0].Policy != "bulkhead" || !got[0].Time.Equal(f.clock.Now()) {
		t.Errorf("events = %+v, want one EventRefused carrying the refusal", got)
	}

	releaseA()
	releaseB()
	for _, r := range []<-chan error{heldA, heldB, queued} {
		if err := <-r; err != nil {
			t.Fatalf("Do = %v", err)
		}
	}
}

func TestBulkheadWithoutAQueueRefusesAtOnce(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxQueue = 0; c.MaxWait = 0 })
	releaseA, heldA := f.hold()
	releaseB, heldB := f.hold()

	err := f.bh.Do(context.Background(), func(context.Context) error { return nil })
	wantBulkheadRefusal(t, err, resilience.ReasonBulkheadFull, 2)
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}

	releaseA()
	releaseB()
	for _, r := range []<-chan error{heldA, heldB} {
		if err := <-r; err != nil {
			t.Fatalf("Do = %v", err)
		}
	}
}

func TestBulkheadRefusesAQueuedCallWhoseWaitRunsOut(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1; c.MaxQueue = 2 })
	release, held := f.hold()
	order := &orderLog{}

	first := f.queue(context.Background(), 1, order, 1)
	f.clock.Advance(2 * time.Second)
	second := f.queue(context.Background(), 2, order, 2)

	f.clock.Advance(3 * time.Second)
	wantBulkheadRefusal(t, <-first, resilience.ReasonBulkheadWait, 1)
	waitPending(t, f.clock, 1)
	if got := f.events.all(); len(got) != 1 || got[0].Kind != resilience.EventRefused {
		t.Errorf("events = %+v, want one EventRefused", got)
	}

	f.clock.Advance(2 * time.Second)
	wantBulkheadRefusal(t, <-second, resilience.ReasonBulkheadWait, 1)
	waitPending(t, f.clock, 0)
	if got := order.get(); len(got) != 0 {
		t.Errorf("operations ran: %v, want none", got)
	}
	if got := f.events.kinds(); len(got) != 2 {
		t.Errorf("events = %v, want two refusals", got)
	}

	release()
	if err := <-held; err != nil {
		t.Fatalf("Do = %v", err)
	}
	wantAvailable(t, f.bh, 1)

	// The room the expired callers left is free again.
	if err := f.bh.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Errorf("Do = %v", err)
	}
}

func TestBulkheadQueuedCallerWhoseContextEndsLeavesTheQueue(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1; c.MaxQueue = 1 })
	release, held := f.hold()
	order := &orderLog{}

	ctx, cancel := context.WithCancel(context.Background())
	queued := f.queue(ctx, 1, order, 1)
	cancel()
	if err := <-queued; !errors.Is(err, context.Canceled) {
		t.Fatalf("Do = %v, want context.Canceled", err)
	}
	waitPending(t, f.clock, 0)
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}

	// Its slot is free: another caller queues, and is served when the place is released.
	next := f.queue(context.Background(), 2, order, 1)
	release()
	if err := <-held; err != nil {
		t.Fatalf("Do = %v", err)
	}
	if err := <-next; err != nil {
		t.Fatalf("Do = %v", err)
	}
	if got := order.get(); len(got) != 1 || got[0] != 2 {
		t.Errorf("order = %v, want [2]", got)
	}
	wantAvailable(t, f.bh, 1)
}

func TestBulkheadTakesNoPlaceForAContextThatHasEnded(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := f.bh.Do(ctx, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, context.Canceled) || called {
		t.Errorf("Do = %v (operation ran: %v), want context.Canceled and no call", err, called)
	}
	wantAvailable(t, f.bh, 2)
}

func TestBulkheadDoesNotCallListenersUnderItsLock(t *testing.T) {
	t.Parallel()

	clk := newManual()
	var bh *resilience.Bulkhead
	available := make(chan int, 1)
	bh, err := resilience.NewBulkhead("bulkhead", resilience.BulkheadConfig{MaxConcurrent: 1},
		resilience.WithClock(clk), resilience.WithListener(func(resilience.Event) { available <- bh.Available() }))
	if err != nil {
		t.Fatalf("NewBulkhead: %v", err)
	}

	gate := make(chan struct{})
	held := startDo(t, context.Background(), bh, func(context.Context) error { <-gate; return nil })
	_ = bh.Do(context.Background(), func(context.Context) error { return nil })
	if got := <-available; got != 0 {
		t.Errorf("Available inside the listener = %d, want 0", got)
	}
	close(gate)
	if err := <-held; err != nil {
		t.Fatalf("Do = %v", err)
	}
}

func TestBulkheadRefusalsAreNotRetried(t *testing.T) {
	t.Parallel()

	for _, reason := range []resilience.Reason{resilience.ReasonBulkheadFull, resilience.ReasonBulkheadWait} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 5, Backoff: fixed(t, 0)},
				resilience.WithClock(newManual()))
			refusal := resilience.NewRefusal("bulkhead", reason)
			calls := 0
			err := p.Do(context.Background(), func(context.Context) error {
				calls++
				return refusal
			})
			if err != error(refusal) || calls != 1 {
				t.Errorf("Do = %v after %d calls, want the refusal after 1", err, calls)
			}
		})
	}
}

func TestNewBulkheadRejectsInvalidConfigurations(t *testing.T) {
	t.Parallel()

	valid := resilience.BulkheadConfig{MaxConcurrent: 2, MaxQueue: 1, MaxWait: time.Second}
	tests := []struct {
		name   string
		policy string
		mutate func(*resilience.BulkheadConfig)
		opts   []resilience.Option
		option string
	}{
		{name: "empty name", policy: "", option: "name"},
		{name: "zero max concurrent", policy: "b", mutate: func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 0 }, option: "MaxConcurrent"},
		{name: "negative max concurrent", policy: "b", mutate: func(c *resilience.BulkheadConfig) { c.MaxConcurrent = -1 }, option: "MaxConcurrent"},
		{name: "negative max queue", policy: "b", mutate: func(c *resilience.BulkheadConfig) { c.MaxQueue = -1 }, option: "MaxQueue"},
		{name: "queue without a wait", policy: "b", mutate: func(c *resilience.BulkheadConfig) { c.MaxWait = 0 }, option: "MaxWait"},
		{name: "queue with a negative wait", policy: "b", mutate: func(c *resilience.BulkheadConfig) { c.MaxWait = -1 }, option: "MaxWait"},
		{name: "nil clock", policy: "b", opts: []resilience.Option{resilience.WithClock(nil)}, option: "WithClock"},
		{name: "nil listener", policy: "b", opts: []resilience.Option{resilience.WithListener(nil)}, option: "WithListener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := valid
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			bh, err := resilience.NewBulkhead(tt.policy, cfg, tt.opts...)
			var ce *resilience.ConfigError
			if !errors.As(err, &ce) || ce.Option != tt.option {
				t.Fatalf("NewBulkhead = %v, want a *ConfigError for %s", err, tt.option)
			}
			if bh != nil {
				t.Error("NewBulkhead returned a bulkhead with its error")
			}
		})
	}
}

func TestNewBulkheadIgnoresTheWaitWithoutAQueue(t *testing.T) {
	t.Parallel()

	for _, wait := range []time.Duration{-1, 0, time.Second} {
		if _, err := resilience.NewBulkhead("b", resilience.BulkheadConfig{MaxConcurrent: 1, MaxWait: wait}); err != nil {
			t.Errorf("NewBulkhead with MaxWait %v and no queue = %v, want nil", wait, err)
		}
	}
}

func TestBulkheadIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	const maxConcurrent = 3
	bh, err := resilience.NewBulkhead("bulkhead",
		resilience.BulkheadConfig{MaxConcurrent: maxConcurrent, MaxQueue: 1000, MaxWait: time.Hour})
	if err != nil {
		t.Fatalf("NewBulkhead: %v", err)
	}

	var (
		running, peak, done atomic.Int64
		wg                  sync.WaitGroup
	)
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := bh.Do(context.Background(), func(context.Context) error {
				n := running.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				running.Add(-1)
				done.Add(1)
				return nil
			})
			if err != nil {
				t.Errorf("Do = %v", err)
			}
		}()
	}
	wg.Wait()

	if peak.Load() > maxConcurrent || done.Load() != 200 {
		t.Errorf("peak = %d (limit %d), done = %d, want at most the limit and 200", peak.Load(), maxConcurrent, done.Load())
	}
	wantAvailable(t, bh, maxConcurrent)
}

func TestBulkheadNeverLeaksAPlaceWhenAContextEndsAsItIsHandedOver(t *testing.T) {
	t.Parallel()

	for range 200 {
		f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1; c.MaxQueue = 1 })
		release, held := f.hold()

		ctx, cancel := context.WithCancel(context.Background())
		queued := f.queue(ctx, 1, &orderLog{}, 1)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); release() }()
		go func() { defer wg.Done(); cancel() }()
		wg.Wait()

		if err := <-held; err != nil {
			t.Fatalf("Do = %v", err)
		}
		if err := <-queued; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("queued Do = %v, want nil or context.Canceled", err)
		}
		wantAvailable(t, f.bh, 1)
		waitPending(t, f.clock, 0)

		// The place is not lost: a later caller takes it.
		if err := f.bh.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatalf("Do after the race = %v", err)
		}
	}
}

func TestBulkheadAcquireReleasesItsPlaceOnce(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	releaseA, err := f.bh.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire = %v", err)
	}
	releaseB, err := f.bh.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire = %v", err)
	}
	wantAvailable(t, f.bh, 0)

	releaseA()
	releaseA()
	wantAvailable(t, f.bh, 1)
	releaseB()
	wantAvailable(t, f.bh, 2)
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestBulkheadAcquireReleaseHandsThePlaceToAQueuedCaller(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1 })
	release, err := f.bh.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire = %v", err)
	}

	type acquired struct {
		release func()
		err     error
	}
	queued := make(chan acquired, 1)
	go func() {
		r, err := f.bh.Acquire(context.Background())
		queued <- acquired{r, err}
	}()
	waitPending(t, f.clock, 1)

	release()
	got := <-queued
	if got.err != nil {
		t.Fatalf("queued Acquire = %v", got.err)
	}
	wantAvailable(t, f.bh, 0)
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}

	release()
	wantAvailable(t, f.bh, 0)
	got.release()
	wantAvailable(t, f.bh, 1)
}

func TestBulkheadAcquireRefusesWhenNoPlaceAndNoQueueRoom(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t, func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1; c.MaxQueue = 0; c.MaxWait = 0 })
	release, err := f.bh.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire = %v", err)
	}
	defer release()

	refused, err := f.bh.Acquire(context.Background())
	wantBulkheadRefusal(t, err, resilience.ReasonBulkheadFull, 1)
	if refused != nil {
		t.Error("release is not nil alongside a refusal")
	}
	if got := f.events.all(); len(got) != 1 || got[0].Kind != resilience.EventRefused || got[0].Err != err {
		t.Errorf("events = %+v, want one EventRefused carrying the refusal", got)
	}
}

func TestBulkheadAcquireWithAnEndedContextTakesNoPlace(t *testing.T) {
	t.Parallel()

	f := newBulkhead(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	release, err := f.bh.Acquire(ctx)
	if !errors.Is(err, context.Canceled) || release != nil {
		t.Errorf("Acquire = %v, %v, want a nil release and context.Canceled", release != nil, err)
	}
	wantAvailable(t, f.bh, 2)
}
