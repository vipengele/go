// Package github is a client for GitHub's REST and GraphQL APIs, built on
// go.vipengele.org/httpclient. It reads from both, writes to the REST API, and also asks for a web page
// and downloads files.
//
// The client comes as two types: ReadClient has no method that writes, and
// Client has the writes. A request GitHub refuses is returned as a typed error,
// and one refused because the App's installation is suspended matches
// ErrSuspended.
//
// Both types read pull requests with their files, reviews, review comments and review threads; issues
// with their comments, events and links; labels; commit statuses, check runs and workflow runs; an
// account's permission; the signed-in user; and one file's contents. With an installation token, and
// no other credential, both list the repositories of the installation.
//
// Only a Client writes. It updates issues; creates and updates issue comments; submits reviews,
// comments on a file of a pull request, and replies to and deletes review comments; creates, updates
// and deletes labels, and adds them to and removes them from issues and pull requests; sets commit
// statuses; and dispatches workflows. A review and its comments are made together or not at all: one comment GitHub
// cannot place fails the whole review.
//
// A write is sent again after a rate limit, which GitHub answers without doing the work. After a 5xx
// or a lost connection the call returns the error and sends nothing more: the change may have been
// made, so whether to ask again is the caller's to decide. An error in reading the answer to a write
// does not undo it either. With an Installation, a write answered with a 401 can also be sent once
// more, with another installation token, as httpclient.OAuth2 does for any request.
//
// DeleteReviewComment, DeleteLabel and RemoveLabel return an error matching ErrNotFound on a 404.
// Whether something already gone counts as success is the caller's to decide, and GitHub answers 404
// also for what the credential may not see.
//
// No type says whether the viewer wrote something. GitHub's viewer is the person under a person's
// token and the App under an App's, so the same answer would mean a different author for each. An
// Actor gives the author's database id, login and kind, and the caller decides
// whom to trust, comparing ids: GitHub can spell one account's login differently
// between reads.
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
// as many items as its total_count says, or when its pages differ in a field
// that describes the whole list. A list that may be cut at the most entries
// GitHub covers in it is an *IncompleteListError too, whose Limit gives that
// number: the files of a pull request, the check runs of a commit and the
// workflow runs of a commit have such a limit. A list that changes
// between two pages can miss or repeat an item, which only a total_count can
// reveal. A list read page by page, such as ReleasePages, ends where its caller stops.
// A GraphQL answer with partial data is a *GraphQLError.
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
// the token could see. FileContent is never cached, since what its URL answers
// depends on the Accept header. The page of a list that names no next page is
// never cached either, since the list can grow while that page stays the same,
// nor is the page at MaxPages, since the list can shrink to end there while that
// page stays the same. A 304 spares rate limit quota only when the client is
// authenticated.
//
// A rate-limited call waits for the time Retry-After gives when the answer
// carries it, else until X-RateLimit-Reset when no requests remain, else one
// minute, doubled for each further rate limit of the call (ADR-0101).
package github
