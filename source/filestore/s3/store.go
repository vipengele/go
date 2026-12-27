package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/s3/internal/sigv4"
	"go.vipengele.org/httpclient"
)

// maxErrorBytes is how much of an error response is read for its error code.
const maxErrorBytes = 64 << 10

// An Option adjusts a Store that New builds.
type Option func(*options)

type options struct {
	creds sigv4.Credentials
	clock clock.Clock
}

// WithCredentials sets the credentials every request is signed with, for the life of the Store.
// sessionToken is empty unless the credentials are temporary ones. New fails without an access key
// ID and a secret.
func WithCredentials(accessKeyID, secret, sessionToken string) Option {
	return func(o *options) {
		o.creds = sigv4.Credentials{AccessKeyID: accessKeyID, SecretAccessKey: secret, SessionToken: sessionToken}
	}
}

// WithClock sets the clock that gives each request its signing time. The default is
// clock.System().
func WithClock(c clock.Clock) Option {
	return func(o *options) { o.clock = c }
}

// Store reads the objects of one bucket as files: a name is an object key and a version is its
// ETag. It is safe for concurrent use.
//
// The credentials are held by the signing Filter's closure and by no field, so formatting a Store
// cannot print them.
type Store struct {
	client *httpclient.Client
	// bucket is the URL of the bucket, its path without a trailing slash.
	bucket url.URL
}

var _ filestore.Store = (*Store)(nil)

// New returns a Store over the bucket cfg names, sending through client with its Filters, among
// them any retry policy, and its response size cap. The requests are idempotent GETs, each attempt
// signed anew; the Store retries nothing itself. A client with a base URL reaches only that URL's
// scheme and authority, so it serves a Store whose requests go there.
//
// Temporary credentials put their session token in X-Amz-Security-Token on every request. An
// httpclient.RedirectPolicy, which httpclient's default Engine applies, drops it from a redirect to
// another authority. A client over a caller's own *http.Client needs that client's CheckRedirect
// set to a RedirectPolicy's CheckRedirect method, and a client whose Engine comes from
// httpclient.NewEngineWithRedirects needs its rule to end by calling RedirectPolicy.CheckRedirect:
// net/http alone forwards the token to another host.
//
// It fails when cfg is invalid, when the credentials are missing, and when a Filter of client at
// httpclient.OrderAttempt does not share its order.
func New(client *httpclient.Client, cfg Config, opts ...Option) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	o := options{clock: clock.System()}
	for _, opt := range opts {
		opt(&o)
	}
	if o.creds.AccessKeyID == "" || o.creds.SecretAccessKey == "" {
		return nil, errors.New("filestore/s3: the access key ID or the secret is missing")
	}

	signed, err := client.With(httpclient.WithFilter(signingFilter(o.creds, cfg.Region, o.clock)))
	if err != nil {
		return nil, fmt.Errorf("filestore/s3: %w", err)
	}

	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, errors.New("filestore/s3: endpoint is not a URL")
	}
	bucket := url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host, Path: strings.TrimRight(endpoint.Path, "/")}
	if cfg.PathStyle {
		bucket.Path += "/" + cfg.Bucket
	} else {
		bucket.Host = cfg.Bucket + "." + bucket.Host
	}

	return &Store{client: signed, bucket: bucket}, nil
}

// signingFilter signs a clone of each attempt, since Sign changes the URL and the headers in place
// and a retrying Filter above sends the original again. It sits at OrderAttempt, inside the retry
// Filter, so each attempt carries its own signing time.
func signingFilter(creds sigv4.Credentials, region string, c clock.Clock) httpclient.Filter {
	return httpclient.NewFilter("filestore-s3-sigv4", httpclient.OrderAttempt, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			signed := req.Clone(req.Context())
			// Every request of a Store is a GET without a body.
			if err := sigv4.Sign(signed, creds, region, sigv4.EmptyPayloadHash, c.Now()); err != nil {
				return nil, err
			}
			return next.RoundTrip(signed)
		})
	}, httpclient.AllowSharedOrder())
}

// Read implements filestore.Store. A non-empty ifVersion is sent as If-None-Match. The content is
// the object's stored bytes, whatever its Content-Encoding, and an object larger than the client's
// response cap fails with an *httpclient.ResponseTooLargeError. A bucket that does not exist is an
// error other than filestore.ErrNotFound.
func (s *Store) Read(ctx context.Context, name, ifVersion string) (filestore.File, error) {
	// The URL of an empty key is the bucket's own, whose answer is a listing.
	if name == "" {
		return filestore.File{}, filestore.ErrNotFound
	}
	u := s.bucket
	u.Path += "/" + name
	// Without an Accept-Encoding of its own net/http asks for gzip and decompresses the answer.
	req := s.get(u).Header("Accept-Encoding", "identity")
	if ifVersion != "" {
		req = req.Header("If-None-Match", ifVersion)
	}

	resp, err := req.Response(ctx)
	if err != nil {
		return filestore.File{}, fmt.Errorf("filestore/s3: read %q: %w", name, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusOK:
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			return filestore.File{}, fmt.Errorf("filestore/s3: read %q: %w", name, err)
		}
		return filestore.File{Name: name, Content: content, Version: resp.Header.Get("ETag")}, nil
	case resp.StatusCode == http.StatusNotModified && ifVersion != "":
		return filestore.File{}, filestore.ErrNotModified
	}

	code := errorCode(resp.Body)
	// A missing bucket is a misconfiguration, not a missing file.
	if resp.StatusCode == http.StatusNotFound && code != "NoSuchBucket" {
		return filestore.File{}, filestore.ErrNotFound
	}
	return filestore.File{}, fmt.Errorf("filestore/s3: read %q: status %d %s", name, resp.StatusCode, code)
}

// get returns the GET of u, marked idempotent so that the client's retry policy applies.
func (s *Store) get(u url.URL) *httpclient.Request {
	return s.client.Get(u.String()).Attr(func(a *httpclient.Attributes) {
		httpclient.Idempotent().Set(a, true)
	})
}

// errorCode returns the Code of an S3 error response, empty when the body holds none. The rest of
// the body is left out of errors: a signature refusal quotes the access key ID and the request.
func errorCode(body io.Reader) string {
	var e struct {
		Code string `xml:"Code"`
	}
	if err := xml.NewDecoder(io.LimitReader(body, maxErrorBytes)).Decode(&e); err != nil {
		return ""
	}
	return e.Code
}
