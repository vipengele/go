package daemon

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
)

// logged is one record a captureHandler received, with its attributes by key.
type logged struct {
	level  slog.Level
	msg    string
	attrs  map[string]slog.Value
	execID string // the ID of the execution context the record was logged under
}

// capturedLog is the records of one test, in the order they were handled. Run logs from one
// goroutine, but the lock keeps a reader in the test goroutine safe while Run still runs.
type capturedLog struct {
	mu      sync.Mutex
	records []logged
}

func (c *capturedLog) add(r logged) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r)
}

func (c *capturedLog) all() []logged {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.records)
}

// captureHandler is a slog.Handler that keeps every record, at every level, in its capturedLog.
// Groups are not modelled: an attribute is kept under its own key.
type captureHandler struct {
	log   *capturedLog
	attrs []slog.Attr
}

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h captureHandler) Handle(ctx context.Context, r slog.Record) error {
	rec := logged{level: r.Level, msg: r.Message, attrs: make(map[string]slog.Value), execID: execctx.ID(ctx)}
	for _, a := range h.attrs {
		rec.attrs[a.Key] = a.Value
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value
		return true
	})
	h.log.add(rec)
	return nil
}

func (h captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return captureHandler{log: h.log, attrs: append(slices.Clone(h.attrs), attrs...)}
}

func (h captureHandler) WithGroup(string) slog.Handler { return h }

// newCapture returns a log to read records from and the logger that writes them.
func newCapture() (*capturedLog, *logging.Logger) {
	c := &capturedLog{}
	return c, logging.Wrap(captureHandler{log: c}, logging.HandlerOptions{})
}

// errAttr returns the error an "err" attribute holds, or nil when it holds none: a logger with no
// redaction rule hands the error on with its type.
func errAttr(v slog.Value) error {
	err, _ := v.Any().(error)
	return err
}
