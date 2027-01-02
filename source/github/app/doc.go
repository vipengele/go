// Package app authenticates as a GitHub App.
//
// An App signs a JWT with its private key for each request it sends as itself,
// such as listing its installations or looking up that of a repository. An
// Installation names one of them, by a repository it is on or by its ID, with
// the repositories and permissions its token is narrowed to. It is the
// credential of a github.Client. It exchanges a JWT for a token when a
// request needs one, and every client built with it shares that token. In the
// last minutes of the token a request is sent with it at once, while the
// exchange for the next one runs beside the request. Installation.Token hands a
// token of its own to a caller that uses it elsewhere.
//
// The package reads no file and no environment variable: where the private key
// is kept, and who can read it there, is the tool's concern. The package
// go.vipengele.org/github never imports this one, so a package's import graph
// proves that it cannot reach the key (ADR-0101).
package app
