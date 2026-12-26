package daemon

import (
	"math"
	"time"
)

// The service-specific exit codes reported to the Windows service control manager under
// UseWindowsService, as ADR-0034 ("On Windows a requested restart is a non-zero service exit")
// decides. The SCM does not relaunch a service that stops with exit code 0, so every ending the
// SCM did not ask for is non-zero: the restart code for a requested restart, which the recovery
// action that go.vipengele.org/daemon/service installs answers with a relaunch and its Status
// reads as starting, and the failure code for every other ending.
const (
	// WindowsRestartExitCode is the exit code of a Run whose error RestartRequested reports as a
	// requested restart.
	WindowsRestartExitCode uint32 = 75

	// WindowsFailureExitCode is the exit code of every other ending the SCM did not ask for: a
	// failed start, a member's exit, and a Run that returns nil because its context ended.
	WindowsFailureExitCode uint32 = 1
)

// windowsStopMargin is added to the grace period in the wait hint of the stop-pending status. It
// covers the work of the stop phase beyond the other members' own: releasing the instance lock and
// cancelling the signal subscription.
const windowsStopMargin = 5 * time.Second

// scmCmd is a control the SCM sends, with the values of svc.Cmd.
type scmCmd uint32

const (
	scmStop        scmCmd = 1
	scmInterrogate scmCmd = 4
	scmShutdown    scmCmd = 5
)

// scmState is a service state reported to the SCM, with the values of svc.State.
type scmState uint32

const (
	scmStopped      scmState = 1
	scmStartPending scmState = 2
	scmStopPending  scmState = 3
	scmRunning      scmState = 4
)

// scmAccepts is the set of controls a service accepts, with the bits of svc.Accepted. The SCM
// always delivers Interrogate.
type scmAccepts uint32

const (
	scmAcceptStop     scmAccepts = 1
	scmAcceptShutdown scmAccepts = 4
)

// scmStatus is a status reported to the SCM, the fields of svc.Status the handler sets. WaitHint is
// in milliseconds.
type scmStatus struct {
	State    scmState
	Accepts  scmAccepts
	WaitHint uint32
}

// scmRequest is a control the SCM sends, the fields of svc.ChangeRequest the handler reads.
type scmRequest struct {
	Cmd scmCmd
}

// scmExecute serves one service run: it reads the SCM's controls from requests, reports each
// status through report and returns the service-specific exit code. A nil requests never
// delivers a control.
type scmExecute func(requests <-chan scmRequest, report func(scmStatus)) (exitCode uint32)

// scmEvent is a step of the run that an scmSession reports to the SCM.
type scmEvent int

const (
	// scmReady is that the service is to be reported running.
	scmReady scmEvent = iota
	// scmStopping is that the service stops, whether the SCM asked for it or not.
	scmStopping
	// scmEnded is that the service has stopped.
	scmEnded

	// scmEvents is the number of events.
	scmEvents
)

// scmSession holds the status last reported to the SCM.
type scmSession struct {
	grace   time.Duration
	report  func(scmStatus)
	current scmStatus
}

// newSCMSession reports start-pending, accepting no control, with a wait hint of startTimeout, and
// returns the session to serve. startTimeout is that of the Host, which may come
// to host.EventReady later, so the companion of UseWindowsService sends scmReady by then.
func newSCMSession(startTimeout, grace time.Duration, report func(scmStatus)) *scmSession {
	s := &scmSession{grace: grace, report: report}
	s.set(scmStatus{State: scmStartPending, WaitHint: waitHint(startTimeout)})
	return s
}

// serve reports the events and answers the requests until scmEnded, and returns whether the SCM
// asked for the stop. scmReady reports running, accepting Stop and Shutdown, and nothing once the
// service stops. A Stop or Shutdown, or scmStopping when it comes first, reports stop-pending with a
// wait hint of the grace period plus windowsStopMargin; the first Stop or Shutdown calls stop.
// Interrogate, and any Stop or Shutdown once stop-pending, is answered with the current status.
func (s *scmSession) serve(requests <-chan scmRequest, events <-chan scmEvent, stop func()) (stopRequested bool) {
	stopPending := scmStatus{State: scmStopPending, WaitHint: waitHint(s.grace + windowsStopMargin)}
	for {
		select {
		case e := <-events:
			switch {
			case e == scmEnded:
				return stopRequested
			case e == scmReady && s.current.State == scmStartPending:
				s.set(scmStatus{State: scmRunning, Accepts: scmAcceptStop | scmAcceptShutdown})
			case e == scmStopping && s.current.State != scmStopPending:
				s.set(stopPending)
			}
		case r, ok := <-requests:
			if !ok {
				requests = nil
				continue
			}
			switch r.Cmd {
			case scmInterrogate:
				s.report(s.current)
			case scmStop, scmShutdown:
				s.set(stopPending)
				if !stopRequested {
					stopRequested = true
					stop()
				}
			}
		}
	}
}

// set makes st the current status and reports it.
func (s *scmSession) set(st scmStatus) {
	s.current = st
	s.report(st)
}

// windowsExitCode is the service-specific exit code of a run that ended with err: 0 when the SCM
// asked for the stop, whatever err is, WindowsRestartExitCode for a requested restart, and
// WindowsFailureExitCode for any other ending, nil included.
func windowsExitCode(stopRequested bool, err error) uint32 {
	switch {
	case stopRequested:
		return 0
	case RestartRequested(err):
		return WindowsRestartExitCode
	default:
		return WindowsFailureExitCode
	}
}

// waitHint is d in whole milliseconds, capped at the largest wait hint the SCM takes. A negative
// d is a hint of 0.
func waitHint(d time.Duration) uint32 {
	ms := d.Milliseconds()
	if ms < 0 { // [lydite:exclude_from_mutation][at 0 both branches return 0]
		return 0
	}
	if ms > math.MaxUint32 { // [lydite:exclude_from_mutation][at math.MaxUint32 both branches return math.MaxUint32]
		return math.MaxUint32
	}
	return uint32(ms)
}
