package rest

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

func download(t *testing.T, c *Client, rawURL string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	n, err := c.Download(t.Context(), rawURL, &out, DownloadOptions{MaxBytes: 1000})
	if n != int64(out.Len()) {
		t.Errorf("Download() = %d with %d bytes written", n, out.Len())
	}

	return out.String(), err
}

func TestADownloadIsSentAgainOnlyBeforeTheFirstByte(t *testing.T) {
	// loseBodyAfter sends the headers of a 200 and start, and then closes the connection.
	loseBodyAfter := func(start string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, start)
			_ = http.NewResponseController(w).Flush()

			panic(http.ErrAbortHandler)
		}
	}

	tests := map[string]struct {
		first http.HandlerFunc
		want  string
		sends int
		waits []time.Duration
	}{
		"a lost connection":         {loseConnection, "file", 2, []time.Duration{initialBackoff}},
		"a 503":                     {answer(503, ""), "file", 2, []time.Duration{initialBackoff}},
		"a 503 with a Retry-After":  {answer(503, "", "Retry-After", "3"), "file", 2, []time.Duration{3 * time.Second}},
		"a rate limit":              {answer(429, "", "Retry-After", "7"), "file", 2, []time.Duration{7 * time.Second}},
		"a body lost at its start":  {loseBodyAfter(""), "file", 2, []time.Duration{initialBackoff}},
		"a body lost after a byte":  {loseBodyAfter("{"), "{", 1, nil},
		"a 404":                     {answer(404, ""), "", 1, nil},
		"a 204":                     {answer(204, ""), "", 1, nil},
		"a 206":                     {answer(206, "part"), "", 1, nil},
		"a 302 with no Location":    {answer(302, ""), "", 1, nil},
		"a 206 longer than the cap": {answer(206, strings.Repeat("x", 1001)), "", 1, nil},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, clk := newServer(t, tt.first, answer(200, "file")), newSleepClock()

			got, err := download(t, newClient(t, "http://127.0.0.1:1", WithClock(clk)), s.URL+"/f")
			if got != tt.want || (err == nil) != (got == "file") || len(s.received()) != tt.sends {
				t.Errorf("Download() = %q, %v after %d requests, want %q after %d", got, err, len(s.received()), tt.want, tt.sends)
			}

			var status *StatusError
			if tt.want == "" && !errors.As(err, &status) {
				t.Errorf("error = %v, want a *StatusError", err)
			}

			if fmt.Sprint(clk.slept()) != fmt.Sprint(tt.waits) {
				t.Errorf("waits = %v, want %v", clk.slept(), tt.waits)
			}
		})
	}
}

func TestADownloadRefusalIsThatOfAnAnonymousRequest(t *testing.T) {
	s := newServer(t, answer(401, ""), answer(429, "", "Retry-After", "600"))
	c := newClient(t, s.URL)

	var rejected *TokenRejectedError
	if _, err := download(t, c, s.URL); err == nil || errors.As(err, &rejected) {
		t.Errorf("error = %v, want a *StatusError alone", err)
	}

	var limit *RateLimitError
	if _, err := download(t, c, s.URL); !errors.As(err, &limit) || limit.Authenticated {
		t.Errorf("error = %+v, want an anonymous *RateLimitError", err)
	}
}

// Every failure of a request that quotes a URL is reported without its query and userinfo, whichever
// way the error is written, and still matches its cause.
func TestTheErrorOfARequestQuotesNoSecretOfAURL(t *testing.T) {
	const signed = "https://ghp_user:ghp_pass@assets.example/f?sig=ghp_query#ghp_fragment"

	cause := errors.New("cause")

	for name, err := range map[string]error{
		"a url.Error":         &url.Error{Op: "Get", URL: signed, Err: cause},
		"a nested url.Error":  &url.Error{Op: "Get", URL: signed, Err: fmt.Errorf("x: %w", &url.Error{Op: "Get", URL: signed, Err: cause})},
		"a cause quoting one": &url.Error{Op: "Get", URL: signed, Err: fmt.Errorf("bad Location %q: %w", signed, cause)},
		"an error around one": fmt.Errorf("proxy %s: %w", signed, cause),
		"a refused scheme":    &url.Error{Op: "Get", URL: signed, Err: &httpclient.RedirectSchemeError{Location: signed}},
		"a refused host":      &url.Error{Op: "Get", URL: signed, Err: &httpclient.RedirectHostError{Location: signed}},
		"the redirect limit":  &url.Error{Op: "Get", URL: signed, Err: &httpclient.RedirectLimitError{Location: signed}},
	} {
		got := withoutQueries(err)

		if text := fmt.Sprintf("%v %+v %#v", got, got, got); strings.Contains(text, "ghp_") {
			t.Errorf("%s: %s", name, text)
		}

		var sent *url.Error
		if errors.As(got, &sent) {
			t.Errorf("%s: the chain holds %v", name, sent)
		}

		if errors.Is(got, cause) != errors.Is(err, cause) {
			t.Errorf("%s: errors.Is() = %t", name, errors.Is(got, cause))
		}
	}
}

