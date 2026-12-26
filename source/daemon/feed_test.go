package daemon

import (
	"strings"
	"testing"
)

func TestMemberPhaseString(t *testing.T) {
	for p, want := range map[memberPhase]string{
		memberIdle:     "not started",
		memberStarting: "starting",
		memberRunning:  "running",
		memberExited:   "exited",
		memberIsolated: "exited with a panic and is isolated",
	} {
		if got := p.String(); got != want {
			t.Errorf("memberPhase(%d).String() = %q, want %q", int(p), got, want)
		}
	}
}

func TestFeedBetweenTwoStartsIsStartingWithNoMemberStarting(t *testing.T) {
	f := feed{
		phase:   phaseStarting,
		members: []memberFeed{{name: "a", phase: memberRunning, done: make(chan struct{})}, {name: "b"}},
		index:   map[string]int{"a": 0, "b": 1},
	}

	if err := f.ready(); err == nil || err.Error() != "daemon: supervisor is starting" {
		t.Errorf("ready() = %v, want the supervisor starting with no member named", err)
	}
	if err := f.running("a"); err != nil {
		t.Errorf("running(a) = %v, want nil", err)
	}
	if err := f.running("b"); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Errorf("running(b) = %v, want b not started", err)
	}
}

func TestFeedTakesARunningMemberWhoseDoneClosedAsExited(t *testing.T) {
	done := make(chan struct{})
	f := feed{
		phase:   phaseRunning,
		members: []memberFeed{{name: "a", phase: memberRunning, done: done}},
		index:   map[string]int{"a": 0},
	}
	if err := f.ready(); err != nil {
		t.Fatalf("ready() = %v while a runs, want nil", err)
	}

	close(done)
	if err := f.ready(); err == nil || err.Error() != `daemon: runner "a" exited` {
		t.Errorf("ready() = %v, want a exited", err)
	}
	if err := f.running("a"); err == nil || !strings.HasSuffix(err.Error(), "is not running: exited") {
		t.Errorf("running(a) = %v, want a not running: exited", err)
	}
}
