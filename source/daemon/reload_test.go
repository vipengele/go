package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// reloadCall is one Reload a reloadMember received: the member's name and the configuration.
type reloadCall[T any] struct {
	member string
	cfg    T
}

// reloadLog is the ordered log of the Reload calls of the reloadRunners of one test that share a
// configuration type.
type reloadLog[T any] struct {
	mu    sync.Mutex
	calls []reloadCall[T]
}

func (l *reloadLog[T]) add(member string, cfg T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, reloadCall[T]{member: member, cfg: cfg})
}

func (l *reloadLog[T]) all() []reloadCall[T] {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// counted is a load that counts its calls and returns cfg.
func counted[T any](calls *atomic.Int32, cfg T) func(context.Context) (T, error) {
	return func(context.Context) (T, error) {
		calls.Add(1)
		return cfg, nil
	}
}

// hangup delivers SIGHUP on the channel of sub as the signal package does, without blocking, and
// reports whether the channel took it.
func hangup(sub subscription) bool {
	select {
	case sub.ch <- syscall.SIGHUP:
		return true
	default:
		return false
	}
}

// roundRecords returns the records about a reload round as a whole.
func roundRecords(c *capturedLog) []logged {
	var out []logged
	for _, r := range c.all() {
		if r.msg == msgReloadRejected || r.msg == msgReloadApplied {
			out = append(out, r)
		}
	}
	return out
}

// logText renders the message and attributes of every record, each value as its text.
func logText(c *capturedLog) string {
	var b strings.Builder
	for _, r := range c.all() {
		b.WriteString(r.msg)
		for k, v := range r.attrs {
			b.WriteString(" " + k + "=" + v.String())
		}
		b.WriteString("\n")
	}
	return b.String()
}

// recordsNamed returns the records with msg.
func recordsNamed(c *capturedLog, msg string) []logged {
	var out []logged
	for _, r := range c.all() {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

func checkReloadCalls[T comparable](t *testing.T, got, want []reloadCall[T]) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("Reload calls = %v, want %v", got, want)
	}
}

// rejection is a load that rejects the configuration, whose error or panic value holds rejectedSecret
// where it has any text, and the attributes of the record of it.
type rejection struct {
	name string
	load func(ctx context.Context) (int, error)
	// overrun has the round's deadline end while load runs.
	overrun bool
	want    map[string]string
}

const rejectedSecret = "s3cr3t"

func rejections() []rejection {
	generic := errors.New("password " + rejectedSecret + " is too short")
	missing := &fs.PathError{Op: "open", Path: rejectedSecret, Err: syscall.ENOENT}
	returns := func(err error) func(context.Context) (int, error) {
		return func(context.Context) (int, error) { return 0, err }
	}
	panics := func(v any) func(context.Context) (int, error) {
		return func(context.Context) (int, error) { panic(v) }
	}
	var none error
	return []rejection{
		{name: "generic error", load: returns(generic), want: map[string]string{
			"cause": "error", "error_type": "*errors.errorString",
		}},
		{name: "wrapped typed error", load: returns(fmt.Errorf("%s: %w", rejectedSecret, &strconv.NumError{Func: "Atoi", Num: rejectedSecret, Err: generic})), want: map[string]string{
			"cause": "error", "error_type": "*strconv.NumError",
		}},
		{name: "joined errors", load: returns(errors.Join(&strconv.NumError{Num: rejectedSecret, Err: generic}, generic)), want: map[string]string{
			"cause": "error", "error_type": "*strconv.NumError",
		}},
		{name: "multiply wrapped errors", load: returns(fmt.Errorf("%w: %w", &strconv.NumError{Num: rejectedSecret, Err: generic}, generic)), want: map[string]string{
			"cause": "error", "error_type": "*strconv.NumError",
		}},
		{name: "join of one error", load: returns(errors.Join(&strconv.NumError{Num: rejectedSecret, Err: generic})), want: map[string]string{
			"cause": "error", "error_type": "*strconv.NumError",
		}},
		{name: "wrapper of no error", load: returns(fmt.Errorf(rejectedSecret+"%w%w", none, none)), want: map[string]string{
			"cause": "error", "error_type": "*fmt.wrapErrors",
		}},
		{name: "path error", load: returns(fmt.Errorf("%s: %w", rejectedSecret, missing)), want: map[string]string{
			"cause": "error", "error_type": "*fs.PathError", "op": "open",
			"errno": syscall.ENOENT.Error(),
		}},
		{name: "path error of no system error", load: returns(&fs.PathError{Op: "read", Path: rejectedSecret, Err: generic}), want: map[string]string{
			"cause": "error", "error_type": "*fs.PathError", "op": "read",
		}},
		{
			name: "path error of a key",
			load: returns(keyError{missing}),
			want: map[string]string{
				"cause": "error", "error_type": "daemon.keyError", "key": "token_file", "origin": "tool.yaml:3",
				"op": "open", "errno": syscall.ENOENT.Error(),
			},
		},
		{name: "context error before the deadline", load: returns(fmt.Errorf("%s: %w", rejectedSecret, context.Canceled)), want: map[string]string{
			"cause": "error", "error_type": "*fmt.wrapError",
		}},
		{name: "panic with an error", load: panics(missing), want: map[string]string{
			"cause": "panic", "panic_type": "*fs.PathError",
		}},
		{name: "panic with another value", load: panics(rejectedSecret), want: map[string]string{
			"cause": "panic", "panic_type": "string",
		}},
		{
			name:    "overrun",
			load:    func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() },
			overrun: true,
			want:    map[string]string{"cause": "timeout"},
		},
	}
}

