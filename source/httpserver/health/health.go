package health

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/securityctx"
)

// defaultCheckTimeout is the per-check timeout when WithCheckTimeout is not given.
const defaultCheckTimeout = 2 * time.Second

// Kind says which question a health check answers. Liveness asks whether the process should be
// restarted; Readiness asks whether it should receive traffic.
type Kind uint8

const (
	// Liveness is a check the process can answer about itself alone. A failing liveness check makes
	// the snapshot down. It holds no downstream dependency, whose outage a restart cannot fix.
	Liveness Kind = iota + 1

	// Readiness is a check of whether the process can serve, downstream dependencies included. A
	// failing readiness check makes the snapshot unready. It is the kind of a check added with none.
	Readiness
)

// valid reports whether k is Liveness or Readiness.
func (k Kind) valid() bool {
	return k == Liveness || k == Readiness
}

// String returns "liveness" or "readiness", the form k takes in JSON.
func (k Kind) String() string {
	switch k {
	case Liveness:
		return "liveness"
	case Readiness:
		return "readiness"
	default:
		return fmt.Sprintf("Kind(%d)", uint8(k))
	}
}

// MarshalText encodes k as "liveness" or "readiness" and rejects any other value.
func (k Kind) MarshalText() ([]byte, error) {
	if !k.valid() {
		return nil, fmt.Errorf("%w: %d", ErrUnknownKind, uint8(k))
	}
	return []byte(k.String()), nil
}

// UnmarshalText decodes "liveness" or "readiness" and rejects any other text.
func (k *Kind) UnmarshalText(text []byte) error {
	switch string(text) {
	case "liveness":
		*k = Liveness
	case "readiness":
		*k = Readiness
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKind, text)
	}
	return nil
}

// Check is one health check. It returns nil when the check passes and an error saying what is
// wrong when it fails. A Check has one run at a time, and every Snapshot taken while it runs shares
// that run and its result. The context therefore ends when the check's timeout expires and not when
// a caller's does, and it carries the values of the context of the caller that started the run, but
// not its security context: a Check answers for the process, not for a caller. A Check that ignores
// the context fails at the timeout all the same, and keeps running until it returns. Until then
// every further Snapshot reports it as failing with ErrCheckTimeout without calling it, so a Check
// stuck on something it does not let the context interrupt holds one goroutine, not one per Snapshot.
type Check func(ctx context.Context) error

// State is the overall status of a Snapshot.
type State string

const (
	// StateOK is a snapshot in which no check failed.
	StateOK State = "ok"

	// StateUnready is a snapshot in which a readiness check failed and no liveness check did.
	StateUnready State = "unready"

	// StateDown is a snapshot in which a liveness check failed.
	StateDown State = "down"
)

// CheckStatus is the outcome of one check in a Snapshot.
type CheckStatus string

const (
	// CheckPass is a check that returned nil within its timeout.
	CheckPass CheckStatus = "pass"

	// CheckFail is a check that returned an error, panicked or outlasted its timeout.
	CheckFail CheckStatus = "fail"
)

// CheckResult is the outcome of one check in a Snapshot. Kinds is in ascending order, Liveness
// before Readiness. Error is empty when Status is CheckPass. Duration is how long the run of the
// check had taken when the Snapshot stopped waiting for it, up to its timeout; a run shared with an
// earlier Snapshot counts from its own start.
type CheckResult struct {
	Name     string
	Kinds    []Kind
	Status   CheckStatus
	Error    string
	Duration time.Duration
}

// checkResultJSON is the wire form of a CheckResult.
type checkResultJSON struct {
	Name       string      `json:"name"`
	Kinds      []Kind      `json:"kinds"`
	Status     CheckStatus `json:"status"`
	Error      string      `json:"error,omitempty"`
	DurationMS int64       `json:"duration_ms"`
}

// MarshalJSON encodes r with the keys name, kinds, status, error and duration_ms. kinds is an
// array, never null; error is omitted when empty; duration_ms is the duration in whole
// milliseconds, truncated.
func (r CheckResult) MarshalJSON() ([]byte, error) {
	kinds := r.Kinds
	if kinds == nil {
		kinds = []Kind{}
	}
	return json.Marshal(checkResultJSON{
		Name:       r.Name,
		Kinds:      kinds,
		Status:     r.Status,
		Error:      r.Error,
		DurationMS: r.Duration.Milliseconds(),
	})
}

