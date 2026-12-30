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
// The provider has to accept that address with any port, as RFC 8252 asks. The browser
// gets there through a link to the listener, which works once and redirects to the provider. Whoever
// uses the link first can complete the sign-in with an account of their own, so it is kept from the other
// accounts of the machine: SignIn writes it into an HTML page with mode 0600, in a new directory
// with mode 0700, and removes both when it returns. That directory is under os.TempDir, which a browser
// confined to a sandbox may not be able to read; WithPageDir is the remedy, naming a directory that
// browser can read, such as a non-hidden one in the home directory. The function that opens the browser is given the file
// URL of that page, because a program passes it on as a process argument, which other accounts can read.
// On Windows the permissions are those the parent directory hands down, and the temporary directory is
// the user's own by default, so a directory given to WithPageDir there must not be readable by other
// accounts. A second use of the link during the sign-in fails it.
//
// The listener answers one callback carrying the state of this sign-in. It refuses every other request
// and goes on waiting, so a web page or a program without the state can neither end the sign-in nor
// slip in a code of its own. A provider that reports an error without the state is refused like them, and the sign-in
// then lasts until its context ends. A program that obtains the code cannot redeem it, since the PKCE
// verifier never leaves the process except to the token endpoint.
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
// endpoint or a callback sent. The package writes no log record and starts no process. The one
// file it writes is the page of a sign-in, which holds the link and no other secret.
package oauth
