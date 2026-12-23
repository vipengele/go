package execctx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
)

// CorrelationIDHeader is the HTTP header that carries the Correlation ID of an operation, unchanged,
// to every service that takes part in it.
const CorrelationIDHeader = "X-Correlation-Id"

// UpstreamIDHeader is the HTTP header that carries the ID of the caller's node to the service it
// calls.
const UpstreamIDHeader = "X-Upstream-Id"

// UpstreamServiceHeader is the HTTP header that carries the caller's service name to the service
// it calls.
const UpstreamServiceHeader = "X-Upstream-Service"

// IDHeader is the HTTP header that carries the ID of the caller's node to the service it calls.
const IDHeader = "X-Correlation-Id"

// ServiceNameHeader is the HTTP header that carries the caller's service name to the service it
// calls.
const ServiceNameHeader = "X-Service-Name"

// maxIDLength is the longest ID ValidID accepts.
const maxIDLength = 128

// maxServiceNameLength is the longest service name ValidServiceName accepts.
const maxServiceNameLength = 64

// callerSkip is the number of frames between start and the code that called an exported
// constructor: the exported function, then its caller. Every exported constructor calls start
// directly, so one depth serves all of them.
const callerSkip = 2

// Option configures the node a function of this package starts.
type Option func(*options)

type options struct {
	clock clock.Clock
	name  string
}

// WithClock makes the node read its start and end times from c. Without it a node uses the clock
// of the node the given context holds, and clock.System() when that context holds none, so a
// clock given to a root reaches every node started beneath it. ExecuteRoot uses the static root's
// clock in place of the given context's.
func WithClock(c clock.Clock) Option {
	return func(o *options) { o.clock = c }
}

// WithServiceName makes the node hold name as its service name. It is ignored when name is not
// ValidServiceName. Without it a node holds the service name of the node the given context holds,
// and none when that context holds none, so a name reaches every node started beneath the one it is
// given to, down to a node given its own. ExecuteRoot uses the static root's name in place of the
// given context's.
func WithServiceName(name string) Option {
	return func(o *options) {
		if ValidServiceName(name) {
			o.name = name
		}
	}
}

// Child returns a context derived from ctx holding a new node, the child of the node ctx holds or
// a node with no parent when ctx holds none, and a done that closes the node. The returned context
// keeps every value, the cancellation and the deadline of ctx; ctx itself still holds its own node.
//
// The new node belongs to the operation of ctx's node: it holds the same Correlation ID, and none
// when ctx's node holds none.
//
// done records the time the node ended, and a property set on the node afterwards is dropped.
// Calling done again does nothing.
func Child(ctx context.Context, opts ...Option) (context.Context, func()) {
	n := start(nodeFrom(ctx), CorrelationID(ctx), resolve(ctx, opts))
	return with(ctx, n), n.end
}

// NewUnitOfWork returns what Child does, except that the new node starts an operation: it holds a
// new Correlation ID, whatever the node ctx holds has. The new node is still the child of ctx's
// node and reads its properties and service name.
func NewUnitOfWork(ctx context.Context, opts ...Option) (context.Context, func()) {
	n := start(nodeFrom(ctx), newID(), resolve(ctx, opts))
	return with(ctx, n), n.end
}

// ContinueFrom starts the unit of work of something received from another service, which sent
// upstreamID as the ID of its own node and correlationID as the Correlation ID of the operation.
// It returns a context derived from ctx holding the new node and a done that closes it.
//
// The new node's parent is a Remote parent whose ID is upstreamID, itself the child of the node ctx
// holds, if any, and done closes the Remote parent too. When upstreamID is not ValidID it is ignored
// and the new node is the child of ctx's node. The new node holds correlationID, or a new
// Correlation ID when correlationID is not ValidID. It never holds that of ctx's node, which many
// received units of work can share. Each of the two IDs is used or ignored independently of the
// other.
//
// The Remote parent stands for code in the other service, so its entry point is empty and its
// start time is the zero time, both unknown.
func ContinueFrom(ctx context.Context, upstreamID, correlationID string, opts ...Option) (context.Context, func()) {
	o := resolve(ctx, opts)
	if !ValidID(correlationID) {
		correlationID = newID()
	}
	if !ValidID(upstreamID) {
		n := start(nodeFrom(ctx), correlationID, o)
		return with(ctx, n), n.end
	}

	remote := newRemote(nodeFrom(ctx), upstreamID, o)
	n := start(remote, correlationID, o)
	return with(ctx, n), func() {
		n.end()
		remote.end()
	}
}