// UnmarshalJSON decodes the form MarshalJSON writes. Duration comes back at millisecond
// resolution.
func (r *CheckResult) UnmarshalJSON(data []byte) error {
	var w checkResultJSON
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*r = CheckResult{
		Name:     w.Name,
		Kinds:    w.Kinds,
		Status:   w.Status,
		Error:    w.Error,
		Duration: time.Duration(w.DurationMS) * time.Millisecond,
	}
	return nil
}

// Snapshot is the health of a process at one moment: every check's result and the overall
// status they add up to.
//
// Status is StateDown when any liveness check failed, else StateUnready when any readiness check
// failed, else StateOK. Live is true when no liveness check failed. Ready is true when no check
// failed, of either kind, so Ready holds exactly when Status is StateOK: a process that is not
// live is not ready either. StartedAt is when the Health was created and Uptime the time since.
// Checks is sorted by name. Update is the self-update state from the Health's UpdateReporter, nil
// when it has none or the snapshot was taken for a probe; it never changes Status, Live or Ready.
//
// A Snapshot carries no schema field: the envelope that versions it is added where it is written.
type Snapshot struct {
	Status    State
	Live      bool
	Ready     bool
	StartedAt time.Time
	Uptime    time.Duration
	Checks    []CheckResult
	Update    *UpdateStatus
}

// snapshotJSON is the wire form of a Snapshot.
type snapshotJSON struct {
	Status        State         `json:"status"`
	Live          bool          `json:"live"`
	Ready         bool          `json:"ready"`
	StartedAt     string        `json:"started_at"`
	UptimeSeconds int64         `json:"uptime_seconds"`
	Checks        []CheckResult `json:"checks"`
	Update        *UpdateStatus `json:"update,omitempty"`
}

// MarshalJSON encodes s with the keys status, live, ready, started_at, uptime_seconds, checks and
// update. started_at is RFC 3339 in UTC to the second; uptime_seconds is the uptime in whole
// seconds, truncated; checks is an array, never null; update is omitted when Update is nil.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	checks := s.Checks
	if checks == nil {
		checks = []CheckResult{}
	}
	return json.Marshal(snapshotJSON{
		Status:        s.Status,
		Live:          s.Live,
		Ready:         s.Ready,
		StartedAt:     s.StartedAt.UTC().Format(time.RFC3339),
		UptimeSeconds: int64(s.Uptime / time.Second),
		Checks:        checks,
		Update:        s.Update,
	})
}

// UnmarshalJSON decodes the form MarshalJSON writes, ignoring any other key, so the body of an
// envelope that carries schema decodes as well. StartedAt and Uptime come back at second
// resolution.
func (s *Snapshot) UnmarshalJSON(data []byte) error {
	var w snapshotJSON
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	startedAt, err := time.Parse(time.RFC3339, w.StartedAt)
	if err != nil {
		return fmt.Errorf("health: snapshot started_at: %w", err)
	}
	*s = Snapshot{
		Status:    w.Status,
		Live:      w.Live,
		Ready:     w.Ready,
		StartedAt: startedAt,
		Uptime:    time.Duration(w.UptimeSeconds) * time.Second,
		Checks:    w.Checks,
		Update:    w.Update,
	}
	return nil
}

// UpdateState is where a daemon's self-update stands.
type UpdateState string

const (
	// UpdateIdle is a daemon with no update in progress.
	UpdateIdle UpdateState = "idle"

	// UpdatePending is an update installed and booted that has not confirmed itself yet.
	UpdatePending UpdateState = "pending"

	// UpdateConfirmed is an update that confirmed itself.
	UpdateConfirmed UpdateState = "confirmed"

	// UpdateRolledBack is an update that failed to confirm and was replaced by the binary it
	// updated.
	UpdateRolledBack UpdateState = "rolled_back"

	// UpdateUnknown is an update state that could not be read: the reporter failed, panicked or
	// outlasted its timeout, or the state it gave is none of the others.
	UpdateUnknown UpdateState = "unknown"
)

// valid reports whether s is one of the five UpdateState constants.
func (s UpdateState) valid() bool {
	switch s {
	case UpdateIdle, UpdatePending, UpdateConfirmed, UpdateRolledBack, UpdateUnknown:
		return true
	default:
		return false
	}
}

