// Package httpclient is an HTTP client that sends each request through a chain of Filters to an
// Engine.
//
// A Transport takes one request and returns one response: RoundTrip(*http.Request)
// (*http.Response, error). An Engine is the innermost Transport, which owns the connections and
// speaks the wire protocol. A Filter is a Transport that holds another Transport and adds behaviour
// to each request and response. An http.RoundTripper is already a Transport, with no adapter.
package httpclient
