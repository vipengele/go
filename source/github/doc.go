// Package github is a client for GitHub's REST and GraphQL APIs, built on
// go.vipengele.org/httpclient. It reads from both, and also asks for a web page and downloads files.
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
// A list or a paged query is read to its end or fails: with a *PageLimitError
// past its page limit, with an *IncompleteListError when a list does not hold
// as many items as its total_count says. A list that changes between two pages
// can miss or repeat an item, which only a total_count can reveal. A list read
// page by page, such as ReleasePages, ends where its caller stops. A GraphQL
// answer with partial data is a *GraphQLError.
//
// The releases of a repository are read from the API with LatestRelease, ReleaseByTag, Releases and
// ReleasePages. LatestReleaseTag reads the tag of the latest one from the redirect of its web page
// instead, without the API or its rate limit quota. It sends no credential, so it names no release of
// a private repository, and any other answer is an *UnexpectedRedirectError.
//
// Download writes a file, such as an Asset, to an io.Writer, capped by DownloadOptions.MaxBytes. It
// sends no credential, follows redirects to any host, refusing one from https to http, and writes no
// log record: the URL GitHub redirects to carries a credential in its query, which no error names.
// Whether the file is the right one is the caller's to check.
//
// Query takes the name of a query and the text after the name. The library
// writes the query keyword and asks for the operation of that name, so a
// mutation in the text never runs.
//
// WithCache takes one cache per credential: an entry is per URL and holds what
// the token could see. A 304 spares rate limit quota only when the client is
// authenticated.
//
// A rate-limited call waits for the time Retry-After gives when the answer
// carries it, else until X-RateLimit-Reset when no requests remain, else one
// minute, doubled for each further rate limit of the call (ADR-0101).
package github
