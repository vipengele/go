package redaction

import (
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// withheldText stands for a withheld message, or for the withheld part of a *url.Error's URL. It is no
// marker, as no Rule writes it.
const withheldText = "[redacted]"

var (
	// suspect matches a message that may hold a URL credential or text a server sent. It answers only
	// whether, never where. Its branches are:
	//   - an @ after a ':' or a "//", its slashes escaped or not: a userinfo;
	//   - a ? or # with a letter or digit anywhere after it, in a message that holds a '/' or a '%'
	//     before it;
	//   - without those, a ? or # with a letter or digit in the same word. A # that starts a word
	//     needs a letter, so that "is it up?" and "worker #2" are prose;
	//   - a quoted string after a URL, which is what the server answered;
	//   - the body an update.StatusError prints.
	suspect = regexp.MustCompile(`(?s)(?::|(?:\\*/){2}).*@|[/%].*[?#].*[\pL\pN]|` +
		`\?\S*[\pL\pN]|[^\s"'(\[]#\S*[\pL\pN]|#\S*\pL|` +
		`(?:\\*/){2}[^"]*"[^"]*"|unexpected status \d+: `)

	// status matches the part of an update.StatusError's message that is safe to show.
	status = regexp.MustCompile(`unexpected status \d+`)
)

// Error returns err with a text that holds no URL credential, whatever [Redaction] the application
// uses; [Redactor.Error] applies it under [Redaction.HTTP] only. The result wraps err, so errors.Is and
// errors.As see the original chain. An err whose text holds nothing to withhold, nil and a result of
// Error included, is returned as it is, so a second pass changes nothing.
//
// The text is built from the chain, one error at a time, and each error's own message, its text
// without that of the errors it wraps, is kept whole or withheld whole. So nothing depends on where
// in a message a URL starts or ends, and the cause of a withheld message still shows:
//
//   - A *url.Error keeps its operation and its URL up to the query or fragment. A URL with an @ is
//     withheld, since nothing in it is known to be free of a userinfo.
//   - Any other message is withheld when it may hold a URL credential, whichever error printed it and
//     however it is quoted. With no cause to show, the type of the error and the status of an
//     update.StatusError are given in its place.
//   - A message that quotes anything is withheld below a message that names a URL, and when its error
//     is of net/http or net/textproto: they quote what a server sent. One with no cause to show keeps
//     what is before the first quote.
//
// Limit: an error flattened into a string has no chain, so it is withheld as one message, and text a
// server sent is not recognised in a flattened one that names no URL.
func Error(err error) error {
	if err == nil {
		return nil
	}
	text := render(err, false)
	if text == err.Error() {
		return err
	}
	return &redactedError{text: text, err: err}
}

// ErrorText returns text, the text of an error whose chain is lost, or "[redacted]" and the status of an
// update.StatusError when text may hold a URL credential: a string has no chain to tell a URL from what
// follows it, so all of it is withheld.
func ErrorText(text string) string {
	if !suspect.MatchString(text) {
		return text
	}
	return withhold(text)
}

// withhold returns what stands for message, with the status of an update.StatusError kept.
func withhold(message string) string {
	if s := status.FindString(message); s != "" {
		return withheldText + ": " + s
	}
	return withheldText
}

// render returns the text of err as Error describes it. fromPeer says that an error around err names a
// URL, so that what err quotes may be what a server sent.
func render(err error, fromPeer bool) string {
	switch e := err.(type) { //nolint:errorlint // each error of the chain is rendered by itself
	case *redactedError:
		// Its text, judged as a message, would lose the causes it shows.
		return render(e.err, fromPeer)
	case *url.Error:
		if e.Err != nil {
			return fmt.Sprintf("%s %s: %s", e.Op, strconv.Quote(showURL(e.URL)), renderCause(e))
		}
	}

	// own is the message of err without the texts of its causes. A cause whose text err does not print
	// is not shown.
	raw := err.Error()
	var own strings.Builder
	var shown []error
	rest := raw
	for _, cause := range causes(err) {
		before, after, ok := strings.Cut(rest, cause.Error())
		if !ok {
			continue
		}
		own.WriteString(before + " ")
		shown = append(shown, cause)
		rest = after
	}
	own.WriteString(rest)
	message := own.String()

	quotesPeer := fromPeer || isNetHTTP(err)
	before, _, quotes := strings.Cut(message, `"`)
	withheld := suspect.MatchString(message)
	if len(shown) == 0 {
		switch {
		case withheld:
			return fmt.Sprintf("%T %s", err, withhold(message))
		case quotesPeer && quotes:
			return before + withheldText
		}
		return raw
	}
	withheld = withheld || quotesPeer && quotes

	fromPeer = fromPeer || strings.Contains(message, "//")
	var pieces strings.Builder
	rest = raw
	for _, cause := range shown {
		before, after, _ := strings.Cut(rest, cause.Error())
		if withheld {
			before = ": "
		}
		pieces.WriteString(before + render(cause, fromPeer))
		rest = after
	}
	if withheld {
		return withhold(message) + pieces.String()
	}
	return pieces.String() + rest
}

// causes returns the errors err wraps directly.
func causes(err error) []error {
	var all []error
	switch u := err.(type) { //nolint:errorlint // each error of the chain is rendered by itself
	case interface{ Unwrap() error }:
		all = []error{u.Unwrap()}
	case interface{ Unwrap() []error }:
		all = u.Unwrap()
	}
	var set []error
	for _, cause := range all {
		if cause != nil {
			set = append(set, cause)
		}
	}
	return set
}

// showURL returns the part of raw, a URL and nothing else, that holds no credential.
func showURL(raw string) string {
	if strings.Contains(raw, "@") {
		return withheldText
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i] + withheldText
	}
	return raw
}

// renderCause returns the text of the cause of ue. A userinfo with a raw '/', '?' or '#' is read as the
// host, which a dial error then names, so a cause that names it is withheld.
func renderCause(ue *url.Error) string {
	if strings.Contains(ue.URL, "@") {
		u, err := url.Parse(ue.URL)
		if err == nil && u.User == nil && u.Host != "" && strings.Contains(ue.Err.Error(), u.Hostname()) {
			return withheldText
		}
	}
	return render(ue.Err, true)
}

// isNetHTTP reports whether the type of err is one of net/textproto or of net/http and the packages
// below it.
func isNetHTTP(err error) bool {
	t := reflect.TypeOf(err)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath() == "net/textproto" || strings.HasPrefix(t.PkgPath()+"/", "net/http/")
}

// redactedError is an error with the text Error gives its wrapped error.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }
