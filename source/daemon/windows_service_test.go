package daemon

import (
	"testing"
	"time"
)

// fakeSCM stands in for the Windows service control manager: the test sends controls on requests
// and reads each status the handler reports on statuses. code receives the exit code the handler
// returned, and runErr is what the dispatcher returns once it has.
type fakeSCM struct {
	requests chan scmRequest
	statuses chan scmStatus
	code     chan uint32
	runErr   error
}

func newFakeSCM() *fakeSCM {
	return &fakeSCM{
		requests: make(chan scmRequest),
		statuses: make(chan scmStatus, 16),
		code:     make(chan uint32, 1),
	}
}

// run is the runWindowsService seam: it serves execute as the dispatcher does.
func (f *fakeSCM) run(execute scmExecute) error {
	f.code <- execute(f.requests, func(st scmStatus) { f.statuses <- st })
	return f.runErr
}

// next returns the next status the handler reports, failing the test when none comes in a few
// seconds.
func (f *fakeSCM) next(t *testing.T) scmStatus {
	t.Helper()
	select {
	case st := <-f.statuses:
		if st.State == scmStopped {
			t.Errorf("status %+v reported, want the stop reported only through the exit code", st)
		}
		return st
	case <-time.After(5 * time.Second):
		t.Fatal("no status reported")
		return scmStatus{}
	}
}

// expect fails the test unless the next status reported is want.
func (f *fakeSCM) expect(t *testing.T, want scmStatus) {
	t.Helper()
	if got := f.next(t); got != want {
		t.Errorf("status = %+v, want %+v", got, want)
	}
}

// quiet fails the test when a status is waiting.
func (f *fakeSCM) quiet(t *testing.T) {
	t.Helper()
	select {
	case st := <-f.statuses:
		t.Errorf("status %+v reported, want none", st)
	default:
	}
}

// send delivers the control cmd to the handler.
func (f *fakeSCM) send(cmd scmCmd) {
	f.requests <- scmRequest{Cmd: cmd}
}

// exitCode returns the exit code the handler returned.
func (f *fakeSCM) exitCode(t *testing.T) uint32 {
	t.Helper()
	select {
	case c := <-f.code:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not return")
		return 0
	}
}

// statusStartPending, statusRunning and statusStopPending are the statuses the handler reports for a
// Host with the default start timeout and with grace.
func statusStartPending() scmStatus {
	return scmStatus{State: scmStartPending, WaitHint: uint32((30 * time.Second).Milliseconds())}
}

func statusRunning() scmStatus {
	return scmStatus{State: scmRunning, Accepts: scmAcceptStop | scmAcceptShutdown}
}

func statusStopPending(grace time.Duration) scmStatus {
	return scmStatus{State: scmStopPending, WaitHint: uint32((grace + 5*time.Second).Milliseconds())}
}

func TestWaitHintIsCappedAtTheLargestTheSCMTakes(t *testing.T) {
	if got := waitHint(2 * time.Second); got != 2000 {
		t.Errorf("waitHint(2s) = %d, want 2000", got)
	}
	if got, want := waitHint(time.Duration(1<<62)), ^uint32(0); got != want {
		t.Errorf("waitHint(huge) = %d, want %d", got, want)
	}
}

func TestWaitHintOfANegativeDurationIsZero(t *testing.T) {
	for _, d := range []time.Duration{-time.Millisecond, -2 * time.Second, time.Duration(-1 << 62)} {
		if got := waitHint(d); got != 0 {
			t.Errorf("waitHint(%v) = %d, want 0", d, got)
		}
	}
}

func TestHostIsWindowsServiceIsFalseForATestProcess(t *testing.T) {
	ok, err := hostIsWindowsService()
	if ok || err != nil {
		t.Errorf("hostIsWindowsService = %v, %v; want false, nil", ok, err)
	}
}

func TestWindowsExitCodes(t *testing.T) {
	if WindowsRestartExitCode != 75 || WindowsFailureExitCode != 1 {
		t.Errorf("codes = %d, %d; want 75, 1, the codes the service package reads",
			WindowsRestartExitCode, WindowsFailureExitCode)
	}
}

func TestSCMSessionIgnoresAClosedControlChannel(t *testing.T) {
	var reported []scmStatus
	s := newSCMSession(time.Second, time.Second, func(st scmStatus) { reported = append(reported, st) })
	requests := make(chan scmRequest)
	close(requests)
	events := make(chan scmEvent)
	served := make(chan bool)
	go func() { served <- s.serve(requests, events, func() { t.Error("stop called") }) }()
	events <- scmReady
	events <- scmEnded
	if <-served {
		t.Error("serve = true, want no stop requested")
	}
	if len(reported) != 2 || reported[1].State != scmRunning {
		t.Errorf("reported %+v, want start-pending then running", reported)
	}
}
