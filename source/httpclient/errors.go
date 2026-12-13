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
