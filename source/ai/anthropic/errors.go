package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/ai/conversational/core"
)

// classify maps an error of the SDK, the transport or the stream to a *conversational.Error. The provider's
// message is never copied into the result; the SDK error stays reachable through Err, as a copy without the
// request: the request holds the API key and the prompt, and the copy keeps only its method and URL for
// Error. The copy's Error text still carries the provider's body.
//
// A status of 400 or above decides the kind. An error event inside a 200 response carries no status of its
// own, so its error type decides, and the result has Status 0. A context error is Other and keeps the
// context error as its cause. An error that is not the provider's answer is the network failing: Unavailable.
func classify(err error) error {
	var ce *conversational.Error
	if errors.As(err, &ce) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &conversational.Error{Kind: conversational.Other, Err: err}
	}
	var ae *sdk.Error
	if !errors.As(err, &ae) {
		return &conversational.Error{Kind: conversational.Unavailable, Err: err}
	}
	out := &conversational.Error{Kind: kindOf(ae), RequestID: ae.RequestID, Err: stripped(ae)}
	if ae.StatusCode >= http.StatusBadRequest {
		out.Status = ae.StatusCode
	}
	if out.Kind == conversational.RateLimited && ae.Response != nil {
		out.RetryAfter = retryAfter(ae.Response.Header.Get("Retry-After"), time.Now())
	}
	return out
}

// stripped copies ae without the request headers and body or the request the response points back to. Error
// and DumpRequest dereference Request, so a request holding only the method and URL stays.
func stripped(ae *sdk.Error) *sdk.Error {
	cp := *ae
	if ae.Request != nil {
		cp.Request = &http.Request{Method: ae.Request.Method, URL: ae.Request.URL, Header: http.Header{}}
	}
	if ae.Response != nil {
		resp := *ae.Response
		resp.Request = nil
		resp.Body = http.NoBody
		cp.Response = &resp
	}
	return &cp
}

func kindOf(ae *sdk.Error) conversational.Kind {
	switch {
	case ae.StatusCode == http.StatusTooManyRequests:
		return conversational.RateLimited
	case ae.StatusCode == 529:
		return conversational.Overloaded
	case ae.StatusCode == http.StatusUnauthorized, ae.StatusCode == http.StatusForbidden:
		return conversational.Unauthenticated
	case ae.StatusCode == http.StatusBadRequest:
		return invalidKind(ae)
	case ae.StatusCode >= 500:
		return conversational.Unavailable
	case ae.StatusCode >= http.StatusBadRequest:
		return conversational.Other
	}
	switch ae.Type() {
	case "rate_limit_error":
		return conversational.RateLimited
	case "overloaded_error":
		return conversational.Overloaded
	case "authentication_error", "permission_error":
		return conversational.Unauthenticated
	case "invalid_request_error":
		return invalidKind(ae)
	case "api_error", "timeout_error":
		return conversational.Unavailable
	}
	return conversational.Other
}

// invalidKind is ContextTooLong for a rejection whose message says the input does not fit the context window
// or limit, else InvalidRequest. Only the message is searched; a body that does not parse is InvalidRequest.
func invalidKind(ae *sdk.Error) conversational.Kind {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(ae.RawJSON()), &body) != nil {
		return conversational.InvalidRequest
	}
	msg := strings.ToLower(body.Error.Message)
	for _, phrase := range []string{"prompt is too long", "context window", "context length", "context limit"} {
		if strings.Contains(msg, phrase) {
			return conversational.ContextTooLong
		}
	}
	return conversational.InvalidRequest
}

// retryAfter reads a Retry-After header, either whole seconds or an HTTP date, and returns 0 for anything
// else or for a time already past. A number of seconds too large for a Duration gives the largest Duration.
func retryAfter(v string, now time.Time) time.Duration {
	n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
	if err == nil && n <= uint64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(n) * time.Second
	}
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(math.MaxInt64)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}
