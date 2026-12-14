package health

import "errors"

// ErrBlankCheckName reports a health check added with a name that is empty or only whitespace.
var ErrBlankCheckName = errors.New("health: check name is blank")

// ErrDuplicateCheck reports a health check added under a name a Health already holds.
var ErrDuplicateCheck = errors.New("health: duplicate check")

// ErrNilCheck reports a health check added with a nil Check.
var ErrNilCheck = errors.New("health: check is nil")

// ErrUnknownKind reports a health check added with a Kind that is neither Liveness nor Readiness.
var ErrUnknownKind = errors.New("health: unknown check kind")

// ErrCheckTimeout is the failure of a health check still running when its timeout expires.
var ErrCheckTimeout = errors.New("health: check timed out")
