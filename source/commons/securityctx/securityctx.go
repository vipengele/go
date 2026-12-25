package securityctx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/execctx"
)

// ErrNoExecutionContext is the error Establish and RunAs return for a context that holds no
// execution context: a security context records the execution context it was established in.
var ErrNoExecutionContext = errors.New("securityctx: context holds no execution context")

// ErrNotSystem is the error RunAs returns when the context's security context does not run as a
// system principal, including when the context holds none.
var ErrNotSystem = errors.New("securityctx: current principal is not a system principal")

// groupKey is the name of the group Attrs writes a security context in.
const groupKey = "security_context"

// callerSkip is the number of frames between establish and the code that called an exported
// function: the exported function, then its caller. Establish and RunAs each call establish
// directly, so one depth serves both.
const callerSkip = 2

// Option configures a security context Establish creates.
type Option func(*options)

type options struct {
	clock clock.Clock
}

// WithClock makes Establish read the time of the security context from c. Without it Establish
// uses the clock of the security context the given context holds, and clock.System() when that
// context holds none, so a clock given to Establish reaches every RunAs beneath it.
func WithClock(c clock.Clock) Option {
	return func(o *options) { o.clock = c }
}

// SecurityContext is the identity a unit of work runs as: its principal, and where and when that
// principal was established. It is a value fixed at creation; the zero SecurityContext names no
// principal and has no parent.
type SecurityContext struct {
	id          string
	executionID string
	time        time.Time
	place       string
	principal   Principal
	parent      *SecurityContext
	clock       clock.Clock
}

// ID returns the security context's ID: 32 lowercase hex digits from crypto/rand.
func (s SecurityContext) ID() string { return s.id }

// ExecutionContextID returns the ID of the execution context the security context was established
// in. It stays that ID when the work later starts other execution contexts.
func (s SecurityContext) ExecutionContextID() string { return s.executionID }

// Time returns the time the security context was established.
func (s SecurityContext) Time() time.Time { return s.time }

// Place returns the code that established the security context, as "function file:line", with
// the base name of the file. It is "" when the caller is unknown.
func (s SecurityContext) Place() string { return s.place }

// Principal returns the principal the work runs as, the value Establish or RunAs was given. It is
// nil for the zero SecurityContext, which From and Parent return with false.
func (s SecurityContext) Principal() Principal { return s.principal }

// Parent returns the security context that was current when this one was established, and false
// when there was none.
func (s SecurityContext) Parent() (SecurityContext, bool) {
	if s.parent == nil {
		return SecurityContext{}, false
	}
	return *s.parent, true
}

// Establish returns a context derived from ctx holding a new security context running as
// principal, whose parent is the security context ctx holds, if any. It returns an error wrapping
// ErrInvalidPrincipal when Validate refuses principal, and ErrNoExecutionContext when ctx holds no
// execution context.
//
// Establish is unrestricted: any principal may be established over any security context. It
// belongs where work is authenticated, such as an authenticated request or a job whose delivery was
// verified, and not at the start of a process, which authenticates nothing.
func Establish(ctx context.Context, principal Principal, opts ...Option) (context.Context, error) {
	return establish(ctx, principal, opts)
}

// RunAs runs fn under a security context running as principal, whose parent is the security
// context ctx holds, and returns what fn returns. Only a system principal may switch identity:
// RunAs returns ErrNotSystem without calling fn when ctx holds no security context or one running
// as a user, and the errors of Establish when principal is invalid or ctx holds no execution
// context.
func RunAs(ctx context.Context, principal Principal, fn func(context.Context) error) error {
	if cur, ok := from(ctx); !ok || cur.principal.Kind() != KindSystem {
		return ErrNotSystem
	}
	ctx, err := establish(ctx, principal, nil)
	if err != nil {
		return err
	}
	return fn(ctx)
}

// From returns the security context ctx holds, and false when it holds none.
func From(ctx context.Context) (SecurityContext, bool) {
	return from(ctx)
}

// Detach returns a context derived from ctx that keeps its values, cancellation and deadline but
// holds no security context: From reports none, and a security context established over it has no
// parent. ctx itself keeps its security context.
//
// Detach belongs where work starts under the identity of no caller, such as a server's requests: they
// must not inherit a security context the context the server runs under happens to hold.
func Detach(ctx context.Context) context.Context {
	// A nil value under ctxKey shadows every security context above it, and from reads it as none.
	return context.WithValue(ctx, ctxKey{}, nil)
}

// Attrs returns the attributes a log record written under ctx carries, and nil when ctx holds no
// security context: one group "security_context" holding "id", the security context's ID;
// "principal_kind", "user" or "system"; and "principal_id", the user ID or service name.
func Attrs(ctx context.Context) []slog.Attr {
	s, ok := from(ctx)
	if !ok {
		return nil
	}
	return []slog.Attr{slog.Group(groupKey,
		slog.String("id", s.id),
		slog.String("principal_kind", string(s.principal.Kind())),
		slog.String("principal_id", s.principal.ID()),
	)}
}

// ctxKey is the context.Context key under which a security context travels. The security context
// is stored by value: a context.Context whose Value forwards the key to its parent receives a
// copy, and a pointer would let it overwrite the security context every holder of ctx reads.
type ctxKey struct{}

// from returns the security context ctx holds, and false when it holds none.
func from(ctx context.Context) (SecurityContext, bool) {
	s, ok := ctx.Value(ctxKey{}).(SecurityContext)
	return s, ok
}

// establish creates the security context Establish and RunAs describe, recording as its place the
// caller of the exported function that called establish.
func establish(ctx context.Context, principal Principal, opts []Option) (context.Context, error) {
	if err := Validate(principal); err != nil {
		return nil, err
	}
	executionID := execctx.ID(ctx)
	if executionID == "" {
		return nil, ErrNoExecutionContext
	}

	o := options{clock: clock.System()}
	var parent *SecurityContext
	if p, ok := from(ctx); ok {
		o.clock = p.clock
		parent = &p
	}
	for _, opt := range opts {
		opt(&o)
	}

	s := SecurityContext{
		id:          newID(),
		executionID: executionID,
		time:        o.clock.Now(),
		place:       callerAt(callerSkip + 1),
		principal:   principal,
		parent:      parent,
		clock:       o.clock,
	}
	return context.WithValue(ctx, ctxKey{}, s), nil
}

// newID returns 32 lowercase hex digits from 16 random bytes. crypto/rand.Read never returns an
// error: when the system's random source fails, it ends the program itself.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// callerAt returns the frame runtime.Caller(skip) names, which counts callerAt itself as 0, as
// "function file:line". The file is its base name: the full path of a binary built without
// -trimpath would expose the build machine's directory layout.
func callerAt(skip int) string {
	pc, file, line, ok := runtime.Caller(skip)
	if !ok {
		return ""
	}
	name := ""
	if fn := runtime.FuncForPC(pc); fn != nil {
		name = fn.Name()
	}
	return name + " " + filepath.Base(file) + ":" + strconv.Itoa(line)
}
