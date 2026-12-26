package selfupdate

import (
	"context"
	"fmt"
	"runtime/debug"

	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// ReleaseInfo is the release channel and watermark a daemon follows, as the consumer's update
// source knows them. Both are plain strings, copied into the reported health.UpdateStatus.
type ReleaseInfo struct {
	Channel   string
	Watermark string
}

// Reporter returns the health.UpdateReporter that reports the update recorded in store. It only
// calls Load, so it writes nothing and takes no lock.
//
// A missing record is health.UpdateIdle. A record that cannot be read, a done ctx, or any other
// store error is health.UpdateUnknown with the cause in Error: an unreadable record is never
// reported as idle. The record's paths are not reported.
//
// release supplies the Channel and Watermark and may be nil, which reports neither. When release
// fails, the status read from the record stands and Error carries the failure. A panic in Load or in
// release is a failure of that call, as a *host.PanicError.
//
// The status is served over HTTP, so an error in Error has the messages that may hold a URL
// credential replaced by "[redacted]", as the logged errors have. Reason is a string, with no chain
// to keep the cause of, so all of it is replaced when it may hold one. The record keeps the Reason
// it was given.
func Reporter(store Store, release func(ctx context.Context) (ReleaseInfo, error)) health.UpdateReporter {
	return func(ctx context.Context) health.UpdateStatus {
		if err := ctx.Err(); err != nil {
			return unreadable(err)
		}

		rec, err := recovered(func() (Record, error) { return store.Load(ctx) })
		if err != nil {
			return unreadable(err)
		}

		st := health.UpdateStatus{
			State:        updateState(rec.Status),
			FromVersion:  rec.FromVersion,
			ToVersion:    rec.ToVersion,
			BootAttempts: rec.BootAttempts,
			Reason:       urlredact.Text(rec.Reason),
			StartedAt:    rec.StartedAt,
			UpdatedAt:    rec.UpdatedAt,
		}

		if release == nil {
			return st
		}

		info, err := recovered(func() (ReleaseInfo, error) { return release(ctx) })
		if err != nil {
			st.Error = fmt.Sprintf("selfupdate: release info: %v", urlredact.Error(err))

			return st
		}

		st.Channel = info.Channel
		st.Watermark = info.Watermark

		return st
	}
}

// recovered returns what call returns, or a *host.PanicError when it panics. The panic must not
// reach the caller of the reporter, which serves its value as written.
func recovered[T any](call func() (T, error)) (v T, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = &host.PanicError{Member: "selfupdate", Value: p, Stack: debug.Stack()}
		}
	}()

	return call()
}

// unreadable is the status of a record that could not be read.
func unreadable(err error) health.UpdateStatus {
	return health.UpdateStatus{State: health.UpdateUnknown, Error: urlredact.Error(err).Error()}
}

// updateState maps a Status to its health.UpdateState. A Status outside the four, which a decoded
// record never holds, is health.UpdateUnknown.
func updateState(s Status) health.UpdateState {
	switch s {
	case StatusIdle:
		return health.UpdateIdle
	case StatusPending:
		return health.UpdatePending
	case StatusConfirmed:
		return health.UpdateConfirmed
	case StatusRolledBack:
		return health.UpdateRolledBack
	default:
		return health.UpdateUnknown
	}
}