func TestALocationThatDoesNotParseIsLeftOutOfARefusedRedirect(t *testing.T) {
	err := withoutQueries(&httpclient.RedirectSchemeError{From: "https", To: "http", Location: "http://a.example/%zz?sig=ghp_query"})

	var scheme *httpclient.RedirectSchemeError
	if !errors.As(err, &scheme) || *scheme != (httpclient.RedirectSchemeError{From: "https", To: "http"}) {
		t.Errorf("withoutQueries() = %#v, want a *RedirectSchemeError with no Location", err)
	}
}

// timeoutError is a net.Error that reports a timeout.
type timeoutError struct{}

func (timeoutError) Error() string   { return "handshake of https://a.example/f?sig=ghp_query timed out" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestADownloadOfARelativeURLIsRefusedWithoutQuotingIt(t *testing.T) {
	c := newClient(t, "http://127.0.0.1:1")

	for _, rawURL := range []string{"/f?sig=ghp_query", "assets.example/f?sig=ghp_query", "https:///f?sig=ghp_query"} {
		if _, err := download(t, c, rawURL); err == nil || err.Error() != "github: the download URL is not absolute" {
			t.Errorf("Download(%q) error = %v", rawURL, err)
		}
	}
}

func TestTheErrorOfARequestKeepsTheTextOfAKnownCause(t *testing.T) {
	refusal := errors.New("not this one")

	for name, tt := range map[string]struct {
		cause error
		want  string
	}{
		"a network error":                 {&net.OpError{Op: "dial", Net: "tcp", Err: refusal}, "dial tcp: not this one"},
		"a certificate":                   {&tls.CertificateVerificationError{Err: refusal}, "tls: failed to verify certificate: not this one"},
		"a closed stream":                 {io.EOF, "EOF"},
		"a cancellation":                  {context.Canceled, "context canceled"},
		"a caller refusal":                {&redirectRefusedError{err: fmt.Errorf("https://a.example/f?sig=ghp_query: %w", refusal)}, "https://a.example/f"},
		"a refusal that is a query alone": {&redirectRefusedError{err: fmt.Errorf("?sig=ghp_query: %w", refusal)}, ""},
		"a plain answer":                  {http.ErrSchemeMismatch, "http: server gave HTTP response to HTTPS client"},
		"a timeout":                       {&url.Error{Op: "Get", URL: "https://a.example/f?sig=ghp_query", Err: timeoutError{}}, "the request timed out"},
		"an unknown cause":                {refusal, "the request failed; its cause is withheld because its text can quote a signed URL"},
	} {
		got := withoutQueries(&url.Error{Op: "Get", URL: "https://a.example", Err: tt.cause})
		if got.Error() != tt.want || !errors.Is(got, tt.cause) {
			t.Errorf("%s: withoutQueries() = %v, want %q", name, got, tt.want)
		}
	}
}

// A wait that outlasts the Timeout of a download ends it with the refusal of the Timeout.
func TestADownloadPastItsTimeoutReportsTheRefusal(t *testing.T) {
	s := newServer(t, answer(503, "", "Retry-After", "3"), answer(200, "file"))
	c := newClient(t, "http://127.0.0.1:1", WithClock(newSleepClock()))

	_, err := c.Download(t.Context(), s.URL, io.Discard, DownloadOptions{MaxBytes: 1000, Timeout: time.Second})

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout {
		t.Errorf("Download() error = %v, want the refusal of the timeout", err)
	}
}

// A read error that wraps io.EOF ends the copy as a failure of the body, not as one of the writer.
func TestABodyErrorThatWrapsEOFQuotesNoSecret(t *testing.T) {
	c := newClient(t, "http://127.0.0.1:1", WithHTTPClient(&http.Client{
		Transport: eofQuotingTransport{},
	}))

	got, err := download(t, c, "http://assets.example/f")
	if got != "{" || !errors.Is(err, io.EOF) {
		t.Fatalf("Download() = %q, %v, want one byte and an error matching io.EOF", got, err)
	}

	if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(text, "SECRET") {
		t.Errorf("the error holds the secret: %s", text)
	}

	if want := "read the body: EOF"; !strings.HasSuffix(err.Error(), want) {
		t.Errorf("error = %q, want the suffix %q", err, want)
	}
}

// eofQuotingTransport answers 200 with a body of one byte, whose next read fails with an error that
// quotes a signed URL and wraps io.EOF.
type eofQuotingTransport struct{}

func (eofQuotingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	failure := fmt.Errorf("reading %s?sig=SECRET: %w", r.URL, io.EOF)
	body := io.MultiReader(strings.NewReader("{"), iotest.ErrReader(failure))

	return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Header: http.Header{}, Body: io.NopCloser(body), Request: r}, nil
}

func TestTheErrorOfABodyQuotesNothingTheServerSent(t *testing.T) {
	for cause, want := range map[error]string{
		nil:                      "the body could not be read",
		io.ErrUnexpectedEOF:      "read the body: unexpected EOF",
		context.DeadlineExceeded: "read the body: context deadline exceeded",
		context.Canceled:         "read the body: context canceled",
	} {
		err := errors.Join(errors.New("malformed MIME header: ghp_query"), cause)

		got := bodyError(err)
		if got.Error() != want || cause != nil && !errors.Is(got, cause) {
			t.Errorf("bodyError(%v) = %v, want %q", err, got, want)
		}
	}
}
