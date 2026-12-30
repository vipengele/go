// Package keychain stores small secrets in the macOS Keychain, through /usr/bin/security.
//
// New returns a Store. Set stores a secret under a service and an account and replaces the one that
// is there, Get reads it and Delete removes it. Get and Delete of a secret that is not there fail
// with an error that wraps ErrNotFound.
//
// # Who can read a stored secret
//
// Any program the user runs can read a stored secret, with no prompt. The Keychain trusts the program
// that created an item, which here is /usr/bin/security and not the application, and every program can
// run /usr/bin/security. That is also why an application without an Apple team still reads its
// secrets after an update: the Keychain would take the new binary for another program. The Keychain
// keeps the secret encrypted on disk and away from other accounts.
//
// # Where a secret appears
//
// A secret goes to security on standard input, never as an argument, which other accounts could see
// in the list of processes. It is stored as base64 behind a short prefix, so none of its bytes is read
// as part of a command, and any string can be stored. Get refuses an item without that prefix, which
// another program wrote. The package logs nothing. Its errors name the service and the exit status of
// security, never the secret, the account or anything security printed.
//
// Get and Delete pass the service and the account to security as process arguments, which other
// accounts can see. Neither may hold anything private, such as an email address: use an opaque name.
//
// # Limits
//
// security reads a command into a buffer of 4096 bytes and runs the rest of a longer line as another
// command. MaxValueLen, MaxNameLen and MaxFileLen keep the longest command well under that. A service,
// an account and the path of a keychain file hold no control character, double quote or backslash, so
// they cannot end the quotes they are written in.
//
// # The keychain
//
// Without WithFile, security uses the user's own keychains: Get, Delete and the replacing of a secret
// take the first match in the search list, and a new secret goes to the default keychain. When a
// keychain is locked, macOS may ask the user for its password and the call waits for the answer, so
// give it a context with a deadline where nobody can answer. security reports a keychain file that
// does not exist as a missing item.
//
// # Platforms
//
// On a system other than macOS, Set, Get and Delete fail with an error that wraps ErrUnsupported.
package keychain