// known returns s when it is one of the five UpdateState constants and UpdateUnknown otherwise.
// An empty state is therefore unknown, never idle: a daemon that cannot say where its update
// stands must not read as one with no update in progress.
func (s UpdateState) known() UpdateState {
	if s.valid() {
		return s
	}
	return UpdateUnknown
}

// UpdateStatus is the self-update state of a daemon, as a Snapshot carries it. FromVersion and
// ToVersion are the versions an update moves between; BootAttempts counts the boots of the new
// binary that have not confirmed it; Reason says why the update is in its state; StartedAt is when
// the update began and UpdatedAt when its state last changed; Channel and Watermark are the
// release channel and the newest release seen on it; Error is what went wrong reading the state,
// or the update itself. Every field but State is optional.
type UpdateStatus struct {
	State        UpdateState
	FromVersion  string
	ToVersion    string
	BootAttempts int
	Reason       string
	StartedAt    time.Time
	UpdatedAt    time.Time
	Channel      string
	Watermark    string
	Error        string
}

// updateStatusJSON is the wire form of an UpdateStatus.
type updateStatusJSON struct {
	Status       UpdateState `json:"status"`
	FromVersion  string      `json:"from_version,omitzero"`
	ToVersion    string      `json:"to_version,omitzero"`
	BootAttempts int         `json:"boot_attempts,omitzero"`
	Reason       string      `json:"reason,omitzero"`
	StartedAt    string      `json:"started_at,omitzero"`
	UpdatedAt    string      `json:"updated_at,omitzero"`
	Channel      string      `json:"channel,omitzero"`
	Watermark    string      `json:"watermark,omitzero"`
	Error        string      `json:"error,omitzero"`
}

// MarshalJSON encodes u with the key status, always present, then from_version, to_version,
// boot_attempts, reason, started_at, updated_at, channel, watermark and error, each omitted when
// zero. status is "unknown" for a State that is none of the UpdateState constants, the empty
// State included. started_at and updated_at are RFC 3339 in UTC to the second.
func (u UpdateStatus) MarshalJSON() ([]byte, error) {
	return json.Marshal(updateStatusJSON{
		Status:       u.State.known(),
		FromVersion:  u.FromVersion,
		ToVersion:    u.ToVersion,
		BootAttempts: u.BootAttempts,
		Reason:       u.Reason,
		StartedAt:    formatUpdateTime(u.StartedAt),
		UpdatedAt:    formatUpdateTime(u.UpdatedAt),
		Channel:      u.Channel,
		Watermark:    u.Watermark,
		Error:        u.Error,
	})
}

// UnmarshalJSON decodes the form MarshalJSON writes. A status that is missing, empty or none of
// the UpdateState constants decodes as UpdateUnknown. StartedAt and UpdatedAt come back at second
// resolution, in UTC, and zero when absent.
func (u *UpdateStatus) UnmarshalJSON(data []byte) error {
	var w updateStatusJSON
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	startedAt, err := parseUpdateTime(w.StartedAt)
	if err != nil {
		return fmt.Errorf("health: update started_at: %w", err)
	}
	updatedAt, err := parseUpdateTime(w.UpdatedAt)
	if err != nil {
		return fmt.Errorf("health: update updated_at: %w", err)
	}
	*u = UpdateStatus{
		State:        w.Status.known(),
		FromVersion:  w.FromVersion,
		ToVersion:    w.ToVersion,
		BootAttempts: w.BootAttempts,
		Reason:       w.Reason,
		StartedAt:    startedAt,
		UpdatedAt:    updatedAt,
		Channel:      w.Channel,
		Watermark:    w.Watermark,
		Error:        w.Error,
	}
	return nil
}

