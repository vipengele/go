package resilience

import (
	"context"
	"log/slog"

	"go.vipengele.org/commons/logging"
)

// SlogListener returns a Listener that writes each Event to l. A nil l means logging.Default(),
// resolved once, and it writes through slog.Default() per record, so a default installed after the
// call is honoured. The logger
// redacts each record before any handler sees it.
//
// The message is the EventKind. The level follows the kind, and a kind the package does not name
// is logged at Info because the set of kinds is open:
//
//   - Debug: EventAttemptStarted, EventAttemptFinished and EventTimeout. A timeout also arrives as
//     an EventRefused, which is logged at Warn, so the refusal is the one a reader of the log acts on.
//   - Warn: EventRetry, EventRefused, EventCircuitState and EventRateLimitWaited.
//   - Error: EventRetryExhausted.
//
// The attributes are "policy" always; "attempt", the Attempt's Number, when it is above zero; "err"
// when the event carries an error; "delay" when the Delay is above zero; and "state" and
// "previous_state" when they are not empty.
//
// The Listener keeps no state and takes no lock, so it is safe to call from several goroutines
// whenever l is. Pass it to a policy with WithListener or to a PolicySet with WithSetListener.
func SlogListener(l *logging.Logger) Listener {
	logger := l
	if logger == nil {
		logger = logging.Default()
	}
	return func(e Event) {
		ctx := context.Background() //nolint:forbidigo // a listener is called with an Event only, so it has no caller context
		level := slogLevel(e.Kind)
		if !logger.Enabled(ctx, level) {
			return
		}

		attrs := make([]slog.Attr, 0, 6)
		attrs = append(attrs, slog.String("policy", e.Policy))
		if e.Attempt.Number > 0 {
			attrs = append(attrs, slog.Int("attempt", e.Attempt.Number))
		}
		if e.Err != nil {
			attrs = append(attrs, slog.Any("err", e.Err))
		}
		if e.Delay > 0 {
			attrs = append(attrs, slog.Duration("delay", e.Delay))
		}
		if e.State != "" {
			attrs = append(attrs, slog.String("state", string(e.State)))
		}
		if e.PreviousState != "" {
			attrs = append(attrs, slog.String("previous_state", string(e.PreviousState)))
		}
		logger.LogAttrs(ctx, level, string(e.Kind), attrs...)
	}
}

// slogLevel returns the level at which an event of kind k is logged.
func slogLevel(k EventKind) slog.Level {
	switch k {
	case EventAttemptStarted, EventAttemptFinished, EventTimeout:
		return slog.LevelDebug
	case EventRetry, EventRefused, EventCircuitState, EventRateLimitWaited:
		return slog.LevelWarn
	case EventRetryExhausted:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