// Entry is Child under another name.
func Entry(ctx context.Context, opts ...Option) (context.Context, func()) {
	n := start(nodeFrom(ctx), CorrelationID(ctx), resolve(ctx, opts))
	return with(ctx, n), n.end
}

// Isolated returns a context derived from ctx holding a new root node, and a done that closes it
// as Child's does. The returned context keeps every value, the cancellation and the deadline of
// ctx; only the node has no parent and no Correlation ID.
func Isolated(ctx context.Context, opts ...Option) (context.Context, func()) {
	n := start(nil, "", resolve(ctx, opts))
	return with(ctx, n), n.end
}

// Execute runs fn under a node Child would start and closes the node when fn returns or panics.
// It returns what fn returns.
func Execute(ctx context.Context, fn func(context.Context) error, opts ...Option) error {
	n := start(nodeFrom(ctx), CorrelationID(ctx), resolve(ctx, opts))
	defer n.end()
	return fn(with(ctx, n))
}

// ExecuteUnitOfWork runs fn under a node NewUnitOfWork would start and closes the node when fn
// returns or panics. It returns what fn returns.
func ExecuteUnitOfWork(ctx context.Context, fn func(context.Context) error, opts ...Option) error {
	n := start(nodeFrom(ctx), newID(), resolve(ctx, opts))
	defer n.end()
	return fn(with(ctx, n))
}

// ExecuteIsolated runs fn under a root node Isolated would start and closes the node when fn
// returns or panics. It returns what fn returns.
func ExecuteIsolated(ctx context.Context, fn func(context.Context) error, opts ...Option) error {
	n := start(nil, "", resolve(ctx, opts))
	defer n.end()
	return fn(with(ctx, n))
}

// EntryRemote starts the node of work received from another service, which sent id as the ID of
// its own node. It returns a context derived from ctx holding the new node and a done that closes
// it. The new node's parent is a Remote parent whose ID is id, itself the child of the node ctx
// holds or a root when ctx holds none, and done closes the Remote parent too. When id is not
// ValidID it is ignored and EntryRemote behaves as Child. The new node holds the Correlation ID of
// ctx's node, as Child's does.
//
// The Remote parent stands for code in the other service, so its entry point is empty and its
// start time is the zero time, both unknown. The request node keeps the receiver's start.
func EntryRemote(ctx context.Context, id string, opts ...Option) (context.Context, func()) {
	o := resolve(ctx, opts)
	if !ValidID(id) {
		n := start(nodeFrom(ctx), CorrelationID(ctx), o)
		return with(ctx, n), n.end
	}

	remote := newRemote(nodeFrom(ctx), id, o)
	n := start(remote, CorrelationID(ctx), o)
	return with(ctx, n), func() {
		n.end()
		remote.end()
	}
}

// ID returns the ID of the node ctx holds, and "" when ctx holds none.
func ID(ctx context.Context) string {
	if n := nodeFrom(ctx); n != nil {
		return n.id
	}
	return ""
}

// CorrelationID returns the Correlation ID of the node ctx holds, and "" when ctx holds none or the
// node has none, as the static root and a node Child starts beneath it have none.
func CorrelationID(ctx context.Context) string {
	if n := nodeFrom(ctx); n != nil {
		return n.correlationID
	}
	return ""
}

// ServiceName returns the service name of the node ctx holds, and "" when ctx holds none or the
// node has none.
func ServiceName(ctx context.Context) string {
	if n := nodeFrom(ctx); n != nil {
		return n.name
	}
	return ""
}

// ValidServiceName reports whether name is 1 to 64 characters, each an ASCII letter or digit, '.',
// '_' or '-'. Only a valid name becomes the service name of a node.
func ValidServiceName(name string) bool {
	return validToken(name, maxServiceNameLength)
}

// ValidID reports whether id is 1 to 128 characters, each an ASCII letter or digit, '.', '_' or
// '-'. Only a valid ID received from another service becomes a Remote parent or a Correlation ID.
func ValidID(id string) bool {
	return validToken(id, maxIDLength)
}

