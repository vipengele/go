// Package urlredact strips the credentials URLs carry from the text of an error, so that daemon and
// its selfupdate package log and report errors through one rule.
package urlredact

import "regexp"

// redacted stands for the text a cut dropped.
const redacted = "[redacted]"

// rest matches what a cut drops: all that is left of the clause but the quote and the separator that
// end it, which its last group holds.
const rest = `.*?("?(?:: |\n)?)$`

var (
	// serverText matches what a server sent, from where it starts: to the end of the line when
	// net/http, net/textproto or net/url quotes it after the words that say what it is (a header line,
	// status line or header value, a GOAWAY's debug data, or the "port" that is the password of a URL
	// that does not parse), and to the end of the text for the body an update.StatusError prints,
	// which can hold anything.
	serverText = regexp.MustCompile(`((?:malformed MIME header[a-z :]*|malformed HTTP (?:response|status code|version)|` +
		`Content-Length(?: headers; got)?|transfer encodings?|(?:trailer|Trailer) key|` +
		`header field (?:name|value for)|pseudo-header|sent GOAWAY [^"\n]*debug|invalid port)[ :=]*)\[?\\*".*|` +
		`(unexpected status \d+: )(?s:.*)`)

	// clause matches the text up to a ": " outside quotes, which wrapping puts between messages, or to
	// the end of the line.
	clause = regexp.MustCompile(`(?:"(?:[^"\\\n]|\\.)*"|[^\n])*?(?:: |\n|$)`)

	// userinfo matches from the word that starts a URL with an @ after it: a "//", its slashes escaped
	// or not, with an @ later in the clause, or a "name:secret@host" word.
	userinfo = regexp.MustCompile(`[^\s"]*(?:(?:\\*/){2}\S.*|:\S*)@` + rest)

	// query matches from the ? or # that starts a query or a fragment. After a '/' that is any with a
	// letter or digit behind it. Elsewhere those must be in the same word, and a # that starts a word
	// needs a letter: "is it up?" and "worker #2" are prose.
	query = regexp.MustCompile(`(?:(/[^?#]*)[?#].*[\pL\pN]|\?\S*[\pL\pN]|([^\s"'(\[])#\S*[\pL\pN]|#\S*\pL)` + rest)
)

// Error returns err with its text as [Text] gives it. The result wraps err, so errors.Is and
// errors.As see the original chain. An err whose text holds nothing to strip, nil included, is
// returned as it is.
func Error(err error) error {
	if err == nil {
		return nil
	}
	raw := err.Error()
	text := Text(raw)
	if text == raw {
		return err
	}
	return &redactedError{text: text, err: err}
}

// Text returns text without the userinfo, query and fragment of any URL in it, relative ones
// included, and without the text a server sent.
//
// It does not look for URLs. A credential in a URL needs an @ after it or a ? or # before it, however
// the URL is quoted or escaped, so text without one of these is kept and any other is cut there: a
// clause, the text up to the next ": " or line end, ends in "[redacted]" from its first ? or # on, or
// from the start of the URL when an @ follows. Nothing after a cut is kept, since nothing says where
// a URL ends. Only prose is exempt: "is it up?", "worker #2" and a "name@host" with no "//" or ':'
// before it, such as a systemd unit.
//
// Limit: a URL holding a ": " outside quotes, or after an unpaired quote, is cut as two clauses.
func Text(text string) string {
	text = serverText.ReplaceAllString(text, "${1}${2}"+redacted)
	return clause.ReplaceAllStringFunc(text, func(c string) string {
		// A userinfo can hold a raw ? or #, so it goes first.
		c = userinfo.ReplaceAllString(c, redacted+"${1}")
		return query.ReplaceAllString(c, "${1}${2}"+redacted+"${3}")
	})
}

// redactedError is an error whose text is its wrapped error's with the URLs stripped.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }
