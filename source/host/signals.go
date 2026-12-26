package host

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// UseSignals adds to h a Companion, called "signals", that handles SIGINT and SIGTERM. However
// often it is called, h gets one.
//
// The first signal stops the Host, which is no failure. The second makes Run return ErrInterrupted
// at once, for main to exit with; the members still stopping are left to do so. From then on, and
// once the Companion has stopped, a signal has the effect it has without UseSignals.
//
// The Companion starts before, and stops after, every member that does not have OrderFirst too.
// A signal that arrives before it starts, while the Configure steps run for example, is not handled.
func UseSignals(h *Host) {
	h.mu.Lock()
	used := h.signals
	h.signals = true
	h.mu.Unlock()
	if !used {
		h.Add(newSignals(h))
	}
}

// signals is the Companion UseSignals adds.
type signals struct {
	*funcService

	// notified is registered for the signals of the process; it is nil when WithSignalSource
	// supplies them.
	notified chan os.Signal
}

func newSignals(h *Host) *signals {
	s := &signals{}
	source := h.tree.signals
	if source == nil {
		// Both signals that matter fit, so neither is lost while run is not receiving.
		s.notified = make(chan os.Signal, 2)
		source = s.notified
	}
	s.funcService = newFunc("signals", func(ctx context.Context, report func(Status)) error {
		defer s.unregister()
		report(Running())
		for _, react := range []func(){h.tree.end, func() { close(h.forced) }} {
			select {
			case <-source:
				react()
			case <-ctx.Done():
				return nil
			}
		}
		return nil
	}, []ServiceOption{WithOrder(OrderFirst)})
	return s
}

// Companion returns true.
func (*signals) Companion() bool { return true }

// Start registers for the signals before it returns, so none that follows is missed.
func (s *signals) Start(ctx context.Context) error {
	if s.notified != nil {
		signal.Notify(s.notified, os.Interrupt, syscall.SIGTERM)
	}
	err := s.funcService.Start(ctx)
	if err != nil {
		s.unregister()
	}
	return err
}

func (s *signals) unregister() {
	if s.notified != nil {
		signal.Stop(s.notified)
	}
}