// validToken reports whether s is 1 to max characters, each an ASCII letter or digit, '.', '_' or
// '-'.
func validToken(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// ctxKey is the context.Context key under which a node travels.
type ctxKey struct{}

// nodeFrom returns the node ctx holds, and nil when it holds none.
func nodeFrom(ctx context.Context) *node {
	n, _ := ctx.Value(ctxKey{}).(*node)
	return n
}

// with returns a context derived from ctx holding n.
func with(ctx context.Context, n *node) context.Context {
	return context.WithValue(ctx, ctxKey{}, n)
}

// resolve applies opts over the defaults for a node started from ctx: the clock and the service
// name of the node ctx holds.
func resolve(ctx context.Context, opts []Option) options {
	o := options{clock: clock.System()}
	if n := nodeFrom(ctx); n != nil {
		o.clock = n.clock
		o.name = n.name
	}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// start creates a node under parent, recording as its entry point the caller of the exported
// function that called start. The caller states the Correlation ID, "" for none: start never takes
// it from parent, because which work shares an operation does not follow from the tree.
func start(parent *node, correlationID string, o options) *node {
	return &node{
		parent:        parent,
		id:            newID(),
		correlationID: correlationID,
		entry:         callerAt(callerSkip + 1),
		started:       o.clock.Now(),
		name:          o.name,
		clock:         o.clock,
	}
}

// newRemote creates the Remote parent whose ID is id, a child of parent.
func newRemote(parent *node, id string, o options) *node {
	return &node{parent: parent, id: id, remote: true, name: o.name, clock: o.clock}
}

// newID returns 32 lowercase hex digits from 16 random bytes. crypto/rand.Read never returns an
// error: when the system's random source fails, it ends the program itself.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// entryPoint is the code that started a node. The zero value names no code. file is the base
// name of the source file: the full path of a binary built without -trimpath would expose the
// build machine's directory layout in every log record.
type entryPoint struct {
	function string
	file     string
	line     int
}

// callerAt returns the frame runtime.Caller(skip) names, which counts callerAt itself as 0.
func callerAt(skip int) entryPoint {
	pc, file, line, ok := runtime.Caller(skip)
	if !ok {
		return entryPoint{}
	}
	e := entryPoint{file: filepath.Base(file), line: line}
	if fn := runtime.FuncForPC(pc); fn != nil {
		e.function = fn.Name()
	}
	return e
}

// format returns the entry point as "function file:line", and "" for the zero value.
func (e entryPoint) format() string {
	if e.file == "" {
		return e.function
	}
	return e.function + " " + e.file + ":" + strconv.Itoa(e.line)
}

// propKey identifies a property by its name and its type, so two keys built with the same name and
// type read and write the same value.
type propKey struct {
	name string
	typ  reflect.Type
}

// node is an execution context. parent, id, correlationID, entry, started, remote, name and clock
// are fixed at creation and read without a lock; props, frozen, closed and ended are guarded by mu.
type node struct {
	parent *node
	id     string
	// correlationID names the operation the node belongs to, "" when it belongs to none.
	correlationID string

	entry   entryPoint
	started time.Time
	// remote marks a Remote parent: the node of a caller in another service, holding its ID.
	remote bool
	// name is the service name, "" when none.
	name  string
	clock clock.Clock

	mu     sync.RWMutex
	props  map[propKey]any
	frozen bool
	closed bool
	ended  time.Time
}

// end closes n, recording the time it ended. A call on a closed node does nothing and does not
// read the clock. The clock is read before n.mu is taken because foreign code must not run under
// the lock: a clock that reads n would deadlock, and a slow one would stall every Get, Set and
// Attrs on n. Closers racing on an open node each read the clock, and the time recorded is that of
// the closer that takes n.mu first. That closer may not have read the clock first, so the recorded
// end can be slightly later than the earliest reading.
func (n *node) end() {
	if n.isClosed() {
		return
	}
	now := n.clock.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	n.closed = true
	n.ended = now
}

// isClosed reports whether end has been called on n.
func (n *node) isClosed() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.closed
}

// endedAt returns the time n ended, and false while it is open.
func (n *node) endedAt() (time.Time, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.ended, n.closed
}

// freeze makes n drop every later store. Unlike end it leaves n open, with no end time.
func (n *node) freeze() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.frozen = true
}

// store sets k to v on n and reports whether it did; a closed or frozen node drops the value.
func (n *node) store(k propKey, v any) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || n.frozen {
		return false
	}
	if n.props == nil {
		n.props = make(map[propKey]any)
	}
	n.props[k] = v
	return true
}

// lookup returns the value of k on the nearest node from n up to the root that holds it. It holds
// one node's lock at a time, so it never waits on one node while holding another.
func (n *node) lookup(k propKey) (any, bool) {
	for cur := n; cur != nil; cur = cur.parent {
		if v, ok := cur.own(k); ok {
			return v, true
		}
	}
	return nil, false
}

// own returns the value of k held on n itself.
func (n *node) own(k propKey) (any, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	v, ok := n.props[k]
	return v, ok
}
