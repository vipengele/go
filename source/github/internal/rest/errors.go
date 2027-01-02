package rest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var (
	// ErrNotFound matches a *StatusError of status 404. GitHub answers it also for a resource the
	// credentials may not see.
	ErrNotFound = errors.New("not found")
	// ErrForbidden matches a *StatusError of status 403 that is not a rate limit.
	ErrForbidden = errors.New("forbidden")
	// ErrSuspended matches a *StatusError of status 403 that says the installation of a GitHub App is
	// suspended. The error matches ErrForbidden too, so ErrSuspended is tested first.
	ErrSuspended = errors.New("the installation is suspended")
)

// The messages of a 403 for a suspended installation: the first answers the exchange for an
// installation token, the second a call with a token already held.
const (
	suspendedExchangeMessage = "This installation has been suspended"
	suspendedCallMessage     = "This GitHub App installation is currently suspended."
)

// A StatusError is an answer of GitHub with a status of 300 or above, or the 200 to a GraphQL query
// whose errors report a rate limit, which only a *RateLimitError wraps.
// A download makes one of every status but 200, its Path the whole URL without its query.
type StatusError struct {
	Method string
	// Path is the path of the request below the API URL, without its query. That of a URL which is not
	// below it, as the GraphQL URL of an Enterprise Server, is whole.
	Path       string
	StatusCode int
	// Message is GitHub's message followed by the text of each of Details. It is empty when the body
	// is not GitHub's JSON.
	Message string
	// Details are the entries of the errors array of the body.
	Details []ErrorDetail

	// rateLimited keeps the 403 a RateLimitError wraps from matching ErrForbidden and ErrSuspended.
	rateLimited bool
}

// An ErrorDetail is one entry of the errors array of an answer. An entry that is a plain string is
// its Message.
type ErrorDetail struct {
	Resource string
	Field    string
	// Code says what is wrong, such as already_exists or missing_field.
	Code    string
	Message string
}

// String returns the Message, or the resource, field and code when there is none.
func (d ErrorDetail) String() string {
	if d.Message != "" {
		return d.Message
	}

	return strings.Join(strings.Fields(d.Resource+" "+d.Field+" "+d.Code), " ")
}

// Error names the method, the path, the status and the message.
func (e *StatusError) Error() string {
	message := e.Message
	if message == "" {
		message = http.StatusText(e.StatusCode)
	}

	return fmt.Sprintf("github: %s %s: status %d: %s", e.Method, e.Path, e.StatusCode, message)
}

// Is reports whether e is what target, ErrNotFound, ErrForbidden or ErrSuspended, names.
func (e *StatusError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrForbidden:
		return e.StatusCode == http.StatusForbidden && !e.rateLimited
	case ErrSuspended:
		return e.Is(ErrForbidden) && (e.Message == suspendedExchangeMessage || e.Message == suspendedCallMessage)
	default:
		return false
	}
}

// A RateLimitError is a request GitHub refused, without doing its work, for a rate limit the call did
// not wait out.
type RateLimitError struct {
	// RetryAt is when to send the request again.
	RetryAt time.Time
	// Limit and Remaining are the hourly quota and what is left of it, 0 when the answer does not say.
	Limit     int
	Remaining int
	// Secondary reports a limit other than the hourly quota: the message names a secondary rate limit,
	// or the answer does not say that the quota is spent.
	Secondary bool
	// Authenticated reports whether the request was sent with credentials, which raise the quota.
	Authenticated bool
	Status        *StatusError
}

// Error describes the answer and names the time to come back.
func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%v: rate limited until %s", e.Status, e.RetryAt.Format(time.RFC3339))
}

// Unwrap returns the answer.
func (e *RateLimitError) Unwrap() error { return e.Status }

// A TokenRejectedError is a 401 to a request sent with credentials: they are wrong, expired or
// revoked.
type TokenRejectedError struct {
	Status *StatusError
}

// Error describes the answer.
func (e *TokenRejectedError) Error() string {
	return fmt.Sprintf("%v: the credentials were rejected", e.Status)
}

// Unwrap returns the answer.
func (e *TokenRejectedError) Unwrap() error { return e.Status }