// formatUpdateTime is t in RFC 3339 in UTC to the second, or empty when t is zero.
func formatUpdateTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// parseUpdateTime parses the form formatUpdateTime writes, the empty string as the zero time.
func parseUpdateTime(text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// UpdateReporter reports a daemon's self-update state for a Snapshot. It is run like a Check: one
// call at a time, shared by the Snapshots taken while it runs, under a context that ends when the
// check timeout expires and not when a caller's does. A reporter that panics or outlasts the
// timeout makes the snapshot's Update UpdateUnknown with the Error saying why, and while such a
// call is still running the reporter is not called again: every Snapshot in the meantime reports
// UpdateUnknown without calling it.
type UpdateReporter func(ctx context.Context) UpdateStatus

// Option configures a Health in New.
type Option func(*Health)

// WithCheckTimeout sets how long each check may run before it fails with ErrCheckTimeout. The
// default is two seconds. A timeout that is zero or negative leaves the default in place.
func WithCheckTimeout(timeout time.Duration) Option {
	return func(h *Health) {
		if timeout > 0 {
			h.timeout = timeout
		}
	}
}

// WithClock sets the clock behind StartedAt, Uptime, each check's Duration and the per-check
// timeout. A test passes a clock.Clock it advances itself, so that a check times out without
// waiting for it. A nil clock is clock.System(), which is also the clock without this option.
func WithClock(clk clock.Clock) Option {
	return func(h *Health) {
		if clk == nil {
			clk = clock.System()
		}
		h.clock = clk
	}
}

// WithUpdateReporter sets the reporter whose UpdateStatus a Snapshot carries as Update. It is
// called for Health.Snapshot and the /status route, never for /livez or /readyz, so a slow
// reporter cannot delay a probe. A nil reporter leaves Update nil, as without this option.
func WithUpdateReporter(reporter UpdateReporter) Option {
	return func(h *Health) {
		h.reporter = reporter
	}
}

// Health is a registry of health checks that runs them all when asked for a Snapshot. Build one
// with New. Add and Snapshot are safe to call from several goroutines at once.
type Health struct {
	timeout   time.Duration
	startedAt time.Time

	// clock is the clock behind StartedAt, Uptime, each check's Duration and its timeout.
	clock clock.Clock

	// reporter is the source of a Snapshot's Update, nil when it has none. reporterState holds its
	// call in progress as a check's state holds its run.
	reporter      UpdateReporter
	reporterState *callState[UpdateStatus]

	// mu guards checks.
	mu     sync.Mutex
	checks map[string]registered
}

// registered is one check a Health holds. kinds is sorted and free of duplicates.
type registered struct {
	check Check
	kinds []Kind
	state *callState[struct{}]
}

// NamedCheck is one check to register with AddAll: Check under Name, as a check of each of Kinds,
// with the defaults and the rules of Add.
type NamedCheck struct {
	Name  string
	Check Check
	Kinds []Kind
}

// namedRegistered is one registered check under its name, as Snapshot takes it to run.
type namedRegistered struct {
	name string
	registered
}

// callState holds the run in progress of one registered check, or call of the UpdateReporter.
type callState[T any] struct {
	// mu guards current, which is nil while nothing runs.
	mu      sync.Mutex
	current *call[T]
}

// call is one run of a function, shared by every caller that waits for it.
type call[T any] struct {
	start time.Time

	// ctx is the context the function runs under. It ends when the timeout expires, or once the
	// function has returned.
	ctx context.Context

	// returned is closed once the function has returned and value and err are set.
	returned chan struct{}
	value    T
	err      error
}

// New returns an empty Health whose uptime counts from now on its clock.
func New(opts ...Option) *Health {
	h := &Health{
		timeout:       defaultCheckTimeout,
		clock:         clock.System(),
		checks:        make(map[string]registered),
		reporterState: &callState[UpdateStatus]{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	h.startedAt = h.clock.Now()
	return h
}

// Add registers check under name, as a check of each of kinds; with no kinds it is a Readiness
// check, and a kind given twice counts once. It rejects a blank name (ErrBlankCheckName), a name
// already registered (ErrDuplicateCheck), a nil check (ErrNilCheck) and a Kind other than
// Liveness or Readiness (ErrUnknownKind), and then registers nothing.
func (h *Health) Add(name string, check Check, kinds ...Kind) error {
	return h.AddAll(NamedCheck{Name: name, Check: check, Kinds: kinds})
}

// AddAll registers every check in checks, each as Add would, or, when any of them is rejected for
// a reason Add gives, none of them. Two checks in checks with the same name are a duplicate.
func (h *Health) AddAll(checks ...NamedCheck) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	batch := make(map[string]registered, len(checks))
	for _, c := range checks {
		if strings.TrimSpace(c.Name) == "" {
			return ErrBlankCheckName
		}
		if c.Check == nil {
			return fmt.Errorf("%w: %q", ErrNilCheck, c.Name)
		}
		_, held := h.checks[c.Name]
		_, repeated := batch[c.Name]
		if held || repeated {
			return fmt.Errorf("%w: %q", ErrDuplicateCheck, c.Name)
		}
		kinds := []Kind{Readiness}
		if len(c.Kinds) > 0 {
			kinds = slices.Clone(c.Kinds)
			slices.Sort(kinds)
			kinds = slices.Compact(kinds)
		}
		for _, k := range kinds {
			if !k.valid() {
				return fmt.Errorf("%w: check %q has kind %d", ErrUnknownKind, c.Name, uint8(k))
			}
		}
		batch[c.Name] = registered{check: c.Check, kinds: kinds, state: &callState[struct{}]{}}
	}
	maps.Copy(h.checks, batch)
	return nil
}

// Snapshot runs every registered check and reports the result. The checks run concurrently, each
// bounded by its timeout. A check that is already running for another Snapshot is not run a second
// time: both share the run. A check that returns an error, panics, or is still running when its
// timeout expires fails; one that outlasts its timeout fails with ErrCheckTimeout, and Snapshot
// returns without waiting for it to finish. Until that run returns, the check is not run again: a
// Snapshot reports it as failing with ErrCheckTimeout and a Duration of zero. When ctx ends first,
// every check this Snapshot still waits for fails with the cause of ctx's end, while its run goes on
// for the other Snapshots. With an UpdateReporter, Snapshot calls it alongside the checks, under the
// same timeout and shared in the same way, and carries its result as Update. Snapshot never fails:
// every problem is the result of a check, or an Update of UpdateUnknown.
func (h *Health) Snapshot(ctx context.Context) Snapshot {
	return h.collect(ctx, nil, true)
}

// SnapshotOf is the Snapshot a probe answers from: it runs, as Snapshot does, only the checks of
// any of kinds, a check of both kinds being of each, or every check when kinds is empty. Its
// Status, Live and Ready add up those checks alone, so SnapshotOf(ctx, Liveness).Live never waits
// on a Readiness check. A Kind that is neither Liveness nor Readiness matches no check, so a
// SnapshotOf of it alone has no checks and reports StateOK. It never calls the UpdateReporter, so its
// Update is nil.
func (h *Health) SnapshotOf(ctx context.Context, kinds ...Kind) Snapshot {
	return h.collect(ctx, kinds, false)
}

// collect runs the checks of any of kinds, or every check when kinds is empty, and, when update is
// true, the UpdateReporter alongside them, and adds up the Snapshot.
func (h *Health) collect(ctx context.Context, kinds []Kind, update bool) Snapshot {
	h.mu.Lock()
	checks := make([]namedRegistered, 0, len(h.checks))
	for name, r := range h.checks {
		if len(kinds) > 0 && !slices.ContainsFunc(r.kinds, func(k Kind) bool { return slices.Contains(kinds, k) }) {
			continue
		}
		checks = append(checks, namedRegistered{name: name, registered: r})
	}
	h.mu.Unlock()
	slices.SortFunc(checks, func(a, b namedRegistered) int { return cmp.Compare(a.name, b.name) })

	results := make([]CheckResult, len(checks))
	var updateStatus *UpdateStatus
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() { results[i] = h.run(ctx, c) })
	}
	if update && h.reporter != nil {
		wg.Go(func() { updateStatus = h.report(ctx) })
	}
	wg.Wait()

	snap := Snapshot{
		Status:    StateOK,
		Live:      true,
		Ready:     true,
		StartedAt: h.startedAt,
		Uptime:    h.clock.Now().Sub(h.startedAt),
		Checks:    results,
		Update:    updateStatus,
	}
	for _, r := range results {
		if r.Status != CheckFail {
			continue
		}
		snap.Ready = false
		if slices.Contains(r.Kinds, Liveness) {
			snap.Live = false
		}
	}
	switch {
	case !snap.Live:
		snap.Status = StateDown
	case !snap.Ready:
		snap.Status = StateUnready
	}
	return snap
}

