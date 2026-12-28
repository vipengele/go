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
)

// A StatusError is an answer of GitHub with a status of 300 or above.
type StatusError struct {
	Method string
	// Path is the path of the request below the API URL, without its query.
	Path       string
	StatusCode int
	// Message is GitHub's message followed by the text of each of Details. It is empty when the body
	// is not GitHub's JSON.
	Message string
	// Details are the entries of the errors array of the body.
	Details []ErrorDetail

	// rateLimited keeps the 403 a RateLimitError wraps from matching ErrForbidden.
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

// Is reports whether e is what target, ErrNotFound or ErrForbidden, names.
func (e *StatusError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.StatusCode == http.StatusNotFound
	case ErrForbidden:
		return e.StatusCode == http.StatusForbidden && !e.rateLimited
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

// A PageLimitError is a list with more to read after the MaxPages pages of its ListOptions.
type PageLimitError struct {
	// Path is the path of the list below the API URL, without its query.
	Path     string
	PageSize int
	MaxPages int
}

// Error names the path and the limit.
func (e *PageLimitError) Error() string {
	return fmt.Sprintf("github: list %s: more to read after %d pages of %d items", e.Path, e.MaxPages, e.PageSize)
}

// An IncompleteListError is a list whose items are not as many as its total_count says, as happens
// when the list changes while it is read.
type IncompleteListError struct {
	// Path is the path of the list below the API URL, without its query.
	Path string
	// Want is the total_count of the first page.
	Want int
	// Got is the number of items read, or the total_count of a later page that differs from Want.
	Got int
}

// Error names the path and the two numbers.
func (e *IncompleteListError) Error() string {
	return fmt.Sprintf("github: list %s: incomplete: want %d items, got %d", e.Path, e.Want, e.Got)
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