// A PageLimitError is a list with more to read after the MaxPages pages of its ListOptions, or a
// GraphQL query with more to read after the MaxPages pages of its QueryPages call.
type PageLimitError struct {
	// Path is the Path a StatusError of the same request has.
	Path string
	// PageSize is 0 for a GraphQL query, whose text sets the size.
	PageSize int
	MaxPages int
}

// Error names the path and the limit.
func (e *PageLimitError) Error() string {
	if e.PageSize == 0 {
		return fmt.Sprintf("github: list %s: more to read after %d pages", e.Path, e.MaxPages)
	}

	return fmt.Sprintf("github: list %s: more to read after %d pages of %d items", e.Path, e.MaxPages, e.PageSize)
}

// An IncompleteListError is a list whose pages do not describe one list: its items are not as many as
// its total_count says, or a field that describes the whole list differs between two pages. Both
// happen when the list changes while it is read, and reading it again can help. It is also a list that
// may be cut at the most entries GitHub covers in it, which Limit gives; reading that again does not
// help.
type IncompleteListError struct {
	// Path is the path of the list below the API URL, without its query.
	Path string
	// Want is the total_count of the first page.
	Want int
	// Got is the number of items read, or the total_count of a later page that differs from Want.
	Got int
	// Changed is the name of the field that differs between two pages, and Want and Got are then 0.
	// It is empty when the numbers of items differ.
	Changed string
	// Limit is the Limit of the Cap that may have cut the list, such as the most files of a pull request
	// or the most check suites whose runs GitHub lists. Want and Got are then 0 and Changed is empty,
	// even when the numbers of items differ too. It is 0 for a list that does not reach a Cap.
	Limit int
}

// Error names the path, and the cap, the field that changed or the two numbers.
func (e *IncompleteListError) Error() string {
	if e.Limit != 0 {
		return fmt.Sprintf("github: list %s: incomplete: may be cut, GitHub covers at most %d", e.Path, e.Limit)
	}

	if e.Changed != "" {
		return fmt.Sprintf("github: list %s: incomplete: %s changed between pages", e.Path, e.Changed)
	}

	return fmt.Sprintf("github: list %s: incomplete: want %d items, got %d", e.Path, e.Want, e.Got)
}

// A GraphQLError is an answer to a GraphQL query that reports errors or holds no data. A rate limit
// among the errors is a *RateLimitError instead.
type GraphQLError struct {
	// Operation is the Name of the GraphQLQuery.
	Operation string
	// Errors are the entries of the errors array, none when the answer only lacks its data.
	Errors []GraphQLErrorEntry
}

// A GraphQLErrorEntry is one entry of the errors array of a GraphQL answer.
type GraphQLErrorEntry struct {
	// Type says what is wrong, such as NOT_FOUND. It is empty for a query GitHub could not run.
	Type    string
	Message string
	// Path leads to the field of the data the entry is about. Each element is a string, the name of a
	// field, or an int, an index of a list.
	Path []any
}

// Error names the operation and the type and message of each entry.
func (e *GraphQLError) Error() string {
	if len(e.Errors) == 0 {
		return fmt.Sprintf("github: query %s: the answer holds no data", e.Operation)
	}

	texts := make([]string, 0, len(e.Errors))
	for _, entry := range e.Errors {
		texts = append(texts, strings.TrimSpace(entry.Type+" "+entry.Message))
	}

	return fmt.Sprintf("github: query %s: %s", e.Operation, strings.Join(texts, "; "))
}

// newStatusError returns the error for an answer of status code with body.
func newStatusError(method, path string, code int, body []byte) *StatusError {
	var answer struct {
		Message string
		Errors  []json.RawMessage
	}

	// A field of another type is skipped and the others are still decoded, so the error is ignored.
	_ = json.Unmarshal(body, &answer)

	status := &StatusError{Method: method, Path: path, StatusCode: code, Message: answer.Message}

	var texts []string

	for _, raw := range answer.Errors {
		var detail ErrorDetail
		if json.Unmarshal(raw, &detail.Message) != nil {
			_ = json.Unmarshal(raw, &detail)
		}

		status.Details = append(status.Details, detail)

		if text := detail.String(); text != "" {
			texts = append(texts, text)
		}
	}

	if len(texts) > 0 {
		if status.Message != "" {
			status.Message += ": "
		}

		status.Message += strings.Join(texts, "; ")
	}

	return status
}
