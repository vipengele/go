// Package oauth signs a person in to a native app, such as a command-line tool, through their browser:
// the OAuth 2.0 authorization code grant with PKCE on a loopback port (RFC 8252, RFC 7636).
//
// New returns a Client for one provider. SignIn opens the browser and returns the Tokens, Refresh
// obtains new ones from a refresh token and Revoke ends a token. TokenSource returns an
// httpclient.TokenSource over a refresh token, for the Filter of httpclient.OAuth2. The package knows
// no provider: what one needs beyond the standard goes in Config.AuthParams. Google, for example,
// issues a refresh token only with access_type=offline and prompt=consent.
//
// # The sign-in
//
// SignIn listens on a free port of 127.0.0.1, and the redirect URI is http://127.0.0.1:<port>/callback.
// The provider has to accept that address with any port, as RFC 8252 asks. The function that opens the
// browser is given the provider's authorization URL.
//
// That URL holds the state and the PKCE challenge, and it becomes a process argument when the function
// passes it to a command. On a machine shared with other accounts, one that reads it there and reaches
// the callback first can sign the person in to an account of its own, or end the sign-in. Calling an API of
// the operating system instead of a command keeps the URL out of the process list only where the system
// hands it to the browser without a command line, as macOS does. On Linux the desktop can itself start the
// browser with the URL as an argument, so calling an API does not avoid the exposure there.
//
// The URL also carries every value of Config.AuthParams and any query of Config.AuthorizationURL, which
// those accounts can then read. Neither may hold anything private, such as an email address in
// login_hint or a token in id_token_hint.
//
// The listener answers one callback carrying the state of this sign-in. It refuses every other request
// and goes on waiting, so a web page or a program without the state can neither end the sign-in nor
// slip in a code of its own. A provider that reports an error without the state is refused like them,
// and the sign-in then lasts until its context ends. A program that obtains the person's code cannot
// redeem it, since the PKCE verifier never leaves the process except to the token endpoint.
//
// # ID tokens are not verified
//
// The package checks no signature, issuer, audience or any other claim of an ID token. It reads the
// expiry, to know when to renew. The server that receives the ID token verifies it; a program must not
// decide anything on the claims of one it got here without verifying it first.
//
// # Errors
//
// A request the provider refused, such as a revoked refresh token, is a *httpclient.TokenRefusedError,
// and its Code invalid_grant says that the person has to sign in again. An endpoint that could not be
// reached, or gave an unusable answer, is a *httpclient.TokenEndpointError. An authorization that the
// person or the provider denied is an *AuthorizationError.
//
// # Secrets
//
// No error holds a token, a code, a verifier, a state or the client secret, and none quotes what an
// endpoint or a callback sent. The error of the function that opens the browser is wrapped as it is, so
// that function must not quote the URL in it. The package writes no log record and no file, and starts
// no process.
package oauth
