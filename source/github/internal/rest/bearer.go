package rest

import (
	"fmt"
	"net/http"
	"net/url"

	"go.vipengele.org/httpclient"
)

// Bearer returns the Filter that sends the secret, as a bearer token, to the origin of apiURL. A
// request to any other scheme, host or port is passed on without it.
//
// The Filter sits at OrderAttempt, inside the retry Filter, so secret is called for each attempt and a
// secret that expires is fresh after a wait. It is called from many goroutines at once. Its error fails
// the attempt, which is then not sent, and must not quote the secret. A read is tried again after it.
func Bearer(apiURL string, secret func() (string, error)) (httpclient.Filter, error) {
	origin, err := url.Parse(apiURL)
	if err != nil {
		// The error of url.Parse quotes the URL, which can hold a password.
		return nil, fmt.Errorf("github: %w", &httpclient.ConfigError{Field: "BaseURL", Reason: "does not parse"})
	}

	return httpclient.NewFilter("auth", httpclient.OrderAttempt, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			if !sameOrigin(origin, req.URL) {
				return next.RoundTrip(req)
			}

			value, err := secret()
			if err != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}

				return nil, err
			}

			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer "+value)

			return next.RoundTrip(req)
		})
	}), nil
}
