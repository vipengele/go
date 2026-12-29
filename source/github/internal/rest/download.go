package rest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

const defaultDownloadTimeout = 5 * time.Minute

// DownloadOptions bounds a download.
type DownloadOptions struct {
	// MaxBytes is the most bytes the file may have. It must be positive.
	MaxBytes int64
	// Timeout bounds the whole download: every attempt, the waits between them and the reading of the
	// body. Zero means five minutes. A deadline of the context that comes earlier wins.
	Timeout time.Duration
}

// newDownloads returns the client of the downloads. Its chain holds no credential and no cache, and it
// logs nothing: the URL GitHub redirects a download to carries a credential in its query.
func (c *Client) newDownloads(userAgent string, client *http.Client) (*httpclient.Client, error) {
	retry, err := c.retryFilter(c.classifyDownload)
	if err != nil {
		return nil, err
	}

	return httpclient.New(
		httpclient.WithHeader("User-Agent", userAgent),
		// net/http asks for gzip by itself and then hides the Content-Length, which the cap is held
		// against.
		httpclient.WithHeader("Accept-Encoding", "identity"),
		httpclient.WithEngine(newDownloadEngine(client)),
		httpclient.WithFilter(retry),
		httpclient.WithLogger(logging.Discard()),
	)
}

// newDownloadEngine returns the Transport of the downloads, which follows redirects as
// checkDownloadRedirect decides. It sends through a copy of client, when that is not nil, without its
// Jar: a cookie is a credential.
func newDownloadEngine(client *http.Client) httpclient.Transport {
	if client == nil {
		return httpclient.NewEngineWithRedirects(checkDownloadRedirect(nil))
	}

	own := *client
	own.CheckRedirect = checkDownloadRedirect(client.CheckRedirect)
	own.Jar = nil

	return httpclient.NewClientEngine(&own)
}

// checkDownloadRedirect returns the CheckRedirect of the downloads. A redirect to another host is
// followed and one from https to http is refused. What is left goes to next, a caller's own rule, when
// it is not nil.
func checkDownloadRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if err := (httpclient.RedirectPolicy{AllowOtherHosts: true}).CheckRedirect(req, via); err != nil {
			return err
		}

		// The policy keeps the Referer within one authority, and it holds the query of the hop before.
		req.Header.Del("Referer")
		// net/http sends userinfo as an Authorization header.
		req.URL.User = nil

		return askCaller(next, req, via)
	}
}

// Download writes the file at rawURL, an absolute URL on any host, to w and returns how many bytes it
// wrote. The request carries no credential. A failure before the first byte of the body is sent again
// as Read sends a request again, and one after it is returned.
//
// No error it returns holds the query, fragment or userinfo of a URL, in its text or in its chain.
func (c *Client) Download(ctx context.Context, rawURL string, w io.Writer, opts DownloadOptions) (int64, error) {
	if opts.MaxBytes <= 0 {
		return 0, fmt.Errorf("github: the download cap of %d bytes is not positive", opts.MaxBytes)
	}

	if opts.Timeout == 0 {
		opts.Timeout = defaultDownloadTimeout
	}

	timeout, err := resilience.NewTimeout("github", opts.Timeout, resilience.WithClock(c.clock))
	if err != nil {
		return 0, fmt.Errorf("github: %w", err)
	}

	// The error of url.Parse quotes the URL.
	u, err := url.Parse(rawURL)

	switch {
	case err != nil:
		return 0, errors.New("github: the download URL is not valid")
	case u.User != nil:
		return 0, errors.New("github: the download URL holds userinfo, and a download sends no credential")
	case u.Scheme == "" || u.Host == "":
		return 0, errors.New("github: the download URL is not absolute")
	}

	call := &call{method: http.MethodGet, path: bareURL(u), reads: true}

	ctx, done := timeout.(resilience.Deadliner).Deadline(context.WithValue(ctx, callKey{}, call))

	n, ofWriter, err := c.download(ctx, call, rawURL, w, opts.MaxBytes)
	// The refusal of the deadline does not stand in for an error of w.
	if refusal := done(err); err != nil && refusal != nil && !ofWriter {
		err = call.failed(refusal)
	}

	return n, err
}

// download makes the request and copies the body to w. It reports whether its error is one of w.
func (c *Client) download(ctx context.Context, call *call, rawURL string, w io.Writer, maxBytes int64) (int64, bool, error) {
	resp, err := c.downloads.Get(rawURL).MaxResponseBytes(maxBytes).Response(ctx)

	// The Content-Length of an answer that is not a 200 is no reason to refuse it: its status is.
	var tooLarge *httpclient.ResponseTooLargeError
	if call.err != nil && (err == nil || errors.As(err, &tooLarge)) {
		if err == nil {
			_ = resp.Body.Close()
		}

		return 0, false, call.err
	}

	if err != nil {
		return 0, false, call.failed(withoutQueries(err))
	}

	defer func() { _ = resp.Body.Close() }()

	body := &failingReader{r: resp.Body}

	n, err := io.Copy(w, body)
	if body.err != nil {
		return n, false, call.failed(bodyError(body.err))
	}

	if err != nil {
		return n, true, call.failed(err)
	}

	return n, false, nil
}

