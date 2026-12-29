package github

import "go.vipengele.org/github/internal/rest"

var (
	// ErrNotFound matches a *StatusError of status 404. GitHub answers it also for a resource the
	// credentials may not see.
	ErrNotFound = rest.ErrNotFound
	// ErrForbidden matches a *StatusError of status 403 that is not a rate limit.
	ErrForbidden = rest.ErrForbidden
)

// A StatusError is an answer of GitHub with a status of 300 or above, or the 200 to a GraphQL query
// whose errors report a rate limit, which only a *RateLimitError wraps.
type StatusError = rest.StatusError

// An ErrorDetail is one entry of the errors array of an answer.
type ErrorDetail = rest.ErrorDetail

// A RateLimitError is a request GitHub refused, without doing its work, for a rate limit the call did
// not wait out. It wraps a *StatusError.
type RateLimitError = rest.RateLimitError

// A TokenRejectedError is a 401 to a request sent with credentials: they are wrong, expired or
// revoked. It wraps a *StatusError.
type TokenRejectedError = rest.TokenRejectedError

// A PageLimitError is a list with more to read after the MaxPages pages of its ListOptions, or a
// GraphQL query with more to read after the MaxPages pages of its QueryPages call, whose PageSize is 0.
type PageLimitError = rest.PageLimitError

// An IncompleteListError is a list whose items are not as many as its total_count says, or whose
// pages differ in a field that describes the whole list, as happens when it changes while it is read.
// It is also a list that may be cut at the most entries GitHub covers in it, which Limit gives: reading
// that one again, or with a larger MaxPages, does not help.
type IncompleteListError = rest.IncompleteListError

// A GraphQLError is an answer to a GraphQL query that reports errors or holds no data. A rate limit
// among the errors is a *RateLimitError instead.
type GraphQLError = rest.GraphQLError

// A GraphQLErrorEntry is one entry of the errors array of a GraphQL answer: its type, its message and
// the path to the field it is about, whose elements are strings and ints.
type GraphQLErrorEntry = rest.GraphQLErrorEntry
