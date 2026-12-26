package ai

import (
	"errors"
	"strconv"
)

// Text is a piece of text, in a Prompt or in the content of a Message.
//
// Cache marks it as part of the stable prefix of the request, which the adapter lets the provider
// cache. An unmarked item may vary between requests, so it follows every marked one.
type Text struct {
	Text  string
	Cache bool
}

// Prompt is the ordered blocks of text a caller writes for a model: the system instructions of a request, or
// what a query asks.
type Prompt []Text

// Validate checks that the cacheable blocks form a leading run: one after an uncacheable block is invalid.
// The error is an *Error of Kind InvalidRequest naming the position of the first such block.
func (p Prompt) Validate() error {
	ended := false
	for i, t := range p {
		switch {
		case !t.Cache:
			ended = true
		case ended:
			return &Error{Kind: InvalidRequest, Err: Printable(errors.New(
				"system block " + strconv.Itoa(i) + ": a cacheable item follows an uncacheable one"))}
		}
	}
	return nil
}
