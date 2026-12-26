//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package daemon

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// signalGuard bounds each wait of the real-signal test so that a lost signal fails it rather than
// hangs it.
const signalGuard = 30 * time.Second

func TestUseReloadARealSIGHUPRunsOneRound(t *testing.T) {
	h := newTestHost(t, host.WithLogger(logging.Discard()))
	UseReload(h, func(context.Context) (int, error) { return 7, nil })
	ready, reloaded := make(readiness), make(chan struct{})
	log := &reloadLog[int]{}
	a := newReloadMember("a", log)
	a.onReload = func(context.Context) error { close(reloaded); return nil }
	h.Add(a, observingMember{newHosted("ready"), ready})
	r := runHost(t, h)
	<-ready
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reloaded:
	case <-time.After(signalGuard):
		t.Fatal("timed out waiting for the Reload")
	}
	r.cancel()
	r.check(t, nil)
	checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 7}})
}
