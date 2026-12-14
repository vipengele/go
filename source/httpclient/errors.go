package httpclient

import (
	"fmt"
	"net/http"
	"strings"
)

// A ConfigError is a mistake in how an Engine, a Filter or a chain of them is configured, found
// when it is built and before any request is sent. A caller matches it with errors.As, also when
// it is wrapped.
type ConfigError struct {
	// Field names the setting that is wrong, such as "Timeout".
	Field string

	// Reason says why the setting is refused.
	Reason string
}

// Error describes the refused setting.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("httpclient: invalid configuration: %s: %s", e.Field, e.Reason)
}

// A DuplicateOrderError is the refusal of a chain in which two or more Filters share one order.
// The order fixes where a Filter sits in the chain, so two Filters on the same order leave their
// relative position undefined. A caller matches it with errors.As, also when it is wrapped.
type DuplicateOrderError struct {
	// Order is the order more than one Filter holds.
	Order int

	// Names are the names of the Filters on Order, in the sequence they were added.
	Names []string
}

// Error describes the clash.
func (e *DuplicateOrderError) Error() string {
	return fmt.Sprintf("httpclient: filters %s share order %d", strings.Join(e.Names, ", "), e.Order)
}

// A ResponseTooLargeError is the refusal of a response body longer than the cap a terminal reads
// it under, the Request's MaxResponseBytes. A terminal returns it before reading the body when the
// Content-Length is above the cap and the status is below 400, and from a read of the body once
// the body is found to exceed it. Response on a status of 400 or above refuses nothing up front
// and streams the body under the cap. A caller matches it with errors.As, also when it is wrapped, as in the error of JSON.
type ResponseTooLargeError struct {
	// Limit is the cap, in bytes.
	Limit int64
}

// Error names the cap.
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("httpclient: response body exceeds the limit of %d bytes", e.Limit)
}

// A StatusError is a status error: the response of status 400 or above that JSON, Text and Do
// return as an error. A caller matches it with errors.As, also when it is wrapped.
//
// It names the method and the URL of the request that was sent, before any redirect, with the
// URL cut to its scheme, host and path, so that no userinfo, query or fragment, any of which can
// carry a credential, reaches the error text.
type StatusError struct {
	// Method is the method of the request.
	Method string

	// StatusCode is the status of the response.
	StatusCode int

	// URL is the URL of the request, with its userinfo, query and fragment removed.
	URL string

	// Response is a copy of the response whose Body holds the part of the body that was kept, at
	// most the Request's MaxResponseErrorBytes, and is already read from the wire and closed there;
	// the rest is dropped, and ContentLength is the length kept. Its Header is the upstream's, framed
	// for the kept body: Content-Length is the length kept and no Transfer-Encoding remains, so a
	// caller that forwards the header and a complete body sends a consistent response. The body is
	// complete only when Truncated is false and BodyErr is nil, so a caller forwards it only then. A
	// truncated body (see Truncated) or one whose read failed (see BodyErr) is a prefix of the
	// upstream body, and the Header keeps any Content-Encoding, so a caller forwarding such a prefix
	// that carries a Content-Encoding does not send a decodable body. The answer to a HEAD request has an empty Body, and its
	// Content-Length header and ContentLength are the upstream's, which describe the representation
	// a GET would return. Its Request holds only Method and a URL cut like URL: no header and no
	// redirect chain.
	Response *http.Response

	// Truncated reports that the upstream body was longer than the Request's MaxResponseErrorBytes,
	// so that Response's Body is only its first MaxResponseErrorBytes bytes. It is false for a body
	// kept whole and for the answer to a HEAD request.
	Truncated bool

	// BodyErr is the error that ended reading the upstream body before its end or the cap, such as
	// a connection that closed before the declared Content-Length arrived, so that Response's Body
	// is only the prefix that was read. It is redacted like the body read errors of JSON, Text and
	// Do, and nil when the body was read to its end or to the cap, and for the answer to a HEAD
	// request. Error does not quote it.
	BodyErr error
}

// Error names the method, the status and the URL. It never quotes the body.
func (e *StatusError) Error() string {
	return fmt.Sprintf("httpclient: %s %s: status %d", e.Method, e.URL, e.StatusCode)
}

// A TokenRefusedError is the refusal of a token request by the token endpoint: it answered 400 or
// 401, so the credentials or the grant are wrong and asking again with them changes nothing. A
// caller matches it with errors.As, also when it is wrapped.
//
// It names the endpoint cut to its scheme, host and path and the OAuth error code, never the
// client secret, a query string, a token or the response body.
type TokenRefusedError struct {
	// Endpoint is the token endpoint URL, with its userinfo, query and fragment removed.
	Endpoint string

	// StatusCode is the status of the response, 400 or 401.
	StatusCode int

	// Code is the OAuth error code the endpoint answered when it is one of the codes of RFC 6749,
	// section 5.2: invalid_request, invalid_client, invalid_grant, unauthorized_client,
	// unsupported_grant_type or invalid_scope. It is empty for any other code and when none was
	// parsed.
	Code string
}

// Error names the endpoint, the status and the code when there is one.
func (e *TokenRefusedError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("httpclient: token endpoint %s refused the request: status %d", e.Endpoint, e.StatusCode)
	}

	return fmt.Sprintf("httpclient: token endpoint %s refused the request: status %d: %s", e.Endpoint, e.StatusCode, e.Code)
}

// A TokenEndpointError is the failure of a token request that is not a refusal: a transport error
// (StatusCode 0), a 5xx or other non-2xx status, a malformed or oversize body, a body with no
// access_token or one with a token_type other than Bearer. A caller matches it with errors.As,
// also when it is wrapped.
//
// It names the endpoint cut to its scheme, host and path, never the client secret, a query
// string, a token or the response body; Err carries the cause under the same rule.
type TokenEndpointError struct {
	// Endpoint is the token endpoint URL, with its userinfo, query and fragment removed.
	Endpoint string

	// StatusCode is the status of the response, 0 when no response arrived.
	StatusCode int

	// Err is the cause. For a transport error or a failed read of the body it is a fixed text that
	// keeps only the underlying error's Timeout() and its match of context.DeadlineExceeded or
	// context.Canceled, so errors.Is still matches a context's end and nothing the underlying
	// error quoted reaches it.
	Err error
}

// Error names the endpoint, the status when a response arrived, and the cause. Without an Endpoint,
// as for a refresh the auth Filter ended at its timeout, it names the token request instead.
func (e *TokenEndpointError) Error() string {
	if e.Endpoint == "" {
		if e.StatusCode == 0 {
			return fmt.Sprintf("httpclient: token request: %v", e.Err)
		}

		return fmt.Sprintf("httpclient: token request: status %d: %v", e.StatusCode, e.Err)
	}

	if e.StatusCode == 0 {
		return fmt.Sprintf("httpclient: token endpoint %s: %v", e.Endpoint, e.Err)
	}

	return fmt.Sprintf("httpclient: token endpoint %s: status %d: %v", e.Endpoint, e.StatusCode, e.Err)
}

// Unwrap returns the cause.
func (e *TokenEndpointError) Unwrap() error { return e.Err }
