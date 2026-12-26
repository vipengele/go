package host

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"go.vipengele.org/commons/logging/logtest"
)

// observed is an Observer that keeps every Event.
type observed struct {
	mu     sync.Mutex
	events []Event
}

func (o *observed) Observe(_ context.Context, e Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

// kinds returns each event as its kind and member, and the state of an EventMemberStatus.
func (o *observed) kinds() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var kinds []string
	for _, e := range o.events {
		k := string(e.Kind)
		if e.Member != "" {
			k += " " + e.Member
		}
		if e.Kind == EventMemberStatus {
			k += " " + string(e.Status.State)
		}
		kinds = append(kinds, k)
	}
	return kinds
}

func TestObserverSeesTheLifeOfEachMember(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, bad := &observed{}, b.fake("bad")
		b.run([]Option{WithObserver(obs)}, b.fake("a"), NewGroup("g", bad))
		bad.exit(errBoom)
		wantErrors(t, b.returned(), errBoom)
		equal(t, "events", obs.kinds(), []string{
			"member starting a", "member status a running", "member started a",
			"member starting g",
			"member starting bad", "member status bad running", "member started bad",
			"member status g running", "member started g",
			"ready",
			"member status bad failed", "member failed bad", "member status g failed", "member failed g",
			"stopping",
			"member stopping g", "member stopping bad", "member stopped bad", "member stopped g",
			"member stopping a", "member status a completed", "member stopped a",
		})
		for _, e := range obs.events {
			if !e.Time.Equal(b.begun) {
				t.Errorf("%s at %v, want the clock's time", e.Kind, e.Time)
			}
			if carries := e.Kind == EventMemberFailed || e.Kind == EventStopping; carries != errors.Is(e.Err, errBoom) {
				t.Errorf("%s %s carries %v", e.Kind, e.Member, e.Err)
			}
		}
	})
}

func TestAnIsolatedPanicDuringStartIsReportedOnce(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, p, next := &observed{}, b.fake("p"), b.fake("next")
		next.onStart = func(context.Context) error { p.exit(&PanicError{Member: "p", Value: errBoom}); return nil }
		b.run([]Option{WithObserver(obs), WithPanicPolicy(PanicIsolate)}, p, next)
		b.stillRunning()
		// The exit may be seen before or after next is reported started.
		failures := slices.DeleteFunc(obs.kinds(), func(k string) bool { return k != "member failed p" })
		equal(t, "failures", failures, []string{"member failed p"})
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

// observingFake is a member that is an Observer.
type observingFake struct {
	*fake
	*observed
}

func TestAMemberThatIsAnObserverReceivesTheEvents(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		top := observingFake{b.fake("top"), &observed{}}
		nested := observingFake{b.fake("nested"), &observed{}}
		b.run(nil, b.fake("a"), top, NewGroup("g", nested))
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		all := top.kinds()
		if len(all) != 26 || all[0] != "member starting a" || all[len(all)-1] != "member stopped a" {
			t.Errorf("top received %v, want every event", all)
		}
		// All but the first seven, which come before its Group starts its members.
		equal(t, "events of nested", nested.kinds(), all[7:])
	})
}

// reverser is an Observer that reverses the Members of every Event it is given.
type reverser struct{}

func (reverser) Observe(_ context.Context, e Event) { slices.Reverse(e.Members) }

func TestAnObserverEditingMembersDoesNotReachTheNextNorTheCaller(t *testing.T) {
	obs := &observed{}
	h, err := New(Secondary(), WithObserver(reverser{}), WithObserver(obs))
	if err != nil {
		t.Fatal(err)
	}
	members := []string{"a", "b"}
	h.Observe(t.Context(), Event{Kind: EventReloadApplied, Members: members})
	if got := obs.events[0].Members; !slices.Equal(got, []string{"a", "b"}) || !slices.Equal(members, got) {
		t.Errorf("Members = %v and the caller's = %v, want [a b] for both", got, members)
	}
}

type panickingObserver struct{}

func (panickingObserver) Observe(context.Context, Event) { panic("observer boom") }

func TestAPanickingObserverIsLoggedAndChangesNothing(t *testing.T) {
	rec := logtest.New()
	before := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(before) })

	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		b.run([]Option{WithObserver(panickingObserver{}), WithObserver(obs)}, b.fake("a"))
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		if got := len(obs.kinds()); got != 8 || len(rec.Records()) != got {
			t.Errorf("%d events and %d records, want 8 of each", got, len(rec.Records()))
		}
		rec.RequireRecord(t, slog.LevelError, msgObserverPanicked, map[string]any{
			"event": string(EventMemberStarting), "panic": "observer boom",
		})
	})
}
