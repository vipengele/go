package github

import (
	"errors"

	"go.vipengele.org/github/internal/rest"
)

// A ReadClient reads from GitHub's API and has no method that writes. It is safe for concurrent use.
type ReadClient struct {
	reads
}

// A Client has every read of a ReadClient and the writes. It is safe for concurrent use.
type Client struct {
	reads
	writes
}

// reads holds the methods both client types have.
type reads struct {
	rest *rest.Client
}

// writes holds the methods only a Client has.
type writes struct {
	rest *rest.Client
}

// NewReadClient returns a ReadClient that names itself userAgent, which GitHub requires and
// NewReadClient refuses empty. The empty token builds an anonymous client. Neither the token nor the
// API URL comes from the environment; the proxy does, unless WithHTTPClient sets a Transport.
func NewReadClient(userAgent string, token Token, opts ...Option) (*ReadClient, error) {
	c, err := connect(userAgent, token, opts)
	if err != nil {
		return nil, err
	}

	return &ReadClient{reads: reads{rest: c}}, nil
}

// NewClient returns a Client that names itself userAgent, which GitHub requires and NewClient
// refuses empty, and authenticates with credential, which is not nil. Token("") builds an anonymous
// client. Neither the credential nor the API URL comes from the environment; the proxy does, unless
// WithHTTPClient sets a Transport.
func NewClient(userAgent string, credential Credential, opts ...Option) (*Client, error) {
	c, err := connect(userAgent, credential, opts)
	if err != nil {
		return nil, err
	}

	return &Client{reads: reads{rest: c}, writes: writes{rest: c}}, nil
}

func connect(userAgent string, credential Credential, opts []Option) (*rest.Client, error) {
	if credential == nil {
		return nil, errors.New("github: the credential is nil")
	}

	filter, err := credential.Filter(rest.APIURL(opts...))
	if err != nil {
		return nil, err
	}

	return rest.New(userAgent, filter, opts...)
}
