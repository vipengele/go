// Package app authenticates as a GitHub App.
//
// An App signs a JWT with its private key for each request it sends as itself,
// and an Installation names the repository whose installation it acts on, with
// the repositories and permissions its token is narrowed to. An Installation is
// the credential of a github.Client. It exchanges a JWT for a token when a
// request needs one, and every client built with it shares that token. In the
// last minutes of the token a request is sent with it at once, while the
// exchange for the next one runs beside the request.
//
// The package reads no file and no environment variable: where the private key
// is kept, and who can read it there, is the tool's concern. The package
// go.vipengele.org/github never imports this one, so a package's import graph
// proves that it cannot reach the key (ADR-0101).
package app