// keyError is found as a *config.FieldError of token_file, set by reflection since the package does
// not import config.
type keyError struct{ error }

func (e keyError) Unwrap() error { return e.error }

func (e keyError) As(target any) bool {
	v := reflect.ValueOf(target).Elem()
	if v.Type().String() != "*config.FieldError" {
		return false
	}
	v.Set(reflect.New(v.Type().Elem()))
	v.Elem().FieldByName("Key").SetString("token_file")
	v.Elem().FieldByName("Origin").SetString("tool.yaml:3")
	return true
}

// checkRejection fails the test unless c holds one round record, a rejection with exactly the
// attributes want beside those of the operation, and no record holds rejectedSecret.
func checkRejection(t *testing.T, c *capturedLog, want map[string]string) {
	t.Helper()
	got := roundRecords(c)
	if len(got) != 1 || got[0].level != slog.LevelWarn || got[0].msg != msgReloadRejected {
		t.Fatalf("round records = %v, want one Warn %q", got, msgReloadRejected)
	}
	attrs := make(map[string]string)
	for k, v := range got[0].attrs {
		if k != "execution_context" && k != "correlation_id" {
			attrs[k] = v.String()
		}
	}
	if !maps.Equal(attrs, want) {
		t.Errorf("rejection attributes = %v, want %v", attrs, want)
	}
	if all := logText(c); strings.Contains(all, rejectedSecret) {
		t.Errorf("records = %s, want no configuration value", all)
	}
}

// Once the deadline has passed, what the load itself returns or panics with can reach the round
// before the end of the context does. The context here never delivers its end, so it always does.
func TestReloadLoadThatEndsAfterTheDeadlineIsClassifiedByWhatItReturns(t *testing.T) {
	tests := []struct {
		name string
		load func(context.Context) (offerFunc, error)
		want string
	}{
		{"context error", func(ctx context.Context) (offerFunc, error) { return nil, fmt.Errorf("a: %w", ctx.Err()) }, "timeout"},
		{"another error", func(context.Context) (offerFunc, error) { return nil, errors.New("bad") }, "error"},
		{"panic with a context error", func(ctx context.Context) (offerFunc, error) { panic(ctx.Err()) }, "panic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := reloadRound{hook: &reloadHook{load: tt.load}}.load(endedUnseen{t.Context()})
			if l.err == nil || len(l.attrs) == 0 || l.attrs[0].Key != "cause" || l.attrs[0].Value.String() != tt.want {
				t.Errorf("load = %v with attributes %v, want an error with cause %s", l.err, l.attrs, tt.want)
			}
		})
	}
}

// endedUnseen is a context past its deadline whose Done never closes.
type endedUnseen struct{ context.Context }

func (endedUnseen) Done() <-chan struct{} { return nil }
func (endedUnseen) Err() error            { return context.DeadlineExceeded }

// lockedBuffer is a bytes.Buffer safe for a read while the Host writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
