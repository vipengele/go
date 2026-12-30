package oauth

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"sync/atomic"
)

// callbackPath is where the provider sends the browser back to.
const callbackPath = "/callback"

// callbackHandler answers the browser during one sign-in. Any program or web page on the machine can
// reach it, so a request counts only when it holds the state, which is random. That makes a check of the
// Host header worthless: a page that rebinds a name to 127.0.0.1 does not know the state.
type callbackHandler struct {
	state string
	ended atomic.Bool
	// result receives the outcome from the one request that sets ended.
	result chan callbackResult
}

type callbackResult struct {
	code string
	err  error
}

func (h *callbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// The browser may ask for /favicon.ico once another program has the port, and the URL of the page
	// holds the code.
	w.Header().Set("Referrer-Policy", "no-referrer")

	switch {
	case r.Method != http.MethodGet:
		page(w, http.StatusMethodNotAllowed, "This request is not part of a sign-in.")
	case r.URL.Path == callbackPath:
		h.callback(w, r)
	default:
		page(w, http.StatusNotFound, "This page is not part of a sign-in.")
	}
}

// callback takes the provider's answer. The state is checked before anything else in the request.
func (h *callbackHandler) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	if !equal(q.Get("state"), h.state) {
		page(w, http.StatusBadRequest, "This page does not belong to the sign-in in progress.")

		return
	}

	const denied = "The sign-in was not completed. You can close this window."

	switch {
	case q.Has("error"):
		h.end(w, http.StatusOK, denied,
			callbackResult{err: &AuthorizationError{Code: authorizationErrorCode(q.Get("error"))}})
	case q.Get("code") == "":
		h.end(w, http.StatusBadRequest, denied,
			callbackResult{err: errors.New("oauth: the callback carries no authorization code")})
	default:
		h.end(w, http.StatusOK, "You can close this window and go back to the application.",
			callbackResult{code: q.Get("code")})
	}
}

// end answers with text and hands result to the sign-in, unless an earlier request ended it.
func (h *callbackHandler) end(w http.ResponseWriter, status int, text string, result callbackResult) {
	if !h.ended.CompareAndSwap(false, true) {
		page(w, http.StatusGone, "This sign-in has already ended.")

		return
	}

	page(w, status, text)
	// The sign-in closes the connection once it has the result, so the page is sent first.
	_ = http.NewResponseController(w).Flush()

	h.result <- result
}

const pageTemplate = `<!doctype html><html lang="en"><meta charset="utf-8"><title>Sign-in</title><p>{{.}}</p></html>
`

// page writes a short page. text is constant: nothing of the request is repeated.
func page(w http.ResponseWriter, status int, text string) {
	// Buffered, since only a page with a Content-Length is whole once it is flushed. Neither the constant
	// template nor the write to a buffer can fail.
	var body bytes.Buffer
	_ = template.Must(template.New("page").Parse(pageTemplate)).Execute(&body, text)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	w.WriteHeader(status)
	_, _ = body.WriteTo(w)
}

func equal(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