// classifyDownload settles what an attempt of a download comes to, as decideDownload does.
func (c *Client) classifyDownload(o httpclient.RetryOutcome) (httpclient.RetryDecision, bool) {
	return c.decideDownload(o, o.Request.Context().Value(callKey{}).(*call)), true
}

// decideDownload reads one byte of the body of a 200, so that a body lost before it counts as a lost
// connection. It reads no other body: an answer of the host of an asset can quote the signed URL.
func (c *Client) decideDownload(o httpclient.RetryOutcome, call *call) httpclient.RetryDecision {
	if o.Err != nil {
		var refused *redirectRefusedError
		if errors.As(o.Err, &refused) {
			return httpclient.DoNotRetry()
		}

		return call.retryRead()
	}

	if o.Response.StatusCode != http.StatusOK {
		status := newStatusError(call.method, call.path, o.Response.StatusCode, nil)

		return c.refused(call, status, o.Response.Header, c.clock.Now())
	}

	call.err = nil

	if _, err := o.Body(1); err != nil {
		call.err = call.failed(bodyError(err))

		return call.retryRead()
	}

	return httpclient.DoNotRetry()
}

// A failingReader keeps the error that ended the reading of r, io.EOF aside, which tells it from an
// error of the writer it is copied to.
type failingReader struct {
	r   io.Reader
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		f.err = err
	}

	return n, err
}

// bareURL returns u without its userinfo, query and fragment.
func bareURL(u *url.URL) string {
	bare := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}

	return bare.String()
}

// bareLocation returns the URL raw as bareURL does, or nothing when it does not parse.
func bareLocation(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}

	return bareURL(u)
}

// A downloadError stands in for an error whose text or chain can hold a signed URL. It matches with
// errors.Is what that error matches, and unwraps to nothing, so that errors.As finds no *url.Error. The
// error is reached through a function, which no formatting verb or reflecting logger looks into.
type downloadError struct {
	text string
	is   func(target error) bool
}

func (e *downloadError) Error() string { return e.text }

func (e *downloadError) Is(target error) bool { return e.is(target) }

func newDownloadError(text string, err error) *downloadError {
	return &downloadError{text: text, is: func(target error) bool { return errors.Is(err, target) }}
}

// withoutQueries returns the error to report for err, the failure of a request, with no query, fragment
// or userinfo of a URL in it. The refusal of a redirect and of a size keep their types.
func withoutQueries(err error) error {
	var (
		tooLarge *httpclient.ResponseTooLargeError
		scheme   *httpclient.RedirectSchemeError
		host     *httpclient.RedirectHostError
		limit    *httpclient.RedirectLimitError
	)

	switch {
	case errors.As(err, &tooLarge):
		return tooLarge
	case errors.As(err, &scheme):
		return &httpclient.RedirectSchemeError{From: scheme.From, To: scheme.To, Location: bareLocation(scheme.Location)}
	case errors.As(err, &host):
		return &httpclient.RedirectHostError{From: host.From, To: host.To, Location: bareLocation(host.Location)}
	case errors.As(err, &limit):
		return &httpclient.RedirectLimitError{Limit: limit.Limit, Location: bareLocation(limit.Location)}
	}

	// The text of any other error can quote a Location whole, as that of one that does not parse does,
	// so only that of a cause known not to is kept.
	var refused *redirectRefusedError
	if errors.As(err, &refused) {
		// A query or a fragment starts at the first of these characters, and the text after it is given up.
		text := refused.Error()
		if i := strings.IndexAny(text, "?#"); i >= 0 {
			text = text[:i]
		}

		return newDownloadError(text, err)
	}

	if text := unquotingCause(err); text != "" {
		return newDownloadError(text, err)
	}

	return newDownloadError("the request failed; its cause is withheld because its text can quote a signed URL", err)
}

// unquotingCause returns a text for the cause of err that quotes nothing of a Location, or nothing when
// no such text is known for the cause.
func unquotingCause(err error) string {
	var network *net.OpError
	if errors.As(err, &network) {
		return network.Error()
	}

	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		return certificate.Error()
	}

	for _, known := range []error{io.ErrUnexpectedEOF, io.EOF, context.DeadlineExceeded, context.Canceled, http.ErrSchemeMismatch} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}

	// A *url.Error is a net.Error and its text quotes the URL, so the text of a timeout is not used.
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return "the request timed out"
	}

	return ""
}

// bodyError returns the error to report for err, the failure of a read of a body. The text of such an
// error can quote what the server sent, so only that of an error known not to is kept.
func bodyError(err error) error {
	var tooLarge *httpclient.ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return tooLarge
	}

	if text := unquotingCause(err); text != "" {
		return newDownloadError("read the body: "+text, err)
	}

	return newDownloadError("the body could not be read", err)
}