// run returns the result of one check, from its run in progress or a new one. A check whose run has
// outlasted its timeout and not returned fails at once, without being called.
func (h *Health) run(ctx context.Context, c namedRegistered) CheckResult {
	result := CheckResult{Name: c.name, Kinds: slices.Clone(c.kinds), Status: CheckPass}
	_, duration, err := bounded(h, ctx, c.state,
		func() string { return fmt.Sprintf("check %q", c.name) },
		func(ctx context.Context) (struct{}, error) { return struct{}{}, c.check(ctx) })
	result.Duration = duration
	if err != nil {
		result.Status = CheckFail
		result.Error = err.Error()
	}
	return result
}

// report calls the UpdateReporter under the check timeout and returns the status it gives, with a
// State that is none of the UpdateState constants made UpdateUnknown. A reporter that panics, is
// still running when the timeout expires or ctx is done, or has a call that outlasted its timeout and
// has not returned yields UpdateUnknown with the Error saying why.
func (h *Health) report(ctx context.Context) *UpdateStatus {
	status, _, err := bounded(h, ctx, h.reporterState, func() string { return "update reporter" },
		func(ctx context.Context) (UpdateStatus, error) { return h.reporter(ctx), nil })
	if err != nil {
		return &UpdateStatus{State: UpdateUnknown, Error: err.Error()}
	}
	status.State = status.State.known()
	return &status
}

