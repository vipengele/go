package github

import "go.vipengele.org/github/internal/rest"

var (
	// ErrNotFound matches a *StatusError of status 404. GitHub answers it also for a resource the
	// credentials may not see.
	ErrNotFound = rest.ErrNotFound
	// ErrForbidden matches a *StatusError of status 403 that is not a rate limit.
	ErrForbidden = rest.ErrForbidden
)

// A StatusError is an answer of GitHub with a status of 300 or above.
type StatusError = rest.StatusError

// An ErrorDetail is one entry of the errors array of an answer.
type ErrorDetail = rest.ErrorDetail

// A RateLimitError is a request GitHub refused, without doing its work, for a rate limit the call did
// not wait out. It wraps a *StatusError.
type RateLimitError = rest.RateLimitError

// A TokenRejectedError is a 401 to a request sent with credentials: they are wrong, expired or
// revoked. It wraps a *StatusError.
type TokenRejectedError = rest.TokenRejectedError

// A PageLimitError is a list with more to read after the MaxPages pages of its ListOptions.
type PageLimitError = rest.PageLimitError

// An IncompleteListError is a list whose items are not as many as its total_count says, as happens
// when the list changes while it is read.
type IncompleteListError = rest.IncompleteListError
