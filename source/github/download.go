package github

import (
	"context"
	"io"

	"go.vipengele.org/github/internal/rest"
)

// DownloadOptions bounds a download. MaxBytes is the most bytes the file may have and must be positive.
// Timeout bounds the whole download, headers, body, further attempts and the waits between them
// included: zero means five minutes, one below zero is refused, and a deadline of the context that
// comes earlier wins.
type DownloadOptions = rest.DownloadOptions

// Download writes the file at url, such as the DownloadURL of an Asset, to w and returns how many bytes
// it wrote. Only a 200 is a download: any other status is a *StatusError, or a *RateLimitError that
// wraps one, whose Path is url without its query.
//
// Neither the client's credential nor the Jar of a client of WithHTTPClient is used, so an asset of a
// private repository cannot be downloaded; a url with userinfo is refused. Redirects are followed to
// any host, and one from https to http is refused. The Transport of a client of WithHTTPClient sends
// the requests and must add no credential, its CheckRedirect can refuse a redirect, and its Timeout
// bounds each attempt. WithTimeout does not apply.
//
// A file longer than MaxBytes is a *httpclient.ResponseTooLargeError. It is refused before anything is
// written when its Content-Length says so, and otherwise once MaxBytes bytes are written.
//
// A failure before the first byte of the file is sent again as that of any read, and one after it is
// returned. What was written before a failure stays in w, and the error is how the caller knows that it
// is not the whole file. Whether the file is the right one is the caller's to check, against a checksum
// or a signature.
//
// GitHub redirects to a signed URL, whose query is a credential. So a download writes no log record, and
// an error names each URL without its query, fragment and userinfo. The error matches its cause with
// errors.Is, but errors.As finds no cause of a failed request or read of the body, only the redirect and size
// errors of httpclient and the refusal of the timeout. An error of w is returned wrapped, as it is.
func (r reads) Download(ctx context.Context, url string, w io.Writer, opts DownloadOptions) (int64, error) {
	return r.rest.Download(ctx, url, w, opts)
}
