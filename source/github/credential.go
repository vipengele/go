package github

import (
	"errors"
	"fmt"

	"go.vipengele.org/httpclient"
)

// A Credential authenticates the requests of a client.
type Credential interface {
	// Filter returns the Filter that authenticates each request to the API at apiURL, which has no
	// trailing slash. The Filter sends the credential to the origin of apiURL and to no other. A nil
	// Filter sends requests without credentials. An error says why the Credential cannot serve
	// apiURL, and the constructor of the client returns it.
	Filter(apiURL string) (httpclient.Filter, error)
}

// A Token is a GitHub access token. The empty Token is anonymous. A non-empty Token is refused by
// the constructors, since no origin check keeps it on the API origin.
//
// Formatting or marshalling a Token, alone or in an exported field, writes a placeholder in its place.
// The token itself is written where the standard library does not call the methods of a value: a
// Token in an unexported field of a struct that is formatted or logged, one formatted with %p, and one
// that is a key of a map encoded as JSON.
type Token string

// Filter returns a nil Filter for the empty Token and an error for any other.
func (t Token) Filter(string) (httpclient.Filter, error) {
	if t != "" {
		return nil, errors.New("github: a non-empty token is refused: no origin check keeps it on the API origin")
	}

	return nil, nil
}

const redacted = "[REDACTED:credential]"

// Format writes a placeholder under every verb fmt passes to it, which is each but %p and %T.
func (Token) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(redacted))
}

// MarshalText returns a placeholder, which JSON and the handlers of log/slog write.
func (Token) MarshalText() ([]byte, error) {
	return []byte(redacted), nil
}
