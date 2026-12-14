package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
)

// maxRequestIDLen is the longest inbound X-Request-Id kept.
const maxRequestIDLen = 128

type requestIDKey struct{}

// RequestID returns the ID of the request whose context is ctx, or "" when the request did not
// pass through a server built by Build.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// requestID returns middleware that gives every request an ID: the inbound X-Request-Id when the
// request carries exactly one that is well-formed, otherwise 32 hex digits from crypto/rand. A
// malformed value is replaced, never rejected. The ID is set on the response header and on the
// request header X-Request-Id, so a reader of either never sees a client value that is not
// well-formed, and stored in the request context for RequestID. Nothing in it can panic: reading
// crypto/rand never returns an error.
func requestID() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := ""
			if values := r.Header.Values("X-Request-Id"); len(values) == 1 && wellFormedRequestID(values[0]) {
				id = values[0]
			} else {
				id = newRequestID()
			}
			r.Header.Set("X-Request-Id", id)
			w.Header().Set("X-Request-Id", id)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
		})
	}
}

// wellFormedRequestID reports whether id is 1 to maxRequestIDLen characters from [A-Za-z0-9._-].
func wellFormedRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// newRequestID returns 32 hex digits from crypto/rand.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
