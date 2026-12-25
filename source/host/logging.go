package host

import (
	"errors"

	"go.vipengele.org/commons/logging"
)

// ConfigureLogging sets the logging step, which Run calls after the configuration step and before
// the Configure steps. The logger it returns is the one Logger returns from then on. An error, or
// no logger, is a failure of Run. The step may read Config, Args and LookupEnv.
//
// A Host has one logger: a second call replaces the step. A call once Run has passed the step, from
// a Configure step for instance, is a failure of Run.
func (h *Host) ConfigureLogging(step func(*Host) (*logging.Logger, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.logSetupTaken {
		h.rejectStep(errors.New("logging step added after logging has been set up"))
		return
	}
	h.logSetup = step
}

// Logger returns the logger of the Host: that of the logging step once it has returned, and until
// then that of WithLogger, or else logging.Default().
func (h *Host) Logger() *logging.Logger {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logger
}

// setUpLogging calls the logging step, if there is one, and keeps its logger.
func (h *Host) setUpLogging() error {
	h.mu.Lock()
	step := h.logSetup
	h.logSetupTaken = true
	h.mu.Unlock()
	if step == nil {
		return nil
	}

	l, err := step(h)
	if err != nil {
		return err
	}
	if l == nil {
		return errors.New("logging step returned no logger")
	}
	h.mu.Lock()
	h.logger = l
	h.mu.Unlock()
	return nil
}
