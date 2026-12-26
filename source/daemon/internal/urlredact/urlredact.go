// Package urlredact strips the credentials URLs carry from the text of an error, so that daemon and
// its selfupdate package log errors through one rule.
package urlredact

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// redactedValue replaces each query value, and the password, of a URL in logged error text.
const redactedValue = "REDACTED"

// Error returns err with the text of every *url.Error in its chain, joined branches included,
// stripped of the URL's query values, fragment and userinfo password, so a credential an HTTP
// client puts in a URL (?access_token=...) stays out of the records that carry it. The
// result wraps err, so errors.Is and errors.As see the original chain; an err with no *url.Error
// is returned as it is.
func Error(err error) error {
	urls := urlErrors(err, nil)
	if len(urls) == 0 {
		return err
	}
	// One pass with the longest URL first: a URL that is a prefix of another would otherwise
	// rewrite the start of the longer one, leaving the rest of it, credentials included, in clear.
	slices.SortFunc(urls, func(a, b *url.Error) int { return cmp.Compare(len(b.URL), len(a.URL)) })
	pairs := make([]string, 0, 4*len(urls))
	for _, ue := range urls {
		clean := redactURL(ue.URL)
		pairs = append(pairs, strconv.Quote(ue.URL), strconv.Quote(clean), ue.URL, clean)
	}
	return &urlRedactedError{text: strings.NewReplacer(pairs...).Replace(err.Error()), err: err}
}

// urlErrors appends every *url.Error in the tree of err to found.
func urlErrors(err error, found []*url.Error) []*url.Error {
	if ue, ok := err.(*url.Error); ok && ue.URL != "" { //nolint:errorlint // walks the tree itself
		found = append(found, ue)
	}
	switch u := err.(type) { //nolint:errorlint // walks the tree itself
	case interface{ Unwrap() error }:
		return urlErrors(u.Unwrap(), found)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			found = urlErrors(e, found)
		}
	}
	return found
}

// redactURL returns raw with each query value and the userinfo password replaced by redactedValue
// and the fragment dropped, keeping the scheme, host, path and query keys. A raw that does not
// parse loses everything from its query on, and its userinfo.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		head, _, _ := strings.Cut(raw, "?")
		head, _, _ = strings.Cut(head, "#")
		if scheme, rest, ok := strings.Cut(head, "://"); ok {
			if i := strings.LastIndex(rest, "@"); i >= 0 {
				return scheme + "://" + rest[i+1:]
			}
		}
		return head
	}
	if u.RawQuery != "" {
		pairs := strings.Split(u.RawQuery, "&")
		for i, p := range pairs {
			if key, _, ok := strings.Cut(p, "="); ok {
				pairs[i] = key + "=" + redactedValue
			}
		}
		u.RawQuery = strings.Join(pairs, "&")
	}
	u.Fragment, u.RawFragment = "", ""
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), redactedValue)
	}
	return u.String()
}

// urlRedactedError is an error whose text is its wrapped error's with URL credentials stripped.
type urlRedactedError struct {
	text string
	err  error
}

func (e *urlRedactedError) Error() string { return e.text }
func (e *urlRedactedError) Unwrap() error { return e.err }
