// Package github is a client for GitHub's REST API, built on
// go.vipengele.org/httpclient.
//
// The client comes as two types: ReadClient has no method that writes, and
// Client has the writes. A request GitHub refuses is returned as a typed error.
//
// A rate-limited call waits for the time Retry-After gives when the answer
// carries it, else until X-RateLimit-Reset when no requests remain, else one
// minute, doubled for each further rate limit of the call (ADR-0101). A time already past counts as
// none given.
package github
