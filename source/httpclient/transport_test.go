package httpclient_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"go.vipengele.org/httpclient"
)

// The assignments compile only while an http.RoundTripper is a Transport with no adapter, and an
// Engine and a TransportFunc are both a Transport and an http.RoundTripper.
func TestTransportAndRoundTripperAreInterchangeable(t *testing.T) {
	t.Parallel()

	// The assignment shows type compatibility only: an Engine is a whole client exchange that
	// follows redirects itself, not a single-hop RoundTripper.
	var roundTripper http.RoundTripper = httpclient.NewEngine(httpclient.RedirectPolicy{})

	var transport httpclient.Transport = roundTripper

	_ = transport

	var fromFunc http.RoundTripper = httpclient.TransportFunc(nil)

	_ = fromFunc
}

func TestTransportFuncCallsTheFunction(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}

	var got *http.Request

	transport := httpclient.TransportFunc(func(r *http.Request) (*http.Response, error) {
		got = r

		return &http.Response{
			StatusCode: http.StatusTeapot,
			Body:       io.NopCloser(strings.NewReader("body")),
			Request:    r,
		}, nil
	})

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	if got != req {
		t.Error("the function did not receive the request")
	}

	if resp.StatusCode != http.StatusTeapot {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusTeapot)
	}
}

func TestTransportFuncReturnsTheError(t *testing.T) {
	t.Parallel()

	want := errors.New("refused")

	transport := httpclient.TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, want
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := transport.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the error")
	}

	if !errors.Is(err, want) {
		t.Errorf("err = %v, want %v", err, want)
	}
}
