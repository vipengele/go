// Package urlredact strips the credentials URLs carry from the text of an error, so that daemon and
// its selfupdate package log and report errors through one rule.
package urlredact

import (
	"regexp"
	"strconv"
	"strings"
)

// redactedURL replaces a URL no part of which is known to be free of a credential.
const redactedURL = "[URL redacted]"

// quoted matches a string in the form %q prints, which holds no raw newline.
const quoted = `"(?:[^"\\\n]|\\.)*"`

var (
	// serverText matches a value that net/http, net/textproto or net/url quotes, one or a list,
	// after the words that say what it is: a header line, status line or header value the server
	// sent, a GOAWAY's debug data, or the "port" that is the password of a URL that does not parse.
	serverText = regexp.MustCompile(`((?:malformed MIME header[a-z :]*|malformed HTTP (?:response|status code|version)|` +
		`Content-Length(?: headers; got)?|transfer encodings?|(?:trailer|Trailer) key|` +
		`header field (?:name|value for)|pseudo-header|sent GOAWAY [^"\n]*debug|invalid port)[ :=]*)` +
		`\[?` + quoted + `(?: ` + quoted + `)*\]?`)

	// token matches a quoted string, or a word that holds a URL.
	token = regexp.MustCompile(quoted + `|[^\s"]*://\S*`)

	// closing matches the punctuation that ends a word and belongs to the sentence around it.
	closing = regexp.MustCompile(`[)\]}>"']?[:;,.]?$`)

	// special matches the scheme of a URL, or the start of a query or a fragment. A # after a space
	// is text, as in "worker #2".
	special = regexp.MustCompile(`(?:^|[a-zA-Z0-9+.-]*:)//|\?|(?:^|\S)#`)
)

// Error returns err with every URL in its text cut to scheme, host and path, whichever error printed
// it: the userinfo, the query and the fragment, any of which can hold a credential, are dropped. A
// URL with an @ after its host is replaced whole, since the @ can end a userinfo that holds a raw
// '/', '?' or '#'. A quoted string that is no URL loses what follows a ? or #, as a relative URL
// does, and the server's text net/http quotes from a malformed response is replaced.
//
// The result wraps err, so errors.Is and errors.As see the original chain. An err whose text holds
// nothing to strip, nil included, is returned as it is.
func Error(err error) error {
	if err == nil {
		return nil
	}
	raw := err.Error()
	text := redact(raw)
	if text == raw {
		return err
	}
	return &redactedError{text: text, err: err}
}

// redact returns text with its URLs and the server's text stripped.
//
// Limits: outside quotes a URL ends at its first space and a relative URL is not recognised, and an
// unpaired quote earlier on a line makes the quoted strings after it read as unquoted.
func redact(text string) string {
	return token.ReplaceAllStringFunc(redactServerText(text), func(tok string) string {
		if tok[0] != '"' {
			end := closing.FindStringIndex(tok)[0]
			return clean(tok[:end]) + tok[end:]
		}
		s, err := strconv.Unquote(tok)
		if err != nil {
			// Not Go's quoting, such as a JSON string with an escape Go lacks.
			return `"` + clean(tok[1:len(tok)-1]) + `"`
		}
		if c := clean(redactServerText(s)); c != s {
			return strconv.Quote(c)
		}
		return tok
	})
}

// redactServerText returns text with each value serverText matches replaced.
func redactServerText(text string) string {
	return serverText.ReplaceAllString(text, "${1}[redacted]")
}

// clean returns s, a quoted string without its quotes or an unquoted word, stripped from its first
// URL, query or fragment on. All that follows counts as part of that URL: a URL can hold a space, a
// quote or another URL, so nothing in s says where it ends.
func clean(s string) string {
	loc := special.FindStringIndex(s)
	if loc == nil {
		return s
	}
	if s[loc[1]-1] == '/' {
		return s[:loc[0]] + cleanURL(s[loc[0]:loc[1]], s[loc[1]:])
	}
	return s[:loc[1]-1]
}

// cleanURL returns the URL made of scheme, its "//" included, and rest without its userinfo, query
// and fragment, or redactedURL when an @ follows the authority. It works on the text because a URL
// that does not parse, or whose userinfo net/http masked, needs the same care.
func cleanURL(scheme, rest string) string {
	authority, path := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority, path = rest[:i], rest[i:]
	}
	if strings.Contains(path, "@") {
		return redactedURL
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	return scheme + authority[strings.LastIndex(authority, "@")+1:] + path
}

// redactedError is an error whose text is its wrapped error's with the URLs stripped.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }
