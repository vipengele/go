// Package github is a client for GitHub's REST API, built on
// go.vipengele.org/httpclient.
//
// The client comes as two types: ReadClient has no method that writes, and
// Client has the writes. A request GitHub refuses is returned as a typed error.
//
// A client authenticates with a Token or with an app Installation. Either
// credential is sent to the origin of the API URL, its scheme, host and port,
// and to no other. With a credential, an http API URL is refused unless its host
// is localhost or a loopback IP address. A rejected credential is a
// *TokenRejectedError, and the call is never sent again without one. App
// authentication, which holds a private key, is the package
// go.vipengele.org/github/app, which this package never imports.
//
// A rate-limited call waits for the time Retry-After gives when the answer
// carries it, else until X-RateLimit-Reset when no requests remain, else one
// minute, doubled for each further rate limit of the call (ADR-0101).
package github