// bounded returns what the call of fn in progress in state returns, or that of a new one when there
// is none, and how long that call had taken, up to the check timeout. It stops waiting when the
// call's timeout expires, with ErrCheckTimeout, or when ctx ends, with the cause of its end; the
// call goes on either way, for the callers sharing it and until fn returns. While a call that
// outlasted its timeout has not returned, bounded fails at once with ErrCheckTimeout and a duration
// of zero. what names the thing fn runs.
func bounded[T any](h *Health, ctx context.Context, state *callState[T], what func() string, fn func(context.Context) (T, error)) (T, time.Duration, error) {
	var zero T
	c := state.join(h, ctx, what, fn)
	if c == nil {
		return zero, 0, fmt.Errorf("%w: an earlier run is still running", ErrCheckTimeout)
	}

	select {
	case <-c.returned:
	case <-ctx.Done():
		return zero, h.clock.Now().Sub(c.start), context.Cause(ctx)
	case <-c.ctx.Done():
		// The context also ends once fn has returned, and returned is closed before it does.
		select {
		case <-c.returned:
		default:
			return zero, h.clock.Now().Sub(c.start), h.timeoutErr()
		}
	}
	return c.value, h.clock.Now().Sub(c.start), c.err
}

// join returns the call in progress, or starts one when there is none. It returns nil when the call
// in progress has outlasted its timeout.
//
// The call runs under the values of ctx without its end, since a caller that goes away must not fail
// the others, and without its security context, since its result reaches callers of other principals.
// A panic in fn is recovered as an error.
func (s *callState[T]) join(h *Health, ctx context.Context, what func() string, fn func(context.Context) (T, error)) *call[T] {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.current; c != nil {
		if c.ctx.Err() != nil {
			return nil
		}
		return c
	}

	// The start is read before the deadline is armed, so that the clock cannot reach the deadline
	// before the start is taken and the duration never exceeds the timeout on a clock that only
	// moves when advanced.
	c := &call[T]{start: h.clock.Now(), returned: make(chan struct{})}
	callCtx, cancel := withDeadline(h.clock, securityctx.Detach(context.WithoutCancel(ctx)), h.timeout)
	c.ctx = callCtx
	s.current = c
	go func() {
		// Deferred calls run last to first: the outcome is set, the call leaves the state, its
		// callers are released, and only then does its context end.
		defer cancel()
		defer close(c.returned)
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.current = nil
		}()
		defer func() {
			if v := recover(); v != nil {
				c.err = fmt.Errorf("health: %s panicked: %v", what(), v)
			}
			// An error returned after the timeout says that fn gave up on its context.
			if c.err != nil && callCtx.Err() != nil {
				c.err = h.timeoutErr()
			}
		}()
		// Without this, an fn that ends its goroutine with runtime.Goexit reads as a pass.
		c.err = fmt.Errorf("health: %s exited without returning", what())
		c.value, c.err = fn(callCtx)
	}()
	return c
}

// timeoutErr is what a call that outlasted the check timeout fails with.
func (h *Health) timeoutErr() error {
	return fmt.Errorf("%w after %v", ErrCheckTimeout, h.timeout)
}
